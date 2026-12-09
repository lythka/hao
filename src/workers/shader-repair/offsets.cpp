#include "passes.h"
#include "llvm/IR/IRBuilder.h"
#include "llvm/IR/IntrinsicInst.h"
#include "llvm/IR/NoFolder.h"
#include <map>
#include <stdexcept>

using namespace llvm;
namespace shader {
using Choices = std::set<int64_t>;
using Axes = std::array<Choices, 2>;
static Choices scalarChoices(Value *v) {
  auto *type = dyn_cast<IntegerType>(v->getType());
  check(type && type->getBitWidth() <= 64, "unproven scalar offset width");
  if (auto *k = dyn_cast<ConstantInt>(v))
    return {k->getSExtValue()};
  if (auto *cast = dyn_cast<CastInst>(v)) {
    unsigned op = cast->getOpcode();
    check(op == Instruction::ZExt || op == Instruction::SExt ||
              op == Instruction::Trunc,
          "unknown scalar offset cast");
    auto *input = cast->getOperand(0);
    Choices choices;
    for (auto n : scalarChoices(input)) {
      APInt bits(input->getType()->getIntegerBitWidth(), n);
      auto converted = op == Instruction::ZExt ? bits.zext(type->getBitWidth())
                       : op == Instruction::SExt
                           ? bits.sext(type->getBitWidth())
                           : bits.trunc(type->getBitWidth());
      choices.insert(converted.getSExtValue());
    }
    return choices;
  }
  auto *b = dyn_cast<BinaryOperator>(v);
  auto *c = b ? dyn_cast<ConstantInt>(b->getOperand(1)) : nullptr;
  check(c && c->getBitWidth() <= 32, "unproven scalar texture offset");
  auto n = c->getSExtValue();
  if (b->getOpcode() == Instruction::And) {
    check(c->getValue().countPopulation() <= 2, "too many offset choices");
    Choices choices{0};
    for (unsigned i = 0; i < c->getBitWidth(); ++i)
      if (c->getValue()[i]) {
        auto old = choices;
        for (auto x : old) {
          APInt value(c->getBitWidth(), x);
          value.setBit(i);
          choices.insert(value.getSExtValue());
        }
      }
    return choices;
  }
  check(b->getOpcode() == Instruction::Or, "unknown texture offset expression");
  Choices choices;
  for (auto x : scalarChoices(b->getOperand(0)))
    choices.insert(x | n);
  return choices;
}
static Axes tableChoices(LoadInst *load) {
  auto *g = dyn_cast<GetElementPtrInst>(load->getPointerOperand());
  auto *root = g ? dyn_cast<AllocaInst>(g->getPointerOperand()) : nullptr;
  auto *arr = root ? dyn_cast<ArrayType>(root->getAllocatedType()) : nullptr;
  check(arr && arr->getNumElements() <= 1024 &&
            arr->getElementType() == load->getType(),
        "unknown offset table");
  std::set<size_t> initialized;
  Axes axes;
  for (auto *u : root->users()) {
    if (auto *cast = dyn_cast<BitCastInst>(u)) {
      for (auto *user : cast->users())
        check(lifetime(user), "offset table escapes");
      continue;
    }
    auto *p = dyn_cast<GetElementPtrInst>(u);
    check(p && p->getNumIndices() == 2 && isa<ConstantInt>(p->getOperand(1)) &&
              cast<ConstantInt>(p->getOperand(1))->isZero(),
          "offset table address escapes");
    for (auto *user : p->users()) {
      if (isa<LoadInst>(user))
        continue;
      auto *s = dyn_cast<StoreInst>(user);
      auto *index = dyn_cast<ConstantInt>(p->getOperand(2));
      check(s && s->getPointerOperand() == p && !s->isVolatile() &&
                !s->isAtomic() && index &&
                index->getLimitedValue() < arr->getNumElements() &&
                initialized.insert(index->getLimitedValue()).second,
            "dynamic or repeated offset table store");
      auto *val = dyn_cast<Constant>(s->getValueOperand());
      for (unsigned i = 0; i < 2; ++i) {
        auto *component =
            val ? dyn_cast_or_null<ConstantInt>(val->getAggregateElement(i))
                : nullptr;
        check(component && component->getBitWidth() == 32,
              "unknown stored texture offset");
        axes[i].insert(component->getSExtValue());
      }
    }
  }
  check(initialized.size() == arr->getNumElements(), "partial offset table");
  return axes;
}
static Axes vectorChoices(Value *v, bool tables, std::set<Value *> &active) {
  if (!active.insert(v).second)
    return {};
  Axes axes;
  if (isa<ConstantAggregateZero>(v))
    axes = {Choices{0}, Choices{0}};
  else if (isa<UndefValue>(
               v)) { /* Both elements must be inserted before use. */
  } else if (auto *ins = dyn_cast<InsertElementInst>(v)) {
    auto *idx = dyn_cast<ConstantInt>(ins->getOperand(2));
    check(idx && idx->getLimitedValue() < 2, "unknown offset component");
    axes = vectorChoices(ins->getOperand(0), tables, active);
    axes[idx->getLimitedValue()] = scalarChoices(ins->getOperand(1));
  } else if (auto *p = dyn_cast<PHINode>(v); tables && p) {
    for (Value *incoming : p->incoming_values()) {
      auto a = vectorChoices(incoming, tables, active);
      for (unsigned i = 0; i < 2; ++i)
        axes[i].insert(a[i].begin(), a[i].end());
    }
  } else if (auto *l = dyn_cast<LoadInst>(v); tables && l)
    axes = tableChoices(l);
  else
    throw InputError("unsupported-air", "unproven vector texture offset");
  active.erase(v);
  return axes;
}
bool sampleOffsets(Module &m, bool tables) {
  bool changed = false;
  for (auto &f : m) {
    auto name = f.getName();
    bool array = name.startswith("air.sample_texture_2d_array.");
    if (!(array || name.startswith("air.sample_texture_2d.")) ||
        !(name.endswith(".v4f16") || name.endswith(".v4f32")))
      continue;
    unsigned slot = array ? 5 : 4;
    for (auto *c : calls(f)) {
      check(c->arg_size() > slot, "missing sample offset");
      auto *off = c->getArgOperand(slot);
      if (isa<Constant>(off))
        continue;
      IRBuilder<NoFolder> b(c);
      check(off->getType() == FixedVectorType::get(b.getInt32Ty(), 2),
            "unknown sample offset type");
      std::set<Value *> active;
      auto *ret = dyn_cast<StructType>(c->getType());
      Type *element = name.endswith(".v4f16") ? b.getHalfTy() : b.getFloatTy();
      check(ret && ret->getNumElements() == 2 &&
                ret->getElementType(0) == FixedVectorType::get(element, 4) &&
                ret->getElementType(1)->isIntegerTy(8),
            "unknown sampled pixel or residency type");
      auto axes = vectorChoices(off, tables, active);
      check(!axes[0].empty() && !axes[1].empty() &&
                axes[0].size() * axes[1].size() <= (tables ? 9 : 4),
            "unproven offset combinations");
      auto *x = b.CreateExtractElement(off, b.getInt32(0));
      auto *y = b.CreateExtractElement(off, b.getInt32(1));
      Value *pixel = nullptr, *status = nullptr;
      for (int64_t a : axes[0])
        for (int64_t d : axes[1]) {
          check(a >= -8 && a <= 7 && d >= -8 && d <= 7,
                "offset outside sampler range");
          auto *sample = cast<CallInst>(c->clone());
          sample->insertBefore(c);
          sample->setArgOperand(
              slot, ConstantVector::get({b.getInt32(a), b.getInt32(d)}));
          auto *p = b.CreateExtractValue(sample, 0),
               *s = b.CreateExtractValue(sample, 1);
          if (pixel) {
            auto *cx = b.CreateICmpEQ(x, b.getInt32(a));
            auto *cy = b.CreateICmpEQ(y, b.getInt32(d));
            auto *match = b.CreateAnd(cx, cy);
            p = b.CreateSelect(match, p, pixel);
            s = b.CreateSelect(match, s, status);
          }
          pixel = p;
          status = s;
        }
      auto *v = b.CreateInsertValue(UndefValue::get(c->getType()), pixel, 0);
      v = b.CreateInsertValue(v, status, 1);
      v->takeName(c);
      c->replaceAllUsesWith(v);
      c->eraseFromParent();
      changed = true;
    }
  }
  return changed;
}
} // namespace shader
