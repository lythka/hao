// Function pointers on the 3802 route, included by standin.c after airpass.c (it uses airpass.c's LLVM loader, parser
// and refusal text). OCLP's 3802 and its Intel backend have no indirect call; every function a pipeline can call
// through a pointer is known when the pipeline is compiled, so each indirect call becomes a call of a dispatcher that
// switches over those functions and calls the chosen one directly.
//
// What 27's Metal sends (MTLCompiler 32023's request writer, the same in 26B131 and 26C62; host replay, measured): a
// pipeline stage is one type-1 request whatever the device answers for supportsFunctionPointers. Its header lists
// the stage's MTLLinkedFunctions: words 36/37 count and offset of `functions` (visible functions: what function
// handles and visible function tables may name), words 40/41 of `privateFunctions` (bound by name only), each a
// 56-byte record {name offset, name size with its NUL, bitcode offset, bitcode size, end, 0, 32-byte hash}; each
// record's bitcode is a module holding that one function. The stage's own module calls a linked function directly by
// its name (`call @custom_fn`), takes one's address through a declaration `NAME.MTL_VISIBLE_FN_REF` (section
// air.externally_defined), and reads a visible_function_table (an opaque `%struct._visible_function_table_t
// addrspace(1)*`) with air.get_function_pointer_visible_function_table(table, i) (an i8* then called indirectly),
// air.get_size_visible_function_table, air.is_null_visible_function_table and air.get_null_visible_function_table.
//
// The translation (fnptr_lower, on 27's module, before airpass.c and the downgrade):
//   - every record's module is linked into the stage's module (32023's LLVMLinkModules2); a name the stage defines
//     itself is not linked again. The linked functions become internal. 31001 and 3802 then see one module with no
//     unresolved name: the function loader's own linked list (req7_link) is not used.
//   - each visible function (words 36/37) gets the index 1 + its place in the request's list; 0 is the null
//     function. A function pointer is its index (inttoptr), so `fp == nullptr` stays a null test.
//   - a visible function table is a device buffer of u32: [0] the table's size, [1 + i] entry i's index (0: none).
//     get_function_pointer(t, i) loads [1 + i]; get_size loads [0]; is_null compares the table pointer with null;
//     get_null is the null pointer. The shim (fnptr.m) makes the tables and function handles that hold these values.
//   - NAME.MTL_VISIBLE_FN_REF (how a stage names a linked function): a call of it calls NAME directly (visible or
//     private); any other use (an address taken) is NAME's index. NAME not linked: a failed compile with Metal's text
//     ("unresolved visible function reference: NAME") when the stage lists it among the references it needs
//     (!air.visible_function_references), else the null function (RenderBox's stitched fragments name a custom_blend
//     they do not list, and link only custom_fn); its address taken when it is only private is refused.
//   - every indirect call becomes a call of one dispatcher per function type: switch (index) { case k: return
//     visible_k(args...); } for the visible functions of exactly that type, and for any other index the type's zero
//     (calling a null or foreign entry is undefined in Metal).
//   - any other intrinsic on visible function tables is refused with its name (intersection function tables stay
//     airpass.c's ray-tracing refusal).
// The visible functions' names, in index order, go to the client in the reply (fnptr_reply): the shim maps a
// function handle's function to its index by name.
// HAO_STANDIN_FNPTR=0 turns the translation off (the request is then translated as before: linked functions only with
// HAO_STANDIN_LINK, and a failed compile for what stays unresolved).

#define FP_FUNCS(X) \
  X(int, LLVMLinkModules2, (LRef, LRef)) X(LRef, LLVMBuildSwitch, (LRef, LRef, LRef, unsigned)) \
  X(void, LLVMAddCase, (LRef, LRef, LRef)) X(LRef, LLVMAppendBasicBlockInContext, (LRef, LRef, const char *)) \
  X(void, LLVMPositionBuilderAtEnd, (LRef, LRef)) X(LRef, LLVMBuildRet, (LRef, LRef)) X(LRef, LLVMBuildRetVoid, (LRef)) \
  X(LRef, LLVMBuildIntToPtr, (LRef, LRef, LRef, const char *)) X(LRef, LLVMBuildPtrToInt, (LRef, LRef, LRef, const char *)) \
  X(LRef, LLVMBuildInBoundsGEP2, (LRef, LRef, LRef, LRef *, unsigned, const char *)) X(LRef, LLVMGetParam, (LRef, unsigned)) \
  X(LRef, LLVMIsAFunction, (LRef)) X(LRef, LLVMIsAInlineAsm, (LRef)) X(LRef, LLVMConstNull, (LRef)) \
  X(LRef, LLVMConstIntToPtr, (LRef, LRef)) X(LRef, LLVMInt64TypeInContext, (LRef)) \
  X(LRef, LLVMGetCalledFunctionType, (LRef)) X(LRef, LLVMVoidTypeInContext, (LRef)) X(LRef, LLVMBuildAdd, (LRef, LRef, LRef, const char *)) \
  X(unsigned, LLVMGetEnumAttributeKindForName, (const char *, size_t)) X(LRef, LLVMCreateEnumAttribute, (LRef, unsigned, uint64_t)) \
  X(LRef, LLVMIsAConstantExpr, (LRef)) X(int, LLVMGetConstOpcode, (LRef)) X(LRef, LLVMConstBitCast, (LRef, LRef)) \
  X(const char *, LLVMGetTarget, (LRef)) X(void, LLVMSetTarget, (LRef, const char *)) \
  X(const char *, LLVMGetDataLayoutStr, (LRef)) X(void, LLVMSetDataLayout, (LRef, const char *))
#define FP_DECL(r, nm, a) r(*nm) a;
static struct { FP_FUNCS(FP_DECL) } FP;
enum { FP_INTERNAL = 8, FP_INT_EQ = 32, FP_REC = 56, FP_MAX = 4096, FP_BITCAST = 41, FP_ASCAST = 60 };

static int fnptr_on(void) { const char *v = getenv("HAO_STANDIN_FNPTR"); return !v || strcmp(v, "0"); }
static int fnptr_llvm(void) {
  static int state;
  if (state) return state > 0 ? 0 : -1;
  state = -1;
  if (air_llvm()) return -1;
  char p[PATH_MAX]; snprintf(p, sizeof p, "%slibLLVM.dylib", env("HAO_GPUCOMPILER_32023", P32023LIBS));
  void *h = dlopen(p, RTLD_LAZY | RTLD_LOCAL);
  if (!h) return -1;
#define FP_SYM(r, nm, a) if (!(FP.nm = (r(*) a)dlsym(h, #nm))) { say("[standin] fnptr: %s lacks %s; off\n", p, #nm); return -1; }
  FP_FUNCS(FP_SYM)
  state = 1;
  return 0;
}

// The visible functions' names of the last translated request, for its reply (NUL-separated, in index order).
static char *gFpNames; static size_t gFpNamesLen; static unsigned gFpCount; static int gFpLinked;
static void fnptr_reset(void) { free(gFpNames); gFpNames = NULL; gFpNamesLen = 0; gFpCount = 0; gFpLinked = 0; }

// Records (words K, K+1) of 27's request D: 1 when every record checks (or there is none), with their count.
static int fnptr_records(const uint8_t *d, size_t dsz, unsigned k, uint32_t *count, uint32_t *at) {
  const uint32_t *w = (const uint32_t *)d;
  *count = w[k]; *at = w[k + 1];
  if (!*count) return 1;
  if (*count > FP_MAX || (uint64_t)*at + (uint64_t)*count * FP_REC > dsz) return 0;
  for (uint32_t j = 0; j < *count; j++) {
    uint32_t r[4]; memcpy(r, d + *at + (size_t)j * FP_REC, sizeof r);
    if (!r[1] || (uint64_t)r[0] + r[1] > dsz || (uint64_t)r[2] + r[3] > dsz || d[r[0] + r[1] - 1]) return 0;
  }
  return 1;
}
static const char *fnptr_rec_name(const uint8_t *d, uint32_t at, uint32_t j) {
  uint32_t r[1]; memcpy(r, d + at + (size_t)j * FP_REC, 4); return (const char *)d + r[0];
}
static int fnptr_refuse(const char *fmt, const char *a) {
  free(gAirRefusal);
  char what[400]; snprintf(what, sizeof what, fmt, a);
  if (asprintf(&gAirRefusal, "the HD 4000 compilers cannot take this pipeline's function pointers (%s)", what) < 0) gAirRefusal = NULL;
  return AIR_REFUSED;
}

// The dispatcher for function type FT over the visible functions VIS[0..NV) (index k + 1 each).
static LRef fnptr_dispatcher(LRef ctx, LRef mod, LRef ft, LRef *vis, unsigned nv, unsigned serial, unsigned *cases) {
  LRef i64 = FP.LLVMInt64TypeInContext(ctx), ret = L.LLVMGetReturnType(ft);
  unsigned np = L.LLVMCountParamTypes(ft);
  LRef *pt = malloc((np + 1) * sizeof *pt);
  pt[0] = i64; L.LLVMGetParamTypes(ft, pt + 1);
  char name[64]; snprintf(name, sizeof name, "__metal27_fnptr_dispatch_%u", serial);
  LRef dft = L.LLVMFunctionType(ret, pt, np + 1, 0), df = L.LLVMAddFunction(mod, name, dft);
  L.LLVMSetLinkage(df, FP_INTERNAL);
  unsigned ai = FP.LLVMGetEnumAttributeKindForName("alwaysinline", 12);
  if (ai) L.LLVMAddAttributeAtIndex(df, ~0u, FP.LLVMCreateEnumAttribute(ctx, ai, 0));
  LRef b = L.LLVMCreateBuilderInContext(ctx);
  LRef entry = FP.LLVMAppendBasicBlockInContext(ctx, df, "entry"), none = FP.LLVMAppendBasicBlockInContext(ctx, df, "none");
  FP.LLVMPositionBuilderAtEnd(b, entry);
  unsigned n = 0;
  for (unsigned k = 0; k < nv; k++) if (vis[k] && L.LLVMGlobalGetValueType(vis[k]) == ft) n++;
  LRef sw = FP.LLVMBuildSwitch(b, FP.LLVMGetParam(df, 0), none, n);
  LRef *args = malloc((np + 1) * sizeof *args);
  for (unsigned p = 0; p < np; p++) args[p] = FP.LLVMGetParam(df, p + 1);
  int isvoid = L.LLVMGetTypeKind(ret) == 0;  // LLVMVoidTypeKind
  for (unsigned k = 0; k < nv; k++) {
    if (!vis[k] || L.LLVMGlobalGetValueType(vis[k]) != ft) continue;
    LRef bb = FP.LLVMAppendBasicBlockInContext(ctx, df, "fn");
    FP.LLVMAddCase(sw, L.LLVMConstInt(i64, k + 1, 0), bb);
    FP.LLVMPositionBuilderAtEnd(b, bb);
    LRef c = L.LLVMBuildCall2(b, ft, vis[k], args, np, "");
    if (isvoid) FP.LLVMBuildRetVoid(b); else FP.LLVMBuildRet(b, c);
  }
  FP.LLVMPositionBuilderAtEnd(b, none);
  if (isvoid) FP.LLVMBuildRetVoid(b); else FP.LLVMBuildRet(b, FP.LLVMConstNull(ret));
  L.LLVMDisposeBuilder(b); free(args); free(pt);
  *cases = n;
  return df;
}

// Every call in MOD (defined functions only), collected first: the lowering adds and removes calls.
static int fnptr_all_calls(LRef mod, LRef **out) {
  int n = 0, cap = 64; LRef *c = malloc(cap * sizeof *c);
  for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f)) {
    if (L.LLVMIsDeclaration(f)) continue;
    for (LRef bb = L.LLVMGetFirstBasicBlock(f); bb; bb = L.LLVMGetNextBasicBlock(bb))
      for (LRef in = L.LLVMGetFirstInstruction(bb); in; in = L.LLVMGetNextInstruction(in)) {
        if (!L.LLVMIsACallInst(in)) continue;
        if (n == cap) c = realloc(c, (cap *= 2) * sizeof *c);
        c[n++] = in;
      }
  }
  *out = c; return n;
}

// The table intrinsics, each call replaced by loads from the table buffer (layout above).
static int fnptr_tables(LRef ctx, LRef mod, int *lowered) {
  LRef i32 = L.LLVMInt32TypeInContext(ctx), i64 = FP.LLVMInt64TypeInContext(ctx);
  LRef fs[512]; int nf = 0;
  for (LRef f = L.LLVMGetFirstFunction(mod); f && nf < 512; f = L.LLVMGetNextFunction(f))
    if (L.LLVMIsDeclaration(f) && strstr(air_name(f), "visible_function_table") && air_prefix(air_name(f), "air.")) fs[nf++] = f;
  for (int k = 0; k < nf; k++) {
    const char *nm = air_name(fs[k]);
    int get = !strcmp(nm, "air.get_function_pointer_visible_function_table"), size = !strcmp(nm, "air.get_size_visible_function_table");
    int isnull = !strcmp(nm, "air.is_null_visible_function_table"), null = !strcmp(nm, "air.get_null_visible_function_table");
    if (!get && !size && !isnull && !null) return fnptr_refuse("%s", nm);
    LRef *calls; int nc = air_calls(fs[k], &calls);
    if (nc < 0) return fnptr_refuse("%s used other than by a call", nm);
    LRef b = L.LLVMCreateBuilderInContext(ctx);
    for (int c = 0; c < nc; c++) {
      LRef call = calls[c], v;
      L.LLVMPositionBuilderBefore(b, call);
      if (null) v = FP.LLVMConstNull(L.LLVMGetReturnType(L.LLVMGlobalGetValueType(fs[k])));
      else {
        LRef t = L.LLVMGetOperand(call, 0);
        if (isnull) v = L.LLVMBuildICmp(b, FP_INT_EQ, t, FP.LLVMConstNull(L.LLVMTypeOf(t)), "");
        else {
          LRef p = L.LLVMBuildBitCast(b, t, L.LLVMPointerType(i32, L.LLVMGetPointerAddressSpace(L.LLVMTypeOf(t))), "");
          LRef at = L.LLVMConstInt(i64, 0, 0);
          if (get) at = FP.LLVMBuildAdd(b, L.LLVMBuildZExt(b, L.LLVMGetOperand(call, 1), i64, ""), L.LLVMConstInt(i64, 1, 0), "");
          LRef e = FP.LLVMBuildInBoundsGEP2(b, i32, p, &at, 1, "");
          LRef ld = L.LLVMBuildLoad2(b, i32, e, "");
          L.LLVMSetAlignment(ld, 4);
          v = get ? FP.LLVMBuildIntToPtr(b, L.LLVMBuildZExt(b, ld, i64, ""), L.LLVMTypeOf(call), "") : ld;
        }
      }
      L.LLVMReplaceAllUsesWith(call, v);
      L.LLVMInstructionEraseFromParent(call);
      (*lowered)++;
    }
    L.LLVMDisposeBuilder(b); free(calls);
    L.LLVMDeleteFunction(fs[k]);
  }
  return 0;
}

// A direct call through a cast of a function whose parameter list differs from the call's only in pointer types of
// the same address space (and whose return type is the call's): after linking, a record's struct types that differ
// from the stage's in what their pointers point to (a library and its client built against different versions of
// the same header: VFX's system_treatment_parameters) stay two types, and the linker calls the definition through a
// cast. Each such call becomes a direct call with those pointer arguments cast to the parameters' types: the same
// addresses, read by the callee with its own types, as the cast call does on Apple's compilers. 3802's IGIL ends the
// process on a call through a function cast (airpass.c refuses those that remain). Returns the number rewritten.
static int fnptr_direct_calls(LRef ctx, LRef mod) {
  LRef *calls; int nc = fnptr_all_calls(mod, &calls), done = 0;
  LRef b = L.LLVMCreateBuilderInContext(ctx);
  for (int c = 0; c < nc; c++) {
    LRef cv = L.LLVMGetCalledValue(calls[c]);
    if (!FP.LLVMIsAConstantExpr(cv) || FP.LLVMGetConstOpcode(cv) != FP_BITCAST || !FP.LLVMIsAFunction(L.LLVMGetOperand(cv, 0)))
      continue;
    LRef fn = L.LLVMGetOperand(cv, 0), ct = FP.LLVMGetCalledFunctionType(calls[c]), dt = L.LLVMGlobalGetValueType(fn);
    unsigned n = L.LLVMCountParamTypes(ct);
    if (n != L.LLVMCountParamTypes(dt) || n > 64 || L.LLVMIsFunctionVarArg(ct) || L.LLVMIsFunctionVarArg(dt) ||
        L.LLVMGetReturnType(ct) != L.LLVMGetReturnType(dt) || L.LLVMGetNumArgOperands(calls[c]) != n) continue;
    LRef a[64], d[64], args[64]; L.LLVMGetParamTypes(ct, a); L.LLVMGetParamTypes(dt, d);
    int ok = 1;
    for (unsigned k = 0; k < n && ok; k++)
      ok = a[k] == d[k] || (L.LLVMGetTypeKind(a[k]) == LK_POINTER && L.LLVMGetTypeKind(d[k]) == LK_POINTER &&
                            L.LLVMGetPointerAddressSpace(a[k]) == L.LLVMGetPointerAddressSpace(d[k]));
    if (!ok) continue;
    L.LLVMPositionBuilderBefore(b, calls[c]);
    for (unsigned k = 0; k < n; k++) {
      args[k] = L.LLVMGetOperand(calls[c], k);
      if (a[k] != d[k]) args[k] = L.LLVMBuildBitCast(b, args[k], d[k], "");
    }
    LRef call = L.LLVMBuildCall2(b, dt, fn, args, n, "");
    L.LLVMSetTailCall(call, L.LLVMIsTailCall(calls[c]));
    L.LLVMSetInstructionCallConv(call, L.LLVMGetInstructionCallConv(calls[c]));
    for (unsigned k = 0; k <= n; k++) air_copy_attrs(calls[c], call, k, k, 1);
    air_copy_attrs(calls[c], call, FN_INDEX, FN_INDEX, 1);
    if (L.LLVMGetTypeKind(L.LLVMTypeOf(calls[c])) != 0) L.LLVMReplaceAllUsesWith(calls[c], call);
    L.LLVMInstructionEraseFromParent(calls[c]);
    done++;
  }
  L.LLVMDisposeBuilder(b); free(calls);
  return done;
}
// Named lists that describe the module itself (AIR version, language version, compiler, options, source): linking appends
// each linked module's entries after the stage's own; only the stage's own count (gFpOwn, before linking) is kept
static const char *const kFpOwn[] = {"air.version", "air.language_version", "llvm.ident", "air.compile_options",
                                     "air.source_file_name"};
enum { FP_OWN = sizeof kFpOwn / sizeof *kFpOwn };
static unsigned gFpOwn[FP_OWN];
static int fnptr_own_list(const char *ln) {
  for (int i = 0; i < FP_OWN; i++) {
    size_t l = strlen(kFpOwn[i]);
    if (ln[0] == '!' && !strncmp(ln + 1, kFpOwn[i], l) && !strncmp(ln + 1 + l, " = !{", 5)) return i;
  }
  return -1;
}
// A visible_function_table argument (stage metadata `air.visible_function_table`) becomes the buffer it is here: the
// opaque `%struct._visible_function_table_t` gets the body { i32 } and the argument's metadata that of a read-only
// device `uint` buffer at the same location index, so 31001, 3802 and the driver bind it as a buffer (the encoder's
// setVisibleFunctionTable:atBufferIndex: sets the table's buffer there; fnptr.m). Done on the module's text (32023's
// C API cannot replace a metadata node's operand), parsed again in a new context. The named lists
// air.visible_function_references and air.visible go: every linked function is now defined in the module. 1: done;
// -1: a form not understood (refused).
static int fnptr_text(int i, LRef *ctx, LRef *mod, int *args) {
  char *text = L.LLVMPrintModuleToString(*mod);
  if (!text) return -1;
  static const char kArg[] = "!\"air.visible_function_table\"", kRead[] = "!\"air.read\"",
                    kName[] = "!\"air.arg_type_name\", !\"visible_function_table\"";

  air_sb out = {0}; int r = 1;
  for (const char *ln = text; *ln;) {
    const char *nl = strchr(ln, '\n'), *le = nl ? nl + 1 : ln + strlen(ln);
    size_t len = (size_t)(le - ln);
    const char *a = memmem(ln, len, kArg, sizeof kArg - 1);
    if (!strncmp(ln, "!air.visible_function_references = ", 35) || !strncmp(ln, "!air.visible = ", 15)) {
      // the stage's references to linked functions and the linked functions' own entries: all resolved here (31001's
      // loader does not finish on a reference whose function is defined)
    } else if (fnptr_own_list(ln) >= 0 && gFpOwn[fnptr_own_list(ln)]) {
      // the stage's own entries: a linked function built for another AIR version would give the module two versions
      const char *c = ln, *close = memchr(ln, '}', len);
      for (unsigned k = 0; c && close && c < close && k < gFpOwn[fnptr_own_list(ln)]; k++) c = memchr(c + 1, ',', (size_t)(close - c - 1));
      if (c && close && c < close) { sb_add(&out, ln, (size_t)(c - ln)); sb_add(&out, close, (size_t)(le - close)); }
      else sb_add(&out, ln, len);
    } else if (!strncmp(ln, "%struct._visible_function_table_t", 33) && memmem(ln, len, " = type opaque", 14)) {
      const char *eq = memmem(ln, len, " = type opaque", 14);
      sb_add(&out, ln, (size_t)(eq - ln)); sb_str(&out, " = type { i32 }"); sb_add(&out, eq + 14, (size_t)(le - eq - 14));
    } else if (*ln == '!' && a) {
      const char *rd = memmem(a, (size_t)(le - a), kRead, sizeof kRead - 1), *nm = memmem(a, (size_t)(le - a), kName, sizeof kName - 1);
      if (!rd || !nm || nm < rd || (rd[sizeof kRead - 1] != ',' && rd[sizeof kRead - 1] != '}')) { r = -1; break; }
      sb_add(&out, ln, (size_t)(a - ln)); sb_str(&out, "!\"air.buffer\"");
      sb_add(&out, a + sizeof kArg - 1, (size_t)(rd + sizeof kRead - 1 - (a + sizeof kArg - 1)));
      sb_str(&out, ", !\"air.address_space\", i32 1, !\"air.arg_type_size\", i32 4, !\"air.arg_type_align_size\", i32 4");
      sb_add(&out, rd + sizeof kRead - 1, (size_t)(nm - (rd + sizeof kRead - 1)));
      sb_str(&out, "!\"air.arg_type_name\", !\"uint\"");
      sb_add(&out, nm + sizeof kName - 1, (size_t)(le - nm - (sizeof kName - 1)));
      (*args)++;
    } else sb_add(&out, ln, len);
    ln = le;
  }
  L.LLVMDisposeMessage(text);
  if (r < 0) { free(out.p); return -1; }
  LRef nctx = L.LLVMContextCreate(), nmod = NULL; char *msg = NULL;
  L.LLVMContextSetDiagnosticHandler(nctx, air_diag, NULL);
  LRef buf = L.LLVMCreateMemoryBufferWithMemoryRangeCopy(out.p, out.n, "air");
  free(out.p);
  if (!buf || L.LLVMParseIRInContext(nctx, buf, &nmod, &msg)) {
    say("[standin] #%d fnptr: the rewritten text does not parse (%.200s)\n", i, msg ? msg : "");
    if (msg) L.LLVMDisposeMessage(msg);
    L.LLVMContextDispose(nctx);
    return -1;
  }
  L.LLVMDisposeModule(*mod); L.LLVMContextDispose(*ctx);
  *mod = nmod; *ctx = nctx;
  return 1;
}

// Whether NAME is among the stage's !air.visible_function_references (each {"air.visible_function_reference", the
// reference, NAME}): the functions it needs linked
static int fnptr_listed(LRef mod, const char *name) {
  unsigned n = L.LLVMGetNamedMetadataNumOperands(mod, "air.visible_function_references");
  if (!n || n > 65536) return 0;
  LRef *ops = malloc(n * sizeof *ops); int hit = 0;
  L.LLVMGetNamedMetadataOperands(mod, "air.visible_function_references", ops);
  for (unsigned k = 0; k < n && !hit; k++) {
    unsigned m = L.LLVMGetMDNodeNumOperands(ops[k]);
    if (m < 3 || m > 16) continue;
    LRef v[16]; L.LLVMGetMDNodeOperands(ops[k], v);
    unsigned len = 0; const char *s = v[2] ? L.LLVMGetMDString(v[2], &len) : NULL;
    hit = s && len == strlen(name) && !memcmp(s, name, len);
  }
  free(ops);
  return hit;
}
// 27's request D (type 1 or 10, 27's header) whose stage module is M (N bytes): the module with its linked functions
// linked in and its function pointers lowered (*OUT, malloc'd, *ON bytes): 1; 0 when there is nothing to do (no linked
// function, no table, no function reference); -1 when it was not translated (the request goes on as before);
// AIR_REFUSED with gAirRefusal set.
static int fnptr_lower(int i, const uint8_t *d, size_t dsz, const uint8_t *m, size_t n, uint8_t **out, size_t *on) {
  fnptr_reset();
  const uint32_t *w = (const uint32_t *)d;
  if (!fnptr_on() || dsz < HDR27 || w[W_HEADER] != HDR27) return 0;
  uint32_t nv, va, np, pa;
  if (!fnptr_records(d, dsz, W27_VISIBLE, &nv, &va) || !fnptr_records(d, dsz, W27_LINKED, &np, &pa)) return -1;
  if (!nv && !np && !memmem(m, n, "visible_function_table", 22) && !memmem(m, n, "MTL_VISIBLE_FN_REF", 18)) return 0;
  if (fnptr_llvm()) return -1;
  LRef ctx = L.LLVMContextCreate(), mod = air_parse(ctx, m, n);
  if (!mod) { L.LLVMContextDispose(ctx); return -1; }
  int r = 0, linked = 0, tables = 0, refs = 0, indirect = 0, dispatchers = 0, nulls = 0;
  for (int k = 0; k < FP_OWN; k++) gFpOwn[k] = L.LLVMGetNamedMetadataNumOperands(mod, kFpOwn[k]);
  // the stage's target: the linker takes a linked module's triple over it (a function built for another platform or
  // AIR version: VFX's iOS-on-Mac library linked into a macOS 13 stage gave the stage air64_v28-apple-ios26.0.0-macabi)
  char *triple = strdup(FP.LLVMGetTarget(mod) ?: ""), *layout = strdup(FP.LLVMGetDataLayoutStr(mod) ?: "");
  LRef *vis = calloc(nv + 1, sizeof *vis);
  char **lnames = calloc(nv + np + 1, sizeof *lnames); unsigned nl = 0;
  for (uint32_t j = 0; j < nv + np && !r; j++) {
    int isvis = j < nv; uint32_t at = isvis ? va : pa, k = isvis ? j : j - nv;
    const char *name = fnptr_rec_name(d, at, k);
    LRef have = L.LLVMGetNamedFunction(mod, name);
    if (have && !L.LLVMIsDeclaration(have)) continue;  // the stage defines it itself
    uint32_t rec[4]; memcpy(rec, d + at + (size_t)k * FP_REC, sizeof rec);
    LRef lm = air_parse(ctx, d + rec[2], rec[3]);
    if (!lm) { r = fnptr_refuse("linked function %s is not readable", name); break; }
    // A stage that only calls NAME (through NAME.MTL_VISIBLE_FN_REF, declared with the stage's own struct types): the
    // record's definition is linked under the reference's name, so the linker pairs the two and maps the record's
    // struct types onto the stage's where they have the same body (an opaque one of the stage takes the record's
    // body). Linked under its own name, the record's types stay apart from the stage's (another type of the same
    // name in the stage blocks the match by name) and the call goes through a function cast.
    char ref[600]; snprintf(ref, sizeof ref, "%s.MTL_VISIBLE_FN_REF", name);
    LRef rf = have ? NULL : L.LLVMGetNamedFunction(mod, ref), lf = L.LLVMGetNamedFunction(lm, name), *rc;
    int byref = rf && lf && L.LLVMIsDeclaration(rf) && !L.LLVMIsDeclaration(lf) && air_calls(rf, &rc) >= 0;
    if (byref) { free(rc); L.LLVMSetValueName2(lf, ref, strlen(ref)); }
    if (FP.LLVMLinkModules2(mod, lm)) { r = fnptr_refuse("linked function %s could not be linked", name); break; }
    if (byref && (rf = L.LLVMGetNamedFunction(mod, ref)) && !L.LLVMIsDeclaration(rf)) {
      L.LLVMSetValueName2(rf, name, strlen(name));
      refs++;
      say("[standin] #%d fnptr: %s linked under its reference's name\n", i, name);
    }
    lnames[nl++] = strdup(name); linked++;
  }
  FP.LLVMSetTarget(mod, triple); FP.LLVMSetDataLayout(mod, layout); free(triple); free(layout);
  for (uint32_t j = 0; j < nv && !r; j++) {
    const char *name = fnptr_rec_name(d, va, j);
    vis[j] = L.LLVMGetNamedFunction(mod, name);
    if (!vis[j] || L.LLVMIsDeclaration(vis[j])) r = fnptr_refuse("visible function %s has no body", name);
  }
  // NAME.MTL_VISIBLE_FN_REF: called, NAME itself (a visible or private linked function, bound by name); any other use
  // (an address taken), NAME's index, which only a visible function has
  LRef i64 = FP.LLVMInt64TypeInContext(ctx);
  for (LRef f = L.LLVMGetFirstFunction(mod), nx; f && !r; f = nx) {
    nx = L.LLVMGetNextFunction(f);
    const char *nm = air_name(f), *sfx = strstr(nm, ".MTL_VISIBLE_FN_REF");
    if (!sfx || sfx[19] || !L.LLVMIsDeclaration(f)) continue;
    char base[512]; snprintf(base, sizeof base, "%.*s", (int)(sfx - nm), nm);
    LRef def = L.LLVMGetNamedFunction(mod, base);
    if (def && L.LLVMIsDeclaration(def)) def = NULL;
    uint32_t j = 0;
    for (; j < nv; j++) if (!strcmp(fnptr_rec_name(d, va, j), base)) break;
    LRef *calls; int nc = air_calls(f, &calls);
    if (nc >= 0) free(calls);
    if (nc >= 0 && def) {  // only called: the definition (a cast when the declared type differs)
      LRef v = L.LLVMTypeOf(def) == L.LLVMTypeOf(f) ? def : FP.LLVMConstBitCast(def, L.LLVMTypeOf(f));
      L.LLVMReplaceAllUsesWith(f, v);
    } else if (j < nv) L.LLVMReplaceAllUsesWith(f, FP.LLVMConstIntToPtr(L.LLVMConstInt(i64, j + 1, 0), L.LLVMTypeOf(f)));
    else if (def) { r = fnptr_refuse("%s is used as a function pointer but is not a visible linked function", base); break; }
    else if (!fnptr_listed(mod, base)) {  // not linked and not among the references the stage needs: the null function
      L.LLVMReplaceAllUsesWith(f, FP.LLVMConstNull(L.LLVMTypeOf(f)));
      say("[standin] #%d fnptr: %s not linked and not listed among the stage's references: null\n", i, base);
      nulls++;
    } else {  // listed and not linked: what Metal answers (31001's text, as before)
      free(gAirRefusal);
      if (asprintf(&gAirRefusal, "unresolved visible function reference: %s", base) < 0) gAirRefusal = NULL;
      say("[standin] #%d fnptr: unresolved visible function reference: %s\n", i, base);
      r = AIR_REFUSED; break;
    }
    L.LLVMDeleteFunction(f);
    refs++;
  }
  int direct = r ? 0 : fnptr_direct_calls(ctx, mod);
  if (direct) say("[standin] #%d fnptr: %d call(s) through a cast of a linked function made direct (pointer arguments cast)\n", i, direct);
  if (!r) r = fnptr_tables(ctx, mod, &tables);
  // indirect calls -> dispatchers, one per function type
  if (!r) {
    LRef *calls; int nc = fnptr_all_calls(mod, &calls);
    LRef dt[64], df[64]; unsigned nd = 0;
    LRef b = L.LLVMCreateBuilderInContext(ctx);
    for (int c = 0; c < nc && !r; c++) {
      LRef cv = L.LLVMGetCalledValue(calls[c]);
      if (FP.LLVMIsAFunction(cv) || FP.LLVMIsAInlineAsm(cv)) continue;
      if (FP.LLVMIsAConstantExpr(cv) && (FP.LLVMGetConstOpcode(cv) == FP_BITCAST || FP.LLVMGetConstOpcode(cv) == FP_ASCAST) &&
          FP.LLVMIsAFunction(L.LLVMGetOperand(cv, 0))) continue;  // a direct call through a cast
      LRef ft = FP.LLVMGetCalledFunctionType(calls[c]), disp = NULL;
      for (unsigned k = 0; k < nd; k++) if (dt[k] == ft) disp = df[k];
      if (!disp) {
        if (nd == 64) { r = fnptr_refuse("%s", "more than 64 function types called through pointers"); break; }
        unsigned cases;
        disp = fnptr_dispatcher(ctx, mod, ft, vis, nv, nd, &cases);
        say("[standin] #%d fnptr: dispatcher %u over %u of %u visible function(s)\n", i, nd, cases, nv);
        dt[nd] = ft; df[nd++] = disp; dispatchers++;
      }
      unsigned na = L.LLVMGetNumArgOperands(calls[c]);
      LRef *args = malloc((na + 1) * sizeof *args);
      L.LLVMPositionBuilderBefore(b, calls[c]);
      args[0] = FP.LLVMBuildPtrToInt(b, cv, i64, "");
      for (unsigned a = 0; a < na; a++) args[a + 1] = L.LLVMGetOperand(calls[c], a);
      LRef nc2 = L.LLVMBuildCall2(b, L.LLVMGlobalGetValueType(disp), disp, args, na + 1, "");
      free(args);
      if (L.LLVMGetTypeKind(L.LLVMTypeOf(calls[c])) != 0) L.LLVMReplaceAllUsesWith(calls[c], nc2);
      L.LLVMInstructionEraseFromParent(calls[c]);
      indirect++;
    }
    L.LLVMDisposeBuilder(b); free(calls);
  }
  if (!r) for (unsigned k = 0; k < nl; k++) {  // linked functions: internal to the stage now
    LRef f = L.LLVMGetNamedFunction(mod, lnames[k]);
    if (f && !L.LLVMIsDeclaration(f)) L.LLVMSetLinkage(f, FP_INTERNAL);
  }
  int targs = 0;
  if (!r && fnptr_text(i, &ctx, &mod, &targs) < 0) r = fnptr_refuse("%s", "a visible_function_table argument it cannot read");
  if (!r) {
    char *msg = NULL;
    if (L.LLVMVerifyModule(mod, VERIFY_RETURN, &msg)) {
      say("[standin] #%d fnptr: translated module does not verify (%.300s)\n", i, msg ? msg : "");
      r = fnptr_refuse("the translated module does not verify: %.200s", msg ? msg : "");
    } else {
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
      r = 1;
      gFpLinked = 1;
      size_t len = 0;
      for (uint32_t j = 0; j < nv; j++) len += strlen(fnptr_rec_name(d, va, j)) + 1;
      gFpNames = malloc(len + 1); gFpNamesLen = len; gFpCount = nv;
      for (uint32_t j = 0, p = 0; j < nv; j++) { const char *s = fnptr_rec_name(d, va, j); size_t l = strlen(s) + 1; memcpy(gFpNames + p, s, l); p += l; }
      say("[standin] #%d fnptr: %d linked function(s) (%u visible, %u private), %d table call(s), %d function reference(s), "
          "%d indirect call(s) through %d dispatcher(s), %d table argument(s), %d null reference(s) (%zu -> %zu B)\n", i,
          linked, nv, np, tables, refs, indirect, dispatchers, targs, nulls, n, *on);
    }
    if (msg) L.LLVMDisposeMessage(msg);
  }
  if (r == AIR_REFUSED) say("[standin] #%d fnptr: %s\n", i, gAirRefusal ? gAirRefusal : "refused");
  for (unsigned k = 0; k < nl; k++) free(lnames[k]);
  free(lnames); free(vis);
  L.LLVMDisposeModule(mod); L.LLVMContextDispose(ctx);
  return r;
}

// The visible functions' names for the client, in the reply's driver section (type 0) after the kernel binary, before
// the threadgroup-limit trailer when there is one (airpass.c, always the last 16 bytes): the names, NUL-terminated,
// in index order, padded to 4, then "HAOFNIDX", u32 the trailer's whole size, u32 the count. The driver decodes the
// binary by its own offsets (as for the limit trailer). Returns the new reply (malloc'd) or NULL.
#define FNPTR_MAGIC "HAOFNIDX"
static uint8_t *fnptr_reply(int i, const uint8_t *r, size_t rs, size_t *os) {
  if (!gFpCount || rs < 8) return NULL;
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
  size_t tl = ((gFpNamesLen + 3) & ~(size_t)3) + 16;
  size_t old_end = (sec + 16 + size + 7) & ~(size_t)7, nsize = size + tl, new_end = (sec + 16 + nsize + 7) & ~(size_t)7;
  if (old_end > rs) old_end = rs;
  *os = new_end + (rs - old_end);
  uint8_t *o = calloc(1, *os), *t = o + sec + 16 + size;
  memcpy(o, r, sec + 16 + size);
  memcpy(t, gFpNames, gFpNamesLen);
  uint32_t f[2] = {(uint32_t)tl, gFpCount};
  memcpy(t + tl - 16, FNPTR_MAGIC, 8); memcpy(t + tl - 8, f, 8);
  memcpy(o + sec + 8, &nsize, 8);
  memcpy(o + new_end, r + old_end, rs - old_end);
  say("[standin] #%d fnptr: %u visible function name(s) carried in the reply (%zu -> %zu B)\n", i, gFpCount, rs, *os);
  return o;
}
