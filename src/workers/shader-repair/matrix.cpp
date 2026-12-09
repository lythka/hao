#include "passes.h"
#include "llvm/IR/IRBuilder.h"
#include "llvm/IR/IntrinsicInst.h"
#include "llvm/IR/NoFolder.h"
#include <map>
#include <regex>
#include <stdexcept>

using namespace llvm;
namespace shader {
struct MatrixBindings {
  Argument *lane = nullptr, *local = nullptr;
};
static std::map<Function *, MatrixBindings> matrixBindings(Module &m) {
  auto *kernels = m.getNamedMetadata("air.kernel");
  check(kernels, "missing matrix kernel metadata");
  std::map<Function *, MatrixBindings> bindings;
  for (auto *n : kernels->operands()) {
    check(n->getNumOperands() >= 3, "unknown kernel signature");
    auto *f = mdconst::dyn_extract_or_null<Function>(n->getOperand(0));
    auto *args = dyn_cast_or_null<MDNode>(n->getOperand(2));
    check(f && args, "missing kernel arguments");
    for (auto &op : args->operands()) {
      auto *arg = dyn_cast_or_null<MDNode>(op);
      check(arg && arg->getNumOperands(), "unknown kernel argument");
      auto *idx = mdconst::dyn_extract_or_null<ConstantInt>(arg->getOperand(0));
      for (auto &field : arg->operands()) {
        auto s = text(field);
        if (s != "air.thread_index_in_simdgroup" &&
            s != "air.thread_position_in_threadgroup")
          continue;
        check(idx && idx->getLimitedValue() < f->arg_size(),
              "invalid matrix builtin");
        auto &b = bindings[f];
        (s == "air.thread_index_in_simdgroup" ? b.lane : b.local) =
            f->getArg(idx->getLimitedValue());
      }
    }
  }
  bool changed;
  do {
    changed = false;
    for (auto &f : m) {
      if (!bindings.count(&f))
        continue;
      auto parent = bindings.at(&f);
      for (auto &bb : f)
        for (auto &i : bb)
          if (auto *c = dyn_cast<CallInst>(&i)) {
            auto *target = c->getCalledFunction();
            if (!target || target->isDeclaration())
              continue;
            for (unsigned j = 0; j < c->arg_size(); ++j) {
              auto *arg = c->getArgOperand(j);
              if (arg != parent.lane && arg != parent.local)
                continue;
              check(j < target->arg_size(), "vararg matrix builtin");
              auto &b = bindings[target];
              auto &member = arg == parent.lane ? b.lane : b.local;
              auto *param = target->getArg(j);
              check(!member || member == param, "ambiguous matrix builtin");
              changed |= !member;
              member = param;
            }
          }
    }
  } while (changed);
  return bindings;
}
class MatrixOperand {
  const Names &names;
  Value *ptr, *index = nullptr, *lane;
  Type *storage, *result;
  unsigned scale = 0;
  std::set<Value *> visited;
  bool depends(Value *v, std::set<Value *> &seen) const {
    if (v == lane)
      return true;
    auto *i = dyn_cast<Instruction>(v);
    if (!i || !seen.insert(v).second)
      return false;
    for (Value *op : i->operand_values())
      if (depends(op, seen))
        return true;
    return false;
  }
  bool depends(Value *v) const {
    std::set<Value *> seen;
    return depends(v, seen);
  }
  void trace(Value *v) {
    if (!visited.insert(v).second || isa<Argument>(v))
      return;
    if (auto *gep = dyn_cast<GetElementPtrInst>(v)) {
      check(gep->getNumIndices() == 1, "unknown shared matrix address");
      auto *i = gep->getOperand(1);
      if (depends(i)) {
        auto *t = gep->getSourceElementType();
        check(i->getType()->isIntegerTy(64) &&
                  (t == storage || t == FixedVectorType::get(storage, 2)),
              "unknown shared matrix stride");
        unsigned stride = t == storage ? 1 : 2;
        check(!index || (index == i && scale == stride),
              "ambiguous matrix index");
        index = i;
        scale = stride;
      } else
        check(isa<ConstantInt>(i), "nonconstant shared matrix stride");
      trace(gep->getPointerOperand());
    } else if (auto *bc = dyn_cast<BitCastInst>(v))
      trace(bc->getOperand(0));
    else if (auto *p = dyn_cast<PHINode>(v))
      for (Value *i : p->incoming_values())
        trace(i);
    else
      throw InputError("unsupported-air", "unknown shared matrix pointer");
  }
  Value *offsetAt(IRBuilder<NoFolder> &b, Value *v, Value *newLane,
                  std::map<Value *, Value *> &cache, const Twine &tag) {
    if (v == lane)
      return newLane;
    if (!depends(v))
      return v;
    if (cache.count(v))
      return cache.at(v);
    auto *ins = cast<Instruction>(v);
    switch (ins->getOpcode()) {
    case Instruction::ZExt:
    case Instruction::SExt:
    case Instruction::Trunc:
    case Instruction::And:
    case Instruction::Or:
    case Instruction::Shl:
    case Instruction::LShr:
    case Instruction::Add:
    case Instruction::Mul:
      break;
    default:
      throw InputError("unsupported-air",
                       "unknown lane-dependent matrix address");
    }
    SmallVector<Value *, 2> args;
    for (Value *op : ins->operand_values())
      args.push_back(offsetAt(b, op, newLane, cache, tag));
    auto *copy = ins->clone();
    for (unsigned i = 0; i < args.size(); ++i)
      copy->setOperand(i, args[i]);
    b.Insert(copy);
    return cache[v] = named(copy, tag + names.of(v));
  }

public:
  MatrixOperand(Value *value, Value *lane, Type *result, const Names &names)
      : names(names), lane(lane), storage(result), result(result) {
    if (auto *c = dyn_cast<CallInst>(value)) {
      check(c->getCalledFunction() &&
                c->getCalledFunction()->getName() ==
                    "air.convert.f.v2f32.f.v2f16" &&
                c->arg_size() == 1 && result->isFloatTy(),
            "unknown matrix conversion");
      value = c->getArgOperand(0);
      storage = Type::getHalfTy(result->getContext());
    }
    auto *load = dyn_cast<LoadInst>(value);
    check(load && !load->isVolatile() && !load->isAtomic() &&
              load->getPointerAddressSpace() == 3 &&
              load->getType() == FixedVectorType::get(storage, 2),
          "matrix input must be a shared vector load");
    ptr = load->getPointerOperand();
    trace(ptr);
    check(index, "missing matrix index");
  }
  Value *fetch(IRBuilder<NoFolder> &b, Value *newLane, unsigned component,
               const Twine &tag) {
    std::map<Value *, Value *> cache;
    auto *other = offsetAt(b, index, newLane, cache, tag);
    auto *delta = named(b.CreateSub(other, index), tag + "delta");
    if (scale != 1)
      delta = named(b.CreateMul(delta, b.getInt64(scale)), tag + "scaled");
    if (component)
      delta =
          named(b.CreateAdd(delta, b.getInt64(component)), tag + "component");
    auto *base =
        named(b.CreateBitCast(ptr, storage->getPointerTo(3)), tag + "base");
    auto *addr = named(b.CreateGEP(storage, base, delta), tag + "addr");
    Value *v = named(
        b.CreateAlignedLoad(storage, addr, Align(storage->isFloatTy() ? 4 : 2)),
        tag + "value");
    return result != storage
               ? named(b.CreateFPExt(v, result), tag + "converted")
               : v;
  }
};
bool matrix(Module &m) {
  struct Site {
    CallInst *call;
    unsigned size;
  };
  std::vector<Site> sites;
  for (auto &f : m) {
    if (!f.getName().startswith("llvm.agx2.") ||
        !f.getName().contains("matmad"))
      continue;
    static const std::regex signature(
        R"(llvm\.agx2\.f(16|32)matmad(4|8)x\2\.v2f\1)");
    check(f.isDeclaration() && !f.isVarArg() &&
              std::regex_match(f.getName().str(), signature),
          "unknown matrix multiply");
    calls(f);
  }
  // The rewritten calls are counted in the assembly's order.
  for (auto &callee : callsInOrder(m))
    if (callee.first->getName().startswith("llvm.agx2.") &&
        callee.first->getName().contains("matmad"))
      for (auto *c : callee.second)
        sites.push_back({c, callee.first->getName().contains("4x4") ? 4u : 8u});
  if (sites.empty())
    return false;
  auto bindings = matrixBindings(m);
  std::set<Function *> changed;
  Names names(m);
  unsigned count = 0;
  for (auto site : sites) {
    auto *c = site.call;
    names.read(*c->getFunction());
    const std::string own = ("sharedmatrix" + Twine(count++) + ".").str();
    auto binding = bindings[c->getFunction()];
    auto *lane = binding.lane, *local = binding.local;
    IRBuilder<NoFolder> b(c);
    check(lane && local && lane->getType()->isIntegerTy(16) &&
              local->getType() == FixedVectorType::get(b.getInt32Ty(), 3),
          "missing matrix lane or thread position");
    auto *vec = dyn_cast<FixedVectorType>(c->getType());
    check(vec && vec->getNumElements() == 2 &&
              (c->getCalledFunction()->getName().endswith(".v2f32")
                   ? vec->getElementType()->isFloatTy()
                   : vec->getElementType()->isHalfTy()) &&
              c->arg_size() == 3 &&
              llvm::all_of(
                  c->args(),
                  [vec](const Use &arg) { return arg->getType() == vec; }),
          "unknown matrix signature");
    Type *t = vec->getElementType();
    MatrixOperand a(c->getArgOperand(0), lane, t, names),
        d(c->getArgOperand(1), lane, t, names);
    StringRef symbol = t->isFloatTy() ? "air.fma.f32" : "air.fma.f16";
    auto *type = FunctionType::get(t, {t, t, t}, false);
    auto *fma = m.getFunction(symbol);
    if (!fma) {
      fma = Function::Create(type, GlobalValue::ExternalLinkage, symbol, m);
      fma->addFnAttr(Attribute::NoUnwind);
      fma->addFnAttr(Attribute::ReadNone);
    }
    check(fma->isDeclaration() && fma->getFunctionType() == type,
          "incompatible matrix fma");
    auto *row = named(b.CreateAnd(lane, b.getInt16(site.size == 4 ? -2 : 22)),
                      own + "arow");
    auto *col = named(b.CreateAnd(lane, b.getInt16(site.size == 4 ? -7 : 9)),
                      own + "bcol");
    Value *acc[2];
    for (unsigned j = 0; j < 2; ++j)
      acc[j] = named(b.CreateExtractElement(c->getArgOperand(2), b.getInt32(j)),
                     own + "c" + Twine(j));
    for (unsigned k = 0; k < site.size; ++k) {
      auto *ai = named(b.CreateOr(row, b.getInt16((k & 3) / 2 + (k & 4) * 2)),
                       own + "ai" + Twine(k));
      auto *bi = named(b.CreateOr(col, b.getInt16((k & 3) * 2 + (k & 4) * 4)),
                       own + "bi" + Twine(k));
      auto *av = a.fetch(b, ai, k & 1, own + "a" + Twine(k) + ".");
      for (unsigned j = 0; j < 2; ++j) {
        auto *dv =
            d.fetch(b, bi, j, own + "b" + Twine(k) + "_" + Twine(j) + ".");
        acc[j] = named(b.CreateCall(fma, {av, dv, acc[j]}),
                       own + "acc" + Twine(k) + "_" + Twine(j));
      }
    }
    auto *v = named(
        b.CreateInsertElement(UndefValue::get(vec), acc[0], b.getInt32(0)),
        own + "result");
    v = b.CreateInsertElement(v, acc[1], b.getInt32(1));
    v->takeName(c);
    changed.insert(c->getFunction());
    c->replaceAllUsesWith(v);
    c->eraseFromParent();
  }
  for (auto *f : changed) {
    auto b = bindings.at(f);
    IRBuilder<NoFolder> build(&*f->getEntryBlock().getFirstInsertionPt());
    auto *x = named(build.CreateExtractElement(b.local, build.getInt32(0)),
                    "matrix.local_x");
    b.lane->replaceAllUsesWith(
        named(build.CreateTrunc(x, build.getInt16Ty()), "matrix.logical_lane"));
  }
  return true;
}
} // namespace shader
