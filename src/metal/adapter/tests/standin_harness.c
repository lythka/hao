// Host test driver (native, no Apple binary): the stand-in's request rewriting, without any compiler loaded.
//   standin_harness req7 TEMPLATE REQ1 OUT      the type-7 downgrade request the stand-in sends for REQ1
//   standin_harness splice REQ MODULE OUT        REQ with its module replaced (what goes to 3802 after the downgrade)
//   standin_harness req13 REQ13 OUT              the type-13 request after option translation and module-cache move
//                                                (HAO_FE_MODULE_CACHE from the environment)
//   standin_harness req14 REQ14 OUT              the type-14 (stitching) request as 31001 gets it (translate14)
//   standin_harness req15 REQ15 OUT              the type-15 request with 27's specialized name in 31001's slot
//   standin_harness reply27 REPLY OUT            a 3802 type-1 reply with its reflection in 27's layout (reflection27)
//   standin_harness template X OUT               the built-in template (installed build, HAO_TEMPLATE_INC), else exit 3
//   standin_harness compat FAKE3802 OUT          loads 3802 (HAO_MTLCOMPILER_3802) as the stand-in does and writes
//                                                "bound" when its dlsym import now reaches HAO_METAL_COMPAT's
//                                                compat_dlsym for the plugin entry, else "unbound"
//                                                With HARNESS_PLUGIN=PATH and HARNESS_TARGETDATA=FILE (a dump's
//                                                .targetdata): a plugin-bound request on a 3802 service set up as
//                                                27's Metal does (SetPluginPath); prints the compile time
//   standin_harness send TYPE REQ OUT            host replay only (x86_64, Rosetta, OCLP's compilers at the
//                                                HAO_MTLCOMPILER_* paths): REQ through the stand-in's own routing as a
//                                                plugin-less request of TYPE; OUT is the reply (exit 1: status != 0);
//                                                prints "[harness] reply thread=same|other stack=caller|other": 27's
//                                                handler must run on the calling thread's own stack
// Exit 0 and OUT written, or exit 3 when the stand-in would not rewrite (layout refused / no change).
#include "../src/standin.c"

static int put(const char *p, const void *d, size_t n) {
  FILE *f = fopen(p, "wb"); if (!f) return 2;
  fwrite(d, 1, n, f); fclose(f); return 0;
}

int main(int argc, char **argv) {
  if (argc < 4) { fprintf(stderr, "usage: see source\n"); return 2; }
  size_t n1, n2, on = 0;
  if (!strcmp(argv[1], "send") && argc == 5) {
    uint8_t *r = readfile(argv[3], &n2); if (!r) return 2;
    void *svc = NULL; unsigned plugin = 0xffffffffu;
    if (getenv("HARNESS_3802") || getenv("HARNESS_PLUGIN")) svc = MTLCodeGenServiceCreate(NULL);  // as 27's Metal does
    if (getenv("HARNESS_PLUGIN")) {
      size_t tn = 0; uint8_t *td = getenv("HARNESS_TARGETDATA") ? readfile(getenv("HARNESS_TARGETDATA"), &tn) : NULL;
      if (MTLCodeGenServiceSetPluginPath(svc, getenv("HARNESS_PLUGIN"), td, tn)) { fprintf(stderr, "[harness] SetPluginPath failed\n"); }
      plugin = 0;
    }
    uint64_t t0 = clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
    __block int st = -1; __block uint8_t *rep = NULL; __block size_t rn = 0;
    pthread_t me = pthread_self();
    uintptr_t top = (uintptr_t)pthread_get_stackaddr_np(me), bottom = top - pthread_get_stacksize_np(me);
    MTLCodeGenServiceBuildRequest(svc, plugin, (unsigned)strtoul(argv[2], NULL, 0), r, n2,
      ^(unsigned s2, const void *d, size_t dn, const char *err) {
        volatile int here = 0;
        fprintf(stderr, "[harness] reply thread=%s stack=%s\n", pthread_equal(pthread_self(), me) ? "same" : "other",
                (uintptr_t)&here > bottom && (uintptr_t)&here < top ? "caller" : "other");
        st = (int)s2; rn = dn; rep = malloc(dn ? dn : 1); if (dn) memcpy(rep, d, dn);
        if (err) fprintf(stderr, "reply error: %s\n", err); });
    fprintf(stderr, "[harness] compile %.1f ms\n", (clock_gettime_nsec_np(CLOCK_UPTIME_RAW) - t0) / 1e6);
    if (st < 0) return 3;
    if (put(argv[4], rep, rn)) return 2;
    return st ? 1 : 0;
  }
  uint8_t *a = readfile(argv[2], &n1), *o = NULL;
  if (!a) return 2;
  if (!strcmp(argv[1], "req7") && argc == 5) {
    uint8_t *r = readfile(argv[3], &n2); if (!r) return 2;
    o = req7_for(a, n1, r, &on);
  } else if (!strcmp(argv[1], "splice") && argc == 5) {
    uint8_t *m = readfile(argv[3], &n2); if (!m) return 2;
    o = resplice(a, n1, NULL, 0, m, (uint32_t)n2, &on);
  } else if (!strcmp(argv[1], "reply27") && argc == 4) {
    o = reflection27(0, a, n1, &on);
  } else if (!strcmp(argv[1], "req13") && argc == 4) {
    int mv; o = translate13(0, a, n1, &on, &mv); (void)mv;
  } else if (!strcmp(argv[1], "req14") && argc == 4) {
    o = translate14(0, a, n1, &on);
  } else if (!strcmp(argv[1], "req15") && argc == 4) {
    o = translate15(0, a, n1); on = n1;
  } else if (!strcmp(argv[1], "template") && argc == 4) {
#ifdef HAO_TEMPLATE_INC
    o = (uint8_t *)kTemplate; on = sizeof kTemplate;
#endif
  } else if (!strcmp(argv[1], "compat") && argc == 4) {
    void *(*resolve)(const char *) = (void *(*)(const char *))S3802("fake_resolve");
    void *got = resolve("MTLCompilerBuildRequestWithOptions");
    void *c = dlopen(env("HAO_METAL_COMPAT", PCOMPAT), RTLD_NOW | RTLD_NOLOAD);
    void *marker = c ? dlsym(c, "compat_marker") : NULL;
    static char res[16];
    snprintf(res, sizeof res, "%s", marker && got == marker ? "bound" : "unbound");
    o = (uint8_t *)res; on = strlen(res);
  } else return 2;
  if (!o) return 3;
  return put(argv[argc - 1], o, on);
}
