#include "passes.h"
#include "llvm/IR/AssemblyAnnotationWriter.h"
#include "llvm/IR/ValueSymbolTable.h"
#include "llvm/Support/FormattedStream.h"

// Metal files a compiled shader under a hash of its function's bitcode, and
// the names of local values are part of that bitcode. The shader caches in
// use were keyed by modules whose repairs were made in LLVM's assembly, where
// every inserted value needs a name and the numbered values keep their
// numbers. So each pass names what it inserts after the instruction it works
// on, as the assembly shows that instruction when the pass begins: by its
// name, or by its number when it has none. The value that replaces an
// instruction takes that instruction's name or number, and nothing else stays
// unnamed. The passes only add their own fixed words to this.
using namespace llvm;
namespace shader {
void Names::read(Function &f) {
  if (!seen.insert(&f).second)
    return;
  numbers.incorporateFunction(f);
  auto note = [&](const Value &v) {
    if (v.hasName())
      printed[&v] = v.getName().str();
    else if (int n = numbers.getLocalSlot(&v); n >= 0)
      printed[&v] = std::to_string(n);
    else
      printed.erase(&v);
  };
  for (auto &a : f.args())
    note(a);
  for (auto &bb : f)
    for (auto &i : bb)
      note(i);
}
std::string Names::of(const Value *v) const {
  auto found = printed.find(v);
  check(found != printed.end(), "value without a name in the assembly");
  return found->second;
}
void Names::moved(const Value *from, const Value *to) {
  auto found = printed.find(from);
  if (found == printed.end())
    return;
  printed[to] = found->second;
  printed.erase(from);
}

// Where the name is taken LLVM picks the next free one. No cache knows such a
// module: its repair in assembly was refused for the name used twice.
Value *named(Value *v, const Twine &name) {
  v->setName(name);
  return v;
}
std::string unused(Function &f, const Twine &base) {
  std::string name = base.str();
  for (unsigned k = 1; f.getValueSymbolTable()->lookup(name); ++k)
    name = (base + "." + Twine(k)).str();
  return name;
}

std::vector<std::pair<Function *, std::vector<CallInst *>>>
callsInOrder(Module &m) {
  std::vector<std::pair<Function *, std::vector<CallInst *>>> result;
  std::map<Function *, size_t> index;
  for (auto &f : m)
    for (auto &bb : f)
      for (auto &i : bb)
        if (auto *c = dyn_cast<CallInst>(&i); c && c->getCalledFunction()) {
          auto *callee = c->getCalledFunction();
          auto at = index.emplace(callee, result.size());
          if (at.second)
            result.push_back({callee, {}});
          result[at.first->second].second.push_back(c);
        }
  return result;
}

std::map<const Instruction *, unsigned> lines(const Function &f) {
  struct Positions final : AssemblyAnnotationWriter {
    std::map<const Instruction *, unsigned> at;
    unsigned first = 0;
    bool started = false;
    void emitBasicBlockStartAnnot(const BasicBlock *bb,
                                  formatted_raw_ostream &os) override {
      // The entry block follows the line that opens the function; only a
      // named entry block has a line for its label.
      if (!started)
        first = os.getLine() - (bb->hasName() ? 2 : 1);
      started = true;
    }
    void emitInstructionAnnot(const Instruction *i,
                              formatted_raw_ostream &os) override {
      at[i] = os.getLine() - first;
    }
  } positions;
  raw_null_ostream sink;
  f.print(sink, &positions);
  return std::move(positions.at);
}
} // namespace shader
