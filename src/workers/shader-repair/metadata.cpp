#include "passes.h"
#include "llvm/IR/IRBuilder.h"
#include "llvm/IR/IntrinsicInst.h"
#include "llvm/IR/NoFolder.h"
#include <map>
#include <regex>
#include <stdexcept>

using namespace llvm;
namespace shader {
StringRef text(Metadata *op) {
  auto *s = dyn_cast_or_null<MDString>(op);
  return s ? s->getString() : StringRef();
}
bool tileMemory(Module &m) {
  std::set<MDNode *> seen;
  std::vector<MDNode *> nodes;
  for (auto &md : m.named_metadata())
    for (auto *n : md.operands())
      nodes.push_back(n);
  std::set<GlobalVariable *> predicates;
  while (!nodes.empty()) {
    auto *n = nodes.back();
    nodes.pop_back();
    if (!seen.insert(n).second)
      continue;
    for (unsigned i = 0; i < n->getNumOperands(); ++i) {
      if (auto *child = dyn_cast_or_null<MDNode>(n->getOperand(i)))
        nodes.push_back(child);
      if (text(n->getOperand(i)) != "air.function_constant" ||
          i + 2 >= n->getNumOperands() ||
          text(n->getOperand(i + 2)) != "air.imageblock_data")
        continue;
      auto *pred = dyn_cast_or_null<MDNode>(n->getOperand(i + 1));
      check(pred && pred->getNumOperands() == 3 &&
                text(pred->getOperand(1)) == "bool" &&
                isa<MDString>(pred->getOperand(2)),
            "unrecognized imageblock predicate");
      auto *g =
          mdconst::dyn_extract_or_null<GlobalVariable>(pred->getOperand(0));
      check(g && g->getAddressSpace() == 2 && g->getValueType()->isIntegerTy(8),
            "imageblock predicate type");
      predicates.insert(g);
    }
  }
  bool changed = false;
  for (auto *g : predicates) {
    StoreInst *store = nullptr;
    for (auto *u : g->users())
      if (auto *s = dyn_cast<StoreInst>(u); s && s->getPointerOperand() == g) {
        check(!store, "multiple stores to imageblock predicate");
        store = s;
      }
    check(store && store->getFunction()->getSection() == "air.static_init",
          "missing predicate initializer");
    auto *call = dyn_cast<CallInst>(store->getValueOperand());
    check(call && call->getCalledFunction() &&
              call->getCalledFunction()->getName() ==
                  "air.normalize_function_constant_predicate.i8" &&
              call->hasOneUse() && call->arg_size() == 1 &&
              call->getArgOperand(0)->getType()->isIntegerTy(8) &&
              call->getCalledFunction()->isDeclaration() &&
              call->getFunction() == store->getFunction(),
          "unknown predicate initializer");
    Value *v = call->getArgOperand(0);
    if (auto *b = dyn_cast<BinaryOperator>(v);
        b && b->getOpcode() == Instruction::And &&
        integer(b->getOperand(0), 8, 0) && integer(b->getOperand(1), 8, 0))
      continue;
    auto *ld = dyn_cast<LoadInst>(v);
    auto *src =
        ld ? dyn_cast<GlobalVariable>(ld->getPointerOperand()) : nullptr;
    static const std::regex symbol(R"(.+\.MTL_FC_INIT_[0-9]+_b)");
    check(ld && !ld->isVolatile() && !ld->isAtomic() &&
              ld->getFunction() == store->getFunction() && src &&
              src->getAddressSpace() == 2 &&
              std::regex_match(src->getName().str(), symbol),
          "unknown function constant");
    auto *zero = ConstantInt::get(ld->getType(), 0);
    auto *off = BinaryOperator::CreateAnd(zero, zero, "", ld);
    // The shader body and the imageblock predicate must see the same
    // disabled function constant.
    off->takeName(ld);
    ld->replaceAllUsesWith(off);
    ld->eraseFromParent();
    changed = true;
  }
  return changed;
}
bool deferBlend(Module &m) {
  if (!llvm::any_of(m.globals(), [](auto &g) {
        return g.getName().startswith("_ZN2RB6Shader8Constant13_shader_stateE");
      }))
    return false;
  auto *refs = m.getNamedMetadata("air.visible_function_references");
  if (!refs)
    return false;
  SmallVector<MDNode *, 8> keep;
  auto *target = m.getFunction("custom_blend.MTL_VISIBLE_FN_REF");
  for (auto *n : refs->operands()) {
    if (target && n->getNumOperands() == 3 &&
        text(n->getOperand(0)) == "air.visible_function_reference" &&
        mdconst::dyn_extract_or_null<Function>(n->getOperand(1)) == target &&
        text(n->getOperand(2)) == "custom_blend")
      continue;
    keep.push_back(n);
  }
  if (keep.size() == refs->getNumOperands())
    return false;
  if (keep.empty())
    refs->eraseFromParent();
  else {
    refs->clearOperands();
    for (auto *n : keep)
      refs->addOperand(n);
  }
  std::vector<Function *> tasks{target};
  std::set<Function *> marked;
  while (!tasks.empty()) {
    auto *f = tasks.back();
    tasks.pop_back();
    for (auto *u : f->users())
      if (auto *c = dyn_cast<CallInst>(u); c && c->getCalledFunction() == f) {
        auto *caller = c->getFunction();
        if (!caller->hasLocalLinkage() || !marked.insert(caller).second)
          continue;
        check(!caller->hasFnAttribute(Attribute::NoInline),
              "noinline blend caller");
        caller->addFnAttr(Attribute::AlwaysInline);
        tasks.push_back(caller);
      }
  }
  return true;
}
} // namespace shader
