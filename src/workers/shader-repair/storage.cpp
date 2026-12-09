#include "passes.h"
#include "llvm/IR/IRBuilder.h"
#include "llvm/IR/IntrinsicInst.h"
#include "llvm/IR/NoFolder.h"
#include <map>
#include <stdexcept>

using namespace llvm;
namespace shader {
bool lifetime(User *u) {
  auto *i = dyn_cast<IntrinsicInst>(u);
  return i && (i->getIntrinsicID() == Intrinsic::lifetime_start ||
               i->getIntrinsicID() == Intrinsic::lifetime_end);
}
static bool half2(Type *ty) {
  auto *v = dyn_cast<FixedVectorType>(ty);
  return v && v->getNumElements() == 2 && v->getElementType()->isHalfTy();
}
static std::vector<LoadInst *> privateLoads(Module &m, bool scalar = false) {
  std::set<Value *> dynamic;
  std::vector<Value *> work;
  std::vector<LoadInst *> loads;
  for (auto &f : m)
    for (auto &bb : f)
      for (auto &i : bb) {
        if (auto *g = dyn_cast<GetElementPtrInst>(&i);
            g && !g->hasAllConstantIndices())
          work.push_back(g);
        if (auto *ld = dyn_cast<LoadInst>(&i);
            ld && ld->getPointerAddressSpace() == 0 &&
            (scalar ? ld->getType()->isHalfTy() : half2(ld->getType())))
          loads.push_back(ld);
      }
  if (loads.empty())
    return {};
  while (!work.empty()) {
    Value *v = work.back();
    work.pop_back();
    if (!dynamic.insert(v).second)
      continue;
    for (Use &u : v->uses()) {
      auto *ins = dyn_cast<Instruction>(u.getUser());
      if (!ins)
        continue;
      if (isa<BitCastInst>(ins) || isa<PHINode>(ins) || isa<SelectInst>(ins) ||
          (isa<GetElementPtrInst>(ins) && u.getOperandNo() == 0))
        work.push_back(ins);
      if (auto *c = dyn_cast<CallInst>(ins);
          c && c->isArgOperand(&u) && c->getCalledFunction() &&
          c->getCalledFunction()->hasLocalLinkage() &&
          c->getArgOperandNo(&u) < c->getCalledFunction()->arg_size())
        work.push_back(c->getCalledFunction()->getArg(c->getArgOperandNo(&u)));
    }
  }
  llvm::erase_if(
      loads, [&](auto *ld) { return !dynamic.count(ld->getPointerOperand()); });
  return loads;
}
static bool constantTable(LoadInst &ld, Names &names) {
  auto *g = dyn_cast<GetElementPtrInst>(ld.getPointerOperand());
  auto *root = g ? dyn_cast<AllocaInst>(g->getPointerOperand()) : nullptr;
  auto *arr = root ? dyn_cast<ArrayType>(root->getAllocatedType()) : nullptr;
  if (!arr || root->getParent() != &root->getFunction()->getEntryBlock() ||
      !half2(arr->getElementType()) || !arr->getNumElements() ||
      arr->getNumElements() > 1024 || ld.isVolatile() || ld.isAtomic())
    return false;
  std::vector<Constant *> init(arr->getNumElements());
  for (auto *user : root->users()) {
    if (auto *cast = dyn_cast<BitCastInst>(user)) {
      for (auto *u : cast->users())
        if (!lifetime(u))
          return false;
      continue;
    }
    auto *gep = dyn_cast<GetElementPtrInst>(user);
    if (!gep || !gep->isInBounds() || gep->getNumIndices() != 2 ||
        !isa<ConstantInt>(gep->getOperand(1)) ||
        !cast<ConstantInt>(gep->getOperand(1))->isZero())
      return false;
    for (auto *u : gep->users()) {
      if (isa<LoadInst>(u))
        continue;
      auto *st = dyn_cast<StoreInst>(u);
      auto *index = dyn_cast<ConstantInt>(gep->getOperand(2));
      if (!st || st->getPointerOperand() != gep || st->isVolatile() ||
          st->isAtomic() || st->getParent() != root->getParent() ||
          (ld.getParent() == st->getParent() && !st->comesBefore(&ld)) ||
          !index || index->getLimitedValue() >= init.size() ||
          init[index->getLimitedValue()])
        return false;
      auto *v = dyn_cast<Constant>(st->getValueOperand());
      if (!v || !half2(v->getType()) ||
          !isa_and_nonnull<ConstantFP>(v->getAggregateElement(0u)) ||
          !isa_and_nonnull<ConstantFP>(v->getAggregateElement(1u)))
        return false;
      init[index->getLimitedValue()] = v;
    }
  }
  if (llvm::is_contained(init, nullptr))
    return false;
  IRBuilder<NoFolder> b(&ld);
  Function &f = *ld.getFunction();
  names.read(f);
  const std::string own = "compat.half2." + names.of(&ld);
  Value *v = init.back(), *index = g->getOperand(2);
  for (size_t k = init.size() - 1; k--;) {
    auto *test = b.CreateICmpEQ(index, ConstantInt::get(index->getType(), k),
                                unused(f, own + ".is" + Twine(k)));
    v = b.CreateSelect(test, init[k], v,
                       k ? unused(f, own + ".v" + Twine(k)) : std::string());
  }
  if (init.size() == 1)
    v = b.CreateSelect(b.getTrue(), v, v);
  v->takeName(&ld);
  ld.replaceAllUsesWith(v);
  ld.eraseFromParent();
  return true;
}
static Type *widenStorage(Type *ty) {
  if (half2(ty))
    return FixedVectorType::get(Type::getInt32Ty(ty->getContext()), 2);
  if (auto *arr = dyn_cast<ArrayType>(ty))
    if (auto *elem = widenStorage(arr->getElementType()))
      return ArrayType::get(elem, arr->getNumElements());
  return nullptr;
}
// A store has no name of its own: its values are named after its line.
struct Listing {
  Names names;
  std::map<Function *, std::map<const Instruction *, unsigned>> lines;
  explicit Listing(Module &m) : names(m) {}
  void read(Function &f) {
    names.read(f);
    if (!lines.count(&f))
      lines[&f] = shader::lines(f);
  }
};
static bool wideRoot(AllocaInst &root, Listing &listing) {
  Type *oldTy = root.getAllocatedType();
  auto *record = dyn_cast<StructType>(oldTy);
  if (record && (record->isPacked() || record->getNumElements() != 1))
    return false;
  auto *array = dyn_cast<ArrayType>(record ? record->getElementType(0) : oldTy);
  auto *newTy = array ? widenStorage(array) : nullptr;
  if (!newTy || root.isArrayAllocation())
    return false;
  std::vector<Value *> pointers{&root};
  std::set<Instruction *> touched;
  std::vector<Instruction *> ops;
  const size_t bytes =
      root.getModule()->getDataLayout().getTypeAllocSize(array);
  bool hasLoad = false;
  for (size_t i = 0; i < pointers.size(); ++i)
    for (auto *u : pointers[i]->users()) {
      auto *ins = dyn_cast<Instruction>(u);
      if (!ins || !touched.insert(ins).second)
        continue;
      bool cast = isa<BitCastInst>(pointers[i]);
      if (!cast && isa<GetElementPtrInst>(ins)) {
        auto *g = llvm::cast<GetElementPtrInst>(ins);
        if (g->getPointerOperand() != pointers[i])
          return false;
        if (record && pointers[i] == &root &&
            (g->getNumIndices() < 2 || !isa<ConstantInt>(g->getOperand(1)) ||
             !llvm::cast<ConstantInt>(g->getOperand(1))->isZero() ||
             !integer(g->getOperand(2), 32, 0)))
          return false;
        if (!widenStorage(g->getResultElementType()))
          return false;
        pointers.push_back(ins);
      } else if (!cast && pointers[i] == &root && isa<BitCastInst>(ins) &&
                 ins->getType() == Type::getInt8PtrTy(root.getContext()))
        pointers.push_back(ins);
      else if (!cast && isa<LoadInst>(ins) && half2(ins->getType()) &&
               !llvm::cast<LoadInst>(ins)->isAtomic())
        hasLoad = true;
      else if (!cast && isa<StoreInst>(ins)) {
        auto *s = llvm::cast<StoreInst>(ins);
        if (!half2(s->getValueOperand()->getType()) ||
            s->getPointerOperand() != pointers[i] || s->isAtomic())
          return false;
      } else if (cast && lifetime(ins)) {
        if (!isa<ConstantInt>(ins->getOperand(0)))
          return false;
      } else if (cast && isa<MemSetInst>(ins)) {
        auto *s = llvm::cast<MemSetInst>(ins);
        auto extent = s->getParamDereferenceableBytes(0);
        if ((extent && extent != bytes) ||
            s->getDestAlign().valueOrOne() > root.getAlign() ||
            pointers[i] != s->getRawDest() ||
            llvm::cast<BitCastInst>(pointers[i])->getOperand(0) != &root ||
            !integer(s->getValue(), 8, 0) ||
            !isa<ConstantInt>(s->getLength()) ||
            llvm::cast<ConstantInt>(s->getLength())->getLimitedValue() !=
                bytes ||
            s->isVolatile())
          return false;
      } else
        return false;
      ops.push_back(ins);
    }
  if (!hasLoad)
    return false;
  Function &f = *root.getFunction();
  listing.read(f);
  IRBuilder<NoFolder> b(&root);
  auto *newRoot = b.CreateAlloca(newTy);
  newRoot->setAlignment(root.getAlign());
  newRoot->takeName(&root);
  std::map<Value *, Value *> map{{&root, newRoot}};
  auto *i32v = FixedVectorType::get(b.getInt32Ty(), 2),
       *i16v = FixedVectorType::get(b.getInt16Ty(), 2);
  for (auto *ins : ops) {
    b.SetInsertPoint(ins);
    if (auto *g = dyn_cast<GetElementPtrInst>(ins)) {
      SmallVector<Value *, 4> indices(g->idx_begin(), g->idx_end());
      bool flat = record && g->getPointerOperand() == &root;
      if (flat)
        indices.erase(indices.begin() + 1);
      auto *ty = flat ? newTy : widenStorage(g->getSourceElementType());
      auto *v = b.CreateGEP(ty, map.at(g->getPointerOperand()), indices);
      llvm::cast<GetElementPtrInst>(v)->setIsInBounds(g->isInBounds());
      v->takeName(g);
      map[g] = v;
    } else if (auto *c = dyn_cast<BitCastInst>(ins)) {
      auto *v = b.CreateBitCast(map.at(c->getOperand(0)), c->getType());
      v->takeName(c);
      map[c] = v;
    } else if (auto *l = dyn_cast<LoadInst>(ins)) {
      const std::string own = "compat.wide." + listing.names.of(l);
      auto *wide =
          b.CreateAlignedLoad(i32v, map.at(l->getPointerOperand()),
                              l->getAlign(), true, unused(f, own + ".bits"));
      auto *v = b.CreateBitCast(
          b.CreateTrunc(wide, i16v, unused(f, own + ".half")), l->getType());
      v->takeName(l);
      l->replaceAllUsesWith(v);
    } else if (auto *s = dyn_cast<StoreInst>(ins)) {
      const std::string own =
          ("compat.wide.store." + Twine(listing.lines.at(&f).at(s))).str();
      auto *bits =
          b.CreateBitCast(s->getValueOperand(), i16v, unused(f, own + ".bits"));
      auto *v = b.CreateZExt(bits, i32v, unused(f, own + ".wide"));
      b.CreateAlignedStore(v, map.at(s->getPointerOperand()), s->getAlign(),
                           s->isVolatile());
    } else {
      auto *copy = llvm::cast<CallInst>(ins->clone());
      copy->insertBefore(ins);
      unsigned n = lifetime(ins) ? 0 : 2, p = lifetime(ins) ? 1 : 0;
      auto *len = llvm::cast<ConstantInt>(copy->getArgOperand(n));
      if (!len->isNegative())
        copy->setArgOperand(
            n, ConstantInt::get(len->getType(), len->getValue() * 2));
      if (isa<MemSetInst>(ins) && copy->getParamDereferenceableBytes(0))
        copy->addDereferenceableParamAttr(0, bytes * 2);
      copy->setArgOperand(p, map.at(copy->getArgOperand(p)));
    }
  }
  for (auto *ins : llvm::reverse(ops))
    ins->eraseFromParent();
  root.eraseFromParent();
  return true;
}
static void privateStorage(Module &m) {
  Names names(m);
  for (auto *ld : privateLoads(m))
    constantTable(*ld, names);
  if (privateLoads(m).empty())
    return;
  Listing listing(m);
  std::set<Function *> changed;
  std::vector<AllocaInst *> roots;
  for (auto &f : m)
    for (auto &bb : f)
      for (auto &i : bb)
        if (auto *a = dyn_cast<AllocaInst>(&i))
          roots.push_back(a);
  for (auto *a : roots) {
    auto *f = a->getFunction();
    if (wideRoot(*a, listing))
      changed.insert(f);
  }
  relax(m, changed);
}
// Count the printable IR only on the bounded helper-inlining path.
// Transformations use the module.
class IRSize final : public raw_ostream {
  uint64_t bytes = 0;
  void write_impl(const char *, size_t n) override { bytes += n; }
  uint64_t current_pos() const override { return bytes; }

public:
  explicit IRSize(const Module &m) {
    SetUnbuffered();
    m.print(*this, nullptr);
  }
};
bool storage(Module &m) {
  if (privateLoads(m).empty())
    return false;
  privateStorage(m);
  auto loads = privateLoads(m);
  if (loads.empty())
    return true;
  check(IRSize(m).tell() <= 8 * 1024 * 1024,
        "private helper expansion exceeds input bound");
  std::set<Function *> closure;
  std::vector<Function *> todo;
  for (auto *ld : loads)
    todo.push_back(ld->getFunction());
  while (!todo.empty()) {
    auto *f = todo.back();
    todo.pop_back();
    if (!closure.insert(f).second)
      continue;
    for (auto *c : calls(*f))
      todo.push_back(c->getFunction());
  }
  todo.assign(closure.begin(), closure.end());
  while (!todo.empty()) {
    auto *f = todo.back();
    todo.pop_back();
    for (auto &bb : *f)
      for (auto &i : bb)
        if (auto *c = dyn_cast<CallInst>(&i)) {
          auto *child = c->getCalledFunction();
          if (child && child->hasLocalLinkage() && closure.insert(child).second)
            todo.push_back(child);
        }
  }
  std::set<Function *> selected, active, done;
  for (auto *f : closure)
    if (f->hasLocalLinkage())
      selected.insert(f);
  check(!selected.empty() && selected.size() <= 128,
        "private helpers outside bounds");
  std::function<void(Function *)> visit = [&](Function *f) {
    if (done.count(f))
      return;
    check(active.insert(f).second, "recursive private helper graph");
    for (auto &bb : *f)
      for (auto &i : bb)
        if (auto *c = dyn_cast<CallInst>(&i))
          if (selected.count(c->getCalledFunction()))
            visit(c->getCalledFunction());
    active.erase(f);
    done.insert(f);
  };
  for (auto *f : selected) {
    visit(f);
    calls(*f);
    check(!f->isUsedByMetadata() && !f->hasFnAttribute(Attribute::NoInline) &&
              !f->hasFnAttribute(Attribute::OptimizeNone),
          "private helper cannot inline: " + f->getName());
    f->addFnAttr(Attribute::AlwaysInline);
  }
  optimize(m, "always-inline,function(sroa,mem2reg),globaldce");
  check(IRSize(m).tell() <= 32 * 1024 * 1024,
        "private helper expansion exceeds output bound");
  check(privateLoads(m, true).empty(),
        "scalar private half load after inlining");
  privateStorage(m);
  check(privateLoads(m).empty(), "dynamic private half2 load remains");
  return true;
}
} // namespace shader
