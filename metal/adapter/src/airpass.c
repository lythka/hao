// AIR translation on the metal27 route, included by standin.c. Two steps around the type-7 downgrade, both with the
// LLVM of 27's own GPUCompiler (32023 libLLVM.dylib, its C API), loaded by path:
//
// air_rewrite (before the downgrade, on 27's AIR): translates forms that OCLP's 31001 downgrader cannot take into the
// forms 27's own toolchain still emits for older targets (`metal -mmacos-version-min=15.0`), which it takes:
//   - sampler-form texture reads. Since the macOS 26 target, `air.read_{texture,depth}_*` take the builtin read
//     sampler (`air.get_read_sampler()`) as their second operand and an offset after the coordinate. 31001 lowers that
//     form for 2d, 2d_array and 2d_ms and ends the process on every other shape (1d, 1d_array, 3d, cube, cube_array,
//     depth_2d, depth_2d_array, depth_cube, texture_buffer; read_write textures too). The read is rewritten to the
//     legacy declaration: the sampler and a constant-zero offset dropped (the offset is the first operand after the
//     coordinate with the coordinate's type). Any other sampler or a nonzero offset leaves the declaration as it is.
//   - os_log (metal_logging): the message is dropped (air_drop_logging), as on a queue without a log state.
//   - sample_compare with gradients: the level form at the LOD the gradients give (air_compare_grad).
//   - `air.atomic.fence(flags, order, scope)` (void): the legacy runtime's `air_atomic_fence` takes a fourth operand
//     (volatile) and returns i32; linked against the three-operand void declaration 3802 faulted (every flag, order
//     and scope). The declaration becomes the runtime's, with a constant false appended (the result is unused).
//   - float compare-and-exchange: the i32 form on the same bits (air_float_cas).
//   - threadgroup globals of type i1: i8 (air_tg_bools).
//   - bfloat: i16 storage, float arithmetic; air.max_work_group_size: dropped (air_text, in the module's text).
// A module with nothing to translate is passed on byte for byte. The rewritten module is verified and written with
// 32023's writer, in the input's bitcode wrapper.
//
// air_unresolved (after the downgrade, on 31001's module): 3802 links every `air.*` function a module declares from the
// Intel runtime (runtime.igil64.split; `air.a.b` is the block `air_a_b`), and a name the runtime lacks ends the process
// ("LLVM ERROR: undefined reference to `air_...()'"). The module's declarations are checked against the runtime's
// block names first; a missing one makes the request a failed compile that names it. A module 32023's reader cannot
// read is a failed compile too (3802's older reader ends the process on it: `bfloat`, which 31001 passes through).
// Host replay: every air.* declaration of the probe set's passing modules (114 names) is a runtime block. No runtime
// file: nothing is checked. A kernel that calls a simdgroup_matrix block must come back from 3802 built for 32
// lanes (air_matrix_refused).
//
// Switches: HAO_STANDIN_AIR=0 turns both steps off (A/B); HAO_STANDIN_RUNTIME names another runtime file (tests).
#include <ctype.h>

typedef void *LRef;
#define AIRP_FUNCS(X) \
  X(LRef, LLVMContextCreate, (void)) X(void, LLVMContextDispose, (LRef)) \
  X(LRef, LLVMCreateMemoryBufferWithMemoryRangeCopy, (const char *, size_t, const char *)) \
  X(void, LLVMDisposeMemoryBuffer, (LRef)) X(int, LLVMParseBitcodeInContext2, (LRef, LRef, LRef *)) \
  X(void, LLVMDisposeModule, (LRef)) X(LRef, LLVMWriteBitcodeToMemoryBuffer, (LRef)) \
  X(const char *, LLVMGetBufferStart, (LRef)) X(size_t, LLVMGetBufferSize, (LRef)) \
  X(int, LLVMVerifyModule, (LRef, int, char **)) X(void, LLVMDisposeMessage, (char *)) \
  X(LRef, LLVMGetFirstFunction, (LRef)) X(LRef, LLVMGetNextFunction, (LRef)) \
  X(const char *, LLVMGetValueName2, (LRef, size_t *)) X(void, LLVMSetValueName2, (LRef, const char *, size_t)) \
  X(int, LLVMIsDeclaration, (LRef)) X(LRef, LLVMGlobalGetValueType, (LRef)) X(LRef, LLVMTypeOf, (LRef)) \
  X(LRef, LLVMGetReturnType, (LRef)) X(unsigned, LLVMCountParamTypes, (LRef)) X(void, LLVMGetParamTypes, (LRef, LRef *)) \
  X(int, LLVMIsFunctionVarArg, (LRef)) X(LRef, LLVMFunctionType, (LRef, LRef *, unsigned, int)) \
  X(LRef, LLVMAddFunction, (LRef, const char *, LRef)) X(void, LLVMDeleteFunction, (LRef)) \
  X(int, LLVMGetTypeKind, (LRef)) X(LRef, LLVMGetFirstUse, (LRef)) X(LRef, LLVMGetNextUse, (LRef)) \
  X(LRef, LLVMGetUser, (LRef)) X(LRef, LLVMIsACallInst, (LRef)) X(LRef, LLVMGetCalledValue, (LRef)) \
  X(unsigned, LLVMGetNumArgOperands, (LRef)) X(LRef, LLVMGetOperand, (LRef, unsigned)) X(int, LLVMIsNull, (LRef)) \
  X(int, LLVMIsConstant, (LRef)) X(LRef, LLVMGetModuleContext, (LRef)) X(LRef, LLVMInt1TypeInContext, (LRef)) \
  X(LRef, LLVMInt32TypeInContext, (LRef)) X(LRef, LLVMConstInt, (LRef, unsigned long long, int)) \
  X(LRef, LLVMCreateBuilderInContext, (LRef)) X(void, LLVMPositionBuilderBefore, (LRef, LRef)) \
  X(LRef, LLVMBuildCall2, (LRef, LRef, LRef, LRef *, unsigned, const char *)) X(void, LLVMDisposeBuilder, (LRef)) \
  X(void, LLVMReplaceAllUsesWith, (LRef, LRef)) X(void, LLVMInstructionEraseFromParent, (LRef)) \
  X(int, LLVMIsTailCall, (LRef)) X(void, LLVMSetTailCall, (LRef, int)) \
  X(unsigned, LLVMGetInstructionCallConv, (LRef)) X(void, LLVMSetInstructionCallConv, (LRef, unsigned)) \
  X(unsigned, LLVMGetAttributeCountAtIndex, (LRef, unsigned)) X(void, LLVMGetAttributesAtIndex, (LRef, unsigned, LRef *)) \
  X(void, LLVMAddAttributeAtIndex, (LRef, unsigned, LRef)) X(unsigned, LLVMGetCallSiteAttributeCount, (LRef, unsigned)) \
  X(void, LLVMGetCallSiteAttributes, (LRef, unsigned, LRef *)) X(void, LLVMAddCallSiteAttribute, (LRef, unsigned, LRef)) \
  X(LRef, LLVMInstructionGetAllMetadataOtherThanDebugLoc, (LRef, size_t *)) \
  X(unsigned, LLVMValueMetadataEntriesGetKind, (LRef, unsigned)) X(LRef, LLVMValueMetadataEntriesGetMetadata, (LRef, unsigned)) \
  X(void, LLVMDisposeValueMetadataEntries, (LRef)) X(LRef, LLVMMetadataAsValue, (LRef, LRef)) \
  X(void, LLVMSetMetadata, (LRef, unsigned, LRef)) X(void, LLVMInstructionSetDebugLoc, (LRef, LRef)) \
  X(LRef, LLVMInstructionGetDebugLoc, (LRef)) X(void, LLVMContextSetDiagnosticHandler, (LRef, void (*)(LRef, void *), void *)) \
  X(LRef, LLVMGetInstructionParent, (LRef)) X(LRef, LLVMGetBasicBlockParent, (LRef)) \
  X(LRef, LLVMGetUndef, (LRef)) X(LRef, LLVMStructGetTypeAtIndex, (LRef, unsigned)) \
  X(LRef, LLVMBuildInsertValue, (LRef, LRef, LRef, unsigned, const char *)) X(LRef, LLVMGetNamedFunction, (LRef, const char *)) \
  X(LRef, LLVMBuildFMul, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildFAdd, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMBuildFSub, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildFDiv, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMBuildFCmp, (LRef, int, LRef, LRef, const char *)) X(LRef, LLVMBuildSelect, (LRef, LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMBuildExtractElement, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildUIToFP, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMConstReal, (LRef, double)) X(LRef, LLVMFloatTypeInContext, (LRef)) X(unsigned, LLVMGetVectorSize, (LRef)) \
  X(LRef, LLVMGetFirstBasicBlock, (LRef)) X(LRef, LLVMGetNextBasicBlock, (LRef)) X(LRef, LLVMGetFirstInstruction, (LRef)) \
  X(LRef, LLVMGetNextInstruction, (LRef)) X(int, LLVMGetInstructionOpcode, (LRef)) X(int, LLVMGetNumOperands, (LRef)) \
  X(char *, LLVMPrintModuleToString, (LRef)) X(int, LLVMParseIRInContext, (LRef, LRef, LRef *, char **)) \
  X(LRef, LLVMGetElementType, (LRef)) X(unsigned, LLVMCountStructElementTypes, (LRef)) \
  X(LRef, LLVMGetFirstGlobal, (LRef)) X(LRef, LLVMGetNextGlobal, (LRef)) X(LRef, LLVMBFloatTypeInContext, (LRef)) \
  X(LRef, LLVMBuildBitCast, (LRef, LRef, LRef, const char *)) X(LRef, LLVMPointerType, (LRef, unsigned)) \
  X(unsigned, LLVMGetPointerAddressSpace, (LRef)) \
  X(LRef, LLVMAddGlobalInAddressSpace, (LRef, LRef, const char *, unsigned)) X(LRef, LLVMGetInitializer, (LRef)) \
  X(void, LLVMSetInitializer, (LRef, LRef)) X(int, LLVMGetLinkage, (LRef)) X(void, LLVMSetLinkage, (LRef, int)) \
  X(unsigned, LLVMGetAlignment, (LRef)) X(void, LLVMSetAlignment, (LRef, unsigned)) \
  X(LRef, LLVMBuildLoad2, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildStore, (LRef, LRef, LRef)) \
  X(LRef, LLVMBuildZExt, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildTrunc, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMIsAStoreInst, (LRef)) X(LRef, LLVMIsALoadInst, (LRef)) X(void, LLVMDeleteGlobal, (LRef)) \
  X(LRef, LLVMInt8TypeInContext, (LRef)) X(int, LLVMGetUnnamedAddress, (LRef)) \
  X(void, LLVMSetUnnamedAddress, (LRef, int)) X(int, LLVMGetVolatile, (LRef)) X(void, LLVMSetVolatile, (LRef, int)) \
  X(int, LLVMGetOrdering, (LRef)) X(unsigned, LLVMGetIntTypeWidth, (LRef)) \
  X(LRef, LLVMBuildInsertElement, (LRef, LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildICmp, (LRef, int, LRef, LRef, const char *)) \
  X(unsigned, LLVMGetNamedMetadataNumOperands, (LRef, const char *)) X(void, LLVMGetNamedMetadataOperands, (LRef, const char *, LRef *)) \
  X(unsigned, LLVMGetMDNodeNumOperands, (LRef)) X(void, LLVMGetMDNodeOperands, (LRef, LRef *)) \
  X(const char *, LLVMGetMDString, (LRef, unsigned *)) X(LRef, LLVMIsAMDNode, (LRef)) \
  X(const char *, LLVMGetStructName, (LRef)) X(LRef, LLVMGetBasicBlockTerminator, (LRef)) \
  X(unsigned, LLVMGetNumSuccessors, (LRef)) X(LRef, LLVMGetSuccessor, (LRef, unsigned)) \
  X(unsigned, LLVMGetNumIndices, (LRef)) X(const unsigned *, LLVMGetIndices, (LRef)) \
  X(LRef, LLVMGetParam, (LRef, unsigned)) X(unsigned, LLVMCountParams, (LRef)) X(LRef, LLVMIsAFunction, (LRef))
#define AIRP_DECL(r, n, a) r(*n) a;
static struct { AIRP_FUNCS(AIRP_DECL) } L;
enum { LK_INTEGER = 8, LK_STRUCT = 10, LK_POINTER = 12, LK_VECTOR = 13, VERIFY_RETURN = 2, FN_INDEX = ~0u };

static int air_on(void) { const char *v = getenv("HAO_STANDIN_AIR"); return !v || strcmp(v, "0"); }
// 32023's libLLVM, once (under the compile lock). 0: ready. Only the C API is used; the stand-in creates its own
// context for each module.
static int air_llvm(void) {
  static int state;  // 0 untried, 1 ready, -1 unavailable
  if (state) return state > 0 ? 0 : -1;
  state = -1;
  char p[PATH_MAX]; snprintf(p, sizeof p, "%slibLLVM.dylib", env("HAO_GPUCOMPILER_32023", P32023LIBS));
  void *h = dlopen(p, RTLD_LAZY | RTLD_LOCAL);
  if (!h) { say("[standin] air: %s: %s; AIR translation off\n", p, dlerror()); return -1; }
#define AIRP_SYM(r, n, a) if (!(L.n = (r(*) a)dlsym(h, #n))) { say("[standin] air: %s lacks %s; AIR translation off\n", p, #n); return -1; }
  AIRP_FUNCS(AIRP_SYM)
  state = 1;
  return 0;
}

// Bitcode, unwrapped: the wrapper's offset and size checked (magic 0x0b17c0de, version, offset, size, cputype).
static int air_unwrap(const uint8_t *m, size_t n, size_t *bo, size_t *bn) {
  uint32_t h[5];
  if (n >= 20) memcpy(h, m, 20);
  if (n >= 20 && h[0] == 0x0b17c0de) {
    if (h[2] < 20 || (size_t)h[2] + h[3] > n) return -1;
    *bo = h[2]; *bn = h[3]; return 0;
  }
  if (n >= 4 && !memcmp(m, "BC\xc0\xde", 4)) { *bo = 0; *bn = n; return 0; }
  return -1;
}
// The context's default diagnostic handler ends the process on an error (an unreadable module): this one only keeps
// the parse's result.
static void air_diag(LRef di, void *c) { (void)di; (void)c; }
static LRef air_parse(LRef ctx, const uint8_t *m, size_t n) {
  size_t bo, bn; LRef mod = NULL;
  if (air_unwrap(m, n, &bo, &bn)) return NULL;
  L.LLVMContextSetDiagnosticHandler(ctx, air_diag, NULL);
  LRef buf = L.LLVMCreateMemoryBufferWithMemoryRangeCopy((const char *)m + bo, bn, "air");
  if (!buf) return NULL;
  if (L.LLVMParseBitcodeInContext2(ctx, buf, &mod)) mod = NULL;
  L.LLVMDisposeMemoryBuffer(buf);
  return mod;
}
static const char *air_name(LRef v) { size_t n; const char *s = L.LLVMGetValueName2(v, &n); return s ? s : ""; }
static int air_prefix(const char *s, const char *p) { return !strncmp(s, p, strlen(p)); }

// Every use of F is a direct call of F. Collects them (malloc'd) and their count; -1 otherwise.
static int air_calls(LRef f, LRef **out) {
  int n = 0, cap = 8; LRef *c = malloc(cap * sizeof *c);
  for (LRef u = L.LLVMGetFirstUse(f); u; u = L.LLVMGetNextUse(u)) {
    LRef user = L.LLVMGetUser(u);
    if (!L.LLVMIsACallInst(user) || L.LLVMGetCalledValue(user) != f) { free(c); return -1; }
    if (n == cap) c = realloc(c, (cap *= 2) * sizeof *c);
    c[n++] = user;
  }
  *out = c; return n;
}
static void air_copy_attrs(LRef from, LRef to, unsigned idx_from, unsigned idx_to, int site) {
  unsigned k = site ? L.LLVMGetCallSiteAttributeCount(from, idx_from) : L.LLVMGetAttributeCountAtIndex(from, idx_from);
  if (!k) return;
  LRef *a = malloc(k * sizeof *a);
  if (site) L.LLVMGetCallSiteAttributes(from, idx_from, a); else L.LLVMGetAttributesAtIndex(from, idx_from, a);
  for (unsigned i = 0; i < k; i++) { if (site) L.LLVMAddCallSiteAttribute(to, idx_to, a[i]); else L.LLVMAddAttributeAtIndex(to, idx_to, a[i]); }
  free(a);
}
// Replace declaration F by one named the same whose parameters are F's without DROP (indices, ascending; ndrop) and
// with EXTRA appended (nextra values, the same for every call), returning RET (NULL: F's return type; another type
// only for a function whose calls' results are unused, or with FIRST_OF_STRUCT the first element of F's struct
// return, put back into an undef struct for the calls' users); every call is rebuilt with its other operands, attributes,
// calling convention, tail flag and metadata. Returns 0, or -1 (nothing changed).
static int air_redeclare(LRef mod, LRef f, const unsigned *drop, unsigned ndrop, LRef *extra, unsigned nextra, LRef ret,
                         int first_of_struct) {
  LRef ft = L.LLVMGlobalGetValueType(f);
  unsigned np = L.LLVMCountParamTypes(ft);
  if (L.LLVMIsFunctionVarArg(ft) || np > 32) return -1;
  LRef pt[40], nt[40]; unsigned keep[40], nk = 0;
  L.LLVMGetParamTypes(ft, pt);
  for (unsigned i = 0, d = 0; i < np; i++) { if (d < ndrop && drop[d] == i) { d++; continue; } keep[nk] = i; nt[nk++] = pt[i]; }
  for (unsigned e = 0; e < nextra; e++) nt[nk + e] = L.LLVMTypeOf(extra[e]);
  LRef *calls; int nc = air_calls(f, &calls);
  if (nc < 0) return -1;
  for (int c = 0; ret && !first_of_struct && c < nc; c++) if (L.LLVMGetFirstUse(calls[c])) { free(calls); return -1; }
  char name[256]; snprintf(name, sizeof name, "%s", air_name(f));
  L.LLVMSetValueName2(f, "", 0);
  LRef nf = L.LLVMAddFunction(mod, name, L.LLVMFunctionType(ret ? ret : L.LLVMGetReturnType(ft), nt, nk + nextra, 0));
  air_copy_attrs(f, nf, FN_INDEX, FN_INDEX, 0); if (!ret) air_copy_attrs(f, nf, 0, 0, 0);
  for (unsigned j = 0; j < nk; j++) air_copy_attrs(f, nf, keep[j] + 1, j + 1, 0);
  LRef b = L.LLVMCreateBuilderInContext(L.LLVMGetModuleContext(mod));
  for (int c = 0; c < nc; c++) {
    LRef old = calls[c], args[40];
    for (unsigned j = 0; j < nk; j++) args[j] = L.LLVMGetOperand(old, keep[j]);
    for (unsigned e = 0; e < nextra; e++) args[nk + e] = extra[e];
    L.LLVMPositionBuilderBefore(b, old);
    LRef call = L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(nf), nf, args, nk + nextra, "");
    L.LLVMSetTailCall(call, L.LLVMIsTailCall(old));
    L.LLVMSetInstructionCallConv(call, L.LLVMGetInstructionCallConv(old));
    air_copy_attrs(old, call, FN_INDEX, FN_INDEX, 1); if (!ret) air_copy_attrs(old, call, 0, 0, 1);
    for (unsigned j = 0; j < nk; j++) air_copy_attrs(old, call, keep[j] + 1, j + 1, 1);
    size_t nm; LRef md = L.LLVMInstructionGetAllMetadataOtherThanDebugLoc(old, &nm);
    for (unsigned k = 0; k < nm; k++)
      L.LLVMSetMetadata(call, L.LLVMValueMetadataEntriesGetKind(md, k),
                        L.LLVMMetadataAsValue(L.LLVMGetModuleContext(mod), L.LLVMValueMetadataEntriesGetMetadata(md, k)));
    if (md) L.LLVMDisposeValueMetadataEntries(md);
    LRef dl = L.LLVMInstructionGetDebugLoc(old);
    if (dl) L.LLVMInstructionSetDebugLoc(call, dl);
    if (first_of_struct) {  // { value, i8 } undef with the value in, as 31001 rebuilds a converted call's result
      L.LLVMPositionBuilderBefore(b, old);
      LRef agg = L.LLVMBuildInsertValue(b, L.LLVMGetUndef(L.LLVMTypeOf(old)), call, 0, "");
      L.LLVMReplaceAllUsesWith(old, agg);
    } else if (!ret) L.LLVMReplaceAllUsesWith(old, call);
    L.LLVMInstructionEraseFromParent(old);
  }
  L.LLVMDisposeBuilder(b);
  free(calls);
  L.LLVMDeleteFunction(f);
  return 0;
}
// A sampler-form read: the operands to drop (the sampler, and the offset when it is there), or -1 to leave F alone.
static int air_read_form(LRef f, unsigned drop[2]) {
  const char *nm = air_name(f);
  if (!(air_prefix(nm, "air.read_texture_") || air_prefix(nm, "air.read_depth_")) || !L.LLVMIsDeclaration(f)) return -1;
  LRef ft = L.LLVMGlobalGetValueType(f);
  unsigned np = L.LLVMCountParamTypes(ft);
  if (np < 3 || np > 32 || L.LLVMIsFunctionVarArg(ft)) return -1;
  LRef pt[32]; L.LLVMGetParamTypes(ft, pt);
  if (L.LLVMGetTypeKind(pt[1]) != LK_POINTER) return -1;
  int coord = -1, off = -1;
  for (unsigned i = 2; i < np; i++) if (L.LLVMGetTypeKind(pt[i]) == LK_VECTOR) { coord = (int)i; break; }
  for (unsigned i = coord + 1; coord >= 0 && i < np; i++) if (pt[i] == pt[coord]) { off = (int)i; break; }
  LRef *calls; int nc = air_calls(f, &calls);
  if (nc <= 0) { if (nc == 0) free(calls); return -1; }
  int ok = 1;
  for (int c = 0; c < nc && ok; c++) {
    LRef s = L.LLVMGetOperand(calls[c], 1);
    ok = s && L.LLVMIsACallInst(s) && L.LLVMGetNumArgOperands(s) == 0 && L.LLVMGetCalledValue(s) &&
         !strcmp(air_name(L.LLVMGetCalledValue(s)), "air.get_read_sampler");
    if (ok && off >= 0) { LRef o = L.LLVMGetOperand(calls[c], (unsigned)off); ok = L.LLVMIsConstant(o) && L.LLVMIsNull(o); }
  }
  free(calls);
  if (!ok) { say("[standin] air: %s: another sampler or a nonzero offset; left as it is\n", nm); return -1; }
  drop[0] = 1; drop[1] = off >= 0 ? (unsigned)off : 0;
  return off >= 0 ? 2 : 1;
}
static int air_fence_form(LRef f) {
  if (strcmp(air_name(f), "air.atomic.fence") || !L.LLVMIsDeclaration(f)) return 0;
  LRef ft = L.LLVMGlobalGetValueType(f);
  return L.LLVMCountParamTypes(ft) == 3 && !L.LLVMIsFunctionVarArg(ft);
}

// Float compare-and-exchange (atomic<float>::compare_exchange_*): OCLP's runtime blocks
// air_atomic_{global,local}_cmpxchg_{weak,strong}_f32 convert the expected and desired values to integers (fptosi),
// compare and store those, and convert the old value back (sitofp): 1.5 is stored as the bits 0x00000001. MSL compares
// and exchanges the bits. Each call becomes the i32 form of the same name on the same memory (operands and the
// result bitcast), which 31001 lowers to the runtime's integer blocks: a bitwise compare-and-exchange. Returns 1 when
// F's calls were translated.
static int air_float_cas(LRef mod, LRef f) {
  const char *nm = air_name(f);
  static const char *const forms[] = {"air.atomic.global.cmpxchg.weak.f32", "air.atomic.global.cmpxchg.strong.f32",
                                      "air.atomic.local.cmpxchg.weak.f32", "air.atomic.local.cmpxchg.strong.f32"};
  size_t k = 0;
  while (k < 4 && strcmp(nm, forms[k])) k++;
  if (k == 4 || !L.LLVMIsDeclaration(f)) return 0;
  LRef ft = L.LLVMGlobalGetValueType(f);
  unsigned np = L.LLVMCountParamTypes(ft);
  if (np < 3 || np > 16 || L.LLVMIsFunctionVarArg(ft)) return 0;
  LRef pt[16]; L.LLVMGetParamTypes(ft, pt);
  LRef ctx = L.LLVMGetModuleContext(mod), i32 = L.LLVMInt32TypeInContext(ctx), fl = L.LLVMFloatTypeInContext(ctx);
  if (L.LLVMGetReturnType(ft) != fl || L.LLVMGetTypeKind(pt[0]) != LK_POINTER || L.LLVMGetTypeKind(pt[1]) != LK_POINTER ||
      pt[2] != fl)
    return 0;
  LRef *calls; int nc = air_calls(f, &calls);
  if (nc <= 0) { if (nc == 0) free(calls); return 0; }
  LRef it[16];
  for (unsigned j = 0; j < np; j++) it[j] = pt[j];
  it[0] = L.LLVMPointerType(i32, L.LLVMGetPointerAddressSpace(pt[0]));
  it[1] = L.LLVMPointerType(i32, L.LLVMGetPointerAddressSpace(pt[1]));
  it[2] = i32;
  char iname[64]; snprintf(iname, sizeof iname, "%.*si32", (int)(strlen(nm) - 3), nm);
  LRef g = L.LLVMGetNamedFunction(mod, iname);
  if (g && L.LLVMGlobalGetValueType(g) != L.LLVMFunctionType(i32, it, np, 0)) { free(calls); return 0; }
  if (!g) { g = L.LLVMAddFunction(mod, iname, L.LLVMFunctionType(i32, it, np, 0)); air_copy_attrs(f, g, FN_INDEX, FN_INDEX, 0); }
  LRef b = L.LLVMCreateBuilderInContext(ctx);
  for (int c = 0; c < nc; c++) {
    LRef old = calls[c], args[16];
    L.LLVMPositionBuilderBefore(b, old);
    for (unsigned j = 0; j < np; j++) args[j] = L.LLVMGetOperand(old, j);
    for (unsigned j = 0; j < 3; j++) args[j] = L.LLVMBuildBitCast(b, args[j], it[j], "");
    LRef call = L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(g), g, args, np, "");
    L.LLVMSetTailCall(call, L.LLVMIsTailCall(old));
    air_copy_attrs(old, call, FN_INDEX, FN_INDEX, 1);
    LRef dl = L.LLVMInstructionGetDebugLoc(old);
    if (dl) L.LLVMInstructionSetDebugLoc(call, dl);
    L.LLVMReplaceAllUsesWith(old, L.LLVMBuildBitCast(b, call, fl, ""));
    L.LLVMInstructionEraseFromParent(old);
  }
  L.LLVMDisposeBuilder(b);
  free(calls);
  L.LLVMDeleteFunction(f);
  return 1;
}

// Threadgroup globals of type i1: LLVM's global optimizer gives a threadgroup bool that is only ever set to one value
// the type i1 (CMImaging's tgValid), and the Intel backend cannot select a 1-bit store to threadgroup memory ("Cannot
// select: store<ST1>", the process ends). Each becomes an i8 global with no initial value (as 27's compiler emits an
// unshrunk threadgroup bool): a store writes the zero-extended value, a load reads the byte and truncates. Only globals whose every use is a plain (non-atomic) load
// or store of the global itself; returns the number translated.
static int air_tg_bools(LRef mod) {
  LRef ctx = L.LLVMGetModuleContext(mod), i1 = L.LLVMInt1TypeInContext(ctx), i8 = L.LLVMInt8TypeInContext(ctx);
  int done = 0;
  LRef gs[64]; int ng = 0;
  for (LRef g = L.LLVMGetFirstGlobal(mod); g && ng < 64; g = L.LLVMGetNextGlobal(g))
    if (L.LLVMGlobalGetValueType(g) == i1 && L.LLVMGetPointerAddressSpace(L.LLVMTypeOf(g)) == 3) gs[ng++] = g;
  for (int k = 0; k < ng; k++) {
    LRef g = gs[k], init = L.LLVMGetInitializer(g);
    int ok = 1;
    for (LRef u = L.LLVMGetFirstUse(g); u && ok; u = L.LLVMGetNextUse(u)) {
      LRef user = L.LLVMGetUser(u);
      ok = (L.LLVMIsALoadInst(user) && L.LLVMGetOperand(user, 0) == g && !L.LLVMGetOrdering(user)) ||
           (L.LLVMIsAStoreInst(user) && L.LLVMGetOperand(user, 1) == g && L.LLVMGetOperand(user, 0) != g && !L.LLVMGetOrdering(user));
    }
    if (!ok) continue;
    char name[512]; snprintf(name, sizeof name, "%s", air_name(g));
    L.LLVMSetValueName2(g, "", 0);
    LRef w = L.LLVMAddGlobalInAddressSpace(mod, i8, name, 3);
    L.LLVMSetLinkage(w, L.LLVMGetLinkage(g));
    L.LLVMSetUnnamedAddress(w, L.LLVMGetUnnamedAddress(g));
    L.LLVMSetAlignment(w, L.LLVMGetAlignment(g) ? L.LLVMGetAlignment(g) : 1);
    // undef, as for every threadgroup variable: threadgroup memory starts with no value on the GPU, and with a
    // constant initializer the global optimizer of 3802 shrinks the byte back to i1
    if (init) L.LLVMSetInitializer(w, L.LLVMGetUndef(i8));
    LRef b = L.LLVMCreateBuilderInContext(ctx);
    for (LRef u = L.LLVMGetFirstUse(g); u; u = L.LLVMGetFirstUse(g)) {
      LRef user = L.LLVMGetUser(u);
      L.LLVMPositionBuilderBefore(b, user);
      if (L.LLVMIsAStoreInst(user)) {
        LRef st = L.LLVMBuildStore(b, L.LLVMBuildZExt(b, L.LLVMGetOperand(user, 0), i8, ""), w);
        L.LLVMSetAlignment(st, L.LLVMGetAlignment(user) ? L.LLVMGetAlignment(user) : 1);
        L.LLVMSetVolatile(st, L.LLVMGetVolatile(user));
      } else {
        LRef ld = L.LLVMBuildLoad2(b, i8, w, "");
        L.LLVMSetAlignment(ld, L.LLVMGetAlignment(user) ? L.LLVMGetAlignment(user) : 1);
        L.LLVMSetVolatile(ld, L.LLVMGetVolatile(user));
        L.LLVMReplaceAllUsesWith(user, L.LLVMBuildTrunc(b, ld, i1, ""));
      }
      L.LLVMInstructionEraseFromParent(user);
    }
    L.LLVMDisposeBuilder(b);
    L.LLVMDeleteGlobal(g);
    done++;
  }
  return done;
}

// insertelement at a lane not known at compile time into a vector of 8- or 16-bit integers (`v[i] = x` on a
// ushort4, uchar4, bool4; CorePhotogrammetry's radix sort counts in a ushort4): the Intel backend lowers it to a whole-
// vector select it cannot select ("Cannot select: v4i16 = IGILISD::SELECT", the process ends). 32-bit and half
// vectors compile. Each such insert becomes one compare and one scalar select per lane, the lanes put back at
// constant indices: the same vector for an index inside it (an index outside gives the vector unchanged where LLVM
// gives poison). Returns the number translated.
enum { OP_INSERTELEMENT = 51, ICMP_EQ = 32 };
static int air_dyn_inserts(LRef mod) {
  LRef ctx = L.LLVMGetModuleContext(mod), b = NULL;
  int done = 0;
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f))
    for (LRef bb = L.LLVMIsDeclaration(f) ? NULL : L.LLVMGetFirstBasicBlock(f); bb; bb = L.LLVMGetNextBasicBlock(bb))
      for (LRef in = L.LLVMGetFirstInstruction(bb), next; in; in = next) {
        next = L.LLVMGetNextInstruction(in);
        if (L.LLVMGetInstructionOpcode(in) != OP_INSERTELEMENT) continue;
        LRef vec = L.LLVMGetOperand(in, 0), val = L.LLVMGetOperand(in, 1), idx = L.LLVMGetOperand(in, 2);
        LRef vt = L.LLVMTypeOf(in), et = L.LLVMGetElementType(vt);
        if (L.LLVMIsConstant(idx) || L.LLVMGetTypeKind(vt) != LK_VECTOR || L.LLVMGetTypeKind(et) != LK_INTEGER ||
            L.LLVMGetIntTypeWidth(et) >= 32)
          continue;
        unsigned n = L.LLVMGetVectorSize(vt);
        if (!n || n > 64) continue;
        if (!b) b = L.LLVMCreateBuilderInContext(ctx);
        L.LLVMPositionBuilderBefore(b, in);
        LRef it = L.LLVMTypeOf(idx), cur = vec;
        for (unsigned j = 0; j < n; j++) {
          LRef k = L.LLVMConstInt(it, j, 0), i32k = L.LLVMConstInt(L.LLVMInt32TypeInContext(ctx), j, 0);
          LRef lane = L.LLVMBuildExtractElement(b, vec, i32k, "");
          LRef x = L.LLVMBuildSelect(b, L.LLVMBuildICmp(b, ICMP_EQ, idx, k, ""), val, lane, "");
          cur = L.LLVMBuildInsertElement(b, cur, x, i32k, "");
        }
        L.LLVMReplaceAllUsesWith(in, cur);
        L.LLVMInstructionEraseFromParent(in);
        done++;
      }
  if (b) L.LLVMDisposeBuilder(b);
  return done;
}

// sample_compare with gradients (27's form, by its arity): the HD 4000 sampler has no compare-with-gradient message,
// and the runtime's grad blocks end 3802 ("Cannot select"). Each call becomes 27's level form of the same shape, at
// the LOD the gradients give for isotropic filtering: lod = max(log2(rho), min_lod_clamp), rho = max(|dPdx * size|,
// |dPdy * size|) with the level-0 size (air.get_width/height); a cube face scales the direction's derivative by
// width / (2 |major axis|). 31001 then takes the level form as it takes MSL's own level(). Returns 1 when F's calls
// were translated.
static LRef air_decl(LRef mod, const char *name, LRef ret, LRef *params, unsigned n) {
  LRef f = L.LLVMGetNamedFunction(mod, name);
  return f ? f : L.LLVMAddFunction(mod, name, L.LLVMFunctionType(ret, params, n, 0));
}
static LRef air_fmax(LRef b, LRef x, LRef y) { return L.LLVMBuildSelect(b, L.LLVMBuildFCmp(b, 2 /* ogt */, x, y, ""), x, y, ""); }
static int air_compare_grad(LRef mod, LRef f) {
  static const struct { const char *shape; unsigned arity; int array, offset, cube; } forms[] = {
    {"2d", 11, 0, 1, 0}, {"2d_array", 12, 1, 1, 0}, {"cube", 9, 0, 0, 1}, {"cube_array", 10, 1, 0, 1}};
  const char *nm = air_name(f);
  for (size_t k = 0; k < sizeof forms / sizeof forms[0]; k++) {
    char want[96]; snprintf(want, sizeof want, "air.sample_compare_depth_%s_grad.f32", forms[k].shape);
    LRef ft = L.LLVMGlobalGetValueType(f);
    if (strcmp(nm, want) || !L.LLVMIsDeclaration(f) || L.LLVMCountParamTypes(ft) != forms[k].arity) continue;
    LRef pt[16]; L.LLVMGetParamTypes(ft, pt);
    LRef *calls; int nc = air_calls(f, &calls);
    if (nc <= 0) { if (nc == 0) free(calls); return 0; }
    LRef ctx = L.LLVMGetModuleContext(mod), fl = L.LLVMFloatTypeInContext(ctx), i32 = L.LLVMInt32TypeInContext(ctx);
    int a = forms[k].array;
    // the level form: tex, smp, format, coord, [array], ref, [offset_en, offset], i1 lod, float lod, float clamp, access
    LRef lp[16]; unsigned ln = 0;
    for (unsigned j = 0; j < 5u + a; j++) lp[ln++] = pt[j];
    if (forms[k].offset) { lp[ln++] = pt[8 + a]; lp[ln++] = pt[9 + a]; }
    lp[ln++] = L.LLVMInt1TypeInContext(ctx); lp[ln++] = fl; lp[ln++] = fl; lp[ln++] = i32;
    char lname[96]; snprintf(lname, sizeof lname, "air.sample_compare_depth_%s.f32", forms[k].shape);
    LRef level = air_decl(mod, lname, L.LLVMGetReturnType(ft), lp, ln);
    char wname[96], hname[96]; snprintf(wname, sizeof wname, "air.get_width_depth_%s", forms[k].shape);
    snprintf(hname, sizeof hname, "air.get_height_depth_%s", forms[k].shape);
    LRef szp[2] = {pt[0], i32};
    LRef getw = air_decl(mod, wname, i32, szp, 2), geth = forms[k].cube ? NULL : air_decl(mod, hname, i32, szp, 2);
    LRef logp[1] = {fl}; LRef log2f = air_decl(mod, "air.fast_log2.f32", fl, logp, 1);
    LRef b = L.LLVMCreateBuilderInContext(ctx), zero = L.LLVMConstInt(i32, 0, 0);
    for (int c = 0; c < nc; c++) {
      LRef old = calls[c], op[16];
      for (unsigned j = 0; j < forms[k].arity; j++) op[j] = L.LLVMGetOperand(old, j);
      L.LLVMPositionBuilderBefore(b, old);
      LRef wa[2] = {op[0], zero};
      LRef w = L.LLVMBuildUIToFP(b, L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(getw), getw, wa, 2, ""), fl, "");
      LRef h = geth ? L.LLVMBuildUIToFP(b, L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(geth), geth, wa, 2, ""), fl, "") : w;
      unsigned nv = L.LLVMGetVectorSize(pt[3]);
      LRef len2[2];
      for (int d = 0; d < 2; d++) {
        LRef g = op[5 + a + d], acc = NULL;
        for (unsigned e = 0; e < nv; e++) {
          LRef x = L.LLVMBuildExtractElement(b, g, L.LLVMConstInt(i32, e, 0), "");
          if (!forms[k].cube) x = L.LLVMBuildFMul(b, x, e ? h : w, "");
          LRef q = L.LLVMBuildFMul(b, x, x, "");
          acc = acc ? L.LLVMBuildFAdd(b, acc, q, "") : q;
        }
        len2[d] = acc;
      }
      LRef rho2 = air_fmax(b, len2[0], len2[1]);
      if (forms[k].cube) {
        LRef ma = NULL;
        for (unsigned e = 0; e < 3; e++) {
          LRef x = L.LLVMBuildExtractElement(b, op[3], L.LLVMConstInt(i32, e, 0), "");
          LRef ax = air_fmax(b, x, L.LLVMBuildFSub(b, L.LLVMConstReal(fl, 0.0), x, ""));
          ma = ma ? air_fmax(b, ma, ax) : ax;
        }
        LRef kf = L.LLVMBuildFDiv(b, w, L.LLVMBuildFMul(b, ma, L.LLVMConstReal(fl, 2.0), ""), "");
        rho2 = L.LLVMBuildFMul(b, rho2, L.LLVMBuildFMul(b, kf, kf, ""), "");
      }
      LRef la[1] = {rho2};
      LRef lod = L.LLVMBuildFMul(b, L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(log2f), log2f, la, 1, ""),
                                 L.LLVMConstReal(fl, 0.5), "");
      lod = air_fmax(b, lod, op[7 + a]);
      LRef args[16]; unsigned na = 0;
      for (unsigned j = 0; j < 5u + a; j++) args[na++] = op[j];
      if (forms[k].offset) { args[na++] = op[8 + a]; args[na++] = op[9 + a]; }
      args[na++] = L.LLVMConstInt(L.LLVMInt1TypeInContext(ctx), 1, 0); args[na++] = lod; args[na++] = op[7 + a];
      args[na++] = op[forms[k].arity - 1];
      LRef call = L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(level), level, args, na, "");
      L.LLVMSetTailCall(call, L.LLVMIsTailCall(old));
      air_copy_attrs(old, call, FN_INDEX, FN_INDEX, 1);
      LRef dl = L.LLVMInstructionGetDebugLoc(old);
      if (dl) L.LLVMInstructionSetDebugLoc(call, dl);
      L.LLVMReplaceAllUsesWith(old, call);
      L.LLVMInstructionEraseFromParent(old);
    }
    L.LLVMDisposeBuilder(b);
    free(calls);
    L.LLVMDeleteFunction(f);
    return 1;
  }
  return 0;
}

// os_log: the message is dropped. MSL's os_log::log is a variadic function around `air.os_log`; 3802 faults on the
// variadic body (va_start), so every call of a void variadic function that calls air.os_log, and every remaining
// direct call, is removed, then those functions. Returns the number of functions and calls removed, or 0.
static int air_drop_logging(LRef mod) {
  LRef log = NULL;
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f)) if (!strcmp(air_name(f), "air.os_log")) log = f;
  if (!log || !L.LLVMIsDeclaration(log)) return 0;
  LRef *calls; int nc = air_calls(log, &calls), removed = 0;
  if (nc <= 0) { if (nc == 0) free(calls); return 0; }
  LRef wrap[16]; int nw = 0;
  for (int c = 0; c < nc; c++) {
    LRef fn = L.LLVMGetBasicBlockParent(L.LLVMGetInstructionParent(calls[c])), ft = L.LLVMGlobalGetValueType(fn);
    int seen = 0; for (int k = 0; k < nw; k++) seen |= wrap[k] == fn;
    if (!seen && nw < 16 && L.LLVMIsFunctionVarArg(ft) && L.LLVMGetTypeKind(L.LLVMGetReturnType(ft)) == 0) wrap[nw++] = fn;
  }
  free(calls);
  for (int k = 0; k < nw; k++) {
    LRef *wc; int n = air_calls(wrap[k], &wc);
    if (n < 0) continue;  // its address is taken: left as it is
    for (int c = 0; c < n; c++) { L.LLVMInstructionEraseFromParent(wc[c]); removed++; }
    free(wc);
    L.LLVMDeleteFunction(wrap[k]); removed++;
  }
  if ((nc = air_calls(log, &calls)) >= 0) {
    for (int c = 0; c < nc; c++) { L.LLVMInstructionEraseFromParent(calls[c]); removed++; }
    free(calls);
    L.LLVMDeleteFunction(log);
  }
  return removed;
}

// Functions the Intel runtime has no block for whose meaning is a plain operation on this device (air_plain_forms):
//   - air.load.device_coherent / air.store.device_coherent (MSL 3.2 `coherent(device)` memory; MPSCore's and
//     MPSNDArray's reductions): a volatile load or store, as the runtime's own atomic load and store blocks are; the
//     HD 4000's data port reads and writes device memory through the GPU-wide L3, so no cache of a single thread
//     group stands between them, and volatile keeps the compilers from merging or moving them.
//   - mtl.force_not_checked.load.* (MetalTools' shader validation: a load its instrumentation does not check): a load.
//   - air.map_screen_to_physical_coordinates / air.map_physical_to_screen_coordinates (a rasterization rate map's
//     decoder): the coordinate itself. The device answers supportsRasterizationRateMapWithLayerCount NO and
//     newRasterizationRateMapWithDescriptor: nil, so every render pass on it is drawn without a rate map, where
//     physical and screen coordinates are the same.
// Returns the number of calls translated.
static unsigned air_natural_align(LRef t) {
  switch (L.LLVMGetTypeKind(t)) {
  case 1: return 2;                 // half
  case 2: return 4;                 // float
  case 3: return 8;                 // double
  case LK_INTEGER: { unsigned w = L.LLVMGetIntTypeWidth(t) / 8; return w ? w : 1; }
  case LK_POINTER: return 8;
  case LK_VECTOR: return air_natural_align(L.LLVMGetElementType(t));
  default: return 0;
  }
}
static int air_plain_forms(LRef mod) {
  int done = 0;
  LRef b = L.LLVMCreateBuilderInContext(L.LLVMGetModuleContext(mod));
  for (LRef f = L.LLVMGetFirstFunction(mod), nx; f; f = nx) {
    nx = L.LLVMGetNextFunction(f);
    const char *nm = air_name(f);
    if (!L.LLVMIsDeclaration(f)) continue;
    LRef ft = L.LLVMGlobalGetValueType(f), pt[4], rt = L.LLVMGetReturnType(ft);
    unsigned np = L.LLVMCountParamTypes(ft);
    if (np > 4) continue;
    L.LLVMGetParamTypes(ft, pt);
    int kind = 0;  // 1 coherent load, 2 coherent store, 3 unchecked load, 4 identity of operand 0
    if (air_prefix(nm, "air.load.device_coherent.") && np == 1) kind = 1;
    else if (air_prefix(nm, "air.store.device_coherent.") && np == 2) kind = 2;
    else if (air_prefix(nm, "mtl.force_not_checked.load.") && np == 1) kind = 3;
    else if ((air_prefix(nm, "air.map_screen_to_physical_coordinates.") ||
              air_prefix(nm, "air.map_physical_to_screen_coordinates.")) && np >= 1 && pt[0] == rt) kind = 4;
    if (!kind) continue;
    LRef vt = kind == 2 ? pt[0] : rt;
    if (kind != 4 && (L.LLVMGetTypeKind(pt[kind == 2]) != LK_POINTER || L.LLVMGetElementType(pt[kind == 2]) != vt ||
                      !air_natural_align(vt)))
      continue;
    LRef *calls; int nc = air_calls(f, &calls);
    if (nc < 0) continue;
    for (int c = 0; c < nc; c++) {
      LRef call = calls[c], v = NULL;
      L.LLVMPositionBuilderBefore(b, call);
      if (kind == 4) v = L.LLVMGetOperand(call, 0);
      else if (kind == 2) {
        LRef st = L.LLVMBuildStore(b, L.LLVMGetOperand(call, 0), L.LLVMGetOperand(call, 1));
        L.LLVMSetVolatile(st, 1); L.LLVMSetAlignment(st, air_natural_align(vt));
      } else {
        v = L.LLVMBuildLoad2(b, vt, L.LLVMGetOperand(call, 0), "");
        if (kind == 1) L.LLVMSetVolatile(v, 1);
        L.LLVMSetAlignment(v, air_natural_align(vt));
      }
      if (v) L.LLVMReplaceAllUsesWith(call, v);
      L.LLVMInstructionEraseFromParent(call);
      done++;
    }
    free(calls);
    L.LLVMDeleteFunction(f);
  }
  L.LLVMDisposeBuilder(b);
  return done;
}
// What the HD 4000 compilers cannot take at all, found in 27's module before the downgrade; such a module is refused
// (a failed compile that names it, air_refusal) instead of being sent:
//   - multisample array textures: 31001's AIR reader asserts on a 2d_ms_array read ("isRegular||isMultisample||
//     isArray", the process ends) and 3802 cannot select a depth_2d_ms_array read, in 27's form and in the macOS 15
//     target's alike (a declared air.* function of such a texture).
//   - ray tracing (acceleration structures, intersection function tables and queries: air.intersect*, air.*
//     acceleration_structure*): 31001's downgrade pass ends the process on many of them, and the runtime has no
//     block for any; the device answers supportsRaytracing NO.
//   - a kernel's write to a texture it reads from memory (a texture held in an argument buffer): 3802 ends the
//     process (SelectionDAGBuilder::LowerCallTo) or fails ("Compilation failed", MetalOld's own route alike). Kernels
//     sample textures and use buffers and samplers from argument buffers.
//   - imageblock data in a fragment function (tile memory, which no GPU of the device's family (Mac1) has: an
//     air.imageblock_data argument or result, a struct passed by value): the Intel backend ends the process lowering
//     most of them (SelectionDAGISel::LowerArguments, iCBE DeclareOutput, "Cannot select") or fails; the few it
//     compiles read memory nothing writes. A guarded one whose function constant is false is gone after
//     specialization.
//   - a pointer from device, constant or threadgroup memory in the generic address space (air_generic_space).
#define AIR_REFUSED (-2)
static char *gAirRefusal;
static char *air_refusal(void) { char *r = gAirRefusal; gAirRefusal = NULL; return r; }
static int air_refuse(const char *what, const char *name) {
  free(gAirRefusal);
  if (asprintf(&gAirRefusal, "the HD 4000 compilers cannot take %s (%s)", name, what) < 0) gAirRefusal = NULL;
  return 1;
}
// Whether metadata node N (a value) has the string S among its operands.
static int air_md_has(LRef n, const char *s) {
  if (!n || !L.LLVMIsAMDNode(n)) return 0;
  unsigned k = L.LLVMGetMDNodeNumOperands(n), len;
  if (!k || k > 4096) return 0;
  LRef *ops = malloc(k * sizeof *ops);
  L.LLVMGetMDNodeOperands(n, ops);
  int hit = 0;
  for (unsigned i = 0; i < k && !hit; i++) {
    const char *t = ops[i] ? L.LLVMGetMDString(ops[i], &len) : NULL;
    if (t) hit = len == strlen(s) && !memcmp(t, s, len);
  }
  free(ops);
  return hit;
}
// The first function of named metadata LIST (!air.vertex, !air.fragment: function, outputs, arguments) with string S
// in one of its arguments (with OUTPUTS, or outputs); its name, or NULL.
static const char *air_stage_with(LRef mod, const char *list, const char *s, int outputs) {
  unsigned n = L.LLVMGetNamedMetadataNumOperands(mod, list);
  if (!n || n > 65536) return NULL;
  LRef *fs = malloc(n * sizeof *fs);
  L.LLVMGetNamedMetadataOperands(mod, list, fs);
  const char *found = NULL;
  for (unsigned i = 0; i < n && !found; i++) {
    unsigned k = L.LLVMIsAMDNode(fs[i]) ? L.LLVMGetMDNodeNumOperands(fs[i]) : 0;
    if (k < 3 || k > 64) continue;
    LRef ops[64]; L.LLVMGetMDNodeOperands(fs[i], ops);
    for (unsigned j = outputs ? 1 : 2; j < 3 && !found; j++) {
      unsigned m = L.LLVMIsAMDNode(ops[j]) ? L.LLVMGetMDNodeNumOperands(ops[j]) : 0;
      if (!m || m > 4096) continue;
      LRef *args = malloc(m * sizeof *args);
      L.LLVMGetMDNodeOperands(ops[j], args);
      for (unsigned a = 0; a < m && !found; a++)
        if (air_md_has(args[a], s)) found = ops[0] ? air_name(ops[0]) : "";
      free(args);
    }
  }
  free(fs);
  return found && *found ? found : found ? "a function" : NULL;
}
// A texture handle (a pointer to a %struct._texture_* or %struct._depth_*) that a function loads from device or
// constant memory (a texture held in an argument buffer), followed through GEPs, casts, phis and selects, into and out
// of aggregates (a metal::texture2d is a struct holding the handle: insertvalue/extractvalue at the same indices),
// into the parameters of the functions it is passed to and back out of their returns, and then written
// (air.write_*, texture atomics): the name of the function that loads it, or NULL. CoreComposite's copy and blur
// kernels pass the loaded texture to an internal function that writes it.
enum { OP_RET_ = 1, OP_LOAD = 27, OP_GEP = 29, OP_BITCAST = 41, OP_PHI_ = 44, OP_CALL_ = 45, OP_SELECT_ = 46,
       OP_EXTRACTVALUE = 53, OP_INSERTVALUE = 54, OP_ASCAST = 60 };
static int air_texture_handle(LRef t) {
  if (L.LLVMGetTypeKind(t) != LK_POINTER) return 0;
  LRef e = L.LLVMGetElementType(t);
  const char *n = e && L.LLVMGetTypeKind(e) == LK_STRUCT ? L.LLVMGetStructName(e) : NULL;
  return n && (air_prefix(n, "struct._texture_") || air_prefix(n, "struct._depth_"));
}
enum { AIR_TW_MAX = 1024, AIR_TW_PATH = 8 };
typedef struct { LRef v; unsigned n, at[AIR_TW_PATH]; } air_tw;  // the handle is V's element at AT[0..N) (N 0: V)
static void air_tw_add(air_tw *w, int *nw, LRef v, const unsigned *at, unsigned n) {
  if (n > AIR_TW_PATH) return;
  for (int k = 0; k < *nw; k++) if (w[k].v == v && w[k].n == n && !memcmp(w[k].at, at, n * sizeof *at)) return;
  if (*nw == AIR_TW_MAX) return;
  w[*nw].v = v; w[*nw].n = n; memcpy(w[*nw].at, at, n * sizeof *at); (*nw)++;
}
static const char *air_written_loaded_texture(LRef mod) {
  air_tw *work = malloc(AIR_TW_MAX * sizeof *work);
  const char *found = NULL;
  for (LRef f = L.LLVMGetFirstFunction(mod); f && !found; f = L.LLVMGetNextFunction(f))
    for (LRef bb = L.LLVMIsDeclaration(f) ? NULL : L.LLVMGetFirstBasicBlock(f); bb && !found; bb = L.LLVMGetNextBasicBlock(bb))
      for (LRef in = L.LLVMGetFirstInstruction(bb); in && !found; in = L.LLVMGetNextInstruction(in)) {
        if (L.LLVMGetInstructionOpcode(in) != OP_LOAD || !air_texture_handle(L.LLVMTypeOf(in)) ||
            !L.LLVMGetPointerAddressSpace(L.LLVMTypeOf(L.LLVMGetOperand(in, 0))))
          continue;  // a handle the function keeps in its own (private) memory is the argument it came from
        int nw = 0, bad = 0;
        air_tw_add(work, &nw, in, NULL, 0);
        for (int w = 0; w < nw && !bad; w++) {
          air_tw cur = work[w];
          for (LRef u = L.LLVMGetFirstUse(cur.v); u && !bad; u = L.LLVMGetNextUse(u)) {
            LRef user = L.LLVMGetUser(u);
            int op = L.LLVMGetInstructionOpcode(user);
            if (op == OP_CALL_) {
              LRef callee = L.LLVMGetCalledValue(user);
              const char *cn = callee ? air_name(callee) : "";
              if (!cur.n) bad = air_prefix(cn, "air.write_") || (air_prefix(cn, "air.atomic") && strstr(cn, "texture"));
              if (bad || !callee || !L.LLVMIsAFunction(callee) || L.LLVMIsDeclaration(callee)) continue;
              unsigned na = L.LLVMGetNumArgOperands(user);  // into the callee's parameters
              for (unsigned a = 0; a < na && a < L.LLVMCountParams(callee); a++)
                if (L.LLVMGetOperand(user, a) == cur.v) air_tw_add(work, &nw, L.LLVMGetParam(callee, a), cur.at, cur.n);
            } else if (op == OP_RET_) {  // out of the function: its calls' results
              LRef fn = L.LLVMGetBasicBlockParent(L.LLVMGetInstructionParent(user));
              for (LRef cu = L.LLVMGetFirstUse(fn); cu; cu = L.LLVMGetNextUse(cu)) {
                LRef call = L.LLVMGetUser(cu);
                if (L.LLVMIsACallInst(call) && L.LLVMGetCalledValue(call) == fn) air_tw_add(work, &nw, call, cur.at, cur.n);
              }
            } else if (op == OP_INSERTVALUE) {
              unsigned ni = L.LLVMGetNumIndices(user), at[AIR_TW_PATH * 2];
              const unsigned *ix = L.LLVMGetIndices(user);
              if (L.LLVMGetOperand(user, 1) == cur.v && ni + cur.n <= AIR_TW_PATH) {  // the handle put into an aggregate
                memcpy(at, ix, ni * sizeof *at); memcpy(at + ni, cur.at, cur.n * sizeof *at);
                air_tw_add(work, &nw, user, at, ni + cur.n);
              } else if (L.LLVMGetOperand(user, 0) == cur.v && cur.n &&  // the aggregate holding it, another element set
                         (ni > cur.n || memcmp(ix, cur.at, ni * sizeof *ix)))
                air_tw_add(work, &nw, user, cur.at, cur.n);
            } else if (op == OP_EXTRACTVALUE) {
              unsigned ni = L.LLVMGetNumIndices(user);
              const unsigned *ix = L.LLVMGetIndices(user);
              if (ni <= cur.n && !memcmp(ix, cur.at, ni * sizeof *ix)) air_tw_add(work, &nw, user, cur.at + ni, cur.n - ni);
            } else if (op == OP_GEP || op == OP_BITCAST || op == OP_ASCAST || op == OP_PHI_ || op == OP_SELECT_) {
              if (op == OP_SELECT_ && L.LLVMGetOperand(user, 0) == cur.v) continue;
              if (cur.n && op != OP_PHI_ && op != OP_SELECT_) continue;
              air_tw_add(work, &nw, user, cur.at, cur.n);
            }
          }
        }
        if (bad) found = air_name(f);
      }
  free(work);
  return found;
}
static int air_generic_space(LRef mod);
// The declarations: multisample arrays, and (RT) ray tracing. A specialization request (air_specialize_refused) is
// checked for multisample arrays alone: its module still has the functions its constants take out (VFX's ray-traced
// passes, which specialize to no ray tracing with every constant 0).
static int air_unsupported_decls(LRef mod, int rt) {
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f)) {
    const char *nm = air_name(f);
    if (!L.LLVMIsDeclaration(f) || !air_prefix(nm, "air.")) continue;
    if (strstr(nm, "_ms_array")) return air_refuse("a multisample array texture", nm);
    if (rt && (air_prefix(nm, "air.intersect") || strstr(nm, "acceleration_structure") ||
               strstr(nm, "intersection_function") || strstr(nm, "intersection_query")))
      return air_refuse("ray tracing", nm);
    if (!rt || !L.LLVMGetFirstUse(f)) continue;
    // features the device does not have, each refused with the device's answer (a failed compile naming it, as the
    // runtime's missing block gave before, now with the reason)
    if (strstr(nm, "_compute_command") || strstr(nm, "_render_command"))
      return air_refuse("indirect command buffers: a device feature the HD 4000 answers NO "
                        "(supportsGFXIndirectCommandBuffers, supportsCMPIndirectCommandBuffers)", nm);
    if (strstr(nm, "_tensor"))
      return air_refuse("tensors: a device feature the HD 4000 answers NO (newTensorWithDescriptor: nil)", nm);
    if (strstr(nm, "simdgroup_event") || strstr(nm, "simdgroup_async_copy"))
      return air_refuse("simdgroup asynchronous copies: a device feature the HD 4000 answers NO (Apple GPU families "
                        "only; supportsFamily: Apple* NO)", nm);
    if (air_prefix(nm, "air.atomic_") && strstr(nm, "_texture"))
      return air_refuse("texture atomics: a device feature the HD 4000 answers NO (supportsFamily: Mac2, Metal3 NO)", nm);
    if (!strcmp(nm, "air.get_private_data"))
      return air_refuse("shader validation's private data (MetalTools): an Apple GPU feature with no form on the HD 4000 "
                        "compilers", nm);
    if (air_prefix(nm, "air.block_read_texture"))
      return air_refuse("block texture reads: an Apple GPU feature with no form on the HD 4000 compilers (a two-read "
                        "translation differs from Apple's results: metal/shaders/metallib/lib/block_reads.py)", nm);
  }
  return 0;
}
static int airc_unsupported(LRef mod);  // forms that end the Intel compiler's process (end of this file)
static int airc_translate(int i, LRef mod);
static int air_unsupported(LRef mod, const uint8_t *m, size_t n) {
  if (air_unsupported_decls(mod, 1)) return 1;
  if (airc_unsupported(mod)) return 1;
  const char *fn;
  if (L.LLVMGetNamedMetadataNumOperands(mod, "air.kernel") && (fn = air_written_loaded_texture(mod)))
    return air_refuse("a write to a texture read from memory (an argument buffer)", fn);
  if (air_generic_space(mod) < 0) return air_refuse("a pointer from device, constant or threadgroup memory", "the generic address space");
  if (memmem(m, n, "air.imageblock_data", 19) && (fn = air_stage_with(mod, "air.fragment", "air.imageblock_data", 1)))
    return air_refuse("imageblock data: tile memory", fn);
  // a fragment's [[stencil]] output (stencil export): Gen7's pixel shader writes no stencil value (render target and
  // depth only; stencil export came with Gen9), and 3802 fails such a fragment without a message. Dropping the output
  // would draw a wrong stencil, so it is refused.
  if (memmem(m, n, "air.stencil", 11) && (fn = air_stage_with(mod, "air.fragment", "air.stencil", 1)))
    return air_refuse("a stencil value written by the fragment function: the HD 4000 cannot export stencil", fn);
  return 0;
}

// ---- bfloat and air.max_work_group_size: rewritten in the module's text ---------------------------------------------
// bfloat (MSL 3.1; MLX's, Morpheus's and MPSGraph's kernels): 31001 passes the type through and 3802's reader ends the
// process on it ("LLVM ERROR: Invalid value"). The HD 4000 has no bfloat, so every bfloat becomes i16, its storage
// (loads, stores, phis, selects, shuffles, struct and array members, arguments keep the 16 bits), and arithmetic on it
// is done in float, to which bfloat widens exactly:
//   fpext bfloat x to float      -> bitcast(zext(x) << 16)
//   fptrunc float y to bfloat    -> y's upper 16 bits rounded to nearest even; a NaN stays a quiet NaN
//   fadd/fsub/fmul/fdiv, fcmp    -> the float operation on the widened operands, the result rounded: float's 24 bits
//                                   give the correctly rounded bfloat result (24 >= 2 * 8 + 2)
//   fneg                         -> the sign bit flipped
//   a call of a function declared with bfloat (llvm.fmuladd.bf16, air.convert.*.bf16, ...) -> the function with f32
//                                   for bf16 in its name, on the widened operands, the result rounded (integer to
//                                   bfloat goes through float: integers beyond 2^24 may round twice)
// Anything else on a bfloat value (frem, casts between bfloat and integers, atomics, a declaration without bf16 in its
// name, a struct return) refuses the module: a failed compile that names it, as before.
// air.max_work_group_size ([[max_total_threads_per_threadgroup(N)]]): the Intel plugin (IGIL) ends the process on any
// kernel that has it ("Encountered unsupported air.max_work_group_size"). It is a promise that the kernel is dispatched
// with at most N threads per threadgroup, so the kernel compiled without it is correct for every size up to N; the
// entry is dropped from the kernel's metadata. The HD 4000 driver reports its own maximum for every compute pipeline
// (MTLIGComputePipelineState: min(1024, SIMD width * 64), the descriptor's maximum not consulted), not N.
// The module is printed with 32023's LLVM, rewritten line by line and parsed again in a new context (27's typed
// pointers; struct names kept), then verified and written as the other translations are.
typedef struct { char *p; size_t n, cap; } air_sb;
static void sb_add(air_sb *b, const char *s, size_t n) {
  if (b->n + n + 1 > b->cap) { b->cap = (b->n + n + 1) * 2; b->p = realloc(b->p, b->cap); }
  memcpy(b->p + b->n, s, n); b->n += n; b->p[b->n] = 0;
}
static void sb_str(air_sb *b, const char *s) { sb_add(b, s, strlen(s)); }
static void sb_fmt(air_sb *b, const char *f, ...) {
  va_list a; va_start(a, f); char *s = NULL; int k = vasprintf(&s, f, a); va_end(a);
  if (k > 0) sb_add(b, s, (size_t)k);
  free(s);
}
static int air_idch(char c) { return isalnum((unsigned char)c) || c == '_' || c == '.' || c == '$' || c == '-'; }
// the type keyword bfloat at S of LINE (not part of a name, a string or a metadata string)
static int air_bftok(const char *line, const char *s) {
  return !strncmp(s, "bfloat", 6) && !air_idch(s[6]) && s[6] != '"' &&
         (s == line || !(air_idch(s[-1]) || s[-1] == '%' || s[-1] == '@' || s[-1] == '"' || s[-1] == '!'));
}
static int air_hasbf(const char *s, size_t n) {
  for (const char *p = s; p + 6 <= s + n; p++) if (*p == 'b' && air_bftok(s, p)) return 1;
  return 0;
}
// A scalar or vector type at *P: 1 bfloat, 2 float, 0 another; *LANES 0 for a scalar. Advances *P past a known one.
static int air_ftype(const char **p, unsigned *lanes) {
  const char *s = *p; *lanes = 0;
  if (*s == '<') {
    char *e; unsigned long n = strtoul(s + 1, &e, 10);
    if (!n || n > 64 || strncmp(e, " x ", 3)) return 0;
    *lanes = (unsigned)n; s = e + 3;
  }
  int k = !strncmp(s, "bfloat", 6) && !air_idch(s[6]) ? 1 : !strncmp(s, "float", 5) && !air_idch(s[5]) ? 2 : 0;
  if (!k) return 0;
  s += k == 1 ? 6 : 5;
  if (*lanes) { if (*s != '>') return 0; s++; }
  *p = s; return k;
}
static void air_ty(char *b, size_t n, unsigned lanes, const char *el) {
  if (lanes) snprintf(b, n, "<%u x %s>", lanes, el); else snprintf(b, n, "%s", el);
}
static void air_splat(char *b, size_t n, unsigned lanes, const char *el, long v) {
  if (!lanes) { snprintf(b, n, "%ld", v); return; }
  size_t at = 0; at += snprintf(b + at, n - at, "<");
  for (unsigned i = 0; i < lanes && at < n; i++) at += snprintf(b + at, n - at, "%s%s %ld", i ? ", " : "", el, v);
  if (at < n) snprintf(b + at, n - at, ">");
}
// One operand from S (to a comma at depth 0 or E), trimmed, into OUT; returns where it stopped, or NULL when it does
// not fit.
static const char *air_operand(const char *s, const char *e, char *out, size_t cap) {
  while (s < e && *s == ' ') s++;
  const char *b = s; int depth = 0, q = 0;
  for (; s < e; s++) {
    if (*s == '"') q = !q;
    else if (q) continue;
    else if (*s == '<' || *s == '(' || *s == '[' || *s == '{') depth++;
    else if (*s == '>' || *s == ')' || *s == ']' || *s == '}') depth--;
    else if (*s == ',' && !depth) break;
  }
  const char *t = s; while (t > b && t[-1] == ' ') t--;
  if ((size_t)(t - b) >= cap) return NULL;
  memcpy(out, b, (size_t)(t - b)); out[t - b] = 0;
  return s;
}
static const char *const kFmf[] = {"fast", "nnan", "ninf", "nsz", "arcp", "contract", "afn", "reassoc"};
// Skips fast-math flags at *P, copying them (with their blanks) into FMF.
static void air_fmf(const char **p, char *fmf, size_t cap) {
  fmf[0] = 0;
  for (int again = 1; again;) {
    again = 0;
    for (size_t k = 0; k < sizeof kFmf / sizeof *kFmf; k++) {
      size_t l = strlen(kFmf[k]);
      if (!strncmp(*p, kFmf[k], l) && (*p)[l] == ' ') { strlcat(fmf, kFmf[k], cap); strlcat(fmf, " ", cap); *p += l + 1; again = 1; }
    }
  }
}
// bfloat V (LANES) widened to float: three lines into O, the last one named DST (NULL: a new name, in RES), then TAIL.
static void air_bf_ext(air_sb *o, int *t, unsigned lanes, const char *v, const char *dst, char *res, size_t cap, const char *tail) {
  char i16[32], i32[32], f32[32], s16[4096];
  air_ty(i16, sizeof i16, lanes, "i16"); air_ty(i32, sizeof i32, lanes, "i32"); air_ty(f32, sizeof f32, lanes, "float");
  air_splat(s16, sizeof s16, lanes, "i32", 16);
  int k = *t; *t += 3;
  char last[64]; snprintf(last, sizeof last, "%%hao.bf%d", k + 2);
  if (!dst) dst = last;
  sb_fmt(o, "  %%hao.bf%d = zext %s %s to %s\n  %%hao.bf%d = shl %s %%hao.bf%d, %s\n  %s = bitcast %s %%hao.bf%d to %s%s\n",
         k, i16, v, i32, k + 1, i32, k, s16, dst, i32, k + 1, f32, tail ? tail : "");
  if (res) snprintf(res, cap, "%s", dst);
}
// float V (LANES) rounded to bfloat (nearest even; NaN quieted) into DST, then TAIL (the original line's metadata). With
// gAirFtz (the module's air.compile.denorms_disable) a subnormal becomes a zero of its sign, as 27's own compiler does.
static int gAirFtz;
static void air_bf_trunc(air_sb *o, int *t, unsigned lanes, const char *v, const char *dst, const char *tail) {
  char i1[32], i16[32], i32[32], f32[32], c16[4096], c1[4096], c7f[4096], cabs[4096], cinf[4096], cq[4096];
  air_ty(i1, sizeof i1, lanes, "i1"); air_ty(i16, sizeof i16, lanes, "i16"); air_ty(i32, sizeof i32, lanes, "i32");
  air_ty(f32, sizeof f32, lanes, "float");
  air_splat(c16, sizeof c16, lanes, "i32", 16); air_splat(c1, sizeof c1, lanes, "i32", 1);
  air_splat(c7f, sizeof c7f, lanes, "i32", 0x7fff); air_splat(cabs, sizeof cabs, lanes, "i32", 0x7fffffff);
  air_splat(cinf, sizeof cinf, lanes, "i32", 0x7f800000); air_splat(cq, sizeof cq, lanes, "i16", 0x40);
  int k = *t; *t += 11;
  sb_fmt(o, "  %%hao.bf%d = bitcast %s %s to %s\n", k, f32, v, i32);
  sb_fmt(o, "  %%hao.bf%d = lshr %s %%hao.bf%d, %s\n", k + 1, i32, k, c16);
  sb_fmt(o, "  %%hao.bf%d = and %s %%hao.bf%d, %s\n", k + 2, i32, k + 1, c1);
  sb_fmt(o, "  %%hao.bf%d = add %s %%hao.bf%d, %s\n", k + 3, i32, k + 2, c7f);
  sb_fmt(o, "  %%hao.bf%d = add %s %%hao.bf%d, %%hao.bf%d\n", k + 4, i32, k, k + 3);
  sb_fmt(o, "  %%hao.bf%d = lshr %s %%hao.bf%d, %s\n", k + 5, i32, k + 4, c16);
  sb_fmt(o, "  %%hao.bf%d = trunc %s %%hao.bf%d to %s\n", k + 6, i32, k + 5, i16);
  sb_fmt(o, "  %%hao.bf%d = and %s %%hao.bf%d, %s\n", k + 7, i32, k, cabs);
  sb_fmt(o, "  %%hao.bf%d = icmp ugt %s %%hao.bf%d, %s\n", k + 8, i32, k + 7, cinf);
  sb_fmt(o, "  %%hao.bf%d = trunc %s %%hao.bf%d to %s\n", k + 9, i32, k + 1, i16);
  sb_fmt(o, "  %%hao.bf%d = or %s %%hao.bf%d, %s\n", k + 10, i16, k + 9, cq);
  if (!gAirFtz) {
    sb_fmt(o, "  %s = select %s %%hao.bf%d, %s %%hao.bf%d, %s %%hao.bf%d%s\n", dst, i1, k + 8, i16, k + 10, i16, k + 6, tail);
    return;
  }
  char cexp[4096], csign[4096]; air_splat(cexp, sizeof cexp, lanes, "i32", 0x7f800000); air_splat(csign, sizeof csign, lanes, "i16", -32768);
  int z = *t; *t += 5;
  sb_fmt(o, "  %%hao.bf%d = select %s %%hao.bf%d, %s %%hao.bf%d, %s %%hao.bf%d\n", z, i1, k + 8, i16, k + 10, i16, k + 6);
  sb_fmt(o, "  %%hao.bf%d = and %s %%hao.bf%d, %s\n", z + 1, i32, k, cexp);
  sb_fmt(o, "  %%hao.bf%d = icmp eq %s %%hao.bf%d, %s\n", z + 2, i32, z + 1, lanes ? "zeroinitializer" : "0");
  sb_fmt(o, "  %%hao.bf%d = and %s %%hao.bf%d, %s\n", z + 3, i16, k + 9, csign);
  sb_fmt(o, "  %s = select %s %%hao.bf%d, %s %%hao.bf%d, %s %%hao.bf%d%s\n", dst, i1, z + 2, i16, z + 3, i16, z, tail);
}
struct air_bfdecl { char name[200], to[200]; };
// air.convert.f.T.f.T: a conversion of a type to itself (what bfloat to float becomes)
static int air_same_convert(const char *cv) {
  if (strncmp(cv, "air.convert.f.", 14)) return 0;
  const char *half = strstr(cv + 14, ".f.");
  return half && strlen(half + 3) == (size_t)(half - cv - 14) && !strncmp(half + 3, cv + 14, (size_t)(half - cv - 14));
}
static int air_bfdecl_find(const struct air_bfdecl *d, int n, const char *name, size_t len) {
  for (int k = 0; k < n; k++) if (strlen(d[k].name) == len && !strncmp(d[k].name, name, len)) return k;
  return -1;
}
static const char *const kArgAttrs[] = {"noundef", "zeroext", "signext", "inreg", "nonnull", "noalias", "nocapture", "readonly",
                                        "writeonly", "immarg"};
// One instruction line LN (N bytes, no newline) into O. 0 done; -1 refused, the reason in WHY.
static int air_bf_line(air_sb *o, const char *ln, size_t n, const struct air_bfdecl *d, int nd, int *t, char *why, size_t wn) {
  const char *s = ln, *e = ln + n;
  int bf = air_hasbf(ln, n);
  while (s < e && *s == ' ') s++;
  char res[128] = "";
  if (*s == '%') {
    const char *eq = strstr(s, " = ");
    if (!eq || eq > e || (size_t)(eq - s) >= sizeof res) { sb_add(o, ln, n); sb_str(o, "\n"); return 0; }
    memcpy(res, s, (size_t)(eq - s)); res[eq - s] = 0; s = eq + 3;
  }
  const char *op = s; while (s < e && isalpha((unsigned char)*s)) s++;
  size_t ol = (size_t)(s - op);
  char opc[24]; snprintf(opc, sizeof opc, "%.*s", (int)(ol < 23 ? ol : 23), op);
  const char *callat = NULL;
  if (!strcmp(opc, "call")) callat = op;
  else if ((!strcmp(opc, "tail") || !strcmp(opc, "notail") || !strcmp(opc, "musttail")) && !strncmp(s, " call ", 6)) { callat = s + 1; s += 5; }
  if (s < e && *s == ' ') s++;
  char fmf[96]; air_fmf(&s, fmf, sizeof fmf);
#define AIR_COPY() do { sb_add(o, ln, n); sb_str(o, "\n"); return 0; } while (0)
#define AIR_REFUSE(...) do { snprintf(why, wn, __VA_ARGS__); return -1; } while (0)
  if (callat) {
    const char *at = memchr(s, '@', (size_t)(e - s));
    if (!at) AIR_COPY();
    const char *nm = at + 1, *ne = nm; while (ne < e && air_idch(*ne)) ne++;
    int k = air_bfdecl_find(d, nd, nm, (size_t)(ne - nm));
    char ret[256]; size_t rl = (size_t)(at - s); while (rl && s[rl - 1] == ' ') rl--;
    if (rl >= sizeof ret) AIR_REFUSE("a call it cannot read");
    memcpy(ret, s, rl); ret[rl] = 0;
    if (k < 0) {  // another callee: fast-math flags go with a bfloat result (an i16 takes none)
      if (!fmf[0] || !air_hasbf(ret, rl)) AIR_COPY();
      sb_add(o, ln, (size_t)(s - ln - strlen(fmf))); sb_add(o, s, (size_t)(e - s)); sb_str(o, "\n");
      return 0;
    }
    // the argument list: from NE's '(' to its matching ')'; then attributes and metadata (REST)
    const char *close = NULL; int depth = 0;
    for (const char *z = ne; z < e; z++) { if (*z == '(') depth++; else if (*z == ')' && !--depth) { close = z; break; } }
    if (ne >= e || *ne != '(' || !close) AIR_REFUSE("a call of %s it cannot read", d[k].name);
    const char *rest = close + 1;
    char rattr[96] = ""; const char *rp = ret;  // return attributes (noundef ...), then the type
    for (int again = 1; again;) {
      again = 0;
      for (size_t z = 0; z < sizeof kArgAttrs / sizeof *kArgAttrs; z++) {
        size_t l = strlen(kArgAttrs[z]);
        if (!strncmp(rp, kArgAttrs[z], l) && rp[l] == ' ') { strlcat(rattr, kArgAttrs[z], sizeof rattr); strlcat(rattr, " ", sizeof rattr); rp += l + 1; again = 1; }
      }
    }
    unsigned rlanes; int rk = air_ftype(&rp, &rlanes);
    if (air_hasbf(ret, rl) && (rk != 1 || *rp)) AIR_REFUSE("%s returns %s", d[k].name, ret);
    // air.convert.f.T.f.T after the mapping (bfloat to float, float to bfloat): the widened value itself
    {
      if (air_same_convert(d[k].to)) {
        char arg[8192]; if (!air_operand(ne + 1, close, arg, sizeof arg)) AIR_REFUSE("an operand too long");
        const char *tp = arg; unsigned lanes; int tk = air_ftype(&tp, &lanes);
        const char *v = tp; while (*v == ' ') v++;
        if (!res[0]) AIR_COPY();
        if (tk == 1 && rk == 2) { air_bf_ext(o, t, lanes, v, res, NULL, 0, NULL); return 0; }  // bfloat -> float
        if (tk == 2 && rk == 1) { air_bf_trunc(o, t, lanes, v, res, ""); return 0; }           // float -> bfloat
      }
    }
    // the arguments, each widened when bfloat
    air_sb args = {0}; sb_str(&args, "");
    for (const char *a = ne + 1; a < close;) {
      char arg[8192]; const char *next = air_operand(a, close, arg, sizeof arg);
      if (!next) { free(args.p); AIR_REFUSE("an operand too long"); }
      const char *tp = arg; unsigned lanes; int tk = air_ftype(&tp, &lanes);
      if (args.n) sb_str(&args, ", ");
      if (tk == 1) {
        const char *v = tp; char attrs[128] = "";
        for (int again = 1; again;) {
          again = 0; while (*v == ' ') v++;
          for (size_t z = 0; z < sizeof kArgAttrs / sizeof *kArgAttrs; z++) {
            size_t l = strlen(kArgAttrs[z]);
            if (!strncmp(v, kArgAttrs[z], l) && v[l] == ' ') { strlcat(attrs, kArgAttrs[z], sizeof attrs); strlcat(attrs, " ", sizeof attrs); v += l; again = 1; }
          }
        }
        char w[64], f32[32]; air_bf_ext(o, t, lanes, v, NULL, w, sizeof w, NULL); air_ty(f32, sizeof f32, lanes, "float");
        sb_fmt(&args, "%s %s%s", f32, attrs, w);
      } else if (air_hasbf(arg, strlen(arg))) { free(args.p); AIR_REFUSE("an argument of %s (%.80s)", d[k].name, arg); }
      else sb_str(&args, arg);
      a = next + 1;
    }
    // the words between the result and "call": "", "tail ", "notail ", "musttail "
    const char *ps = ln; while (*ps == ' ') ps++;
    if (*ps == '%') ps = strstr(ps, " = ") + 3;
    char lead[16]; snprintf(lead, sizeof lead, "%.*s", (int)(callat - ps < 15 ? callat - ps : 15), ps);
    if (rk == 1) {
      char f32[32], w[32]; air_ty(f32, sizeof f32, rlanes, "float");
      int k2 = (*t)++; snprintf(w, sizeof w, "%%hao.bf%d", k2);
      sb_fmt(o, "  %s = %scall %s%s%s @%s(%s)%.*s\n", w, lead, fmf, rattr, f32, d[k].to, args.p, (int)(e - rest), rest);
      air_bf_trunc(o, t, rlanes, w, res, "");
    } else if (res[0]) sb_fmt(o, "  %s = %scall %s%s @%s(%s)%.*s\n", res, lead, fmf, ret, d[k].to, args.p, (int)(e - rest), rest);
    else sb_fmt(o, "  %scall %s%s @%s(%s)%.*s\n", lead, fmf, ret, d[k].to, args.p, (int)(e - rest), rest);
    free(args.p);
    return 0;
  }
  if (!bf) AIR_COPY();
  int bin = !strcmp(opc, "fadd") || !strcmp(opc, "fsub") || !strcmp(opc, "fmul") || !strcmp(opc, "fdiv");
  if (!strcmp(opc, "phi") || !strcmp(opc, "select")) {  // keep the bits; an i16 takes no fast-math flags
    if (!fmf[0]) AIR_COPY();
    sb_add(o, ln, (size_t)(s - ln - strlen(fmf))); sb_add(o, s, (size_t)(e - s)); sb_str(o, "\n");
    return 0;
  }
  if (!strcmp(opc, "fpext") || !strcmp(opc, "fptrunc")) {
    unsigned lanes, l2; const char *p = s; int k1 = air_ftype(&p, &lanes);
    char v[8192]; const char *to = strstr(p, " to ");
    if (!to || to > e || to - p >= (long)sizeof v) AIR_REFUSE("%s it cannot read", opc);
    snprintf(v, sizeof v, "%.*s", (int)(to - p), p);
    const char *q = to + 4; int k2 = air_ftype(&q, &l2);
    if (!strcmp(opc, "fpext") && k1 == 1 && k2 == 2 && lanes == l2) {
      char tail[1024]; if (e - q >= (long)sizeof tail) AIR_REFUSE("%s with too much metadata", opc);
      snprintf(tail, sizeof tail, "%.*s", (int)(e - q), q);
      air_bf_ext(o, t, lanes, v, res, NULL, 0, tail);
      return 0;
    }
    if (!strcmp(opc, "fptrunc") && k1 == 2 && k2 == 1 && lanes == l2) {
      char tail[1024]; if (e - q >= (long)sizeof tail) AIR_REFUSE("%s with too much metadata", opc);
      snprintf(tail, sizeof tail, "%.*s", (int)(e - q), q);
      air_bf_trunc(o, t, lanes, v, res, tail);
      return 0;
    }
    if (k1 != 1 && k2 != 1) AIR_COPY();
    AIR_REFUSE("%s between bfloat and another type than float", opc);
  }
  if (bin || !strcmp(opc, "fcmp") || !strcmp(opc, "fneg")) {
    char pred[16] = "";
    if (!strcmp(opc, "fcmp")) {
      const char *p0 = s; while (s < e && isalpha((unsigned char)*s)) s++;
      snprintf(pred, sizeof pred, "%.*s ", (int)(s - p0 < 12 ? s - p0 : 12), p0);
      if (s < e && *s == ' ') s++;
    }
    unsigned lanes; const char *p = s; int k1 = air_ftype(&p, &lanes);
    if (k1 != 1) AIR_COPY();
    char x[8192], y[8192] = ""; const char *q = air_operand(p, e, x, sizeof x);
    if (q && strcmp(opc, "fneg")) { if (q >= e) AIR_REFUSE("%s it cannot read", opc); q = air_operand(q + 1, e, y, sizeof y); }
    if (!q) AIR_REFUSE("an operand too long");
    char tail[1024]; if (e - q >= (long)sizeof tail) AIR_REFUSE("%s with too much metadata", opc);
    snprintf(tail, sizeof tail, "%.*s", (int)(e - q), q);
    char i16[32]; air_ty(i16, sizeof i16, lanes, "i16");
    if (!strcmp(opc, "fneg")) {
      char sign[4096]; air_splat(sign, sizeof sign, lanes, "i16", -32768);
      sb_fmt(o, "  %s = xor %s %s, %s%s\n", res, i16, x, sign, tail);
      return 0;
    }
    char wx[32], wy[32], f32[32]; air_bf_ext(o, t, lanes, x, NULL, wx, sizeof wx, NULL); air_bf_ext(o, t, lanes, y, NULL, wy, sizeof wy, NULL);
    air_ty(f32, sizeof f32, lanes, "float");
    if (!strcmp(opc, "fcmp")) { sb_fmt(o, "  %s = fcmp %s%s%s %s, %s%s\n", res, fmf, pred, f32, wx, wy, tail); return 0; }
    char w[32]; int k2 = (*t)++; snprintf(w, sizeof w, "%%hao.bf%d", k2);
    sb_fmt(o, "  %s = %s %s%s %s, %s\n", w, opc, fmf, f32, wx, wy);
    air_bf_trunc(o, t, lanes, w, res, tail);
    return 0;
  }
  static const char *const storage[] = {"load", "store", "getelementptr", "alloca", "bitcast", "extractelement",
                                        "insertelement", "shufflevector", "extractvalue", "insertvalue", "ret", "freeze",
                                        "icmp", "inttoptr", "ptrtoint", "addrspacecast"};  // the last four: pointers to bfloat
  for (size_t z = 0; z < sizeof storage / sizeof *storage; z++) if (!strcmp(opc, storage[z])) AIR_COPY();
  AIR_REFUSE("%s on a bfloat value", opc);
#undef AIR_COPY
#undef AIR_REFUSE
}
// Whether type T holds a bfloat (a vector, array, pointer or struct of it; depth-limited for recursive structs).
static int air_type_bf(LRef t, LRef bft, int depth) {
  if (!t || depth > 6) return 0;
  if (t == bft) return 1;
  switch (L.LLVMGetTypeKind(t)) {
  case 11: case LK_POINTER: case LK_VECTOR: return air_type_bf(L.LLVMGetElementType(t), bft, depth + 1);
  case LK_STRUCT: {
    unsigned n = L.LLVMCountStructElementTypes(t);
    for (unsigned k = 0; k < n; k++) if (air_type_bf(L.LLVMStructGetTypeAtIndex(t, k), bft, depth + 1)) return 1;
    return 0;
  }
  case 9: {
    if (air_type_bf(L.LLVMGetReturnType(t), bft, depth + 1)) return 1;
    unsigned n = L.LLVMCountParamTypes(t);
    if (n > 64) return 0;
    LRef pt[64]; L.LLVMGetParamTypes(t, pt);
    for (unsigned k = 0; k < n; k++) if (air_type_bf(pt[k], bft, depth + 1)) return 1;
    return 0;
  }
  default: return 0;
  }
}
static int air_module_bf(LRef ctx, LRef mod) {
  LRef bft = L.LLVMBFloatTypeInContext(ctx);
  for (LRef g = L.LLVMGetFirstGlobal(mod); g; g = L.LLVMGetNextGlobal(g)) if (air_type_bf(L.LLVMGlobalGetValueType(g), bft, 0)) return 1;
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f)) {
    if (air_type_bf(L.LLVMGlobalGetValueType(f), bft, 0)) return 1;
    for (LRef bb = L.LLVMIsDeclaration(f) ? NULL : L.LLVMGetFirstBasicBlock(f); bb; bb = L.LLVMGetNextBasicBlock(bb))
      for (LRef in = L.LLVMGetFirstInstruction(bb); in; in = L.LLVMGetNextInstruction(in)) {
        if (air_type_bf(L.LLVMTypeOf(in), bft, 0)) return 1;
        int n = L.LLVMGetNumOperands(in);
        for (int k = 0; k < n; k++) if (air_type_bf(L.LLVMTypeOf(L.LLVMGetOperand(in, (unsigned)k)), bft, 0)) return 1;
      }
  }
  return 0;
}
#define AIR_MWG "air.max_work_group_size"
static unsigned gAirMaxThreads;  // the request's kernel limit (max_total_threads_per_threadgroup), 0: none
// The text rewrite of *MOD (in *CTX): 1 rewritten (*MOD and *CTX are the new ones, the old disposed), 0 nothing to do,
// -1 refused (the reason in gAirRefusal), -2 not translated (the text did not parse again).
// The generic address space (8: MSL 4's `this` of a member function declared without an address space, and other
// unqualified pointers 27's compiler makes from a qualified one with addrspacecast). The legacy compilers have no
// such space: a load or store through it cannot be selected ("Cannot select: load<(addrspace=8)>") and IGIL's
// uniformity analysis ends the process on a call that passes one. When every pointer into it comes from a private
// (thread) pointer, it is the private space: the module's text gets the private space for it, and the casts become
// bitcasts. 1: so; -1: a pointer from another space goes into it (refused, air_unsupported); 0: none.
static int gAirGeneric;
static int air_generic_space(LRef mod) {
  int any = 0;
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f))
    for (LRef bb = L.LLVMIsDeclaration(f) ? NULL : L.LLVMGetFirstBasicBlock(f); bb; bb = L.LLVMGetNextBasicBlock(bb))
      for (LRef in = L.LLVMGetFirstInstruction(bb); in; in = L.LLVMGetNextInstruction(in)) {
        if (L.LLVMGetInstructionOpcode(in) != OP_ASCAST) continue;
        LRef to = L.LLVMTypeOf(in), from = L.LLVMTypeOf(L.LLVMGetOperand(in, 0));
        unsigned ta = L.LLVMGetPointerAddressSpace(to), fa = L.LLVMGetPointerAddressSpace(from);
        if (ta == 8 || fa == 8) { if ((ta == 8 ? fa : ta) != 0) return -1; any = 1; }
      }
  return any;
}
static int air_text(int i, const uint8_t *m, size_t n, LRef *ctx, LRef *mod, int *nbf, int *nmwg) {
  int bf = air_module_bf(*ctx, *mod), mwg = memmem(m, n, AIR_MWG, strlen(AIR_MWG)) != NULL, gen = air_generic_space(*mod) > 0;
  if (!bf && !mwg && !gen) return 0;
  char *text = L.LLVMPrintModuleToString(*mod);
  if (!text) return -2;
  char why[300] = "";
  struct air_bfdecl *d = NULL; int nd = 0, cap = 0;
  long *ids = NULL; int nid = 0;
  air_sb conv = {0}, out = {0};
  int r = 1;
  gAirFtz = strstr(text, "!\"air.compile.denorms_disable\"") != NULL;
  if (strstr(text, "%hao.bf")) { snprintf(why, sizeof why, "the module already has %%hao.bf names"); r = -1; goto done; }
  // bfloat constants (0xRhhhh) as i16 numbers
  for (const char *p = text; *p;) {
    const char *x = strstr(p, "0xR");
    if (!x) { sb_str(&conv, p); break; }
    sb_add(&conv, p, (size_t)(x - p));
    if ((x == text || !air_idch(x[-1])) && isxdigit((unsigned char)x[3]) && isxdigit((unsigned char)x[4]) &&
        isxdigit((unsigned char)x[5]) && isxdigit((unsigned char)x[6]) && !air_idch(x[7])) {
      char h[5] = {x[3], x[4], x[5], x[6], 0};
      sb_fmt(&conv, "%d", (int)(int16_t)strtol(h, NULL, 16));
      p = x + 7;
    } else { sb_add(&conv, x, 3); p = x + 3; }
  }
  // first pass: declarations with bfloat (each mapped to its float version), the max_work_group_size entries
  for (const char *ln = conv.p; ln && *ln;) {
    const char *nl = strchr(ln, '\n'), *le = nl ? nl : ln + strlen(ln);
    if (!strncmp(ln, "declare ", 8) && air_hasbf(ln, (size_t)(le - ln))) {
      const char *at = memchr(ln, '@', (size_t)(le - ln));
      const char *ne = at ? at + 1 : le; while (ne < le && air_idch(*ne)) ne++;
      if (!at || ne >= le || *ne != '(' || ne - at - 1 >= 199) { snprintf(why, sizeof why, "a declaration it cannot read"); r = -1; goto done; }
      if (nd == cap) d = realloc(d, (size_t)(cap = cap ? cap * 2 : 16) * sizeof *d);
      snprintf(d[nd].name, sizeof d[nd].name, "%.*s", (int)(ne - at - 1), at + 1);
      char *o = d[nd].to; o[0] = 0;
      for (const char *q = d[nd].name; *q;) {
        if (!strncmp(q, "bf16", 4)) { strlcat(o, "f32", sizeof d[nd].to); q += 4; }
        else { size_t l = strlen(o); if (l + 1 < sizeof d[nd].to) { o[l] = *q; o[l + 1] = 0; } q++; }
      }
      if (!strcmp(d[nd].name, d[nd].to)) { snprintf(why, sizeof why, "no float version of %s", d[nd].name); r = -1; goto done; }
      nd++;
    }
    if (*ln == '!' && strstr(ln, "!{!\"" AIR_MWG "\"") && strstr(ln, "!{!\"" AIR_MWG "\"") < le) {
      if (nid % 16 == 0) ids = realloc(ids, (size_t)(nid + 16) * sizeof *ids);
      ids[nid++] = strtol(ln + 1, NULL, 10);
      const char *v = strstr(ln, "\", i32 ");  // the limit, for the pipeline's answer (air_limit_reply)
      long lim = v && v < le ? strtol(v + 7, NULL, 10) : 0;
      if (lim > 0 && lim <= 65536 && (!gAirMaxThreads || (unsigned)lim < gAirMaxThreads)) gAirMaxThreads = (unsigned)lim;
    }
    ln = nl ? nl + 1 : NULL;
  }
  // second pass: the lines
  int t = 0;
  for (const char *ln = conv.p; ln && *ln;) {
    const char *nl = strchr(ln, '\n'), *le = nl ? nl : ln + strlen(ln);
    size_t ll = (size_t)(le - ln);
    if (!strncmp(ln, "declare ", 8) && air_hasbf(ln, ll)) {  // the declaration's float version instead, once
      const char *at = memchr(ln, '@', ll), *ne = at + 1; while (ne < le && air_idch(*ne)) ne++;
      int k = air_bfdecl_find(d, nd, at + 1, (size_t)(ne - at - 1));
      char probe[260]; snprintf(probe, sizeof probe, "@%s(", d[k].to);
      int have = 0;
      for (const char *z = strstr(conv.p, probe); z && !have; z = strstr(z + 1, probe)) {
        const char *bol = z; while (bol > conv.p && bol[-1] != '\n') bol--;
        have = !strncmp(bol, "declare ", 8) || !strncmp(bol, "define ", 7);
      }
      for (int j = 0; j < k && !have; j++) have = !strcmp(d[j].to, d[k].to);
      have |= air_same_convert(d[k].to);  // no call is made
      if (!have) {
        for (const char *z = ln; z < le;) {
          if (z == at) { sb_fmt(&out, "@%s", d[k].to); z = ne; }
          else if (*z == 'b' && air_bftok(ln, z)) { sb_str(&out, "float"); z += 6; }
          else sb_add(&out, z++, 1);
        }
        sb_str(&out, "\n");
      }
    } else if (ln[0] == ' ' && ln[1] == ' ') {
      if (air_bf_line(&out, ln, ll, d, nd, &t, why, sizeof why)) { r = -1; goto done; }
    } else if (*ln == '!' && nid) {  // a kernel's entry without its max_work_group_size node
      for (const char *z = ln; z < le;) {
        int drop = 0;
        if (z[0] == ',' && z[1] == ' ' && z[2] == '!' && isdigit((unsigned char)z[3])) {
          char *e2; long id = strtol(z + 3, &e2, 10);
          for (int j = 0; j < nid && !drop; j++) drop = ids[j] == id && !isdigit((unsigned char)*e2);
          if (drop && z != ln && strncmp(ln, "!air.", 5)) { z = e2; continue; }
        }
        sb_add(&out, z++, 1);
      }
      sb_str(&out, "\n");
    } else { sb_add(&out, ln, ll); sb_str(&out, "\n"); }
    ln = nl ? nl + 1 : NULL;
  }
  // every remaining bfloat is storage: i16
  if (bf) {
    air_sb fin = {0};
    for (const char *z = out.p; *z;) {
      if (*z == 'b' && air_bftok(out.p, z)) { sb_str(&fin, "i16"); z += 6; } else sb_add(&fin, z++, 1);
    }
    free(out.p); out = fin;
  }
  if (gen) {  // the generic space is the private one: " addrspace(8)" goes, a cast between the two is a bitcast
    air_sb fin = {0};
    for (const char *ln = out.p; ln && *ln;) {
      const char *nl = strchr(ln, '\n'), *le = nl ? nl : ln + strlen(ln);
      air_sb line = {0};
      // a line that names the generic space: its addrspacecasts (to or from it) become bitcasts
      int had = memmem(ln, (size_t)(le - ln), " addrspace(8)", 13) != NULL;
      for (const char *z = ln; had && z < le;) {
        if (!strncmp(z, " addrspace(8)", 13)) { z += 13; continue; }
        if (had && !strncmp(z, "addrspacecast ", 14)) { sb_str(&line, "bitcast "); z += 14; continue; }
        sb_add(&line, z++, 1);
      }
      if (!had) { sb_add(&fin, ln, (size_t)(le - ln)); free(line.p); sb_str(&fin, "\n"); ln = nl ? nl + 1 : NULL; continue; }
      if (line.p) sb_add(&fin, line.p, line.n);
      sb_str(&fin, "\n");
      free(line.p);
      ln = nl ? nl + 1 : NULL;
    }
    free(out.p); out = fin;
    gAirGeneric = 1;
  }
  LRef nctx = L.LLVMContextCreate(), nmod = NULL; char *msg = NULL;
  L.LLVMContextSetDiagnosticHandler(nctx, air_diag, NULL);
  LRef buf = L.LLVMCreateMemoryBufferWithMemoryRangeCopy(out.p, out.n, "air");
  if (!buf || L.LLVMParseIRInContext(nctx, buf, &nmod, &msg)) {
    say("[standin] #%d air: the rewritten text does not parse (%.200s); not translated\n", i, msg ? msg : "");
    if (msg) L.LLVMDisposeMessage(msg);
    L.LLVMContextDispose(nctx);
    r = -2; goto done;
  }
  L.LLVMDisposeModule(*mod); L.LLVMContextDispose(*ctx);
  *mod = nmod; *ctx = nctx;
  *nbf = bf; *nmwg = nid;
done:
  if (r == -1) {
    free(gAirRefusal);
    if (asprintf(&gAirRefusal, "the HD 4000 compilers have no bfloat: %s", why) < 0) gAirRefusal = NULL;
  }
  L.LLVMDisposeMessage(text); free(conv.p); free(out.p); free(d); free(ids);
  return r;
}

// Pre-downgrade translation of module M (N bytes, as 27's request carries it). 1: *OUT (malloc'd, *ON bytes) is the
// translated module; 0: nothing to translate; -1: not translated (unreadable, or the result did not verify);
// AIR_REFUSED: a module the legacy compilers cannot take (air_unsupported), not to be sent.
static int air_rewrite(int i, const uint8_t *m, size_t n, uint8_t **out, size_t *on) {
  gAirMaxThreads = 0; gAirGeneric = 0;
  if (!air_on() || air_llvm()) return -1;
  LRef ctx = L.LLVMContextCreate(), mod = air_parse(ctx, m, n);
  if (!mod) { say("[standin] #%d air: module not readable by 32023's LLVM; not translated\n", i); L.LLVMContextDispose(ctx); return -1; }
  if (air_unsupported(mod, m, n)) {
    say("[standin] #%d air: %s: not sent to 31001\n", i, gAirRefusal ? gAirRefusal : "refused");
    L.LLVMDisposeModule(mod); L.LLVMContextDispose(ctx);
    return AIR_REFUSED;
  }
  int nbf = 0, nmwg = 0, tx = air_text(i, m, n, &ctx, &mod, &nbf, &nmwg);
  if (tx < 0) {
    if (tx == -2) { free(gAirRefusal); gAirRefusal = strdup("the bfloat or max_work_group_size translation did not parse"); }
    say("[standin] #%d air: %s: not sent to 31001\n", i, gAirRefusal ? gAirRefusal : "refused");
    L.LLVMDisposeModule(mod); L.LLVMContextDispose(ctx);
    return AIR_REFUSED;
  }
  int reads = 0, fences = 0, grads = 0, cas = 0, r = 0;
  LRef fs[256]; int nf = 0;
  for (LRef f = L.LLVMGetFirstFunction(mod); f && nf < 256; f = L.LLVMGetNextFunction(f)) fs[nf++] = f;
  for (int k = 0; k < nf; k++) {
    unsigned drop[2]; int nd = air_read_form(fs[k], drop);
    if (nd > 0 && !air_redeclare(mod, fs[k], drop, (unsigned)nd, NULL, 0, NULL, 0)) { reads++; continue; }
    if (air_compare_grad(mod, fs[k])) { grads++; continue; }
    if (air_float_cas(mod, fs[k])) { cas++; continue; }
    if (air_fence_form(fs[k])) {
      LRef v = L.LLVMConstInt(L.LLVMInt1TypeInContext(ctx), 0, 0);
      if (!air_redeclare(mod, fs[k], NULL, 0, &v, 1, L.LLVMInt32TypeInContext(ctx), 0)) fences++;
    }
  }
  int logs = air_drop_logging(mod), bools = air_tg_bools(mod), inserts = air_dyn_inserts(mod), plain = air_plain_forms(mod);
  if (plain) say("[standin] #%d air: %d coherent, unchecked or rate-map call(s) made plain operations\n", i, plain);
  int crash = airc_translate(i, mod);
  if (reads) {  // the read sampler getter, once unused
    for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f))
      if (!strcmp(air_name(f), "air.get_read_sampler")) {
        LRef *calls; int nc = air_calls(f, &calls);
        int used = 0;
        for (int c = 0; c < nc; c++) if (L.LLVMGetFirstUse(calls[c])) used = 1;
        if (nc >= 0 && !used) { for (int c = 0; c < nc; c++) L.LLVMInstructionEraseFromParent(calls[c]); L.LLVMDeleteFunction(f); }
        if (nc >= 0) free(calls);
        break;
      }
  }
  if (reads || fences || logs || grads || cas || bools || inserts || plain || crash || tx > 0) {
    char *msg = NULL;
    if (L.LLVMVerifyModule(mod, VERIFY_RETURN, &msg)) {
      say("[standin] #%d air: translated module does not verify (%.200s); not translated\n", i, msg ? msg : "");
      r = -1;
    } else {
      // 32023's writer wraps AIR itself (magic 0x0b17c0de, as 27's toolchain writes it); raw bitcode gets the input's
      // wrapper header with the new size
      LRef wb = L.LLVMWriteBitcodeToMemoryBuffer(mod);
      size_t bo, bn, wn = L.LLVMGetBufferSize(wb);
      const uint8_t *ws = (const uint8_t *)L.LLVMGetBufferStart(wb);
      uint32_t magic = 0; if (wn >= 4) memcpy(&magic, ws, 4);
      air_unwrap(m, n, &bo, &bn);
      if (magic == 0x0b17c0de) bo = 0;
      *on = bo + wn; *out = malloc(*on);
      memcpy(*out, m, bo); memcpy(*out + bo, ws, wn);
      if (bo >= 20) { uint32_t s32 = (uint32_t)wn; memcpy(*out + 12, &s32, 4); }
      L.LLVMDisposeMemoryBuffer(wb);
      say("[standin] #%d air: %d sampler-form read declaration(s), %d fence declaration(s), %d compare-with-gradient "
          "declaration(s), %d os_log function(s) and call(s), %d float compare-and-exchange declaration(s), %d threadgroup "
          "bool(s), %d dynamic narrow insert(s), %s bfloat, %d max_work_group_size entr%s, %s generic address space translated "
          "(%zu -> %zu B)\n", i, reads, fences, grads, logs, cas, bools, inserts, nbf ? "the module's" : "no", nmwg,
          nmwg == 1 ? "y" : "ies", gAirGeneric ? "the module's" : "no", n, *on);
      r = 1;
    }
    if (msg) L.LLVMDisposeMessage(msg);
  }
  L.LLVMDisposeModule(mod); L.LLVMContextDispose(ctx);
  return r;
}

// The Intel runtime's block names (runtime.igil64.split: u32 count, then count x (name, NUL, u32 offset)), sorted.
#define AIR_RUNTIME "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split"
static char **gRtNames; static size_t gRtCount;
static int air_cmp(const void *a, const void *b) { return strcmp(*(char *const *)a, *(char *const *)b); }
static int air_runtime(void) {
  static int state;
  if (state) return state > 0 ? 0 : -1;
  state = -1;
  const char *p = env("HAO_STANDIN_RUNTIME", AIR_RUNTIME);
  size_t n; uint8_t *d = readfile(p, &n);
  if (!d || n < 4) { say("[standin] air: no runtime at %s; declarations not checked\n", p); free(d); return -1; }
  uint32_t count; memcpy(&count, d, 4);
  if (!count || count > n / 6) { free(d); return -1; }
  char **names = calloc(count, sizeof *names); size_t pos = 4;
  for (uint32_t k = 0; k < count; k++) {
    const uint8_t *z = memchr(d + pos, 0, n - pos);
    if (!z || (size_t)(z - d) + 5 > n) { for (uint32_t j = 0; j < k; j++) free(names[j]); free(names); free(d); return -1; }
    names[k] = strndup((const char *)d + pos, (size_t)(z - d) - pos);
    pos = (size_t)(z - d) + 5;
  }
  free(d);
  qsort(names, count, sizeof *names, air_cmp);
  gRtNames = names; gRtCount = count; state = 1;
  say("[standin] air: %u runtime blocks from %s\n", count, p);
  return 0;
}
enum { OP_RET = 1, OP_PHI = 44, OP_CALL = 45, OP_SELECT = 46 };  // LLVMOpcode

// ---- simdgroup_matrix: the SIMD-group must be 32 lanes ------------------------------------------------------------
// 27's AIR types an 8x8 simdgroup_matrix <64 x T>, but a lane's value holds only that lane's two elements (vector
// elements 0 and 1: thread_elements() is an extract or insert at index 0 or 1, and arithmetic on the vector acts on
// them), laid out over the 32 lanes of an Apple SIMD-group. The runtime's simdgroup_matrix blocks keep that layout
// (metal/shaders/metallib lib/air_runtime.py), so load, store, multiply_accumulate and thread_elements() agree, and
// the module is passed as it is. The layout needs 32 lanes, and the Intel compiler picks the SIMD width per kernel:
// at most 16 for any cross-lane operation (simd_shuffle, simd_broadcast, so every multiply_accumulate), and by
// register use (host replay: 8 live floats compile at 32, 16 at 16, 24 and more at 8). A kernel that calls a
// simdgroup_matrix block is therefore a failed compile unless 3802 built it for 32 lanes:
// LargestCompiledSIMDSize of the kernel binary's execution-environment patch token (Intel's "CTNI" program binary in
// the reply's driver section). A reply that does not read so is refused too.
static int gAirMatrix;  // the downgraded module calls a simdgroup_matrix block (air_unresolved)
static int air_uses_matrix(LRef mod) {
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f))
    if (L.LLVMIsDeclaration(f) && L.LLVMGetFirstUse(f) && air_prefix(air_name(f), "air.simdgroup_matrix_")) return 1;
  return 0;
}
// The SIMD width of the one kernel in a 3802 reply R (RS bytes): 8, 16 or 32; 0 when it does not read as one kernel
// binary with an execution environment.
#define AIR_TOKEN_EXECUTION_ENVIRONMENT 23
static unsigned air_matrix_width(const uint8_t *r, size_t rs) {
  if (rs < 8) return 0;
  uint64_t count; memcpy(&count, r, 8);
  if (count == 0 || count > 64) return 0;
  const uint8_t *d = NULL; size_t dn = 0, off = 8;
  for (uint64_t k = 0; k < count; k++) {
    uint64_t type, size;
    if (off + 16 > rs) return 0;
    memcpy(&type, r + off, 8); memcpy(&size, r + off + 8, 8);
    if (size > rs - off - 16) return 0;
    if (type == 0 && size) { if (d) return 0; d = r + off + 16; dn = size; }
    off = (off + 16 + size + 7) & ~(size_t)7;
  }
  if (!d) return 0;
  const uint8_t *c = NULL;  // the program header: "CTNI", version, device, pointer size, kernels, stepping, patch list
  for (size_t z = 0; z + 4 <= dn && z < 64 && !c; z += 4) if (!memcmp(d + z, "CTNI", 4)) c = d + z;
  if (!c || (size_t)(c - d) + 28 > dn) return 0;
  uint32_t h[7]; memcpy(h, c, 28);
  size_t at = (size_t)(c - d) + 28 + h[6];
  if (h[4] != 1 || at + 40 > dn) return 0;  // one kernel; its header: checksum, hash, 7 sizes
  uint32_t kh[7]; memcpy(kh, d + at + 12, 28);  // 0, name, patch list, kernel heap, general, dynamic, surface state
  uint64_t pl = (uint64_t)at + 40 + kh[1] + kh[3] + kh[4] + kh[5] + kh[6], pe = pl + kh[2];
  if (pe > dn) return 0;
  unsigned simd = 0;
  for (uint64_t q = pl; q + 8 <= pe;) {
    uint32_t tok, sz; memcpy(&tok, d + q, 4); memcpy(&sz, d + q + 4, 4);
    if (sz < 8 || q + sz > pe) return 0;
    if (tok == AIR_TOKEN_EXECUTION_ENVIRONMENT && sz >= 24) { if (simd) return 0; memcpy(&simd, d + q + 20, 4); }
    q += sz;
  }
  return simd == 8 || simd == 16 || simd == 32 ? simd : 0;
}
// 1 and *WHY (malloc'd) when request I's module calls a simdgroup_matrix block and its kernel is not 32 lanes wide.
static int air_matrix_refused(int i, const uint8_t *r, size_t rs, char **why) {
  if (!gAirMatrix) return 0;
  unsigned w = air_matrix_width(r, rs);
  if (w == 32) { say("[standin] #%d air: simdgroup_matrix kernel compiled for 32 lanes\n", i); return 0; }
  if (asprintf(why, w ? "the HD 4000 compiler built this simdgroup_matrix kernel for %u lanes; simdgroup_matrix needs a "
                        "32-lane SIMD-group" : "the width of this simdgroup_matrix kernel could not be read from the "
                        "HD 4000 compiler's reply; simdgroup_matrix needs a 32-lane SIMD-group", w) < 0) *why = NULL;
  say("[standin] #%d air: simdgroup_matrix kernel compiled for %u lanes (0: unknown): a failed compile\n", i, w);
  return 1;
}

// A loop that cannot exit with a branch inside it (a block from which no return is reachable ending in a branch to
// two places; with every function constant 0, MTLBVHBuilder's and MPSRayIntersector's binning loops step by 0), when
// the branch's condition depends on more than constants (a thread position, a load) or the loop holds a barrier: the
// Intel plugin's uniformity analysis ends the process on it (IGILUniformAnalysis::calculate_dep). Such a loop whose
// branches follow constants alone and that holds no barrier compiles (MPSNeuralNetwork's LSTM kernels with every
// constant 0), as does one without a branch. Such a kernel never finishes on any GPU. Returns the function, or NULL.
static int air_bbcmp(const void *a, const void *b) {
  uintptr_t x = (uintptr_t)*(LRef const *)a, y = (uintptr_t)*(LRef const *)b; return x < y ? -1 : x > y;
}
// Whether V follows constants alone: constants, and instructions (phis included, a phi already on the walk counted as
// such) whose operands do; an argument, a load or a call does not. DEPTH bounds the walk.
static int air_const_derived_r(LRef v, int depth, LRef *phis, int np) {
  if (L.LLVMIsConstant(v)) return 1;
  if (depth <= 0 || !L.LLVMGetInstructionParent(v)) return 0;  // an argument, or too deep
  int op = L.LLVMGetInstructionOpcode(v), n = L.LLVMGetNumOperands(v);
  if (op == OP_LOAD || op == OP_CALL) return 0;
  if (op == OP_PHI) {
    for (int k = 0; k < np; k++) if (phis[k] == v) return 1;
    if (np == 32) return 0;
    phis[np++] = v;
  }
  for (int k = 0; k < n; k++)
    if (!air_const_derived_r(L.LLVMGetOperand(v, (unsigned)k), depth - 1, phis, np)) return 0;
  return 1;
}
static int air_const_derived(LRef v) { LRef phis[32]; return air_const_derived_r(v, 32, phis, 0); }
static const char *air_endless_branch(LRef mod) {
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f)) {
    if (L.LLVMIsDeclaration(f)) continue;
    int n = 0;
    for (LRef bb = L.LLVMGetFirstBasicBlock(f); bb; bb = L.LLVMGetNextBasicBlock(bb)) n++;
    if (n < 2 || n > 65536) continue;
    LRef *bs = malloc((size_t)n * sizeof *bs), *sorted = malloc((size_t)n * sizeof *sorted);
    int *idx = malloc((size_t)n * sizeof *idx), k = 0;
    char *reach = calloc((size_t)n, 1);
    for (LRef bb = L.LLVMGetFirstBasicBlock(f); bb; bb = L.LLVMGetNextBasicBlock(bb)) sorted[k] = bs[k] = bb, k++;
    qsort(sorted, (size_t)n, sizeof *sorted, air_bbcmp);
    for (int i = 0; i < n; i++) { LRef *at = bsearch(&bs[i], sorted, (size_t)n, sizeof *sorted, air_bbcmp); idx[at - sorted] = i; }
    for (int i = 0; i < n; i++) {  // a block that returns
      LRef t = L.LLVMGetBasicBlockTerminator(bs[i]);
      reach[i] = t && L.LLVMGetInstructionOpcode(t) == OP_RET;
    }
    for (int changed = 1; changed;) {  // blocks with a successor that reaches a return
      changed = 0;
      for (int i = 0; i < n; i++) {
        if (reach[i]) continue;
        LRef t = L.LLVMGetBasicBlockTerminator(bs[i]);
        unsigned ns = t ? L.LLVMGetNumSuccessors(t) : 0;
        for (unsigned j = 0; j < ns && !reach[i]; j++) {
          LRef sb = L.LLVMGetSuccessor(t, j), *at = bsearch(&sb, sorted, (size_t)n, sizeof *sorted, air_bbcmp);
          if (at && reach[idx[at - sorted]]) reach[i] = changed = 1;
        }
      }
    }
    int branch = 0, varying = 0, barrier = 0;
    for (int i = 0; i < n; i++) {
      if (reach[i]) continue;
      LRef t = L.LLVMGetBasicBlockTerminator(bs[i]);
      if (t && L.LLVMGetNumSuccessors(t) >= 2 && L.LLVMGetSuccessor(t, 0) != L.LLVMGetSuccessor(t, 1)) {
        branch = 1;
        if (L.LLVMGetNumOperands(t) == 3 && !air_const_derived(L.LLVMGetOperand(t, 0))) varying = 1;
      }
      for (LRef in = L.LLVMGetFirstInstruction(bs[i]); in && !barrier; in = L.LLVMGetNextInstruction(in))
        if (L.LLVMGetInstructionOpcode(in) == OP_CALL) {
          LRef c = L.LLVMGetCalledValue(in);
          const char *cn = c ? air_name(c) : "";
          barrier = air_prefix(cn, "air.wg.barrier") || air_prefix(cn, "air.simdgroup.barrier") || strstr(cn, "barrier") != NULL;
        }
    }
    int bad = branch && (varying || barrier);
    free(bs); free(sorted); free(idx); free(reach);
    if (bad) return air_name(f);
  }
  return NULL;
}

// After the downgrade: the first `air.*` function module M declares and calls that the runtime has no block for, in
// WHY (malloc'd); 1 then, else 0.
static int air_unresolved(int i, const uint8_t *m, size_t n, char **why) {
  gAirMatrix = 0;
  if (!air_on() || air_runtime() || air_llvm()) return 0;
  LRef ctx = L.LLVMContextCreate(), mod = air_parse(ctx, m, n);
  if (!mod) {  // 32023 reads every bitcode 3802 reads; what it cannot read (31001 passes bfloat through) ends 3802
    say("[standin] #%d air: downgraded module not readable by 32023's LLVM: not sent to 3802\n", i);
    L.LLVMContextDispose(ctx);
    *why = strdup("the downgraded module is not readable (a type the HD 4000 compiler lacks, such as bfloat)");
    return 1;
  }
  int bad = 0;
  for (LRef f = L.LLVMGetFirstFunction(mod); f && !bad; f = L.LLVMGetNextFunction(f)) {
    const char *nm = air_name(f);
    // air.* is linked from the runtime by its block name; mtl.* (MetalTools' mtl.force_not_checked.load.*) by its own
    // name, which no runtime block has
    if (!(air_prefix(nm, "air.") || air_prefix(nm, "mtl.")) || !L.LLVMIsDeclaration(f) || !L.LLVMGetFirstUse(f)) continue;
    char u[256]; size_t k = 0;
    int air = air_prefix(nm, "air.");
    for (; nm[k] && k < sizeof u - 1; k++) u[k] = air && nm[k] == '.' ? '_' : nm[k];
    u[k] = 0;
    const char *key = u;
    if (bsearch(&key, gRtNames, gRtCount, sizeof *gRtNames, air_cmp)) continue;
    bad = 1;
    if (asprintf(why, "the HD 4000 compiler has no implementation of %s", nm) < 0) *why = NULL;
    say("[standin] #%d air: %s has no runtime block %s: not sent to 3802\n", i, nm, u);
  }
  const char *ef = bad ? NULL : air_endless_branch(mod);
  if (ef) {
    bad = 1;
    if (asprintf(why, "%s has a loop that never exits with a branch inside it", ef) < 0) *why = NULL;
    say("[standin] #%d air: %s has a loop that never exits with a branch inside it: not sent to 3802\n", i, ef);
  }
  gAirMatrix = !bad && air_uses_matrix(mod);  // its kernel must be 32 lanes wide (air_matrix_refused)
  L.LLVMDisposeModule(mod); L.LLVMContextDispose(ctx);
  return bad;
}

// The kernel's own threadgroup limit, for the pipeline's answer. [[max_total_threads_per_threadgroup(N)]] is dropped
// from the module (IGIL refuses it), and the HD 4000 driver answers maxTotalThreadsPerThreadgroup from the SIMD width
// alone (-[MTLIGComputePipelineState storeCompilerOutput:]: min(1024, SIMD width x 64)). The reply carries N to the
// client: the driver binary (section type 0 of a compute reply, which the client's driver maps through
// MTLIGFunctionVariant) gets a 16-byte trailer, "HAOMTPTG", u32 N, u32 1, past the kernel binary its decoder reads by
// the header's offsets. The shim (selectors.m) reads it there and answers min(driver, N, descriptor's maximum).
// Returns the new reply (malloc'd, *os bytes) or NULL when there is no limit or not this layout.
#define AIR_LIMIT_MAGIC "HAOMTPTG"
static uint8_t *air_limit_reply(int i, const uint8_t *r, size_t rs, size_t *os) {
  unsigned lim = gAirMaxThreads;
  if (!lim || rs < 8) return NULL;
  uint64_t count; memcpy(&count, r, 8);
  size_t off = 8, sec = 0, found = 0;
  if (count == 0 || count > 64) return NULL;
  for (uint64_t k = 0; k < count; k++) {
    uint64_t type, size;
    if (off + 16 > rs) return NULL;
    memcpy(&type, r + off, 8); memcpy(&size, r + off + 8, 8);
    if (size > rs - off - 16) return NULL;
    if (type == 0 && size) { sec = off; found++; }
    off = (off + 16 + size + 7) & ~(size_t)7;
  }
  if (off != ((rs + 7) & ~(size_t)7) || found != 1) return NULL;
  uint64_t size; memcpy(&size, r + sec + 8, 8);
  size_t old_end = (sec + 16 + size + 7) & ~(size_t)7, nsize = size + 16, new_end = (sec + 16 + nsize + 7) & ~(size_t)7;
  if (old_end > rs) old_end = rs;
  *os = new_end + (rs - old_end);
  uint8_t *o = calloc(1, *os);
  memcpy(o, r, sec + 16 + size);
  uint32_t t[2] = {lim, 1};
  memcpy(o + sec + 16 + size, AIR_LIMIT_MAGIC, 8); memcpy(o + sec + 16 + size + 8, t, 8);
  memcpy(o + sec + 8, &nsize, 8);
  memcpy(o + new_end, r + old_end, rs - old_end);
  say("[standin] #%d air: the kernel's limit of %u threads per threadgroup carried in the reply (%zu -> %zu B)\n", i, lim, rs, *os);
  return o;
}

// A specialization request (type 15, to 31001) whose module declares a multisample array texture: 31001's reader
// asserts on it while it specializes (AppleMetalOpenGLRenderer's dsTextureToBuffer,
// "isRegular||isMultisample||isArray": the process ends). 1 and *WHY (malloc'd) then; 0 otherwise.
static int air_specialize_refused(int i, const uint8_t *m, size_t n, char **why) {
  if (!air_on() || air_llvm()) return 0;
  LRef ctx = L.LLVMContextCreate(), mod = air_parse(ctx, m, n);
  int r = mod && air_unsupported_decls(mod, 0);
  if (r) {
    *why = air_refusal();
    say("[standin] #%d air: %s: specialization not sent to 31001\n", i, *why ? *why : "refused");
  }
  if (mod) L.LLVMDisposeModule(mod);
  L.LLVMContextDispose(ctx);
  return r;
}

// ---- forms that end the Intel compiler's process (3802, its Intel plugin and IGIL) ---------------------------------
// Each found by reducing a module that ended the census's compiler process to the form that does (tests/air/crash_*),
// and translated into a form with the same result that 3802 compiles, or refused where the HD 4000 compilers have no
// such form. airc_translate runs with the other translations, airc_unsupported with the other refusals.
//   - atomic_exchange on a float: the runtime's blocks use an intrinsic the backend cannot select; the i32 exchange of
//     the same bits.
//   - 27's atomics (MSL 4) take a memory-flags operand before the volatile flag (`..., order, scope, flags, i1`); the
//     Intel runtime's blocks take `..., order, scope, i1`. 3802 links the call through a cast of the block, and IGIL's
//     uniformity analysis ends the process on it for an exchange (atomic_exchange, every type and space). Each
//     declaration of 27's form whose every call passes flags 0 and relaxed order(s) loses the flags operand: the legacy
//     form, as metal/shaders/metallib's legacy_sync writes it for the repaired libraries.
//   - in a vertex or fragment function, a pointer into constant memory compared with null (`p != nullptr` on a
//     `constant T*` argument): the Intel backend ends the process legalizing the compare. The same compare on the
//     pointer cast into device memory compiles (the cast keeps the address; device pointers compile in that compare).
//   - a store of a float or float vector below 4-byte alignment (packed structs) to device or threadgroup memory:
//     IGIL splits it into bytes with integer operations on the float value ("Broken function found"). Such a store
//     becomes one byte store per byte of the value, in memory order (a store of the same bytes).
//   - a sample (or gather) whose texel offset is not a constant, with a constexpr sampler that reads one level (pixel
//     coordinates, or no mip filter): the Intel backend ends the process (the sampler message's offset is an
//     immediate), or 3802 fails without a message. The offset in texels is added to the coordinate (divided by level
//     0's size in normalized coordinates) and the offset is zero. A sampler parameter of an internal function is such a
//     sampler when every call passes one of the same kind.
//   - in a vertex or fragment function, private memory of one or two 16-bit lanes indexed at run time (a ushort2 or
//     half2 table, a short used as an index): the Intel backend ends the process loading it (kernels compile it). It
//     is held in 32-bit lanes.
//   - in a vertex or fragment function, a 64-bit shift by an amount known only at run time, in the module or in the
//     runtime blocks of float to 64-bit integer conversions (air.convert.{u,s}.{i64,vNi64}.f.{f32,f16,...}): the
//     Intel backend cannot select it there ("Cannot select: shl_parts"; kernels compile). The shift is done on the two
//     32-bit halves; a conversion becomes the runtime block's own computation with that shift (same results).
//   - in a fragment function, a byte store at the buffer plus a fragment input: the input is copied first (see
//     airc_byte_store_inputs; the Intel plugin fails the compile writing the byte through the input register).
//   - refused: a sample or gather whose texel offset is known only at run time with any other sampler (mipmaps, or a
//     sampler argument): the offset is an immediate of the sampler message and there is no level to count it in.
//   - refused: a call through a function cast to another parameter list (IGIL ends the process; which argument goes
//     to which parameter is not defined), and in a vertex or fragment function a pointer loaded from device memory
//     (the Intel compiler has no binding for it in those stages; the argument buffer support (metal/shims/argbuf)
//     covers pointers loaded from constant memory).
#define AIRC_FUNCS(X) \
  X(LRef, LLVMBuildAddrSpaceCast, (LRef, LRef, LRef, const char *)) X(LRef, LLVMConstPointerNull, (LRef)) \
  X(int, LLVMGetICmpPredicate, (LRef)) X(LRef, LLVMIsAConstantExpr, (LRef)) X(int, LLVMGetConstOpcode, (LRef)) \
  X(LRef, LLVMGetElementAsConstant, (LRef, unsigned)) X(unsigned long long, LLVMConstIntGetZExtValue, (LRef)) \
  X(LRef, LLVMIsAFunction, (LRef)) X(LRef, LLVMIsAGlobalVariable, (LRef)) X(LRef, LLVMIsAConstantDataSequential, (LRef)) \
  X(LRef, LLVMBuildSIToFP, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildFPExt, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMBuildShl, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildLShr, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMBuildAShr, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildAnd, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMBuildOr, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildSub, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMBuildAdd, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildGEP2, (LRef, LRef, LRef, LRef *, unsigned, const char *)) \
  X(LRef, LLVMVectorType, (LRef, unsigned)) X(LRef, LLVMInt64TypeInContext, (LRef)) X(LRef, LLVMConstNull, (LRef)) \
  X(LRef, LLVMGetCalledFunctionType, (LRef)) X(LRef, LLVMIsAArgument, (LRef)) X(LRef, LLVMGetParamParent, (LRef)) \
  X(LRef, LLVMGetFirstParam, (LRef)) X(LRef, LLVMGetNextParam, (LRef)) X(LRef, LLVMIsAAllocaInst, (LRef)) \
  X(LRef, LLVMGetAllocatedType, (LRef)) X(LRef, LLVMBuildAlloca, (LRef, LRef, const char *)) \
  X(LRef, LLVMBuildInBoundsGEP2, (LRef, LRef, LRef, LRef *, unsigned, const char *)) X(unsigned, LLVMGetArrayLength, (LRef)) \
  X(LRef, LLVMArrayType, (LRef, unsigned)) X(LRef, LLVMInt16TypeInContext, (LRef)) X(LRef, LLVMIsAGetElementPtrInst, (LRef)) \
  X(void, LLVMSetOperand, (LRef, unsigned, LRef))
static struct { AIRC_FUNCS(AIRP_DECL) } LC;
enum { LKC_HALF = 1, LKC_FLOAT = 2, LKC_ARRAY = 11, LINK_INTERNAL = 8, LINK_PRIVATE = 9, OPC_SHL = 20, OPC_LSHR = 21, OPC_ASHR = 22, OPC_LOAD = 27, OPC_STORE = 28,
       OPC_GEP = 29, OPC_ZEXT = 31, OPC_SEXT = 32, OPC_BITCAST = 41, OPC_ICMP = 42, ICMP_NE_ = 33, ICMP_ULT_ = 36, FCMP_OGT_ = 2, FCMP_UNO_ = 8 };
static int airc_llvm(void) {
  static int state;
  if (state) return state > 0 ? 0 : -1;
  state = -1;
  char p[PATH_MAX]; snprintf(p, sizeof p, "%slibLLVM.dylib", env("HAO_GPUCOMPILER_32023", P32023LIBS));
  void *h = dlopen(p, RTLD_LAZY | RTLD_LOCAL);
  if (!h) return -1;
#define AIRC_SYM(r, n, a) if (!(LC.n = (r(*) a)dlsym(h, #n))) { say("[standin] air: %s lacks %s; crash forms not translated\n", p, #n); return -1; }
  AIRC_FUNCS(AIRC_SYM)
  state = 1;
  return 0;
}
// A module of vertex or fragment functions alone (a module with a kernel too is left as it is).
static int airc_graphics(LRef mod) {
  return (L.LLVMGetNamedMetadataNumOperands(mod, "air.vertex") || L.LLVMGetNamedMetadataNumOperands(mod, "air.fragment")) &&
         !L.LLVMGetNamedMetadataNumOperands(mod, "air.kernel");
}
#define AIRC_EACH_INSTRUCTION(mod, f, bb, in, next) \
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f)) \
    for (LRef bb = L.LLVMIsDeclaration(f) ? NULL : L.LLVMGetFirstBasicBlock(f); bb; bb = L.LLVMGetNextBasicBlock(bb)) \
      for (LRef in = L.LLVMGetFirstInstruction(bb), next; in && ((next = L.LLVMGetNextInstruction(in)), 1); in = next)
static int airc_const_zero(LRef v) { return v && L.LLVMIsConstant(v) && L.LLVMIsNull(v); }

// 27's atomics: the flags operand dropped (see above). The operand layout by kind, as legacy_sync reads it: compare-
// and-exchange (ptr, expected, desired, success order, failure order, scope, flags, volatile), load (ptr, order, scope,
// flags, volatile), every other (ptr, value, order, scope, flags, volatile).
static int airc_atomic_kind(const char *nm) {
  static const char *const ops[] = {"load.", "store.", "xchg.", "exchange.", "cmpxchg.weak.", "cmpxchg.strong.", "add.",
                                    "sub.", "and.", "or.", "xor.", "min.", "max.", NULL};
  const char *p = air_prefix(nm, "air.atomic.global.") ? nm + 18 : air_prefix(nm, "air.atomic.local.") ? nm + 17 : NULL;
  if (!p) return 0;
  for (int k = 0; ops[k]; k++)
    if (air_prefix(p, ops[k])) {
      const char *t = p + strlen(ops[k]);
      if (air_prefix(t, "u.") || air_prefix(t, "s.")) t += 2;
      if (strcmp(t, "i32") && strcmp(t, "i64") && strcmp(t, "f32")) return 0;
      return k == 0 ? 5 : (k == 4 || k == 5) ? 8 : 6;
    }
  return 0;
}
static int airc_atomics(LRef mod) {
  LRef fs[256]; int nf = 0, done = 0;
  for (LRef f = L.LLVMGetFirstFunction(mod); f && nf < 256; f = L.LLVMGetNextFunction(f))
    if (L.LLVMIsDeclaration(f) && airc_atomic_kind(air_name(f))) fs[nf++] = f;
  for (int k = 0; k < nf; k++) {
    int arity = airc_atomic_kind(air_name(fs[k]));
    LRef ft = L.LLVMGlobalGetValueType(fs[k]), pt[8];
    if ((int)L.LLVMCountParamTypes(ft) != arity || L.LLVMIsFunctionVarArg(ft)) continue;  // the legacy form already
    L.LLVMGetParamTypes(ft, pt);
    int ok = 1;
    for (int j = arity - 4; j < arity - 1; j++) ok &= L.LLVMGetTypeKind(pt[j]) == LK_INTEGER && L.LLVMGetIntTypeWidth(pt[j]) == 32;
    ok &= L.LLVMGetTypeKind(pt[arity - 1]) == LK_INTEGER && L.LLVMGetIntTypeWidth(pt[arity - 1]) == 1;
    LRef *calls; int nc = ok ? air_calls(fs[k], &calls) : -1;
    if (nc < 0) continue;
    for (int c = 0; c < nc && ok; c++)  // flags 0, relaxed order(s): what the legacy blocks implement
      ok = airc_const_zero(L.LLVMGetOperand(calls[c], (unsigned)arity - 2)) &&
           airc_const_zero(L.LLVMGetOperand(calls[c], (unsigned)arity - 4)) &&
           (arity != 8 || airc_const_zero(L.LLVMGetOperand(calls[c], (unsigned)arity - 5)));
    free(calls);
    if (!ok) { say("[standin] air: %s: flags or an order other than relaxed; left as it is\n", air_name(fs[k])); continue; }
    unsigned drop = (unsigned)arity - 2;
    if (!air_redeclare(mod, fs[k], &drop, 1, NULL, 0, NULL, 0)) done++;
  }
  return done;
}

// atomic_exchange on a float: the runtime's f32 exchange blocks use an intrinsic the Intel backend cannot select
// ("Cannot select: target intrinsic %llvm.igil.atom.xchgf32.global", the process ends). An exchange moves the bits:
// each call becomes the i32 exchange of the same name on the same memory (pointer, value and result bitcast).
static int airc_float_xchg(LRef mod) {
  LRef fs[8]; int nf = 0, done = 0;
  for (LRef f = L.LLVMGetFirstFunction(mod); f && nf < 8; f = L.LLVMGetNextFunction(f))
    if (L.LLVMIsDeclaration(f) && (!strcmp(air_name(f), "air.atomic.global.xchg.f32") || !strcmp(air_name(f), "air.atomic.local.xchg.f32")))
      fs[nf++] = f;
  for (int k = 0; k < nf; k++) {
    LRef f = fs[k], ft = L.LLVMGlobalGetValueType(f), ctx = L.LLVMGetModuleContext(mod);
    LRef i32 = L.LLVMInt32TypeInContext(ctx), fl = L.LLVMFloatTypeInContext(ctx), pt[8], it[8];
    unsigned np = L.LLVMCountParamTypes(ft);
    if (np < 2 || np > 8 || L.LLVMIsFunctionVarArg(ft)) continue;
    L.LLVMGetParamTypes(ft, pt);
    if (L.LLVMGetReturnType(ft) != fl || L.LLVMGetTypeKind(pt[0]) != LK_POINTER || pt[1] != fl) continue;
    for (unsigned j = 0; j < np; j++) it[j] = pt[j];
    it[0] = L.LLVMPointerType(i32, L.LLVMGetPointerAddressSpace(pt[0])); it[1] = i32;
    LRef *calls; int nc = air_calls(f, &calls);
    if (nc < 0) continue;
    char iname[64]; snprintf(iname, sizeof iname, "%.*si32", (int)(strlen(air_name(f)) - 3), air_name(f));
    LRef g = L.LLVMGetNamedFunction(mod, iname), gt = L.LLVMFunctionType(i32, it, np, 0);
    if (g && L.LLVMGlobalGetValueType(g) != gt) { free(calls); continue; }
    if (!g) { g = L.LLVMAddFunction(mod, iname, gt); air_copy_attrs(f, g, FN_INDEX, FN_INDEX, 0); }
    LRef b = L.LLVMCreateBuilderInContext(ctx);
    for (int c = 0; c < nc; c++) {
      LRef old = calls[c], args[8];
      L.LLVMPositionBuilderBefore(b, old);
      for (unsigned j = 0; j < np; j++) args[j] = L.LLVMGetOperand(old, j);
      for (unsigned j = 0; j < 2; j++) args[j] = L.LLVMBuildBitCast(b, args[j], it[j], "");
      LRef call = L.LLVMBuildCall2(b, gt, g, args, np, "");
      L.LLVMSetTailCall(call, L.LLVMIsTailCall(old));
      air_copy_attrs(old, call, FN_INDEX, FN_INDEX, 1);
      L.LLVMReplaceAllUsesWith(old, L.LLVMBuildBitCast(b, call, fl, ""));
      L.LLVMInstructionEraseFromParent(old);
    }
    L.LLVMDisposeBuilder(b);
    free(calls);
    L.LLVMDeleteFunction(f);
    done++;
  }
  return done;
}

// A null compare of a constant-space pointer, in a vertex or fragment function: on the pointer cast to device space.
static int airc_null_compares(LRef mod) {
  LRef ctx = L.LLVMGetModuleContext(mod), b = NULL, dp = L.LLVMPointerType(L.LLVMInt8TypeInContext(ctx), 1);
  int done = 0;
  AIRC_EACH_INSTRUCTION(mod, f, bb, in, next) {
    if (L.LLVMGetInstructionOpcode(in) != OPC_ICMP) continue;
    int pred = LC.LLVMGetICmpPredicate(in);
    LRef x = L.LLVMGetOperand(in, 0), y = L.LLVMGetOperand(in, 1);
    if ((pred != ICMP_EQ && pred != ICMP_NE_) || L.LLVMGetTypeKind(L.LLVMTypeOf(x)) != LK_POINTER ||
        L.LLVMGetPointerAddressSpace(L.LLVMTypeOf(x)) != 2)
      continue;
    if (airc_const_zero(x)) { LRef t = x; x = y; y = t; }
    if (!airc_const_zero(y) || airc_const_zero(x)) continue;
    if (!b) b = L.LLVMCreateBuilderInContext(ctx);
    L.LLVMPositionBuilderBefore(b, in);
    LRef c = L.LLVMBuildICmp(b, pred, LC.LLVMBuildAddrSpaceCast(b, x, dp, ""), LC.LLVMConstPointerNull(dp), "");
    L.LLVMReplaceAllUsesWith(in, c);
    L.LLVMInstructionEraseFromParent(in);
    done++;
  }
  if (b) L.LLVMDisposeBuilder(b);
  return done;
}

// A float (vector) store below 4-byte alignment to device or threadgroup memory: one byte store per byte.
static int airc_unaligned_stores(LRef mod) {
  LRef ctx = L.LLVMGetModuleContext(mod), b = NULL, i8 = L.LLVMInt8TypeInContext(ctx), i64 = LC.LLVMInt64TypeInContext(ctx);
  int done = 0;
  AIRC_EACH_INSTRUCTION(mod, f, bb, in, next) {
    if (L.LLVMGetInstructionOpcode(in) != OPC_STORE || L.LLVMGetAlignment(in) >= 4 || L.LLVMGetOrdering(in)) continue;
    LRef v = L.LLVMGetOperand(in, 0), p = L.LLVMGetOperand(in, 1), t = L.LLVMTypeOf(v);
    unsigned as = L.LLVMGetPointerAddressSpace(L.LLVMTypeOf(p)), lanes = 1;
    if (L.LLVMGetTypeKind(t) == LK_VECTOR) { lanes = L.LLVMGetVectorSize(t); t = L.LLVMGetElementType(t); }
    if (L.LLVMGetTypeKind(t) != LKC_FLOAT || (as != 1 && as != 3) || !lanes || lanes > 16) continue;
    if (!b) b = L.LLVMCreateBuilderInContext(ctx);
    L.LLVMPositionBuilderBefore(b, in);
    unsigned n = 4 * lanes;
    int vol = L.LLVMGetVolatile(in);
    LRef bytes = L.LLVMBuildBitCast(b, v, LC.LLVMVectorType(i8, n), ""), bp = L.LLVMBuildBitCast(b, p, L.LLVMPointerType(i8, as), "");
    for (unsigned k = 0; k < n; k++) {
      LRef idx = L.LLVMConstInt(i64, k, 0);
      LRef s = L.LLVMBuildStore(b, L.LLVMBuildExtractElement(b, bytes, idx, ""), LC.LLVMBuildGEP2(b, i8, bp, &idx, 1, ""));
      L.LLVMSetAlignment(s, 1);
      if (vol) L.LLVMSetVolatile(s, 1);
    }
    L.LLVMInstructionEraseFromParent(in);
    done++;
  }
  if (b) L.LLVMDisposeBuilder(b);
  return done;
}

// In a fragment function, a byte store to device memory at the buffer plus a fragment input (`b[in.q] = 1` on a uchar
// buffer, q a flat integer; [[sample_id]] and [[primitive_id]] alike): 3802 writes a byte as a compare-and-exchange
// loop on its aligned word, and computes the word's address, the byte's shift and its mask in the register that holds
// the address (`AND i0.x, i0.x, 0xFFFFFFFC`, then its y and w), here the pixel shader's input register; IGIL takes no
// write to an input, and the plugin fails the compile without a message (CoreRE's fsFragmentQuery). Any arithmetic on
// the input first (`b[in.q * 2]`, `b[in.q + 1]`, an index from the position or from memory) puts the address in a
// temporary and compiles, as do 16- and 32-bit stores, byte loads and vertex functions (vertex_id, instance_id). So
// the input is copied first: an index of the store's address (through GEPs and bitcasts) that is an i32 argument of
// the function, or its zext or sext, takes air.max.u.i32(argument, 0), the same value through an operation LLVM does
// not fold (an add of 0 is folded away again, and the address is the input once more).
static int airc_byte_store_inputs(LRef mod) {
  if (!L.LLVMGetNamedMetadataNumOperands(mod, "air.fragment") || L.LLVMGetNamedMetadataNumOperands(mod, "air.kernel")) return 0;
  LRef ctx = L.LLVMGetModuleContext(mod), i32 = L.LLVMInt32TypeInContext(ctx), b = NULL, umax = NULL;
  int done = 0;
  AIRC_EACH_INSTRUCTION(mod, f, bb, in, next) {
    if (L.LLVMGetInstructionOpcode(in) != OPC_STORE) continue;
    LRef v = L.LLVMGetOperand(in, 0), p = L.LLVMGetOperand(in, 1), t = L.LLVMTypeOf(v);
    if (L.LLVMGetTypeKind(t) != LK_INTEGER || L.LLVMGetIntTypeWidth(t) != 8 || L.LLVMGetPointerAddressSpace(L.LLVMTypeOf(p)) != 1)
      continue;
    for (int depth = 0; p && depth < 8; depth++) {
      int op = L.LLVMGetInstructionOpcode(p);
      if (op == OPC_BITCAST) { p = L.LLVMGetOperand(p, 0); continue; }
      if (op != OPC_GEP) break;
      for (int k = 1; k < L.LLVMGetNumOperands(p); k++) {
        LRef at = p, x = L.LLVMGetOperand(p, (unsigned)k); unsigned slot = (unsigned)k;
        int xop = L.LLVMGetInstructionOpcode(x);
        if (xop == OPC_ZEXT || xop == OPC_SEXT) { at = x; slot = 0; x = L.LLVMGetOperand(x, 0); }
        if (L.LLVMTypeOf(x) != i32) continue;
        int arg = 0;
        for (unsigned a = 0; a < L.LLVMCountParams(f) && !arg; a++) arg = L.LLVMGetParam(f, a) == x;
        if (!arg) continue;
        if (!b) {
          LRef pt[2] = {i32, i32};
          b = L.LLVMCreateBuilderInContext(ctx); umax = air_decl(mod, "air.max.u.i32", i32, pt, 2);
          if (L.LLVMGlobalGetValueType(umax) != L.LLVMFunctionType(i32, pt, 2, 0)) { L.LLVMDisposeBuilder(b); return done; }
        }
        L.LLVMPositionBuilderBefore(b, at);
        LRef args[2] = {x, L.LLVMConstInt(i32, 0, 0)};
        LC.LLVMSetOperand(at, slot, L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(umax), umax, args, 2, ""));
        done++;
      }
      p = L.LLVMGetOperand(p, 0);
    }
  }
  if (b) L.LLVMDisposeBuilder(b);
  return done;
}

// A sample or gather with an offset known only at run time and a constexpr sampler that reads one level: the offset
// added to the coordinate. A constexpr sampler is a bitcast of a constant [2 x i64] global; in its first word bit 15 is
// coord::pixel and bits 13-14 the mip filter (none 0, nearest 1, linear 2; 27's toolchain: samplers that differ in one
// property differ in those bits alone). In pixel coordinates (no mipmaps there) an offset of k texels is k added to
// the coordinate; in normalized coordinates with no mip filter (level 0 alone) it is k divided by level 0's size.
// A sampler parameter of an internal function (QuartzCore's simple_rim_* pass their constexpr sampler to a helper that
// samples in a loop) is such a sampler when every call passes one of the same kind: the rewrite is then exact on every
// path. Returns 2 for pixel coordinates, 1 for normalized coordinates without a mip filter, 0 otherwise (a sampler the
// shader receives as an argument among them: its coordinates and mip filter are known only when it is bound).
#define AIRC_SAMPLER_PIXEL 0x8000ull
#define AIRC_SAMPLER_MIP 0x6000ull
static int airc_one_level_sampler_r(LRef s, int depth) {
  if (s && LC.LLVMIsAArgument(s)) {
    LRef f = LC.LLVMGetParamParent(s), p = LC.LLVMGetFirstParam(f);
    int lk = L.LLVMGetLinkage(f), mode = 0;
    unsigned k = 0;
    for (; p && p != s; p = LC.LLVMGetNextParam(p)) k++;
    if (!p || depth <= 0 || (lk != LINK_INTERNAL && lk != LINK_PRIVATE) || !L.LLVMGetFirstUse(f)) return 0;
    for (LRef u = L.LLVMGetFirstUse(f); u; u = L.LLVMGetNextUse(u)) {
      LRef c = L.LLVMGetUser(u);  // a call of f with f as the callee (any other use: callers not known)
      if (!L.LLVMIsACallInst(c) || L.LLVMGetCalledValue(c) != f || k >= L.LLVMGetNumArgOperands(c)) return 0;
      int m = airc_one_level_sampler_r(L.LLVMGetOperand(c, k), depth - 1);
      if (!m || (mode && m != mode)) return 0;
      mode = m;
    }
    return mode;
  }
  if (!s || !LC.LLVMIsAConstantExpr(s) || LC.LLVMGetConstOpcode(s) != OPC_BITCAST) return 0;
  LRef g = L.LLVMGetOperand(s, 0), init = g && LC.LLVMIsAGlobalVariable(g) ? L.LLVMGetInitializer(g) : NULL;
  if (!init || !LC.LLVMIsAConstantDataSequential(init)) return 0;
  LRef w = LC.LLVMGetElementAsConstant(init, 0);
  if (!w || L.LLVMGetTypeKind(L.LLVMTypeOf(w)) != LK_INTEGER || L.LLVMGetIntTypeWidth(L.LLVMTypeOf(w)) != 64) return 0;
  unsigned long long v = LC.LLVMConstIntGetZExtValue(w);
  return v & AIRC_SAMPLER_PIXEL ? 2 : !(v & AIRC_SAMPLER_MIP) ? 1 : 0;
}
static int airc_one_level_sampler(LRef s) { return airc_one_level_sampler_r(s, 8); }
// Level 0's size of the call's texture (operand 0) as a float vector of LANES, for air.sample_SHAPE / air.gather_SHAPE
// (width, height, depth; the coordinate's lanes), or NULL for a shape without such queries.
static LRef airc_level0_size(LRef b, LRef mod, LRef call, const char *nm, unsigned lanes) {
  const char *sh = strchr(nm + 4, '_'), *dot;
  if (sh && air_prefix(sh, "_compare_")) sh += 8;  // sample_compare_depth_2d, gather_compare_...: the depth texture's shape
  dot = sh ? strchr(sh + 1, '.') : NULL;
  if (!sh || !dot || dot - sh - 1 > 40) return NULL;
  char shape[48]; snprintf(shape, sizeof shape, "%.*s", (int)(dot - sh - 1), sh + 1);  // texture_2d, depth_2d_array, ...
  if (strstr(shape, "cube") || strstr(shape, "_ms") || (lanes == 3) != !!strstr(shape, "_3d")) return NULL;
  LRef ctx = L.LLVMGetModuleContext(mod), i32 = L.LLVMInt32TypeInContext(ctx), f32 = L.LLVMFloatTypeInContext(ctx);
  LRef tex = L.LLVMGetOperand(call, 0), pt[2] = {L.LLVMTypeOf(tex), i32}, args[2] = {tex, L.LLVMConstInt(i32, 0, 0)};
  static const char *const q[] = {"width", "height", "depth"};
  LRef v = L.LLVMGetUndef(LC.LLVMVectorType(f32, lanes));
  for (unsigned k = 0; k < lanes; k++) {
    char fn[96]; snprintf(fn, sizeof fn, "air.get_%s_%s", q[k], shape);
    LRef f = air_decl(mod, fn, i32, pt, 2);
    if (L.LLVMGlobalGetValueType(f) != L.LLVMFunctionType(i32, pt, 2, 0)) return NULL;
    LRef n = L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(f), f, args, 2, "");
    v = L.LLVMBuildInsertElement(b, v, L.LLVMBuildUIToFP(b, n, f32, ""), L.LLVMConstInt(i32, k, 0), "");
  }
  return v;
}
// The coordinate and texel offset operands of an air.sample_* / air.gather_* call IN (*coord, *off; 0 when absent):
// the coordinate is the first float vector after texture and sampler, the offset the next i32 vector of as many lanes.
// Returns the call's name, or NULL for another instruction.
static const char *airc_offset_operands(LRef in, unsigned *coord, unsigned *off) {
  LRef callee = L.LLVMIsACallInst(in) ? L.LLVMGetCalledValue(in) : NULL;
  const char *nm = callee ? air_name(callee) : "";
  if (!air_prefix(nm, "air.sample_") && !air_prefix(nm, "air.gather_")) return NULL;
  unsigned na = L.LLVMGetNumArgOperands(in); *coord = *off = 0;
  for (unsigned k = 2; k < na && !*coord; k++) {
    LRef t = L.LLVMTypeOf(L.LLVMGetOperand(in, k));
    if (L.LLVMGetTypeKind(t) == LK_VECTOR && L.LLVMGetTypeKind(L.LLVMGetElementType(t)) == LKC_FLOAT) *coord = k;
  }
  for (unsigned k = *coord + 1; *coord && k < na && !*off; k++) {
    LRef t = L.LLVMTypeOf(L.LLVMGetOperand(in, k)), ct = L.LLVMTypeOf(L.LLVMGetOperand(in, *coord));
    if (L.LLVMGetTypeKind(t) == LK_VECTOR && L.LLVMGetVectorSize(t) == L.LLVMGetVectorSize(ct) &&
        L.LLVMGetTypeKind(L.LLVMGetElementType(t)) == LK_INTEGER)
      *off = k;
  }
  return nm;
}
static int airc_sample_offsets(LRef mod) {
  LRef b = NULL; int done = 0;
  AIRC_EACH_INSTRUCTION(mod, f, bb, in, next) {
    unsigned coord, off;
    const char *nm = airc_offset_operands(in, &coord, &off);
    if (!nm) continue;
    unsigned na = L.LLVMGetNumArgOperands(in);
    LRef o = off ? L.LLVMGetOperand(in, off) : NULL;
    int mode = o && !L.LLVMIsConstant(o) ? airc_one_level_sampler(L.LLVMGetOperand(in, 1)) : 0;
    if (!mode || na > 32) continue;
    if (!b) b = L.LLVMCreateBuilderInContext(L.LLVMGetModuleContext(mod));
    L.LLVMPositionBuilderBefore(b, in);
    LRef c = L.LLVMGetOperand(in, coord), size = NULL;
    if (mode == 1 && !(size = airc_level0_size(b, mod, in, nm, L.LLVMGetVectorSize(L.LLVMTypeOf(c))))) continue;
    LRef d = LC.LLVMBuildSIToFP(b, o, L.LLVMTypeOf(c), "");
    if (size) d = L.LLVMBuildFDiv(b, d, size, "");  // normalized: in units of level 0's texels
    LRef nc = L.LLVMBuildFAdd(b, c, d, "");
    // the call is rebuilt with the two operands changed: setting them in place keeps every attribute and flag
    LRef args[32];
    for (unsigned k = 0; k < na; k++) args[k] = L.LLVMGetOperand(in, k);
    args[coord] = nc; args[off] = LC.LLVMConstNull(L.LLVMTypeOf(o));
    LRef call = L.LLVMBuildCall2(b, LC.LLVMGetCalledFunctionType(in), L.LLVMGetCalledValue(in), args, na, "");
    L.LLVMSetTailCall(call, L.LLVMIsTailCall(in));
    air_copy_attrs(in, call, FN_INDEX, FN_INDEX, 1); air_copy_attrs(in, call, 0, 0, 1);
    for (unsigned k = 0; k < na; k++) air_copy_attrs(in, call, k + 1, k + 1, 1);
    size_t nmd; LRef md = L.LLVMInstructionGetAllMetadataOtherThanDebugLoc(in, &nmd);
    for (unsigned k = 0; k < nmd; k++)
      L.LLVMSetMetadata(call, L.LLVMValueMetadataEntriesGetKind(md, k),
                        L.LLVMMetadataAsValue(L.LLVMGetModuleContext(mod), L.LLVMValueMetadataEntriesGetMetadata(md, k)));
    if (md) L.LLVMDisposeValueMetadataEntries(md);
    L.LLVMReplaceAllUsesWith(in, call);
    L.LLVMInstructionEraseFromParent(in);
    done++;
  }
  if (b) L.LLVMDisposeBuilder(b);
  return done;
}

// Private memory of one or two 16-bit lanes (i16, half, <2 x i16>, <2 x half>; a vertex or fragment function's table
// indexed at run time, CoreRE's vsSdfFont): held in 32-bit lanes. An alloca of such an element (or an array of them)
// whose every use is a load or store of the element (directly or through a GEP to one element), or a lifetime marker,
// becomes the same alloca of i32 lanes: a store stores the lanes zero-extended, a load loads them and truncates (the
// bits stored are the bits loaded; a half moves as its i16 bits). The lifetime markers are dropped (hints only). A
// scalar's load is volatile: otherwise the backend narrows the truncated i32 load back into a 16-bit extending load,
// which ends the process as well (measured: ushort, half, and a ushort used as an index; volatile keeps the i32 load).
static unsigned airc_lanes16(LRef t, int *half) {
  unsigned lanes = 1;
  if (L.LLVMGetTypeKind(t) == LK_VECTOR) { lanes = L.LLVMGetVectorSize(t); t = L.LLVMGetElementType(t); }
  *half = L.LLVMGetTypeKind(t) == LKC_HALF;
  return lanes <= 2 && (*half || (L.LLVMGetTypeKind(t) == LK_INTEGER && L.LLVMGetIntTypeWidth(t) == 16)) ? lanes : 0;
}
// A load or store of element type ET through P (and P not the value stored), or a lifetime call when LIFETIME.
static int airc_elem_access(LRef u, LRef p, LRef et, int lifetime) {
  int op = L.LLVMGetInstructionOpcode(u);
  if (op == OPC_LOAD) return L.LLVMTypeOf(u) == et && !L.LLVMGetOrdering(u);
  if (op == OPC_STORE) return L.LLVMGetOperand(u, 1) == p && L.LLVMGetOperand(u, 0) != p && L.LLVMTypeOf(L.LLVMGetOperand(u, 0)) == et && !L.LLVMGetOrdering(u);
  LRef c = lifetime && L.LLVMIsACallInst(u) ? L.LLVMGetCalledValue(u) : NULL;
  return c && air_prefix(air_name(c), "llvm.lifetime.");
}
// Every use of alloca A as above (at most 512 uses, each GEP or cast with at most 256: the rewrite's lists).
static int airc_private16_uses(LRef a, LRef et, int arr) {
  int n = 0;
  for (LRef u = L.LLVMGetFirstUse(a); u; u = L.LLVMGetNextUse(u)) {
    LRef x = L.LLVMGetUser(u);
    int op = L.LLVMGetInstructionOpcode(x), m = 0;
    if (++n > 512) return 0;
    if (op == OPC_BITCAST) {  // lifetime markers alone
      for (LRef v = L.LLVMGetFirstUse(x); v; v = L.LLVMGetNextUse(v))
        if (++m > 256 || !L.LLVMIsACallInst(L.LLVMGetUser(v)) || !airc_elem_access(L.LLVMGetUser(v), x, et, 1)) return 0;
    } else if (arr && LC.LLVMIsAGetElementPtrInst(x)) {  // one element: [0, i]
      if (L.LLVMGetNumOperands(x) != 3 || L.LLVMGetOperand(x, 0) != a || !airc_const_zero(L.LLVMGetOperand(x, 1))) return 0;
      for (LRef v = L.LLVMGetFirstUse(x); v; v = L.LLVMGetNextUse(v))
        if (++m > 256 || !airc_elem_access(L.LLVMGetUser(v), x, et, 0)) return 0;
    } else if (arr || !airc_elem_access(x, a, et, 0))
      return 0;
  }
  return 1;
}
static int airc_private16(LRef mod) {
  LRef ctx = L.LLVMGetModuleContext(mod), b = NULL, i32 = L.LLVMInt32TypeInContext(ctx), i16 = LC.LLVMInt16TypeInContext(ctx);
  int done = 0;
  AIRC_EACH_INSTRUCTION(mod, f, bb, in, next) {
    if (!LC.LLVMIsAAllocaInst(in)) continue;
    LRef at = LC.LLVMGetAllocatedType(in), et = at;
    int arr = L.LLVMGetTypeKind(at) == LKC_ARRAY, half;
    if (arr) et = L.LLVMGetElementType(at);
    unsigned lanes = airc_lanes16(et, &half);
    if (!lanes || !airc_private16_uses(in, et, arr)) continue;
    LRef wt = lanes == 1 ? i32 : LC.LLVMVectorType(i32, lanes), it = lanes == 1 ? i16 : LC.LLVMVectorType(i16, lanes);
    if (!b) b = L.LLVMCreateBuilderInContext(ctx);
    L.LLVMPositionBuilderBefore(b, in);
    LRef na = LC.LLVMBuildAlloca(b, arr ? LC.LLVMArrayType(wt, LC.LLVMGetArrayLength(at)) : wt, "");
    L.LLVMSetAlignment(na, 4 * lanes);
    LRef us[512]; int nu = 0;  // (the uses change as they are rewritten)
    for (LRef u = L.LLVMGetFirstUse(in); u; u = L.LLVMGetNextUse(u)) us[nu++] = L.LLVMGetUser(u);
    for (int k = 0; k < nu; k++) {
      LRef x = us[k], p = na, acc[256];
      int na_ = 0, cast = L.LLVMGetInstructionOpcode(x) == OPC_BITCAST, gep = arr && !cast;
      if (arr || cast) for (LRef v = L.LLVMGetFirstUse(x); v; v = L.LLVMGetNextUse(v)) acc[na_++] = L.LLVMGetUser(v);
      else acc[na_++] = x;
      if (cast) {  // the lifetime markers
        for (int j = 0; j < na_; j++) L.LLVMInstructionEraseFromParent(acc[j]);
        L.LLVMInstructionEraseFromParent(x);
        continue;
      }
      if (gep) {
        L.LLVMPositionBuilderBefore(b, x);
        LRef idx[2] = {L.LLVMGetOperand(x, 1), L.LLVMGetOperand(x, 2)};
        p = LC.LLVMBuildInBoundsGEP2(b, LC.LLVMGetAllocatedType(na), na, idx, 2, "");
      }
      for (int j = 0; j < na_; j++) {
        LRef y = acc[j];
        L.LLVMPositionBuilderBefore(b, y);
        if (L.LLVMGetInstructionOpcode(y) == OPC_LOAD) {
          LRef w = L.LLVMBuildLoad2(b, wt, p, "");
          L.LLVMSetAlignment(w, 4 * lanes);
          if (L.LLVMGetVolatile(y) || lanes == 1) L.LLVMSetVolatile(w, 1);  // (a scalar: see above)
          LRef v = L.LLVMBuildTrunc(b, w, it, "");
          L.LLVMReplaceAllUsesWith(y, half ? L.LLVMBuildBitCast(b, v, et, "") : v);
        } else {
          LRef v = L.LLVMGetOperand(y, 0);
          if (half) v = L.LLVMBuildBitCast(b, v, it, "");
          LRef st = L.LLVMBuildStore(b, L.LLVMBuildZExt(b, v, wt, ""), p);
          L.LLVMSetAlignment(st, 4 * lanes);
          if (L.LLVMGetVolatile(y)) L.LLVMSetVolatile(st, 1);
        }
        L.LLVMInstructionEraseFromParent(y);
      }
      if (gep) L.LLVMInstructionEraseFromParent(x);
    }
    L.LLVMInstructionEraseFromParent(in);
    next = L.LLVMGetNextInstruction(na);  // (the instructions that followed the alloca may be gone)
    done++;
  }
  if (b) L.LLVMDisposeBuilder(b);
  return done;
}

// 64-bit shifts on 32-bit halves. X and the result are i64; N (i64 or i32) is taken modulo 64 (LLVM: an amount of 64
// or more gives poison, so any result is the shift's). OP: OPC_SHL, OPC_LSHR or OPC_ASHR.
static LRef airc_shift64(LRef b, LRef ctx, int op, LRef x, LRef n) {
  LRef i32 = L.LLVMInt32TypeInContext(ctx), v2 = LC.LLVMVectorType(i32, 2), z = L.LLVMConstInt(i32, 0, 0);
  LRef c31 = L.LLVMConstInt(i32, 31, 0), c32 = L.LLVMConstInt(i32, 32, 0);
  LRef h = L.LLVMBuildBitCast(b, x, v2, "");
  LRef lo = L.LLVMBuildExtractElement(b, h, z, ""), hi = L.LLVMBuildExtractElement(b, h, L.LLVMConstInt(i32, 1, 0), "");
  if (L.LLVMGetIntTypeWidth(L.LLVMTypeOf(n)) != 32) n = L.LLVMBuildTrunc(b, n, i32, "");
  LRef k = LC.LLVMBuildAnd(b, n, L.LLVMConstInt(i32, 63, 0), ""), k31 = LC.LLVMBuildAnd(b, k, c31, "");
  LRef small = L.LLVMBuildICmp(b, ICMP_ULT_, k, c32, ""), kz = L.LLVMBuildICmp(b, ICMP_EQ, k, z, "");
  LRef back = LC.LLVMBuildAnd(b, LC.LLVMBuildSub(b, c32, k, ""), c31, "");  // 32 - k, for 0 < k < 32
  LRef nlo, nhi;
  if (op == OPC_SHL) {
    LRef carry = L.LLVMBuildSelect(b, kz, z, LC.LLVMBuildLShr(b, lo, back, ""), "");
    LRef lk = LC.LLVMBuildShl(b, lo, k31, "");
    nlo = L.LLVMBuildSelect(b, small, lk, z, "");
    nhi = L.LLVMBuildSelect(b, small, LC.LLVMBuildOr(b, LC.LLVMBuildShl(b, hi, k31, ""), carry, ""), lk, "");
  } else {
    int a = op == OPC_ASHR;
    LRef carry = L.LLVMBuildSelect(b, kz, z, LC.LLVMBuildShl(b, hi, back, ""), "");
    LRef hk = a ? LC.LLVMBuildAShr(b, hi, k31, "") : LC.LLVMBuildLShr(b, hi, k31, "");
    nlo = L.LLVMBuildSelect(b, small, LC.LLVMBuildOr(b, LC.LLVMBuildLShr(b, lo, k31, ""), carry, ""), hk, "");
    nhi = L.LLVMBuildSelect(b, small, hk, a ? LC.LLVMBuildAShr(b, hi, c31, "") : z, "");
  }
  LRef r = L.LLVMBuildInsertElement(b, L.LLVMGetUndef(v2), nlo, z, "");
  r = L.LLVMBuildInsertElement(b, r, nhi, L.LLVMConstInt(i32, 1, 0), "");
  return L.LLVMBuildBitCast(b, r, LC.LLVMInt64TypeInContext(ctx), "");
}
// The Intel runtime's float to 64-bit integer block (air_convert_{u,s}_i64_f_f32; the f16 blocks extend to float
// first), operation for operation, with its one 64-bit shift (the 24-bit significand by exponent - 150) on halves:
//   t = copysign(trunc(|x|), x) when |x| <= 2^23, else x;  e = exponent of |t|;  m = significand of |t| with its 1
//   r = e < 150 ? (bits(|t| + 2^23) & 0x7fffff) : m << ((e + 42) & 63)
//   unsigned: e < 191 ? r : 2^63, and 0 for a NaN;  signed: e < 190 ? (t > 0 ? r : -r) : -2^63
static LRef airc_cvt64(LRef b, LRef mod, LRef x, int sign) {
  LRef ctx = L.LLVMGetModuleContext(mod), f32 = L.LLVMFloatTypeInContext(ctx), i32 = L.LLVMInt32TypeInContext(ctx);
  LRef i64 = LC.LLVMInt64TypeInContext(ctx);
  if (L.LLVMGetTypeKind(L.LLVMTypeOf(x)) == LKC_HALF) x = LC.LLVMBuildFPExt(b, x, f32, "");
  LRef fabs_ = air_decl(mod, "air.fabs.f32", f32, &f32, 1), rint_ = air_decl(mod, "air.rint.f32", f32, &f32, 1);
  LRef ft = L.LLVMGlobalGetValueType(fabs_), two23 = L.LLVMConstReal(f32, 8388608.0);
  LRef a = L.LLVMBuildCall2(b, ft, fabs_, &x, 1, ""), r = L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(rint_), rint_, &a, 1, "");
  LRef t = L.LLVMBuildFSub(b, r, L.LLVMBuildSelect(b, L.LLVMBuildFCmp(b, FCMP_OGT_, r, a, ""), L.LLVMConstReal(f32, 1.0),
                                                   L.LLVMConstReal(f32, 0.0), ""), "");
  LRef sgn = LC.LLVMBuildAnd(b, L.LLVMBuildBitCast(b, x, i32, ""), L.LLVMConstInt(i32, 0x80000000u, 0), "");
  LRef v = L.LLVMBuildBitCast(b, LC.LLVMBuildOr(b, L.LLVMBuildBitCast(b, t, i32, ""), sgn, ""), f32, "");
  LRef w = L.LLVMBuildSelect(b, L.LLVMBuildFCmp(b, FCMP_OGT_, a, two23, ""), x, v, "");
  LRef aw = L.LLVMBuildCall2(b, ft, fabs_, &w, 1, ""), bits = L.LLVMBuildBitCast(b, aw, i32, "");
  LRef m = LC.LLVMBuildOr(b, LC.LLVMBuildAnd(b, bits, L.LLVMConstInt(i32, 0x7fffff, 0), ""), L.LLVMConstInt(i32, 0x800000, 0), "");
  LRef e0 = LC.LLVMBuildLShr(b, bits, L.LLVMConstInt(i32, 23, 0), ""), e = LC.LLVMBuildAnd(b, e0, L.LLVMConstInt(i32, 255, 0), "");
  LRef k = LC.LLVMBuildAdd(b, e0, L.LLVMConstInt(i32, 42, 0), "");
  LRef sh = airc_shift64(b, ctx, OPC_SHL, L.LLVMBuildZExt(b, m, i64, ""), k);
  LRef sm = LC.LLVMBuildAnd(b, L.LLVMBuildBitCast(b, L.LLVMBuildFAdd(b, aw, two23, ""), i32, ""), L.LLVMConstInt(i32, 0x7fffff, 0), "");
  LRef res = L.LLVMBuildSelect(b, L.LLVMBuildICmp(b, ICMP_ULT_, e, L.LLVMConstInt(i32, 150, 0), ""), L.LLVMBuildZExt(b, sm, i64, ""), sh, "");
  LRef min = L.LLVMConstInt(i64, 0x8000000000000000ull, 0);
  if (sign) {
    LRef neg = LC.LLVMBuildSub(b, L.LLVMConstInt(i64, 0, 0), res, "");
    res = L.LLVMBuildSelect(b, L.LLVMBuildFCmp(b, FCMP_OGT_, w, L.LLVMConstReal(f32, 0.0), ""), res, neg, "");
    return L.LLVMBuildSelect(b, L.LLVMBuildICmp(b, ICMP_ULT_, e, L.LLVMConstInt(i32, 190, 0), ""), res, min, "");
  }
  res = L.LLVMBuildSelect(b, L.LLVMBuildICmp(b, ICMP_ULT_, e, L.LLVMConstInt(i32, 191, 0), ""), res, min, "");
  return L.LLVMBuildSelect(b, L.LLVMBuildFCmp(b, FCMP_UNO_, x, x, ""), L.LLVMConstInt(i64, 0, 0), res, "");
}
// air.convert.{u,s}.{i64,vNi64}.f.{f32,f16,vNf32,vNf16}: the sign (0 unsigned, 1 signed), else -1.
static int airc_cvt64_name(const char *nm) {
  int s = air_prefix(nm, "air.convert.s.") ? 1 : air_prefix(nm, "air.convert.u.") ? 0 : -1;
  if (s < 0) return -1;
  const char *p = nm + 14;
  if (p[0] == 'v' && p[1] >= '2' && p[1] <= '4') p += 2;
  if (!air_prefix(p, "i64.f.")) return -1;
  p += 6;
  if (p[0] == 'v' && p[1] >= '2' && p[1] <= '4') p += 2;
  return !strcmp(p, "f32") || !strcmp(p, "f16") ? s : -1;
}
static int airc_shifts64(LRef mod) {
  LRef ctx = L.LLVMGetModuleContext(mod), b = NULL; int done = 0;
  AIRC_EACH_INSTRUCTION(mod, f, bb, in, next) {
    int op = L.LLVMGetInstructionOpcode(in);
    LRef callee = L.LLVMIsACallInst(in) ? L.LLVMGetCalledValue(in) : NULL;
    int cv = callee && L.LLVMGetNumArgOperands(in) == 1 ? airc_cvt64_name(air_name(callee)) : -1;
    LRef t = L.LLVMTypeOf(in), r = NULL;
    if (cv < 0 && !((op == OPC_SHL || op == OPC_LSHR || op == OPC_ASHR) && L.LLVMGetTypeKind(t) == LK_INTEGER &&
                    L.LLVMGetIntTypeWidth(t) == 64 && !L.LLVMIsConstant(L.LLVMGetOperand(in, 1))))
      continue;
    if (!b) b = L.LLVMCreateBuilderInContext(ctx);
    L.LLVMPositionBuilderBefore(b, in);
    if (cv < 0) r = airc_shift64(b, ctx, op, L.LLVMGetOperand(in, 0), L.LLVMGetOperand(in, 1));
    else if (L.LLVMGetTypeKind(t) != LK_VECTOR) r = airc_cvt64(b, mod, L.LLVMGetOperand(in, 0), cv);
    else {
      LRef x = L.LLVMGetOperand(in, 0), i32 = L.LLVMInt32TypeInContext(ctx);
      r = L.LLVMGetUndef(t);
      for (unsigned k = 0; k < L.LLVMGetVectorSize(t); k++) {
        LRef idx = L.LLVMConstInt(i32, k, 0);
        r = L.LLVMBuildInsertElement(b, r, airc_cvt64(b, mod, L.LLVMBuildExtractElement(b, x, idx, ""), cv), idx, "");
      }
    }
    L.LLVMReplaceAllUsesWith(in, r);
    L.LLVMInstructionEraseFromParent(in);
    done++;
  }
  if (b) L.LLVMDisposeBuilder(b);
  for (LRef f = L.LLVMGetFirstFunction(mod), nf; f; f = nf) {  // the conversion declarations, once unused
    nf = L.LLVMGetNextFunction(f);
    if (L.LLVMIsDeclaration(f) && airc_cvt64_name(air_name(f)) >= 0 && !L.LLVMGetFirstUse(f)) L.LLVMDeleteFunction(f);
  }
  return done;
}

// Whether V (a texel offset) takes a value from outside the function's own arithmetic: an argument (a stage input,
// fsOverdrawHeatmap's viewport index), a load or a call. An offset built from constants and loop counters alone (phis
// of such values) is a constant for each iteration once 3802 unrolls the loop, as it does for the census's sampling
// loops (SceneKit, AvatarKit, Chess: 260 such functions compile); only the first kind is refused. 1: from outside;
// 0: constants and counters; -1: not followed to the end (left to 3802, as before).
static int airc_outside_value(LRef v, LRef *seen, int *ns) {
  if (L.LLVMIsConstant(v)) return 0;
  if (LC.LLVMIsAArgument(v)) return 1;
  if (!L.LLVMGetInstructionParent(v)) return -1;
  for (int k = 0; k < *ns; k++) if (seen[k] == v) return 0;
  if (*ns == 64) return -1;
  seen[(*ns)++] = v;
  int op = L.LLVMGetInstructionOpcode(v);
  if (op == OPC_LOAD) return 1;
  int n = L.LLVMGetNumOperands(v), r = 0;
  if (L.LLVMIsACallInst(v)) {  // arithmetic (air.convert, min, clamp ...) on its operands; anything else is from outside
    LRef c = L.LLVMGetCalledValue(v);
    const char *cn = c ? air_name(c) : "";
    if (!air_prefix(cn, "air.") || strstr(cn, "get_") || strstr(cn, "read") || strstr(cn, "sample") || strstr(cn, "gather") ||
        strstr(cn, "load") || strstr(cn, "atomic") || strstr(cn, "simd") || strstr(cn, "quad"))
      return 1;
    n = (int)L.LLVMGetNumArgOperands(v);
  }
  for (int k = 0; k < n && r <= 0; k++) {
    int x = airc_outside_value(L.LLVMGetOperand(v, (unsigned)k), seen, ns);
    if (x) r = x;
  }
  return r;
}
static int airc_unsupported(LRef mod) {
  if (airc_llvm()) return 0;
  int gfx = airc_graphics(mod);
  AIRC_EACH_INSTRUCTION(mod, f, bb, in, next) {
    LRef callee = L.LLVMIsACallInst(in) ? L.LLVMGetCalledValue(in) : NULL;
    if (callee && LC.LLVMIsAConstantExpr(callee) && LC.LLVMGetConstOpcode(callee) == OPC_BITCAST &&
        LC.LLVMIsAFunction(L.LLVMGetOperand(callee, 0))) {
      LRef ct = LC.LLVMGetCalledFunctionType(in), dt = L.LLVMGlobalGetValueType(L.LLVMGetOperand(callee, 0));
      unsigned n = L.LLVMCountParamTypes(ct), same = n == L.LLVMCountParamTypes(dt) && n <= 64;
      if (same) {
        LRef a[64], d[64]; L.LLVMGetParamTypes(ct, a); L.LLVMGetParamTypes(dt, d);
        for (unsigned k = 0; k < n && same; k++) same = a[k] == d[k];
      }
      if (!same) return air_refuse("a call through a function cast to another parameter list", air_name(L.LLVMGetOperand(callee, 0)));
    }
    unsigned coord, off;  // a run-time texel offset that airc_sample_offsets does not translate (see there)
    const char *snm = airc_offset_operands(in, &coord, &off);
    LRef seen[64]; int ns = 0;
    if (snm && off && !L.LLVMIsConstant(L.LLVMGetOperand(in, off)) && !airc_one_level_sampler(L.LLVMGetOperand(in, 1)) &&
        airc_outside_value(L.LLVMGetOperand(in, off), seen, &ns) > 0)
      return air_refuse("a texel offset known only at run time, with a sampler that is not a constexpr one reading a "
                        "single level: the HD 4000 sampler takes an offset only as an immediate, and with mipmaps the "
                        "level it counts texels in is the hardware's choice", air_name(f));
    if (gfx && L.LLVMGetInstructionOpcode(in) == OPC_LOAD && L.LLVMGetTypeKind(L.LLVMTypeOf(in)) == LK_POINTER && L.LLVMGetFirstUse(in) &&
        L.LLVMGetPointerAddressSpace(L.LLVMTypeOf(L.LLVMGetOperand(in, 0))) == 1)
      return air_refuse("a pointer loaded from device memory in a vertex or fragment function", air_name(f));
  }
  return 0;
}
// The translations above; the number of forms translated, logged.
static int airc_translate(int i, LRef mod) {
  if (airc_llvm()) return 0;
  int gfx = airc_graphics(mod), fx = airc_float_xchg(mod), at = airc_atomics(mod), nc = gfx ? airc_null_compares(mod) : 0;
  int us = airc_unaligned_stores(mod), so = airc_sample_offsets(mod), sh = gfx ? airc_shifts64(mod) : 0;
  int pv = gfx ? airc_private16(mod) : 0;
  int bi = airc_byte_store_inputs(mod);  // after airc_unaligned_stores, whose byte stores it covers too
  if (fx || at || nc || us || so || sh || pv || bi)
    say("[standin] #%d air: %d float exchange(s), %d atomic declaration(s) to the legacy form, %d constant null compare(s), "
        "%d unaligned float store(s), %d run-time sample offset(s), %d 64-bit shift(s) or conversion(s), "
        "%d private 16-bit table(s), %d fragment input byte store address(es) translated\n", i, fx, at, nc, us, so, sh, pv, bi);
  return fx + at + nc + us + so + sh + pv + bi;
}
