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
//   standin_harness replay CAP OUT               a captured request (CAP: a .cap record of the capture build) through
//                                                the stand-in's MTLCodeGenServiceBuildRequest, as 27's Metal sends it:
//                                                a service, SetPluginPath with the captured plugin path and target data
//                                                when it is plugin-bound. OUT is the reply. Prints "[harness] key HEX
//                                                captured HEX|none" and "[harness] compile MS ms status N" (replyseed.py
//                                                reads them; HAO_STANDIN_REPLY_CACHE_DIR keeps the reply as an entry)
//                                                (HARNESS_REENTER: the reply handler waits for another thread's
//                                                MTLCodeGenServiceCreate; prints "[harness] reenter ok|blocked")
//   standin_harness key CAP OUT                  only the stand-in's key for CAP (hex into OUT; exit 4: no key)
//   standin_harness family CAP OUT               the family key of CAP (hex into OUT; exit 4: none)
//   standin_harness describe X OUT               the key's request-independent parts (hao_rc_describe) into OUT
// Exit 0 and OUT written, or exit 3 when the stand-in would not rewrite (layout refused / no change).
#include "../src/standin.c"

static int put(const char *p, const void *d, size_t n) {
  FILE *f = fopen(p, "wb"); if (!f) return 2;
  fwrite(d, 1, n, f); fclose(f); return 0;
}

int main(int argc, char **argv) {
  if (argc < 4) { fprintf(stderr, "usage: see source\n"); return 2; }
  size_t n1, n2, on = 0;
  if (!strcmp(argv[1], "describe") && argc == 4) {  // the key's parts (replycache's text): format ... stack
    if (!rc_ready()) { fprintf(stderr, "[harness] no key parts\n"); return 4; }
    const char *t = hao_rc_describe(); return put(argv[3], t, strlen(t));
  }
  if ((!strcmp(argv[1], "replay") || !strcmp(argv[1], "key") || !strcmp(argv[1], "family")) && argc == 4) {
    size_t cn; uint8_t *c = readfile(argv[2], &cn);
    if (!c || cn < 112 || memcmp(c, "HAOCAP01", 8)) { fprintf(stderr, "[harness] not a capture record\n"); return 2; }
    uint32_t u[4]; uint64_t rq, tl; uint32_t pl, gl;
    memcpy(u, c + 8, 16); memcpy(&rq, c + 88, 8); memcpy(&tl, c + 96, 8); memcpy(&pl, c + 104, 4); memcpy(&gl, c + 108, 4);
    if (112 + (uint64_t)gl + pl + tl + rq != cn) { fprintf(stderr, "[harness] capture record size does not check\n"); return 2; }
    const uint8_t *pp = c + 112 + gl, *td = pp + pl, *req = td + tl;
    char *path = strndup((const char *)pp, pl);
    unsigned type = u[0], plugin = u[1];
    int only_key = strcmp(argv[1], "replay") != 0;  // no compiler loaded: the key's plugin path and target data directly
    void *svc = only_key ? (void *)&only_key : MTLCodeGenServiceCreate(NULL);  // as 27's Metal does
    if (plugin != 0xffffffffu) {
      if (only_key) service_plugin(svc, path, td, (size_t)tl);
      else if (MTLCodeGenServiceSetPluginPath(svc, path, td, (size_t)tl)) fprintf(stderr, "[harness] SetPluginPath failed\n");
    }
    static const uint8_t zero[32];
    char cap[65] = "none"; if (memcmp(c + 24, zero, 32)) hao_rc_hex(c + 24, 32, cap);
    uint8_t key[32]; char kh[65] = "none";
    lock(); int keyed = !reply_key(svc, plugin, type, req, (size_t)rq, key); unlock();
    if (keyed) hao_rc_hex(key, 32, kh);
    fprintf(stderr, "[harness] key %s captured %s\n", kh, cap);
    if (!strcmp(argv[1], "key")) { if (!keyed) return 4; return put(argv[3], kh, 64); }
    if (!strcmp(argv[1], "family")) {
      lock(); int fk = !family_key(svc, plugin, type, req, (size_t)rq, key); unlock();
      if (!fk) return 4;
      hao_rc_hex(key, 32, kh); return put(argv[3], kh, 64);
    }
    uint64_t t0 = clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
    __block int st = -1; __block uint8_t *rep = NULL; __block size_t rn = 0;
    int reenter = getenv("HARNESS_REENTER") != NULL;
    __block double create_ms = -1;  // HARNESS_CREATE_DURING: another thread's MTLCodeGenServiceCreate while this compiles
    dispatch_semaphore_t created = dispatch_semaphore_create(0);
    if (getenv("HARNESS_CREATE_DURING"))
      dispatch_async(dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{
        usleep(300000); uint64_t c0 = clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
        MTLCodeGenServiceCreate(NULL); create_ms = (clock_gettime_nsec_np(CLOCK_UPTIME_RAW) - c0) / 1e6;
        dispatch_semaphore_signal(created); });
    MTLCodeGenServiceBuildRequest(svc, plugin, type, req, (size_t)rq, ^(unsigned s2, const void *d, size_t dn, const char *err) {
      if (reenter) {  // as 27's MTLCompilerService: another thread enters the stand-in while this handler waits for it
        dispatch_semaphore_t done = dispatch_semaphore_create(0);
        dispatch_async(dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{ MTLCodeGenServiceCreate(NULL); dispatch_semaphore_signal(done); });
        long t = dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC));
        fprintf(stderr, "[harness] reenter %s\n", t ? "blocked" : "ok");
      }
      if (st >= 0) return;
      st = (int)s2; rn = dn; rep = malloc(dn ? dn : 1); if (dn) memcpy(rep, d, dn);
      if (err) fprintf(stderr, "reply error: %s\n", err); });
    fprintf(stderr, "[harness] compile %.3f ms status %d reply %zu\n", (clock_gettime_nsec_np(CLOCK_UPTIME_RAW) - t0) / 1e6, st, rn);
    if (getenv("HARNESS_CREATE_DURING")) { dispatch_semaphore_wait(created, DISPATCH_TIME_FOREVER);
      fprintf(stderr, "[harness] create during compile %.1f ms\n", create_ms); }
    if (st < 0) return 3;
    if (put(argv[3], rep, rn)) return 2;
    return st ? 1 : 0;
  }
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
    o = req7_for(a, n1, r, n2, &on);
  } else if (!strcmp(argv[1], "splice") && argc == 5) {
    uint8_t *m = readfile(argv[3], &n2); if (!m) return 2;
    o = resplice(a, n1, NULL, 0, m, (uint32_t)n2, &on);
  } else if (!strcmp(argv[1], "reply27") && argc == 4) {
    o = reflection27(0, a, n1, &on);
  } else if (!strcmp(argv[1], "req13") && argc == 4) {
    int ch; o = translate13(0, a, n1, &on, &ch, NULL); (void)ch;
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
