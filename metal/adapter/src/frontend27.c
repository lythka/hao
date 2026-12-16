// Source requests through 27's own frontend (included by standin.c, after replycache.c). Off by default.
//
// A plugin-less source request (type 13 MTLBuildLibraryFromSourceToArchive, type 3 MTLBuildLibraryFromSource) goes
// to OCLP's 31001 frontend on the 3802 route (translate13). 31001 knows the Metal language up to 3.0, so a source that
// asks for a newer version is compiled as metal3.0: `__METAL_VERSION__` reads 300 where the client asked for 410, and
// the source takes other branches than it does on any other Mac, or fails on what 3.1 added (bfloat). With the switch
// on, such a request goes to macOS 27's own MTLCompiler instead (MTLCompilerOS.dylib, the native route's file) with
// 27's own bytes (fe27_request: precise fp32 functions keep fast math off, as on the legacy route): its frontend
// keeps the version, dialect, options, definitions, includes, module cache and diagnostics as asked, and its reply is
// 27's own (a library of 27's AIR). 27's Metal then sends each pipeline stage of that library as a type-1 request,
// which the 3802 route serves as before (airpass.c, fnptr.c, the 31001 downgrade, 3802 and the Intel plugin): the AIR
// translation runs on what the frontend produced. A request the legacy
// frontend already compiles with its own meaning stays on the legacy route:
//   native ("frontend27"): the source asks for -std=metalM.N / macos-metalM.N / ios-metalM.N above 3.0 (31001 would
//     lower it), or -fmetal-rtz-fp-conversion (31001 has no spelling for it and would drop it);
//   legacy: everything else (versions up to 3.0, the dialects 31001 knows), translated as before.
// A request routed native is never sent to 31001 afterwards: its failure (27's own diagnostics) is the answer, so no
// version is lowered because a retry compiles. When 27's compiler cannot be loaded the request is a failed compile
// that says so. Every request logs its route ("[standin] #N type 13 route frontend27|legacy: why"; dump log; unified
// log on the installed build).
// Switch: HAO_STANDIN_FRONTEND27=1 (=all: every source request native, for A/B), or the root-owned switch file
// /private/var/db/hao/metal27-frontend27 (a compiler service gets no client environment). It is part of the
// reply-cache key (frontend27_stamp). HAO_MTLCOMPILER_NATIVE moves 27's compiler (as native.c); HAO_FE_MODULE_CACHE
// moves the module cache (test harness, as translate13).
#ifndef FE27_PATH
#define FE27_PATH "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/%s/Libraries/MTLCompilerOS.dylib"
#endif

// 0 off, 1 on, 2 every source request native ("all": A/B and tests; the legacy route never takes one). Unset and
// without the switch file: HAO_STANDIN_FRONTEND27_DEFAULT (a build flag, 0; a test build for a harness that passes
// no environment of its own, the census, sets 1).
#ifndef HAO_STANDIN_FRONTEND27_DEFAULT
#define HAO_STANDIN_FRONTEND27_DEFAULT 0
#endif
static int frontend27_on(void) {
  static int v = -1;  // racing first calls compute and store the same value
  if (__atomic_load_n(&v, __ATOMIC_RELAXED) < 0) { const char *e = getenv("HAO_STANDIN_FRONTEND27");
    __atomic_store_n(&v, e && !strcmp(e, "all") ? 2 : e && *e ? !strcmp(e, "1")
                         : hao_rc_flag("frontend27") || HAO_STANDIN_FRONTEND27_DEFAULT, __ATOMIC_RELAXED); }
  return __atomic_load_n(&v, __ATOMIC_RELAXED);
}
// The reply-cache key's switch list (standin.c key_switches): named only when not the default, so a key made with
// the switch off is the key the stand-in made before this file existed (the seed's switch list, replyseed.py SWITCHES)
static void frontend27_stamp(char *sw, size_t n) {
  size_t l = strlen(sw);
  const char *b = getenv("HAO_STANDIN_FRONTEND27_BINDS");
  if (frontend27_on() && l < n) l += (size_t)snprintf(sw + l, n - l, " frontend27=%d", frontend27_on());
  if (b && !strcmp(b, "0") && l < n) snprintf(sw + l, n - l, " frontend27_binds=0");
}

// The source request's options: *O and *ON (without the NUL), *OO their offset; 0 when the layout is not type 13's
// (translate13's reading: u64 source size, u64 options size, source, padding to 4 or 8, options, NUL)
static int fe27_options(const uint8_t *r, size_t sz, const char **o, size_t *on, size_t *oo) {
  uint64_t sl = 0, ol = 0;
  if (sz < 16) return 0;
  memcpy(&sl, r, 8); memcpy(&ol, r + 8, 8); ol &= 0xffffffffull;
  if (sl > sz || ol > sz || !ol) return 0;
  size_t a8 = (16 + sl + 7) & ~(size_t)7, a4 = (16 + sl + 3) & ~(size_t)3;
  *oo = a8 + ol == sz ? a8 : a4 + ol == sz ? a4 : 0;
  if (!*oo || r[sz - 1]) return 0;
  *o = (const char *)r + *oo; *on = ol - 1;
  return 1;
}
// -std=<dialect>M.N with M.N above 3.0 (metal, macos-metal, ios-metal): 1 and the version text in FROM
static int fe27_std_above_30(const char *t, size_t n, char *from, size_t fn) {
  static const char *const dialects[] = {"-std=metal", "-std=macos-metal", "-std=ios-metal"};
  for (size_t k = 0; k < sizeof dialects / sizeof dialects[0]; k++) {
    size_t kl = strlen(dialects[k]);
    if (n < kl + 3 || memcmp(t, dialects[k], kl)) continue;
    const char *v = t + kl; size_t vn = n - kl;
    unsigned maj = 0, min = 0; size_t p = 0;
    while (p < vn && v[p] >= '0' && v[p] <= '9') maj = maj * 10 + (unsigned)(v[p++] - '0');
    if (!p || p >= vn || v[p] != '.') return 0;
    size_t q = ++p;
    while (p < vn && v[p] >= '0' && v[p] <= '9') min = min * 10 + (unsigned)(v[p++] - '0');
    if (p == q || p != vn) return 0;
    if (maj < 3 || (maj == 3 && min == 0)) return 0;
    snprintf(from, fn, "%.*s", (int)(n - 5), t + 5);
    return 1;
  }
  return 0;
}
// The route of a source request: 1 native (WHY says which option), 0 legacy
static int frontend27_route(const uint8_t *r, size_t sz, char *why, size_t wn) {
  const char *o; size_t on, oo;
  if (!fe27_options(r, sz, &o, &on, &oo)) { snprintf(why, wn, "layout not recognized"); return 0; }
  int native = 0; char from[32];
  for (size_t at = 0, len; next_arg(o, on, &at, &len); at += len) {
    if (fe27_std_above_30(o + at, len, from, sizeof from)) {
      snprintf(why, wn, "the source asks for %s (31001 knows up to metal3.0)", from); native = 1; break; }
    if (!opt_cmp(o + at, len, "-fmetal-rtz-fp-conversion")) {
      snprintf(why, wn, "-fmetal-rtz-fp-conversion (31001 has no spelling for it)"); native = 1; break; }
  }
  if (!native && frontend27_on() == 2) {
    snprintf(why, wn, "every source request (HAO_STANDIN_FRONTEND27=all)"); native = 1; }
  if (!native) snprintf(why, wn, "31001 compiles it with the meaning asked for");
  return native;
}

// Weak definitions. dyld binds a weak name to the first loaded image that exports it. OCLP's 3802 and 31001 libLLVMs
// define many LLVM names for their own, older layouts; 27's compiler and its frontend library
// (libGPUCompilerImplLazy.dylib) are files on disk, not shared-cache images, so their weak references were bound into
// whichever OCLP compiler came first, and 27's frontend faulted (host replay, each of the 9 captured source requests:
// in llvm::StoreInst's constructor after 3802, in 31001's llvm::PassManager::run after 31001). fe27_binds fixes the
// order (3802, 31001, then 27's compiler and its frontend library: fe27_sym) and then binds every pointer of 27's
// images into an OCLP compiler image to the same name in 32023's libLLVM, else libGPUCompilerImpl, else the frontend
// library, else 27's compiler. A pointer's name is the OCLP image's own export at that address (its export trie: some
// OCLP images keep no symbol table, which dladdr needs); in an OCLP data segment (a vtable's address point) the
// export before it, with the offset. The re-walk counts what is left. HAO_STANDIN_FRONTEND27_BINDS=0 leaves them (A/B).
struct fe27_exp { uintptr_t at; const char *name; };
struct fe27_exps { struct fe27_exp *e; size_t n, cap; };
static uint64_t fe27_uleb(const uint8_t **p, const uint8_t *end) {
  uint64_t v = 0; unsigned sh = 0;
  while (*p < end) { uint8_t c = *(*p)++; if (sh < 64) v |= (uint64_t)(c & 0x7f) << sh; sh += 7; if (!(c & 0x80)) break; }
  return v;
}
static void fe27_trie(const uint8_t *t, const uint8_t *end, const uint8_t *node, char *name, size_t nl, uintptr_t base,
                      struct fe27_exps *x, int depth) {
  if (node < t || node >= end || depth > 128) return;
  const uint8_t *p = node;
  uint64_t term = fe27_uleb(&p, end);
  const uint8_t *kids = p + term;
  if (term && p < end) {
    uint64_t flags = fe27_uleb(&p, end);
    if (!(flags & 0x08) && (flags & 3) == 0) {  // not a re-export; a regular symbol
      uint64_t off = fe27_uleb(&p, end);
      if (x->n == x->cap) { x->cap = x->cap ? x->cap * 2 : 4096; x->e = realloc(x->e, x->cap * sizeof *x->e); }
      x->e[x->n++] = (struct fe27_exp){base + off, strdup(name)};
    }
  }
  if (kids >= end) return;
  p = kids; unsigned n = *p++;
  for (unsigned k = 0; k < n && p < end; k++) {
    const uint8_t *s0 = p; while (p < end && *p) p++;
    size_t el = (size_t)(p - s0); p++;
    uint64_t child = fe27_uleb(&p, end);
    if (nl + el + 1 > 4096) continue;
    memcpy(name + nl, s0, el); name[nl + el] = 0;
    fe27_trie(t, end, t + child, name, nl + el, base, x, depth + 1);
    name[nl] = 0;
  }
}
static int fe27_exp_cmp(const void *a, const void *b) {
  uintptr_t x = ((const struct fe27_exp *)a)->at, y = ((const struct fe27_exp *)b)->at;
  return x < y ? -1 : x > y;
}
// Every regular export of every loaded OCLP compiler image (helper_binds's oclp_image), sorted by address
static void fe27_oclp_exports(struct binds32023 *b, struct fe27_exps *x) {
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const struct mach_header_64 *mh = (const void *)_dyld_get_image_header(i);
    if (!mh || mh->magic != MH_MAGIC_64 || !oclp_image(_dyld_get_image_name(i), b->helper)) continue;
    intptr_t slide = _dyld_get_image_vmaddr_slide(i);
    const struct segment_command_64 *le = NULL; uint32_t off = 0, size = 0;
    const struct load_command *lc = (const void *)(mh + 1);
    for (uint32_t j = 0; j < mh->ncmds; j++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
      if (lc->cmd == LC_SEGMENT_64 && !strcmp(((const struct segment_command_64 *)lc)->segname, SEG_LINKEDIT)) le = (const void *)lc;
      else if (lc->cmd == LC_DYLD_INFO || lc->cmd == LC_DYLD_INFO_ONLY) {
        off = ((const struct dyld_info_command *)lc)->export_off; size = ((const struct dyld_info_command *)lc)->export_size; }
      else if (lc->cmd == LC_DYLD_EXPORTS_TRIE) {
        off = ((const struct linkedit_data_command *)lc)->dataoff; size = ((const struct linkedit_data_command *)lc)->datasize; }
    }
    if (!le || !size || off < le->fileoff || off + size > le->fileoff + le->filesize) continue;
    const uint8_t *t = (const uint8_t *)(uintptr_t)(le->vmaddr + slide + off - le->fileoff);
    static char name[4097]; name[0] = 0;
    fe27_trie(t, t + size, t, name, 0, (uintptr_t)mh, x, 0);
  }
  if (x->n) qsort(x->e, x->n, sizeof *x->e, fe27_exp_cmp);
}
// The export at V (DATA: the last one at or before V, *ADD the offset), or NULL
static const char *fe27_name(const struct fe27_exps *x, uintptr_t v, int data, uintptr_t *add) {
  size_t lo = 0, hi = x->n;
  while (lo < hi) { size_t mid = (lo + hi) / 2; if (x->e[mid].at <= v) lo = mid + 1; else hi = mid; }
  if (!lo) return NULL;
  const struct fe27_exp *e = &x->e[lo - 1];
  if (e->at != v && !data) return NULL;
  *add = v - e->at;
  return e->name;
}
static int fe27_binds(const char *compiler, void *hc) {
  const char *bo = getenv("HAO_STANDIN_FRONTEND27_BINDS");
  if (bo && !strcmp(bo, "0")) { note("frontend27 binds: off (HAO_STANDIN_FRONTEND27_BINDS=0)"); return 0; }
  static struct binds32023 b;  // under the lock; too large for a compiler thread's stack
  memset(&b, 0, sizeof b);
  b.dir = env("HAO_GPUCOMPILER_32023", P32023LIBS);
  char p[1024];
  snprintf(p, sizeof p, "%slibGPUCompilerImplLazy.dylib", b.dir);
  void *h[4] = {NULL, NULL, dlopen(p, RTLD_NOW | RTLD_LOCAL), hc};
  Dl_info li; void *any = h[2] ? dlsym(h[2], "__clang_metalfe_GPUCompiler_compileFromSourceWrapper") : NULL;
  if (!any || !dladdr(any, &li) || !li.dli_fname) { note("frontend27: %s not loaded", p); return -1; }
  b.helper = env("HAO_LLVM_HELPER_31001", PHELPER31001);  // the helper is 32023 code too: not an OCLP image here
  snprintf(p, sizeof p, "%slibLLVM.dylib", b.dir); h[0] = dlopen(p, RTLD_NOW | RTLD_NOLOAD);
  snprintf(p, sizeof p, "%slibGPUCompilerImpl.dylib", b.dir); h[1] = dlopen(p, RTLD_NOW | RTLD_NOLOAD);
  oclp_ranges(&b);
  struct fe27_exps x = {0};
  fe27_oclp_exports(&b, &x);
  int scanned = 0, err = 0, left = 0, moved = 0;
  for (int pass = 1; pass >= 0; pass--)
    for (uint32_t i = 0; i < _dyld_image_count(); i++) {
      const struct mach_header_64 *mh = (const void *)_dyld_get_image_header(i);
      const char *nm = _dyld_get_image_name(i);
      if (!mh || !nm || mh->magic != MH_MAGIC_64 || (mh->flags & 0x80000000u /* MH_DYLIB_IN_CACHE */)) continue;
      if (strcmp(nm, compiler) && strcmp(nm, li.dli_fname) && strncmp(nm, b.dir, strlen(b.dir))) continue;
      if (pass) scanned++;
      intptr_t slide = _dyld_get_image_vmaddr_slide(i);
      const struct load_command *lc = (const void *)(mh + 1);
      for (uint32_t j = 0; j < mh->ncmds; j++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
        const struct segment_command_64 *g = (const void *)lc;
        if (lc->cmd != LC_SEGMENT_64 || (strncmp(g->segname, "__DATA", 6) && strncmp(g->segname, "__AUTH", 6))) continue;
        const struct section_64 *sec = (const void *)(g + 1);
        for (uint32_t k = 0; k < g->nsects; k++, sec++) {
          uint32_t type = sec->flags & SECTION_TYPE;
          if (type == S_ZEROFILL || type == S_GB_ZEROFILL || type == S_THREAD_LOCAL_ZEROFILL || sec->size < 8) continue;
          uint8_t *q = (uint8_t *)(uintptr_t)(sec->addr + slide), *end = q + sec->size - 8;
          for (q = (uint8_t *)(((uintptr_t)q + 3) & ~(uintptr_t)3); q <= end; q += 4) {
            uintptr_t v; memcpy(&v, q, sizeof v);
            int where = in_oclp(&b, v);
            if (!where) continue;
            uintptr_t add = 0;
            const char *name = fe27_name(&x, v, where == 2, &add);
            if (!name) continue;          // a constant that falls in an OCLP image's range, not a bound pointer
            if (!pass) { left++; say("[standin] frontend27 left: %s+%#lx in %s\n", name, (unsigned long)add, nm); continue; }
            void *to = NULL;
            for (int t = 0; t < 4 && !to; t++) {
              void *w = h[t] && name[0] == '_' ? dlsym(h[t], name + 1) : NULL; Dl_info di;
              if (w && dladdr(w, &di) && di.dli_fname && !in_oclp(&b, (uintptr_t)w)) to = w;
            }
            if (!to) continue;
            if (put_word(q, (char *)to + add)) { err = 1; continue; }
            moved++;
            say("[standin] frontend27 bind %s+%#lx in %s\n", name, (unsigned long)add, nm);
          }
        }
      }
    }
  for (size_t k = 0; k < x.n; k++) free((void *)x.e[k].name);
  free(x.e);
  note("frontend27 binds: %d image(s) of 27's compiler scanned, %d OCLP segments (%zu exports), %d pointer(s) moved "
       "to 32023's own definitions; re-walk: %d left%s", scanned, b.noclp, x.n, moved, left, err ? ", a write failed" : "");
  return err ? -1 : moved;
}
// 27's own compiler and one service of it (plugin-less: no plugin path is ever set), made at the first native
// request with this process's name. Under the compile lock (build).
static void *gFe27H, *gFe27Svc;
static void *fe27_sym(const char *s) {
  if (!gFe27H) {
    char def[256]; Dl_info i;
    snprintf(def, sizeof def, FE27_PATH,
             dladdr((void *)fe27_sym, &i) && i.dli_fname && strstr(i.dli_fname, "/Versions/32024/") ? "32024" : "32023");
    const char *p = env("HAO_MTLCOMPILER_NATIVE", def);
    (void)S3802("MTLCodeGenServiceCreate");   // OCLP's compilers first, always (then fe27_binds sees every weak bind,
    (void)S31001("MTLCodeGenServiceCreate");  // and neither binds a weak name of its own to 27's on-disk images later)
    void *h = dlopen(p, RTLD_NOW | RTLD_LOCAL);
    if (!h) { const char *e = dlerror(); note("frontend27: 27's own MTLCompiler %s not loaded: %s", p, e ? e : "-"); return NULL; }
    say("[standin] frontend27: 27's own MTLCompiler %s\n", p);
    Dl_info ci; void *c = dlsym(h, "MTLCodeGenServiceBuildRequest");
    if (!c || !dladdr(c, &ci) || !ci.dli_fname || fe27_binds(ci.dli_fname, h) < 0) return NULL;
    gFe27H = h;
  }
  return dlsym(gFe27H, s);
}
// 27's MTLCodeGenServiceCreate takes the process name as a libc++ std::string
static void *fe27_service(void) {
  if (gFe27Svc) return gFe27Svc;
  void *(*create)(void *) = (void *(*)(void *))fe27_sym("MTLCodeGenServiceCreate");
  void (*init)(void *, const char *, size_t) = (void (*)(void *, const char *, size_t))dlsym(RTLD_DEFAULT,
      "_ZNSt3__112basic_stringIcNS_11char_traitsIcEENS_9allocatorIcEEE6__initEPKcm");
  if (!create || !init) { note("frontend27: no MTLCodeGenServiceCreate or std::string constructor"); return NULL; }
  static uint64_t name[4];  // a std::string (24 bytes), kept for the service's lifetime
  const char *pn = getprogname(); init(name, pn, strlen(pn));
  gFe27Svc = create(name);
  say("[standin] frontend27: service %p\n", gFe27Svc);
  return gFe27Svc;
}

// 27's request as its own frontend gets it, with two changes, each logged:
//   - precise fp32 functions keep the legacy route's meaning: with -fmetal-math-fp32-functions=precise, a
//     -fmetal-math-mode=fast or =relaxed becomes =safe. 27's frontend writes precise function calls then (air.sin.f32,
//     not air.fast_sin.f32) but marks them, and the module, fast (air.compile.fast_math_enable), which 31001's
//     downgrade keeps (host replay: `call fast float @air.sin.f32`, unsafe-fp-math true); the legacy compilers' fp32
//     functions are precise only without fast math (translate13 compiles such a request with -fno-fast-math). Safe
//     math: precise calls, fast_math_disable. At least the precision asked for, at the cost of speed. Without a math
//     mode (27's frontend then defaults to fast) =safe is added.
//   - the module cache moves with HAO_FE_MODULE_CACHE (test harness), as on the legacy route.
// NULL: unchanged.
static uint8_t *fe27_request(int i, const uint8_t *r, size_t sz, size_t *osz) {
  const char *dir = module_cache_dir(), *o; size_t on, oo;
  if (!fe27_options(r, sz, &o, &on, &oo)) return NULL;
  static const char mc[] = "-fmodules-cache-path=\"", mm[] = "-fmetal-math-mode=";
  int precise = 0, changed = 0, mode = 0;
  for (size_t at = 0, len; next_arg(o, on, &at, &len); at += len) {
    if (!opt_cmp(o + at, len, "-fmetal-math-fp32-functions=precise")) precise = 1;
    if (len > sizeof mm - 1 && !memcmp(o + at, mm, sizeof mm - 1)) mode = 1;
  }
  char *b = malloc(on + 64), rep[1100]; size_t bn = 0, bc = on + 64, last = 0;
  for (size_t at = 0, len; next_arg(o, on, &at, &len); at += len) {
    const char *t = o + at, *to = NULL;
    if (precise && len > sizeof mm - 1 && !memcmp(t, mm, sizeof mm - 1) && opt_cmp(t, len, "-fmetal-math-mode=safe")) {
      to = "-fmetal-math-mode=safe";
      note("#%d frontend27: %.*s with -fmetal-math-fp32-functions=precise compiled as -fmetal-math-mode=safe (the HD 4000 "
           "compilers' fp32 functions are precise only without fast math)", i, (int)len, t);
    } else if (dir && len > sizeof mc && !memcmp(t, mc, sizeof mc - 1) && t[len - 1] == '"' && strlen(dir) < 1000) {
      snprintf(rep, sizeof rep, "%s%s\"", mc, dir); to = rep;
      say("[standin] #%d frontend27: module cache -> %s\n", i, dir);
    }
    if (!to) continue;
    put_bytes(&b, &bn, &bc, o + last, at - last); put_bytes(&b, &bn, &bc, to, strlen(to));
    last = at + len; changed = 1;
  }
  put_bytes(&b, &bn, &bc, o + last, on - last);
  if (precise && !mode) {  // 27's frontend defaults to fast math
    static const char safe[] = " -fmetal-math-mode=safe";
    put_bytes(&b, &bn, &bc, safe, sizeof safe - 1); changed = 1;
    note("#%d frontend27: -fmetal-math-fp32-functions=precise without a math mode: -fmetal-math-mode=safe added", i);
  }
  if (!changed) { free(b); return NULL; }
  b[bn++] = 0;
  *osz = oo + bn;
  uint8_t *q = calloc(1, *osz);
  memcpy(q, r, oo); memcpy(q + oo, b, bn); free(b);
  uint64_t ol; memcpy(&ol, r + 8, 8); ol = (ol & 0xffffffff00000000ull) | (uint64_t)bn;
  memcpy(q + 8, &ol, 8);
  return q;
}

// The type-13/3 hook of build(): 1 when the request was answered here (CB called once), 0 for the legacy route
static int frontend27_build(int i, unsigned type, const void *d, size_t sz, reply_t cb) {
  if (!frontend27_on()) return 0;
  char why[200];
  int native = frontend27_route(d, sz, why, sizeof why);
  note("#%d type %u route %s: %s", i, type, native ? "frontend27" : "legacy", why);
  if (!native) return 0;
  void *svc = fe27_service();
  build_t f = svc ? (build_t)fe27_sym("MTLCodeGenServiceBuildRequest") : NULL;
  if (!f) {
    cb(2, NULL, 0, "macOS 27's own Metal compiler is not available to compile this source (frontend27)");
    return 1;
  }
  size_t qn = sz; uint8_t *q = fe27_request(i, d, sz, &qn);
  if (q) dump("sent", i, q, qn);
  __block unsigned st = 2; __block uint8_t *rep = NULL; __block size_t rn = 0; __block char *err = NULL; __block int got = 0;
  dispatch_semaphore_t sem = dispatch_semaphore_create(0);
  uint64_t t0 = now_ns();
  f(svc, 0xffffffffu, type, q ? q : d, qn, ^(unsigned s2, const void *r2, size_t n2, const char *e2) {
    if (__atomic_fetch_add(&got, 1, __ATOMIC_ACQ_REL)) return;  // the first reply
    st = s2; rn = n2; rep = malloc(n2 ? n2 : 1); if (n2) memcpy(rep, r2, n2); err = e2 ? strdup(e2) : NULL;
    dispatch_semaphore_signal(sem); });
  dispatch_semaphore_wait(sem, DISPATCH_TIME_FOREVER);  // 27's compiler replies before it returns (as 31001); else wait
  free(q);
  double ms = (now_ns() - t0) / 1e6;
  say("[standin] #%d frontend27 reply status=%u size=%zu %.1f ms err=%s\n", i, st, rn, ms, err ? err : "-");
  dump("reply", i, rep, rn);
  dumplog(i, "#%d frontend27 type=%u status=%u reply=%zu ms=%.3f\n", i, type, st, rn, ms);
  cb(st, rep, rn, err);
  free(rep); free(err);
  return 1;
}
