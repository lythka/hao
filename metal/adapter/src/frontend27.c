// Source requests through 27's own frontend (included by standin.c, after replycache.c). Off by default.
//
// A plugin-less source request (type 13 MTLBuildLibraryFromSourceToArchive, type 3 MTLBuildLibraryFromSource) goes
// to OCLP's 31001 frontend on the 3802 route (translate13). 31001 knows the Metal language up to 3.0, so a source that
// asks for a newer version is compiled as metal3.0: `__METAL_VERSION__` reads 300 where the client asked for 410, and
// the source takes other branches than it does on any other Mac, or fails on what 3.1 added (bfloat). With the switch
// on, such a request goes to macOS 27's own MTLCompiler instead (MTLCompilerOS.dylib, the native route's file) with
// 27's own bytes: its frontend keeps the version, dialect, options, definitions, includes, module cache, math flags
// and diagnostics as asked, and its reply is 27's own (a library of 27's AIR). 27's Metal then sends each pipeline
// stage of that library as a type-1 request, which the 3802 route serves as before (airpass.c, fnptr.c, the 31001
// downgrade, 3802 and the Intel plugin): the AIR translation runs on what the frontend produced. A request the legacy
// frontend already compiles with its own meaning stays on the legacy route:
//   native ("frontend27"): the source asks for -std=metalM.N / macos-metalM.N / ios-metalM.N above 3.0 (31001 would
//     lower it), or -fmetal-rtz-fp-conversion (31001 has no spelling for it and would drop it);
//   legacy: everything else (versions up to 3.0, the dialects 31001 knows), translated as before.
// A request routed native is never sent to 31001 afterwards: its failure (27's own diagnostics) is the answer, so no
// version is lowered because a retry compiles. When 27's compiler cannot be loaded the request is a failed compile
// that says so. Every request logs its route ("[standin] #N type 13 route frontend27|legacy: why"; dump log; unified
// log on the installed build).
// Switch: HAO_STANDIN_FRONTEND27=1 (=all: every source request native, for A/B), or the root-owned switch file /private/var/db/hao/metal27-frontend27 (a compiler
// service gets no client environment). It is part of the reply-cache key (frontend27_stamp). HAO_MTLCOMPILER_NATIVE
// moves 27's compiler (as native.c); HAO_FE_MODULE_CACHE moves the module cache (test harness, as translate13).
#ifndef FE27_PATH
#define FE27_PATH "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/%s/Libraries/MTLCompilerOS.dylib"
#endif

// 0 off, 1 on, 2 every source request native ("all": A/B and tests; the legacy route never takes one)
static int frontend27_on(void) {
  static int v = -1;  // racing first calls compute and store the same value
  if (__atomic_load_n(&v, __ATOMIC_RELAXED) < 0) { const char *e = getenv("HAO_STANDIN_FRONTEND27");
    __atomic_store_n(&v, e && !strcmp(e, "all") ? 2 : (e && !strcmp(e, "1")) || hao_rc_flag("frontend27"), __ATOMIC_RELAXED); }
  return __atomic_load_n(&v, __ATOMIC_RELAXED);
}
// The reply-cache key's switch list (rc_ready): a type-13 reply differs with the route
static void frontend27_stamp(char *sw, size_t n) {
  size_t l = strlen(sw);
  if (l < n) snprintf(sw + l, n - l, " frontend27=%d", frontend27_on());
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
  if (!native && frontend27_on() == 2) { snprintf(why, wn, "every source request (HAO_STANDIN_FRONTEND27=all)"); native = 1; }
  if (!native) snprintf(why, wn, "31001 compiles it with the meaning asked for");
  return native;
}

// 27's own compiler and one service of it (plugin-less: no plugin path is ever set), made at the first native
// request with this process's name. Under the compile lock (build).
static void *gFe27H, *gFe27Svc;
//
// Weak definitions. dyld binds a weak symbol to the first loaded image that defines it. OCLP's 3802 libLLVM is loaded
// first on this route (MTLCodeGenServiceCreate), and defines many LLVM names for its own, older layout. 27's compiler
// and its frontend library (libGPUCompilerImplLazy.dylib, loaded at the first source compile) are files on disk, not
// shared-cache images, so their weak references were bound into 3802: 27's frontend then faulted in codegen
// (llvm::StoreInst's constructor, a null type; host replay, every source request with 3802 loaded first, none
// without it). As for 31001's helper (helper_binds): 3802 is loaded first (a fixed order), 27's compiler and its
// frontend library are loaded, and every pointer of theirs into an OCLP image is bound to the same name in 32023's
// libLLVM, else libGPUCompilerImpl, else the frontend library itself; the re-walk counts what is left.
// HAO_STANDIN_FRONTEND27_BINDS=0 leaves them (A/B).
static int fe27_binds(const char *compiler) {
  const char *bo = getenv("HAO_STANDIN_FRONTEND27_BINDS");
  if (bo && !strcmp(bo, "0")) { note("frontend27 binds: off (HAO_STANDIN_FRONTEND27_BINDS=0)"); return 0; }
  static struct binds32023 b;  // under the lock; too large for a compiler thread's stack
  memset(&b, 0, sizeof b);
  b.dir = env("HAO_GPUCOMPILER_32023", P32023LIBS);
  char p[1024];
  snprintf(p, sizeof p, "%slibGPUCompilerImplLazy.dylib", b.dir);
  void *lazy = dlopen(p, RTLD_NOW | RTLD_LOCAL);
  Dl_info li; void *any = lazy ? dlsym(lazy, "__clang_metalfe_GPUCompiler_compileFromSourceWrapper") : NULL;
  if (!any || !dladdr(any, &li) || !li.dli_fname) { note("frontend27: %s not loaded", p); return -1; }
  b.helper = li.dli_fname; b.h[2] = lazy;
  snprintf(p, sizeof p, "%slibLLVM.dylib", b.dir); b.h[0] = dlopen(p, RTLD_NOW | RTLD_NOLOAD);
  snprintf(p, sizeof p, "%slibGPUCompilerImpl.dylib", b.dir); b.h[1] = dlopen(p, RTLD_NOW | RTLD_NOLOAD);
  oclp_ranges(&b);
  int scanned = 0, err = 0, left = 0;
  for (int pass = 1; pass >= 0; pass--)
    for (uint32_t i = 0; i < _dyld_image_count(); i++) {
      const struct mach_header_64 *mh = (const void *)_dyld_get_image_header(i);
      const char *nm = _dyld_get_image_name(i);
      if (!mh || !nm || mh->magic != MH_MAGIC_64 || (mh->flags & 0x80000000u /* MH_DYLIB_IN_CACHE */)) continue;
      if (strcmp(nm, compiler) && strncmp(nm, b.dir, strlen(b.dir))) continue;
      int r = walk_data(&b, mh, _dyld_get_image_vmaddr_slide(i), pass);
      if (r < 0) err = 1; else if (!pass) left += r;
      if (pass) scanned++;
    }
  note("frontend27 binds: %d image(s) of 27's compiler scanned (%d OCLP segments), %d pointer(s) moved to 32023's "
       "own definitions; re-walk: %d left (%d constant(s) in OCLP code not at a symbol)%s", scanned, b.noclp, b.moved,
       left, b.other, err ? ", a write failed" : "");
  return err ? -1 : b.moved;
}
static void *fe27_sym(const char *s) {
  if (!gFe27H) {
    char def[256]; Dl_info i;
    snprintf(def, sizeof def, FE27_PATH,
             dladdr((void *)fe27_sym, &i) && i.dli_fname && strstr(i.dli_fname, "/Versions/32024/") ? "32024" : "32023");
    const char *p = env("HAO_MTLCOMPILER_NATIVE", def);
    (void)S3802("MTLCodeGenServiceCreate");  // OCLP's compilers first, always: then fe27_binds sees every weak bind
    void *h = dlopen(p, RTLD_NOW | RTLD_LOCAL);
    if (!h) { const char *e = dlerror(); note("frontend27: 27's own MTLCompiler %s not loaded: %s", p, e ? e : "-"); return NULL; }
    say("[standin] frontend27: 27's own MTLCompiler %s\n", p);
    Dl_info ci; void *c = dlsym(h, "MTLCodeGenServiceBuildRequest");
    if (!c || !dladdr(c, &ci) || !ci.dli_fname || fe27_binds(ci.dli_fname) < 0) return NULL;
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

// 27's request as its own frontend gets it: unchanged but for the module cache, which moves with HAO_FE_MODULE_CACHE
// (test harness) as on the legacy route. NULL: unchanged.
static uint8_t *fe27_request(int i, const uint8_t *r, size_t sz, size_t *osz) {
  const char *dir = module_cache_dir(), *o; size_t on, oo;
  if (!dir || !fe27_options(r, sz, &o, &on, &oo)) return NULL;
  static const char mc[] = "-fmodules-cache-path=\"";
  for (size_t at = 0, len; next_arg(o, on, &at, &len); at += len) {
    if (len <= sizeof mc || memcmp(o + at, mc, sizeof mc - 1) || o[at + len - 1] != '"') continue;
    size_t dl = strlen(dir), nn = on - len + (sizeof mc - 1) + dl + 1;
    *osz = oo + nn + 1;
    uint8_t *q = calloc(1, *osz);
    memcpy(q, r, oo);
    char *p = (char *)q + oo;
    memcpy(p, o, at); p += at;
    memcpy(p, mc, sizeof mc - 1); p += sizeof mc - 1;
    memcpy(p, dir, dl); p += dl; *p++ = '"';
    memcpy(p, o + at + len, on - at - len);
    uint64_t ol; memcpy(&ol, r + 8, 8); ol = (ol & 0xffffffff00000000ull) | (uint64_t)(nn + 1);
    memcpy(q + 8, &ol, 8);
    say("[standin] #%d frontend27: module cache -> %s\n", i, dir);
    return q;
  }
  return NULL;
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
