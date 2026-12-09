#include "passes.h"
#include "llvm/IR/IRBuilder.h"
#include "llvm/IR/IntrinsicInst.h"
#include "llvm/IR/NoFolder.h"
#include <map>
#include <stdexcept>

using namespace llvm;
namespace shader {
// Scalarize only connected integer operations rooted in a half-vector bitcast.
bool halfVector(Function &f, Names &names) {
  std::map<Value *, Value *> roots;
  SmallPtrSet<Instruction *, 32> island;
  std::set<Value *> used;
  for (auto &bb : f)
    for (auto &ins : bb) {
      auto *cast = dyn_cast<BitCastInst>(&ins);
      auto *ty = dyn_cast<FixedVectorType>(ins.getType());
      if (cast && ty && ty->getNumElements() >= 3 &&
          ty->getElementType()->isIntegerTy(16) &&
          cast->getSrcTy() ==
              FixedVectorType::get(Type::getHalfTy(f.getContext()),
                                   ty->getNumElements()))
        roots[cast] = cast->getOperand(0);
    }
  if (roots.empty())
    return false;
  bool again;
  do {
    again = false;
    for (auto &bb : f)
      for (auto &ins : bb) {
        switch (ins.getOpcode()) {
        case Instruction::Add:
        case Instruction::Sub:
        case Instruction::Mul:
        case Instruction::And:
        case Instruction::Or:
        case Instruction::Xor:
        case Instruction::UDiv:
        case Instruction::SDiv:
        case Instruction::URem:
        case Instruction::SRem:
        case Instruction::ICmp:
          break;
        default:
          continue;
        }
        auto *operandType =
            dyn_cast<FixedVectorType>(ins.getOperand(0)->getType());
        if (!operandType || !operandType->getElementType()->isIntegerTy(16))
          continue;
        for (Value *op : ins.operand_values())
          if (roots.count(op) ||
              (isa<Instruction>(op) && island.count(cast<Instruction>(op)))) {
            again |= island.insert(&ins).second;
            if (roots.count(op))
              used.insert(op);
          }
      }
  } while (again);
  if (island.empty())
    return false;
  names.read(f);
  std::map<Value *, SmallVector<Value *, 4>> lanes;
  std::vector<Instruction *> remove;
  for (auto &bb : f)
    for (auto &ins : make_early_inc_range(bb)) {
      bool root = used.count(&ins), op = island.count(&ins);
      bool exit = isa<BitCastInst>(ins) &&
                  ins.getType()->getScalarType()->isHalfTy() &&
                  lanes.count(ins.getOperand(0));
      if (!root && !op && !exit)
        continue;
      auto *ty = cast<FixedVectorType>(ins.getType());
      IRBuilder<NoFolder> b(root ? ins.getNextNode() : &ins);
      const std::string own = "mlfx." + names.of(&ins);
      unsigned extracted = 0;
      auto lane = [&](Value *v, unsigned k) -> Value * {
        if (lanes.count(v))
          return lanes.at(v)[k];
        if (auto *c = dyn_cast<Constant>(v)) {
          if (isa<UndefValue>(c))
            return UndefValue::get(v->getType()->getScalarType());
          if (auto *e = c->getAggregateElement(k))
            return e;
        }
        return named(b.CreateExtractElement(v, b.getInt32(k)),
                     "mlfx." + names.of(v) + ".x" + Twine(extracted++) + "." +
                         Twine(k));
      };
      SmallVector<Value *, 4> values, left, right;
      if (op)
        for (unsigned side = 0; side < 2; ++side)
          for (unsigned k = 0; k < ty->getNumElements(); ++k)
            (side ? right : left).push_back(lane(ins.getOperand(side), k));
      for (unsigned k = 0; k < ty->getNumElements(); ++k) {
        Value *v;
        if (root)
          v = named(b.CreateBitCast(named(b.CreateExtractElement(roots.at(&ins),
                                                                 b.getInt32(k)),
                                          own + ".h" + Twine(k)),
                                    b.getInt16Ty()),
                    own + ".l" + Twine(k));
        else if (exit)
          v = named(b.CreateBitCast(lane(ins.getOperand(0), k), b.getHalfTy()),
                    own + ".h" + Twine(k));
        else if (auto *cmp = dyn_cast<ICmpInst>(&ins))
          v = named(b.CreateICmp(cmp->getPredicate(), left[k], right[k]),
                    own + ".c" + Twine(k));
        else {
          v = named(b.CreateBinOp(cast<BinaryOperator>(ins).getOpcode(),
                                  left[k], right[k]),
                    own + ".l" + Twine(k));
          cast<Instruction>(v)->copyIRFlags(&ins);
        }
        values.push_back(v);
      }
      if (root) {
        lanes[&ins] = values;
        continue;
      }
      Value *vec = UndefValue::get(ty);
      for (unsigned k = 0; k < values.size(); ++k) {
        vec = b.CreateInsertElement(vec, values[k], b.getInt32(k));
        if (k + 1 < values.size())
          named(vec, own + ".v" + Twine(k));
      }
      if (op && !isa<ICmpInst>(ins))
        lanes[vec] = values;
      vec->takeName(&ins);
      ins.replaceAllUsesWith(vec);
      remove.push_back(&ins);
    }
  for (auto *ins : remove)
    ins->eraseFromParent();
  return true;
}
} // namespace shader
