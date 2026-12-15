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
// A module with nothing to translate is passed on byte for byte. The rewritten module is verified and written with
// 32023's writer, in the input's bitcode wrapper.
//
// air_unresolved (after the downgrade, on 31001's module): 3802 links every `air.*` function a module declares from the
// Intel runtime (runtime.igil64.split; `air.a.b` is the block `air_a_b`), and a name the runtime lacks ends the process
// ("LLVM ERROR: undefined reference to `air_...()'"). The module's declarations are checked against the runtime's
// block names first; a missing one makes the request a failed compile that names it. A module 32023's reader cannot
// read is a failed compile too (3802's older reader ends the process on it: `bfloat`, which 31001 passes through).
// Host replay: every air.* declaration of the probe set's passing modules (114 names) is a runtime block. No runtime
// file: nothing is checked. A module that uses a simdgroup_matrix value other than through the runtime's
// simdgroup_matrix blocks is refused too (air_matrix_misuse).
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
  X(LRef, LLVMGetNextInstruction, (LRef)) X(int, LLVMGetInstructionOpcode, (LRef)) X(int, LLVMGetNumOperands, (LRef))
#define AIRP_DECL(r, n, a) r(*n) a;
static struct { AIRP_FUNCS(AIRP_DECL) } L;
enum { LK_STRUCT = 10, LK_POINTER = 12, LK_VECTOR = 13, VERIFY_RETURN = 2, FN_INDEX = ~0u };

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

// Texture types 31001 and 3802 cannot take at all: multisample arrays. 31001's AIR reader asserts on a 2d_ms_array
// read ("isRegular||isMultisample||isArray", the process ends) and 3802 cannot select a depth_2d_ms_array read, in
// 27's form and in the macOS 15 target's alike. A module that declares a function of such a texture is refused
// before the downgrade (air_refusal names it).
#define AIR_REFUSED (-2)
static char *gAirRefusal;
static char *air_refusal(void) { char *r = gAirRefusal; gAirRefusal = NULL; return r; }
static int air_unsupported(LRef mod) {
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f)) {
    const char *nm = air_name(f);
    if (!L.LLVMIsDeclaration(f) || !air_prefix(nm, "air.") || !strstr(nm, "_ms_array")) continue;
    free(gAirRefusal);
    if (asprintf(&gAirRefusal, "the HD 4000 compilers cannot take %s (a multisample array texture)", nm) < 0) gAirRefusal = NULL;
    return 1;
  }
  return 0;
}

// Pre-downgrade translation of module M (N bytes, as 27's request carries it). 1: *OUT (malloc'd, *ON bytes) is the
// translated module; 0: nothing to translate; -1: not translated (unreadable, or the result did not verify);
// AIR_REFUSED: a module the legacy compilers cannot take (air_unsupported), not to be sent.
static int air_rewrite(int i, const uint8_t *m, size_t n, uint8_t **out, size_t *on) {
  if (!air_on() || air_llvm()) return -1;
  LRef ctx = L.LLVMContextCreate(), mod = air_parse(ctx, m, n);
  if (!mod) { say("[standin] #%d air: module not readable by 32023's LLVM; not translated\n", i); L.LLVMContextDispose(ctx); return -1; }
  if (air_unsupported(mod)) {
    say("[standin] #%d air: %s: not sent to 31001\n", i, gAirRefusal ? gAirRefusal : "refused");
    L.LLVMDisposeModule(mod); L.LLVMContextDispose(ctx);
    return AIR_REFUSED;
  }
  int reads = 0, fences = 0, grads = 0, r = 0;
  LRef fs[256]; int nf = 0;
  for (LRef f = L.LLVMGetFirstFunction(mod); f && nf < 256; f = L.LLVMGetNextFunction(f)) fs[nf++] = f;
  for (int k = 0; k < nf; k++) {
    unsigned drop[2]; int nd = air_read_form(fs[k], drop);
    if (nd > 0 && !air_redeclare(mod, fs[k], drop, (unsigned)nd, NULL, 0, NULL, 0)) { reads++; continue; }
    if (air_compare_grad(mod, fs[k])) { grads++; continue; }
    if (air_fence_form(fs[k])) {
      LRef v = L.LLVMConstInt(L.LLVMInt1TypeInContext(ctx), 0, 0);
      if (!air_redeclare(mod, fs[k], NULL, 0, &v, 1, L.LLVMInt32TypeInContext(ctx), 0)) fences++;
    }
  }
  int logs = air_drop_logging(mod);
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
  if (reads || fences || logs || grads) {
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
          "declaration(s), %d os_log function(s) and call(s) translated (%zu -> %zu B)\n", i, reads, fences, grads, logs,
          n, *on);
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
// simdgroup_matrix values (<64 x T>, the whole 8x8 matrix) are held whole by every lane (the runtime's
// simdgroup_matrix blocks). A module may pass them only between those functions, phis and selects: anything else
// (thread_elements(): an element by index, which on Apple GPUs is the lane's own share) would compute another thing.
// Returns the first function that does, or NULL.
enum { OP_RET = 1, OP_CALL = 34, OP_PHI = 44, OP_SELECT = 45 };
static int air_is_matrix(LRef v) { LRef t = L.LLVMTypeOf(v); return L.LLVMGetTypeKind(t) == LK_VECTOR && L.LLVMGetVectorSize(t) == 64; }
static const char *air_matrix_misuse(LRef mod) {
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f))
    for (LRef bb = L.LLVMIsDeclaration(f) ? NULL : L.LLVMGetFirstBasicBlock(f); bb; bb = L.LLVMGetNextBasicBlock(bb))
      for (LRef in = L.LLVMGetFirstInstruction(bb); in; in = L.LLVMGetNextInstruction(in)) {
        int op = L.LLVMGetInstructionOpcode(in), n = L.LLVMGetNumOperands(in), m = air_is_matrix(in);
        for (int k = 0; k < n && !m; k++) m = air_is_matrix(L.LLVMGetOperand(in, (unsigned)k));
        if (!m || op == OP_PHI || op == OP_SELECT) continue;
        if (op == OP_CALL) {
          LRef callee = L.LLVMGetCalledValue(in);
          if (callee && air_prefix(air_name(callee), "air.simdgroup_matrix_8x8_")) continue;
        }
        return air_name(f);
      }
  return NULL;
}

// After the downgrade: the first `air.*` function module M declares and calls that the runtime has no block for, in
// WHY (malloc'd); 1 then, else 0.
static int air_unresolved(int i, const uint8_t *m, size_t n, char **why) {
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
    if (!air_prefix(nm, "air.") || !L.LLVMIsDeclaration(f) || !L.LLVMGetFirstUse(f)) continue;
    char u[256]; size_t k = 0;
    for (; nm[k] && k < sizeof u - 1; k++) u[k] = nm[k] == '.' ? '_' : nm[k];
    u[k] = 0;
    const char *key = u;
    if (bsearch(&key, gRtNames, gRtCount, sizeof *gRtNames, air_cmp)) continue;
    bad = 1;
    if (asprintf(why, "the HD 4000 compiler has no implementation of %s", nm) < 0) *why = NULL;
    say("[standin] #%d air: %s has no runtime block %s: not sent to 3802\n", i, nm, u);
  }
  const char *mf = bad ? NULL : air_matrix_misuse(mod);
  if (mf) {
    bad = 1;
    if (asprintf(why, "%s uses a simdgroup_matrix value element by element (thread_elements)", mf) < 0) *why = NULL;
    say("[standin] #%d air: %s uses a simdgroup_matrix value element by element: not sent to 3802\n", i, mf);
  }
  L.LLVMDisposeModule(mod); L.LLVMContextDispose(ctx);
  return bad;
}
