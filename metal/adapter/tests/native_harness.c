// Host test driver for the native route's service lifecycle (src/native.c), built natively from src/standin.c with
// tests/native_fake.c as 27's own MTLCompiler (HAO_MTLCOMPILER_NATIVE) and, built with -DFAKE_3802, as OCLP's 3802
// and 31001 (HAO_MTLCOMPILER_3802, HAO_MTLCOMPILER_31001; a path that does not exist: no 3802 installed). A service
// is set up as 27's Metal does it: MTLCodeGenServiceCreate, then SetPluginPath with HARNESS_PLUGIN when that is set.
// Every reply is counted per request; the last line is "[nh] replies=N fake=creates,destroys,builds,max-at-once".
//   native_harness reenter            the reply handler waits (2 s at most) for another thread's
//                                     MTLCodeGenServiceCreate: "[nh] reenter ok|blocked"
//   native_harness nested             the reply handler sends a second request on the same service and thread
//   native_harness concurrent T R     T threads, each a service of its own (a device), R requests each
//   native_harness destroy-during     MTLCodeGenServiceDestroy while a build of the service is inside the compiler:
//                                     "[nh] destroy returned, native destroys N" (N while the build is still held)
//   native_harness async              the compiler replies after BuildRequest returned (FAKE_ASYNC=1): Destroy right
//                                     after BuildRequest, then wait for the reply
//   native_harness many N             N services; the last one's plugin is set and it compiles
//   native_harness one                one request: "[nh] setplugin N" and the reply's status and error
#include "../src/standin.c"
#include <stdatomic.h>

static atomic_int gReplies, gBad;
static dispatch_semaphore_t gEntered, gRelease;
// tests/native_fake.c calls this at the start of every build
__attribute__((visibility("default"))) void nh_fake_build(unsigned type) {
  (void)type;
  if (gEntered) { dispatch_semaphore_signal(gEntered); dispatch_semaphore_wait(gRelease, DISPATCH_TIME_FOREVER); }
}
static const uint8_t kReq[64];
static void *service(void) {
  void *s = MTLCodeGenServiceCreate(NULL);
  const char *p = getenv("HARNESS_PLUGIN");
  if (p) { int r = MTLCodeGenServiceSetPluginPath(s, p, "td", 2); fprintf(stderr, "[nh] setplugin %d\n", r); }
  return s;
}
static unsigned plugin_index(void) { return getenv("HARNESS_PLUGIN") ? 0 : 0xffffffffu; }
// one request; its replies are counted: a second reply to one request is an error
static void send1(void *s, void (^after)(void)) {
  __block int n = 0;
  MTLCodeGenServiceBuildRequest(s, plugin_index(), 1, kReq, sizeof kReq, ^(unsigned st, const void *r, size_t rs, const char *e) {
    if (n++) { atomic_fetch_add(&gBad, 1); fprintf(stderr, "[nh] a second reply to one request\n"); return; }
    atomic_fetch_add(&gReplies, 1);
    fprintf(stderr, "[nh] reply status %u, %zu B%s%s\n", st, rs, e ? ": " : "", e ? e : "");
    (void)r;
    if (after) after();
  });
}
static void finish(void) {
  int c[4] = {-1, -1, -1, -1};
  void (*counts)(int *) = gNativeH ? (void (*)(int *))dlsym(gNativeH, "nh_fake_counts") : NULL;
  if (counts) counts(c);
  fprintf(stderr, "[nh] replies=%d bad=%d fake=%d,%d,%d,%d\n", atomic_load(&gReplies), atomic_load(&gBad), c[0], c[1], c[2], c[3]);
}

int main(int argc, char **argv) {
  if (argc < 2) { fprintf(stderr, "usage: see source\n"); return 2; }
  const char *m = argv[1];
  if (!strcmp(m, "one")) {
    void *s = service(); send1(s, NULL); MTLCodeGenServiceDestroy(s);
  } else if (!strcmp(m, "reenter")) {
    void *s = service();
    send1(s, ^{
      dispatch_semaphore_t done = dispatch_semaphore_create(0);
      dispatch_async(dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{
        void *o = MTLCodeGenServiceCreate(NULL); (void)o; dispatch_semaphore_signal(done); });
      long t = dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 2 * NSEC_PER_SEC));
      fprintf(stderr, "[nh] reenter %s\n", t ? "blocked" : "ok");
    });
    MTLCodeGenServiceDestroy(s);
  } else if (!strcmp(m, "nested")) {
    void *s = service();
    send1(s, ^{ send1(s, NULL); });
    MTLCodeGenServiceDestroy(s);
  } else if (!strcmp(m, "concurrent") && argc == 4) {
    int t = atoi(argv[2]), r = atoi(argv[3]);
    dispatch_apply((size_t)t, dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^(size_t k) {
      (void)k; void *s = service();
      for (int i = 0; i < r; i++) send1(s, NULL);
      MTLCodeGenServiceDestroy(s);
    });
  } else if (!strcmp(m, "destroy-during")) {
    void *s = service();
    gEntered = dispatch_semaphore_create(0); gRelease = dispatch_semaphore_create(0);
    dispatch_semaphore_t sent = dispatch_semaphore_create(0);
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{ send1(s, NULL); dispatch_semaphore_signal(sent); });
    dispatch_semaphore_wait(gEntered, DISPATCH_TIME_FOREVER);
    gEntered = NULL;
    MTLCodeGenServiceDestroy(s);
    int c[4] = {0}; void (*counts)(int *) = (void (*)(int *))dlsym(gNativeH, "nh_fake_counts"); counts(c);
    fprintf(stderr, "[nh] destroy returned, native destroys %d\n", c[1]);
    dispatch_semaphore_signal(gRelease);
    dispatch_semaphore_wait(sent, DISPATCH_TIME_FOREVER);
  } else if (!strcmp(m, "async")) {
    void *s = service();
    send1(s, NULL);
    MTLCodeGenServiceDestroy(s);
    for (int i = 0; i < 200 && !atomic_load(&gReplies); i++) usleep(10000);
    usleep(100000);  // a second reply, or the deferred destroy
  } else if (!strcmp(m, "many") && argc == 3) {
    int n = atoi(argv[2]); const char *p = getenv("HARNESS_PLUGIN");
    unsetenv("HARNESS_PLUGIN");
    void *s = NULL;
    for (int i = 0; i < n; i++) s = MTLCodeGenServiceCreate(NULL);
    if (p) setenv("HARNESS_PLUGIN", p, 1);
    if (p) fprintf(stderr, "[nh] setplugin %d\n", MTLCodeGenServiceSetPluginPath(s, p, "td", 2));
    send1(s, NULL);
  } else {
    fprintf(stderr, "usage: see source\n"); return 2;
  }
  finish();
  return 0;
}
