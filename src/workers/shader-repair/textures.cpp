#include "passes.h"
#include "llvm/IR/IRBuilder.h"
#include "llvm/IR/IntrinsicInst.h"
#include "llvm/IR/NoFolder.h"
#include "llvm/IR/ValueSymbolTable.h"
#include <map>
#include <stdexcept>

using namespace llvm;
namespace shader {
// AIR texture declarations change together with every direct call.
bool sampler(Function &f) {
  StringRef name = f.getName();
  bool cube = name.startswith("air.read_texture_cube."),
       one = name.startswith("air.read_texture_1d.");
  bool depth = name.startswith("air.read_depth_2d.");
  if (!(cube || one || depth || name.startswith("air.read_texture_2d.")) ||
      !f.isDeclaration() || f.arg_size() < 2 || f.use_empty())
    return false;
  auto *p = dyn_cast<PointerType>(f.getArg(1)->getType());
  if (!p)
    return false;
  auto *s = dyn_cast<StructType>(p->getNonOpaquePointerElementType());
  if (!s || !s->hasName() || !s->getName().contains("_sampler_t"))
    return false;
  check(p->getAddressSpace() == 2 && s->getName() == "struct._sampler_t",
        "unknown sampler type: " + name);
  auto &ctx = f.getContext();
  auto *w = IntegerType::get(ctx, name.contains(".i16.") ? 16 : 32);
  auto *i32 = Type::getInt32Ty(ctx);
  Type *v = FixedVectorType::get(w, 2);
  SmallVector<Type *, 6> types;
  if (one)
    types = {w, w, i32};
  else if (cube)
    types = {v, w, w, i32};
  else {
    if (depth)
      types.push_back(i32);
    types.append({v, v, w, i32});
  }
  check(f.arg_size() == 2 + types.size(), "sampler arity: " + name);
  for (unsigned i = 0; i < types.size(); ++i)
    check(f.getArg(i + 2)->getType() == types[i], "sampler signature: " + name);
  Indices drop{1};
  if (!one && !cube)
    drop.push_back(depth ? 4 : 3);
  for (auto *c : calls(f)) {
    auto *getter = dyn_cast<CallInst>(c->getArgOperand(1));
    check(getter && getter->getCalledFunction() &&
              getter->getCalledFunction()->getName() ==
                  "air.get_read_sampler" &&
              getter->arg_empty(),
          "read sampler is not the builtin: " + name);
    if (drop.size() == 2) {
      auto *offset = dyn_cast<Constant>(c->getArgOperand(drop.back()));
      check(offset && offset->isNullValue(), "nonzero texture offset: " + name);
    }
  }
  dropParameters(f, drop);
  return true;
}
static Function *wider(Function &f) {
  auto name = f.getName();
  auto pos = name.find(".i16.");
  if (!name.startswith("air.read_") || pos == StringRef::npos ||
      !f.isDeclaration() || !f.getReturnType()->isStructTy())
    return nullptr;
  auto *wide = f.getParent()->getFunction(
      (name.take_front(pos) + name.drop_front(pos + 4)).str());
  if (!wide)
    return nullptr;
  check(wide->isDeclaration() && wide->getReturnType() == f.getReturnType() &&
            f.arg_size() == wide->arg_size() && !f.isVarArg() &&
            !wide->isVarArg() && !f.isUsedByMetadata(),
        "different texture overloads: " + name);
  calls(f);
  return wide;
}
bool textureWidth(Module &m) {
  std::map<Function *, Function *> overloads;
  for (auto &f : m)
    if (auto *wide = wider(f))
      overloads[&f] = wide;
  if (overloads.empty())
    return false;
  // The widened coordinates are counted through the module from top to bottom.
  std::vector<CallInst *> sites;
  for (auto &f : m)
    for (auto &bb : f)
      for (auto &i : bb)
        if (auto *c = dyn_cast<CallInst>(&i);
            c && overloads.count(c->getCalledFunction()))
          sites.push_back(c);
  Names names(m);
  unsigned counter = 0;
  for (auto *c : sites) {
    Function &f = *c->getCalledFunction(), *wide = overloads.at(&f),
             &caller = *c->getFunction();
    auto name = f.getName();
    names.read(caller);
    IRBuilder<> b(c);
    SmallVector<Value *, 8> args;
    auto attrs = c->getAttributes();
    for (unsigned i = 0; i < f.arg_size(); ++i) {
      auto *v = c->getArgOperand(i);
      auto *from = v->getType(), *to = wide->getArg(i)->getType();
      if (from != to) {
        check(from->getScalarType()->isIntegerTy(16) &&
                  to->getScalarType()->isIntegerTy(32) &&
                  (from->isVectorTy() == to->isVectorTy()) &&
                  (!from->isVectorTy() ||
                   isa<FixedVectorType>(from) &&
                       cast<VectorType>(from)->getElementCount() ==
                           cast<VectorType>(to)->getElementCount()) &&
                  !attrs.hasParamAttr(i, Attribute::SExt),
              "unsupported texture coordinate: " + name);
        for (auto attr : attrs.getParamAttrs(i))
          check(attr.isEnumAttribute() &&
                    (attr.getKindAsEnum() == Attribute::NoUndef ||
                     attr.getKindAsEnum() == Attribute::ZExt),
                "unsupported texture operand attribute");
        if (auto *k = dyn_cast<Constant>(v)) {
          check(!isa<ConstantExpr>(k),
                "unsupported constant texture coordinate");
          unsigned count = from->isVectorTy()
                               ? cast<FixedVectorType>(from)->getNumElements()
                               : 1;
          for (unsigned j = 0; j < count; ++j) {
            auto *element = from->isVectorTy() ? k->getAggregateElement(j) : k;
            check(isa<UndefValue>(k) ||
                      (element && isa<ConstantInt>(element) &&
                       !cast<ConstantInt>(element)->isNegative()),
                  "negative or unknown texture coordinate: " + name);
          }
          v = b.CreateZExt(v, to);
        } else {
          std::string wanted;
          do
            wanted = ("tcw" + Twine(++counter) + "." + names.of(c)).str();
          while (caller.getValueSymbolTable()->lookup(wanted));
          v = b.CreateZExt(v, to, wanted);
        }
        attrs = attrs.removeParamAttribute(f.getContext(), i, Attribute::ZExt);
      }
      args.push_back(v);
    }
    replaceCall(*c, *wide, args, attrs);
  }
  for (auto &pair : overloads)
    pair.first->eraseFromParent();
  return true;
}
} // namespace shader
