#include "passes.h"
#include "llvm/IR/IRBuilder.h"
#include "llvm/IR/IntrinsicInst.h"
#include "llvm/IR/NoFolder.h"
#include <map>
#include <stdexcept>

using namespace llvm;
namespace shader {
// Discover the extra validity arguments before changing any function type.
// Recursive calls and loop phis may reach the same pointer more than once.
class Validity {
  Module &module;
  std::map<Function *, std::set<unsigned>> needed;
  std::map<Value *, Value *> flags;
  std::set<Value *> explored;
  std::set<Function *> spills;
  std::vector<ICmpInst *> comparisons;
  Names names;

  static Value *compared(ICmpInst &cmp) {
    if (!cmp.isEquality() || !cmp.getOperand(0)->getType()->isPointerTy() ||
        cmp.getOperand(0)->getType()->getPointerAddressSpace() != 1)
      return nullptr;
    if (isa<ConstantPointerNull>(cmp.getOperand(0)))
      return cmp.getOperand(1);
    if (isa<ConstantPointerNull>(cmp.getOperand(1)))
      return cmp.getOperand(0);
    return nullptr;
  }
  void discover(Value *v) {
    if (!explored.insert(v).second)
      return;
    if (auto *a = dyn_cast<Argument>(v)) {
      auto *f = a->getParent();
      if (f->hasLocalLinkage()) {
        needed[f].insert(a->getArgNo());
        auto sites = calls(*f);
        check(!sites.empty(),
              "internal pointer without a direct caller: " + f->getName());
        for (auto *c : sites)
          discover(c->getArgOperand(a->getArgNo()));
      }
    } else if (auto *p = dyn_cast<PHINode>(v)) {
      for (Value *incoming : p->incoming_values())
        discover(incoming);
    } else if (auto *s = dyn_cast<SelectInst>(v)) {
      discover(s->getTrueValue());
      discover(s->getFalseValue());
    } else if (auto *bc = dyn_cast<BitCastInst>(v))
      discover(bc->getOperand(0));
    else if (auto *gep = dyn_cast<GetElementPtrInst>(v);
             gep && gep->isInBounds())
      discover(gep->getPointerOperand());
  }
  Value *spill(Value *v, Instruction *before) {
    IRBuilder<NoFolder> b(before);
    check(module.getDataLayout().getPointerSizeInBits(1) == 64,
          "unsupported device pointer size");
    Function &f = *before->getFunction();
    const std::string name = names.of(v);
    auto *slot =
        b.CreateAlloca(v->getType(), nullptr, unused(f, "valid.slot." + name));
    slot->setAlignment(Align(8));
    b.CreateAlignedStore(v, slot, Align(8), true);
    auto *addr = b.CreateBitCast(slot, b.getInt64Ty()->getPointerTo(),
                                 unused(f, "valid.address." + name));
    auto *bits = b.CreateAlignedLoad(b.getInt64Ty(), addr, Align(8), true,
                                     unused(f, "valid.bits." + name));
    spills.insert(&f);
    return b.CreateICmpNE(bits, b.getInt64(0), unused(f, "valid" + name));
  }
  std::string own(Instruction *pointer) {
    return unused(*pointer->getFunction(), "valid" + names.of(pointer));
  }
  Value *flag(Value *v) {
    if (flags.count(v))
      return flags.at(v);
    auto &ctx = module.getContext();
    Value *result = nullptr;
    if (isa<ConstantPointerNull>(v))
      result = ConstantInt::getFalse(ctx);
    else if (auto *g = dyn_cast<GlobalValue>(v)) {
      check(!g->hasExternalWeakLinkage(),
            "unproved global pointer: " + g->getName());
      result = ConstantInt::getTrue(ctx);
    } else if (auto *a = dyn_cast<Argument>(v)) {
      auto *f = a->getParent();
      check(!f->hasLocalLinkage(), "missing internal validity argument");
      bool valid = a->hasNonNullAttr() || a->getDereferenceableBytes() > 0;
      for (auto &ins : f->getEntryBlock())
        if (auto *ld = dyn_cast<LoadInst>(&ins))
          valid |= ld->getPointerOperand() == a;
      result = valid ? static_cast<Value *>(ConstantInt::getTrue(ctx))
                     : spill(a, &*f->getEntryBlock().getFirstInsertionPt());
    } else if (auto *p = dyn_cast<PHINode>(v)) {
      auto *phi =
          PHINode::Create(Type::getInt1Ty(ctx), p->getNumIncomingValues(),
                          own(p), p->getNextNode());
      flags[v] = phi;
      for (unsigned i = 0; i < p->getNumIncomingValues(); ++i)
        phi->addIncoming(flag(p->getIncomingValue(i)), p->getIncomingBlock(i));
      return phi;
    } else if (auto *s = dyn_cast<SelectInst>(v)) {
      auto *yes = flag(s->getTrueValue()), *no = flag(s->getFalseValue());
      result = SelectInst::Create(s->getCondition(), yes, no, own(s),
                                  s->getNextNode());
    } else if (auto *gep = dyn_cast<GetElementPtrInst>(v);
               gep && gep->isInBounds())
      result = flag(gep->getPointerOperand());
    else if (auto *c = dyn_cast<BitCastInst>(v))
      result = flag(c->getOperand(0));
    else if (auto *i = dyn_cast<IntToPtrInst>(v)) {
      auto *bits = i->getOperand(0);
      check(bits->getType()->isIntegerTy(
                module.getDataLayout().getPointerSizeInBits(1)),
            "unrepresentable pointer width");
      result = new ICmpInst(i->getNextNode(), CmpInst::ICMP_NE, bits,
                            ConstantInt::get(bits->getType(), 0), own(i));
    } else if (auto *ld = dyn_cast<LoadInst>(v)) {
      check(!ld->isAtomic(), "atomic device pointer load");
      if (ld->getMetadata(LLVMContext::MD_nonnull) ||
          ld->getMetadata(LLVMContext::MD_dereferenceable))
        result = ConstantInt::getTrue(ctx);
      else if (ld->isVolatile())
        throw InputError("unsupported-air",
                         "unsupported volatile device-pointer load");
      else {
        SmallVector<std::pair<unsigned, MDNode *>, 4> tags;
        ld->getAllMetadata(tags);
        for (auto pair : tags)
          check(pair.first == LLVMContext::MD_tbaa ||
                    pair.first == LLVMContext::MD_tbaa_struct ||
                    pair.first == LLVMContext::MD_invariant_group ||
                    pair.first == LLVMContext::MD_alias_scope ||
                    pair.first == LLVMContext::MD_noalias ||
                    pair.first == LLVMContext::MD_nontemporal ||
                    pair.first == LLVMContext::MD_invariant_load ||
                    pair.first == LLVMContext::MD_dbg,
                "unsupported pointer-load metadata");
        IRBuilder<NoFolder> b(ld);
        auto *ty = module.getDataLayout().getIntPtrType(ctx, 1);
        Function &f = *ld->getFunction();
        const std::string name = names.of(ld);
        auto *addr =
            b.CreateBitCast(ld->getPointerOperand(),
                            ty->getPointerTo(ld->getPointerAddressSpace()),
                            unused(f, "valid.address." + name));
        auto *bits = b.CreateAlignedLoad(ty, addr, ld->getAlign(), false,
                                         unused(f, "valid.bits." + name));
        bits->copyMetadata(*ld);
        auto *ptr = b.CreateIntToPtr(bits, ld->getType());
        ptr->takeName(ld);
        result = b.CreateICmpNE(bits, ConstantInt::get(ty, 0),
                                unused(f, "valid" + name));
        flags[ptr] = result;
        ld->replaceAllUsesWith(ptr);
        // Erase later: other calls to flag may still hold this instruction.
        loads.push_back(ld);
      }
    } else if (auto *c = dyn_cast<CallInst>(v); c && c->getCalledFunction())
      result = spill(c, c->getNextNode());
    else
      throw InputError("unsupported-air", "unknown device pointer origin");
    flags[v] = result;
    return result;
  }
  std::vector<Instruction *> loads;
  void thread() {
    std::vector<std::pair<Function *, Function *>> funcs;
    for (auto &old : make_early_inc_range(module)) {
      if (!needed.count(&old))
        continue;
      check(!old.isVarArg() && !old.isUsedByMetadata(),
            "unsupported internal function reference");
      SmallVector<Type *, 8> types;
      for (auto &a : old.args())
        types.push_back(a.getType());
      for (size_t j = 0; j < needed.at(&old).size(); ++j)
        types.push_back(Type::getInt1Ty(module.getContext()));
      auto *f =
          Function::Create(FunctionType::get(old.getReturnType(), types, false),
                           old.getLinkage(), old.getAddressSpace(), "");
      module.getFunctionList().insert(old.getIterator(), f);
      f->copyAttributesFrom(&old);
      f->takeName(&old);
      f->getBasicBlockList().splice(f->end(), old.getBasicBlockList());
      for (auto &a : old.args()) {
        auto *b = f->getArg(a.getArgNo());
        b->takeName(&a);
        names.moved(&a, b);
        a.replaceAllUsesWith(b);
      }
      unsigned i = old.arg_size();
      const bool only = needed.at(&old).size() == 1;
      for (auto index : needed.at(&old)) {
        auto *extra = f->getArg(i++), *pointer = f->getArg(index);
        extra->setName(
            unused(*f, only ? Twine("valid") : "valid." + names.of(pointer)));
        flags[pointer] = extra;
      }
      funcs.emplace_back(&old, f);
    }
    for (auto [old, f] : funcs) {
      for (auto *c : calls(*old)) {
        SmallVector<Value *, 8> extra;
        for (auto i : needed.at(old))
          extra.push_back(flag(c->getArgOperand(i)));
        SmallVector<Value *, 8> args(c->arg_begin(), c->arg_end());
        args.append(extra);
        names.moved(c, replaceCall(*c, *f, args, c->getAttributes()));
      }
      old->eraseFromParent();
    }
  }
  void effects() {
    std::vector<Function *> pending(spills.begin(), spills.end());
    const Attribute::AttrKind attrs[] = {Attribute::ReadNone,
                                         Attribute::ReadOnly,
                                         Attribute::WriteOnly,
                                         Attribute::ArgMemOnly,
                                         Attribute::InaccessibleMemOnly,
                                         Attribute::InaccessibleMemOrArgMemOnly,
                                         Attribute::Speculatable,
                                         Attribute::NoSync};
    while (!pending.empty()) {
      auto *f = pending.back();
      pending.pop_back();
      for (auto a : attrs)
        f->removeFnAttr(a);
      for (auto *c : calls(*f)) {
        for (auto a : attrs)
          c->removeFnAttr(a);
        auto *caller = c->getFunction();
        if (spills.insert(caller).second)
          pending.push_back(caller);
      }
    }
  }

public:
  void relax(const std::set<Function *> &changed) {
    spills = changed;
    effects();
  }
  explicit Validity(Module &m) : module(m), names(m) {}
  bool rewrite() {
    for (auto &f : module)
      for (auto &bb : f)
        for (auto &ins : bb)
          if (auto *cmp = dyn_cast<ICmpInst>(&ins))
            if (auto *v = compared(*cmp)) {
              comparisons.push_back(cmp);
              discover(v);
            }
    if (comparisons.empty())
      return false;
    for (auto &f : module)
      names.read(f);
    thread();
    for (auto *cmp : comparisons) {
      auto *v = flag(compared(*cmp));
      auto *newCmp = BinaryOperator::CreateXor(
          v,
          ConstantInt::get(v->getType(),
                           cmp->getPredicate() == CmpInst::ICMP_EQ),
          "", cmp);
      newCmp->takeName(cmp);
      newCmp->copyMetadata(*cmp);
      cmp->replaceAllUsesWith(newCmp);
      cmp->eraseFromParent();
    }
    for (auto *ld : loads)
      ld->eraseFromParent();
    effects();
    return true;
  }
};

bool validity(Module &m) { return Validity(m).rewrite(); }
void relax(Module &m, const std::set<Function *> &changed) {
  Validity(m).relax(changed);
}
} // namespace shader
