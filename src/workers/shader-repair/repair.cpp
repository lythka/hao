#include "repair.h"
#include "passes.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/AsmParser/Parser.h"
#include "llvm/Bitcode/BitcodeReader.h"
#include "llvm/Bitcode/BitcodeWriter.h"
#include "llvm/IR/Constants.h"
#include "llvm/IR/Instructions.h"
#include "llvm/IR/Module.h"
#include "llvm/IR/Verifier.h"
#include "llvm/Support/MemoryBufferRef.h"
#include "llvm/Support/SHA256.h"
#include "llvm/Support/SourceMgr.h"
#include <map>
#include <regex>
#include <stdexcept>
#include <tuple>

using namespace llvm;
namespace shader {
void check(bool ok, const Twine &why, const char *reason) {
  if (!ok)
    throw InputError(reason, why.str());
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
              !c->hasOperandBundles() &&
              c->getFunctionType() == f.getFunctionType(),
          "unsupported call to " + f.getName());
    result.push_back(c);
  }
  return result;
}
CallInst *replaceCall(CallInst &old, Function &target, ArrayRef<Value *> args,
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
  return c;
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
  const bool cmp = name.contains(".cmpxchg.");
  const bool load = name.contains(".load."), store = name.contains(".store.");
  auto &ctx = f.getContext();
  Type *i32 = Type::getInt32Ty(ctx), *i1 = Type::getInt1Ty(ctx);
  SmallVector<Type *, 8> args;
  Type *ret = Type::getVoidTy(ctx);
  if (barrier) {
    args = {i32, i32, i32};
  } else {
    Type *value = name.endswith(".f32")   ? Type::getFloatTy(ctx)
                  : name.endswith(".i64") ? Type::getInt64Ty(ctx)
                                          : i32;
    args.push_back(
        value->getPointerTo(name.startswith("air.atomic.global.") ? 1 : 3));
    if (cmp)
      args.push_back(value->getPointerTo());
    if (!load)
      args.push_back(value);
    if (cmp)
      args.push_back(i32);
    args.append({i32, i32, i32, i1});
    if (!store)
      ret = cmp && f.getReturnType() == i1 ? i1 : cmp ? i32 : value;
  }
  unsigned n = args.size(), drop = barrier ? 1 : n - 2;
  bool legacy = f.arg_size() == n - 1;
  if (legacy)
    args.erase(args.begin() + drop);
  check(f.isDeclaration() &&
            f.getFunctionType() == FunctionType::get(ret, args, false),
        "unrecognized synchronization declaration " + name, "sync-signature");
  if (legacy)
    return false;
  for (auto *c : calls(f)) {
    bool ok = barrier ? integer(c->getArgOperand(1), 32, 5)
                      : integer(c->getArgOperand(n - 4), 32, 0) &&
                            integer(c->getArgOperand(n - 2), 32, 0) &&
                            (!cmp || integer(c->getArgOperand(n - 5), 32, 0));
    check(ok,
          "unrepresentable synchronization order or fence in " +
              c->getFunction()->getName(),
          "sync-order");
  }
  dropParameters(f, {drop});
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

static void checkEntries(const Module &m, const std::vector<Entry> &entries) {
  for (const auto &entry : entries) {
    const GlobalValue *symbol = m.getNamedValue(entry.name);
    const auto *alias = dyn_cast_or_null<GlobalAlias>(symbol);
    const auto *function =
        dyn_cast_or_null<Function>(alias ? alias->getAliaseeObject() : symbol);
    if (!function || function->isDeclaration() || symbol->hasLocalLinkage() ||
        symbol->getValueType() != function->getFunctionType())
      throw InputError("missing-export",
                       "function table entry lacks an exported AIR definition",
                       entry.name);
  }
}

// Metal files a compiled shader under a hash of its function's bitcode. The
// bitcode writer numbers types, constants, metadata and attributes in the
// order the module met them in memory, so the same code built by different
// steps has different bytes. Printing the module and parsing the text leaves
// only what LLVM's assembly says. Writing that with the use-list order kept,
// as llvm-as does, gives the bytes the shader caches in use were keyed by.
// The parsed module needs a context of its own: in the first one its named
// types would meet themselves and be renamed.
static std::unique_ptr<Module> reparsed(std::unique_ptr<Module> m,
                                        LLVMContext &ctx) {
  std::string ir;
  raw_string_ostream printer(ir);
  m->print(printer, nullptr);
  printer.flush();
  const std::string id = m->getModuleIdentifier(),
                    source = m->getSourceFileName();
  m.reset();
  SMDiagnostic problem;
  auto parsed = parseAssembly(MemoryBufferRef(ir, id), problem, ctx);
  if (!parsed) {
    problem.print("shader-repair", errs());
    throw InputError("unsupported-air", "repaired module is not assembly");
  }
  // The assembly has no line for an empty source name, and the parser would
  // put the buffer's name there.
  parsed->setSourceFileName(source);
  return parsed;
}

Bytes repair(View bitcode, const std::vector<Entry> &entries,
             const std::string &profile) {
  LLVMContext ctx;
  ctx.setOpaquePointers(false);
  StringRef raw(reinterpret_cast<const char *>(bitcode.data()), bitcode.size());
  auto result =
      parseBitcodeFile(MemoryBufferRef(raw, entries.front().name), ctx);
  if (!result)
    throw InputError("invalid-bitcode", toString(result.takeError()));
  Module &m = **result;
  check(ctx.supportsTypedPointers(), "opaque pointer module");
  check(!verifyModule(m, &errs()), "invalid input module");

  checkEntries(m, entries);
  auto originalExports = exports(m);
  bool changed = false;
  if (profile != "legacy-sync") {
    for (auto &f : make_early_inc_range(m))
      changed |= sampler(f);
    changed |= textureWidth(m);
    changed |= validity(m);
    Names names(m);
    for (auto &f : m)
      if (!f.isDeclaration())
        changed |= halfVector(f, names);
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
  if (entries.size() > 1 && m.getSourceFileName().empty())
    m.setSourceFileName("air-module-" + toHex(SHA256::hash(bitcode), true) +
                        ".air");
  checkEntries(m, entries);
  check(exports(m) == originalExports, "public shader ABI changed");
  check(!verifyModule(m, &errs()), "invalid repaired module");
  LLVMContext fresh;
  fresh.setOpaquePointers(false);
  auto final = reparsed(std::move(*result), fresh);
  checkEntries(*final, entries);
  check(!verifyModule(*final, &errs()), "invalid repaired module");
  SmallVector<char, 0> out;
  raw_svector_ostream stream(out);
  WriteBitcodeToFile(*final, stream, /*ShouldPreserveUseListOrder=*/true);
  return Bytes(out.begin(), out.end());
}
} // namespace shader
