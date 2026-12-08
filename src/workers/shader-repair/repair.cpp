#include "repair.h"
#include "passes.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Bitcode/BitcodeReader.h"
#include "llvm/Bitcode/BitcodeWriter.h"
#include "llvm/IR/Constants.h"
#include "llvm/IR/Instructions.h"
#include "llvm/IR/Module.h"
#include "llvm/IR/Verifier.h"
#include "llvm/Support/MemoryBufferRef.h"
#include "llvm/Support/SHA256.h"
#include <map>
#include <regex>
#include <stdexcept>
#include <tuple>

using namespace llvm;
namespace shader {
void check(bool ok, const Twine &why) {
  if (!ok)
    throw std::runtime_error(why.str());
}
bool integer(Value *v, unsigned bits, unsigned n) {
  auto *c = dyn_cast<ConstantInt>(v);
  return c && c->getBitWidth() == bits && c->equalsInt(n);
}
static AttributeList attributes(LLVMContext &ctx, AttributeList old,
                                ArrayRef<unsigned> keep) {
  SmallVector<AttributeSet, 8> params;
  for (unsigned i : keep)
    params.push_back(old.getParamAttrs(i));
  return AttributeList::get(ctx, old.getFnAttrs(), old.getRetAttrs(), params);
}
std::vector<CallInst *> calls(Function &f) {
  std::vector<CallInst *> result;
  for (Use &use : f.uses()) {
    auto *c = dyn_cast<CallInst>(use.getUser());
    check(c && c->isCallee(&use) && c->getCalledFunction() == &f &&
              !c->isMustTailCall() && c->arg_size() == f.arg_size() &&
              !c->hasOperandBundles(),
          "unsupported call to " + f.getName());
    result.push_back(c);
  }
  return result;
}
void replaceCall(CallInst &old, Function &target, ArrayRef<Value *> args,
                 AttributeList attrs) {
  auto *c = CallInst::Create(target.getFunctionType(), &target, args, "", &old);
  c->setCallingConv(old.getCallingConv());
  c->setAttributes(attrs);
  c->setTailCallKind(old.getTailCallKind());
  c->copyIRFlags(&old);
  c->copyMetadata(old);
  c->takeName(&old);
  old.replaceAllUsesWith(c);
  old.eraseFromParent();
}
void dropParameters(Function &old, const Indices &drop) {
  auto sites = calls(old);
  check(old.isDeclaration() && !old.isVarArg() && !old.isUsedByMetadata(),
        "unsupported declaration " + old.getName());
  Indices keep;
  SmallVector<Type *, 8> types;
  for (auto &a : old.args()) {
    if (llvm::is_contained(drop, a.getArgNo()))
      continue;
    keep.push_back(a.getArgNo());
    types.push_back(a.getType());
  }
  auto *type = FunctionType::get(old.getReturnType(), types, false);
  auto *f = Function::Create(type, old.getLinkage(), old.getAddressSpace(), "");
  old.getParent()->getFunctionList().insert(old.getIterator(), f);
  f->copyAttributesFrom(&old);
  f->setAttributes(attributes(old.getContext(), old.getAttributes(), keep));
  f->takeName(&old);
  for (auto *c : sites) {
    SmallVector<Value *, 8> args;
    for (auto i : keep)
      args.push_back(c->getArgOperand(i));
    replaceCall(*c, *f, args,
                attributes(f->getContext(), c->getAttributes(), keep));
  }
  old.eraseFromParent();
}
static bool synchronization(Function &f) {
  StringRef name = f.getName();
  bool barrier = name == "air.wg.barrier" || name == "air.simdgroup.barrier";
  static const std::regex atomic(
      R"(air\.atomic\.(global|local)\.(load|store|exchange|xchg|cmpxchg\.(weak|strong)|(add|sub|and|or|xor|min|max)(\.[us])?)\.(i32|i64|f32))");
  if (!barrier &&
      !(name.startswith("air.atomic.") && std::regex_match(name.str(), atomic)))
    return false;
  if (!f.isDeclaration())
    return false;
  bool cmp = name.contains(".cmpxchg.");
  unsigned n = barrier ? 3 : cmp ? 8 : name.contains(".load.") ? 5 : 6;
  if (f.arg_size() == n - 1)
    return false;
  check(f.arg_size() == n && !f.isVarArg(),
        "unrecognized synchronization signature: " + name);
  for (unsigned i = barrier ? 0 : n - 4; i < n; ++i)
    check(f.getArg(i)->getType()->isIntegerTy(!barrier && i == n - 1 ? 1 : 32),
          "synchronization type: " + name);
  for (auto *c : calls(f)) {
    bool ok = barrier ? integer(c->getArgOperand(1), 32, 5)
                      : integer(c->getArgOperand(n - 4), 32, 0) &&
                            integer(c->getArgOperand(n - 2), 32, 0) &&
                            (!cmp || integer(c->getArgOperand(n - 5), 32, 0));
    check(ok, "unrepresentable synchronization order or fence in " +
                  c->getFunction()->getName());
  }
  dropParameters(f, {barrier ? 1u : n - 2});
  return true;
}

// A pass may remove an internal helper or relax memory effects. The exported
// functions' signatures, parameter attributes and calling conventions survive.
using Signature = std::tuple<FunctionType *, GlobalValue::LinkageTypes,
                             CallingConv::ID, std::vector<AttributeSet>>;
static std::map<std::string, Signature> exports(Module &m) {
  std::map<std::string, Signature> result;
  for (auto &f : m) {
    if (f.isDeclaration() || f.hasLocalLinkage())
      continue;
    std::vector<AttributeSet> attrs{f.getAttributes().getRetAttrs()};
    for (auto &arg : f.args())
      attrs.push_back(f.getAttributes().getParamAttrs(arg.getArgNo()));
    result.emplace(f.getName().str(),
                   Signature{f.getFunctionType(), f.getLinkage(),
                             f.getCallingConv(), std::move(attrs)});
  }
  return result;
}

Bytes repair(View bitcode, const std::string &name, bool shared,
             const std::string &profile) {
  LLVMContext ctx;
  ctx.setOpaquePointers(false);
  StringRef raw(reinterpret_cast<const char *>(bitcode.data()), bitcode.size());
  auto result = parseBitcodeFile(MemoryBufferRef(raw, name), ctx);
  if (!result)
    throw std::runtime_error(toString(result.takeError()));
  Module &m = **result;
  check(ctx.supportsTypedPointers(), "opaque pointer module");
  check(!verifyModule(m, &errs()), "invalid input module");

  auto originalExports = exports(m);
  bool changed = false;
  if (profile != "legacy-sync") {
    for (auto &f : make_early_inc_range(m))
      changed |= sampler(f);
    for (auto &f : make_early_inc_range(m))
      changed |= textureWidth(f);
    changed |= validity(m);
    for (auto &f : m)
      if (!f.isDeclaration())
        changed |= halfVector(f);
    changed |= storage(m);
  }
  if (profile != "hello")
    for (auto &f : make_early_inc_range(m))
      changed |= synchronization(f);
  if (profile == "golden-gate") {
    changed |= tileMemory(m);
    bool winograd = llvm::any_of(m, [](auto &f) {
      return !f.isDeclaration() && f.getName().startswith("cnnConvWinograd_");
    });
    if (winograd) {
      changed |= matrix(m);
      changed |= sampleOffsets(m, false);
    }
    if (m.getFunction("dilateFlow") ||
        m.getFunction("brnetv3_build_tensors_low_resolution") ||
        m.getFunction("bbrnet_build_tensors_low_resolution"))
      changed |= sampleOffsets(m, true);
    changed |= deferBlend(m);
  }
  if (!changed)
    return {};
  if (profile == "hello")
    optimize(m, "instcombine", true);
  if (shared && m.getSourceFileName().empty())
    m.setSourceFileName("air-module-" + toHex(SHA256::hash(bitcode), true) +
                        ".air");
  check(exports(m) == originalExports, "public shader ABI changed");
  check(!verifyModule(m, &errs()), "invalid repaired module");
  SmallVector<char, 0> out;
  raw_svector_ostream stream(out);
  WriteBitcodeToFile(m, stream);
  return Bytes(out.begin(), out.end());
}
} // namespace shader
