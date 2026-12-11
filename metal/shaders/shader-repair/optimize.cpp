#include "passes.h"
#include "llvm/IR/IRBuilder.h"
#include "llvm/IR/IntrinsicInst.h"
#include "llvm/IR/NoFolder.h"
#include "llvm/Passes/PassBuilder.h"
#include <map>
#include <stdexcept>

using namespace llvm;
namespace shader {
void optimize(Module &m, StringRef passes, bool link) {
  const auto triple = m.getTargetTriple();
  m.setTargetTriple("unknown-unknown-unknown");
  FastMathFlags flags;
  flags.setNoNaNs();
  flags.setNoInfs();
  flags.setNoSignedZeros();
  flags.setAllowReciprocal();
  flags.setAllowContract();
  flags.setApproxFunc();
  if (link)
    for (auto &f : m)
      for (auto &bb : f)
        for (auto &i : bb) {
          if (!isa<FPMathOperator>(i))
            continue;
          check(i.getFastMathFlags() != flags, "ambiguous fast-math contract");
          if (i.isFast())
            i.setHasAllowReassoc(false);
        }
  PassBuilder builder;
  LoopAnalysisManager loops;
  FunctionAnalysisManager functions;
  CGSCCAnalysisManager scc;
  ModuleAnalysisManager modules;
  builder.registerModuleAnalyses(modules);
  builder.registerCGSCCAnalyses(scc);
  builder.registerFunctionAnalyses(functions);
  builder.registerLoopAnalyses(loops);
  builder.crossRegisterProxies(loops, functions, scc, modules);
  ModulePassManager pipeline;
  if (auto e = builder.parsePassPipeline(pipeline, passes))
    throw std::runtime_error(toString(std::move(e)));
  pipeline.run(m, modules);
  if (link)
    for (auto &f : m)
      for (auto &bb : f)
        for (auto &i : bb)
          if (isa<FPMathOperator>(i) && !(i.getFastMathFlags() != flags))
            i.setFast(true);
  m.setTargetTriple(triple);
}
} // namespace shader
