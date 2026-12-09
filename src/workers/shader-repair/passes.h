#pragma once
#include "container.h"
#include "llvm/ADT/SmallVector.h"
#include "llvm/IR/Constants.h"
#include "llvm/IR/Instructions.h"
#include "llvm/IR/Module.h"
#include "llvm/IR/ModuleSlotTracker.h"
#include <map>
#include <set>
#include <vector>

namespace shader {
using Indices = llvm::SmallVector<unsigned, 8>;
void check(bool, const llvm::Twine &, const char *reason = "unsupported-air");
bool integer(llvm::Value *, unsigned bits, unsigned n);
std::vector<llvm::CallInst *> calls(llvm::Function &);
llvm::CallInst *replaceCall(llvm::CallInst &, llvm::Function &,
                            llvm::ArrayRef<llvm::Value *>, llvm::AttributeList);

// The names of inserted values; names.cpp has the rule.
class Names {
  llvm::ModuleSlotTracker numbers;
  std::map<const llvm::Value *, std::string> printed;
  std::set<const llvm::Function *> seen;

public:
  explicit Names(llvm::Module &m) : numbers(&m, false) {}
  // Keeps the function's names and numbers as they are now.
  void read(llvm::Function &);
  std::string of(const llvm::Value *) const;
  void moved(const llvm::Value *from, const llvm::Value *to);
};
llvm::Value *named(llvm::Value *, const llvm::Twine &name);
// The first of base, base.1, base.2 that the function does not use.
std::string unused(llvm::Function &, const llvm::Twine &base);
// Direct calls as the assembly lists them: the called functions by their
// first call, each with its calls from top to bottom.
std::vector<std::pair<llvm::Function *, std::vector<llvm::CallInst *>>>
callsInOrder(llvm::Module &);
// Each instruction's line in the function's assembly, counted from the line
// that opens the function.
std::map<const llvm::Instruction *, unsigned> lines(const llvm::Function &);
void dropParameters(llvm::Function &, const Indices &);
llvm::StringRef text(llvm::Metadata *);
bool lifetime(llvm::User *);
void relax(llvm::Module &, const std::set<llvm::Function *> &);
void optimize(llvm::Module &, llvm::StringRef passes, bool link = false);
bool sampler(llvm::Function &);
bool textureWidth(llvm::Module &);
bool validity(llvm::Module &);
bool halfVector(llvm::Function &, Names &);
bool storage(llvm::Module &);
bool tileMemory(llvm::Module &);
bool matrix(llvm::Module &);
bool sampleOffsets(llvm::Module &, bool tables);
bool deferBlend(llvm::Module &);
} // namespace shader
