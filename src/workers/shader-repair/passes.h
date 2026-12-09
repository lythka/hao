#pragma once
#include "container.h"
#include "llvm/ADT/SmallVector.h"
#include "llvm/IR/Constants.h"
#include "llvm/IR/Instructions.h"
#include "llvm/IR/Module.h"
#include <set>
#include <vector>

namespace shader {
using Indices = llvm::SmallVector<unsigned, 8>;
void check(bool, const llvm::Twine &, const char *reason = "unsupported-air");
bool integer(llvm::Value *, unsigned bits, unsigned n);
std::vector<llvm::CallInst *> calls(llvm::Function &);
void replaceCall(llvm::CallInst &, llvm::Function &,
                 llvm::ArrayRef<llvm::Value *>, llvm::AttributeList);
void dropParameters(llvm::Function &, const Indices &);
llvm::StringRef text(llvm::Metadata *);
bool lifetime(llvm::User *);
void relax(llvm::Module &, const std::set<llvm::Function *> &);
void optimize(llvm::Module &, llvm::StringRef passes, bool link = false);
bool sampler(llvm::Function &);
bool textureWidth(llvm::Function &);
bool validity(llvm::Module &);
bool halfVector(llvm::Function &);
bool storage(llvm::Module &);
bool tileMemory(llvm::Module &);
bool matrix(llvm::Module &);
bool sampleOffsets(llvm::Module &, bool tables);
bool deferBlend(llvm::Module &);
} // namespace shader
