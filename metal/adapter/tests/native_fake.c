// A fake of 27's own MTLCompiler for tests/native_harness.c (the native route's service lifecycle). Services are
// never freed, so a call on a destroyed one is seen: it aborts, as does a Destroy while a build runs or before its
// reply has started.
//   FAKE_SLEEP_US   each build sleeps this long (default 0)
//   FAKE_ASYNC=1    the reply comes 50 ms after BuildRequest returned, on another thread
//   FAKE_TWICE=1    every build replies twice
// Built with -DFAKE_3802 it stands for OCLP's 3802 and 31001 instead: every request is named on stderr and fails.
// The harness's hook nh_fake_build(type), when it exports one, runs at the start of every build.
#include <Block.h>
#include <dispatch/dispatch.h>
#include <dlfcn.h>
#include <stdatomic.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
typedef void (^reply_t)(unsigned, const void *, size_t, const char *);
struct svc { uint32_t magic; atomic_int dead, building, pending; };
static atomic_int creates, destroys, builds, inflight, maxin;

static struct svc *alive(void *p, const char *what) {
  struct svc *s = p;
  if (!s || s->magic != 0x4e535643 || atomic_load(&s->dead)) { fprintf(stderr, "[fake] %s on a dead service %p\n", what, p); abort(); }
  return s;
}
void *MTLCodeGenServiceCreate(void *name) {
  (void)name; struct svc *s = calloc(1, sizeof *s); s->magic = 0x4e535643; atomic_fetch_add(&creates, 1); return s;
}
void MTLCodeGenServiceDestroy(void *p) {
  struct svc *s = alive(p, "Destroy");
  if (atomic_load(&s->building) || atomic_load(&s->pending)) { fprintf(stderr, "[fake] Destroy with work in flight\n"); abort(); }
  atomic_store(&s->dead, 1); atomic_fetch_add(&destroys, 1);
}
int MTLCodeGenServiceSetPluginPath(void *p, const char *path, const void *td, size_t tds) {
  (void)path; (void)td; (void)tds; alive(p, "SetPluginPath"); return 0;
}
void MTLCodeGenServiceBuildRequest(void *p, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  (void)plugin; (void)d; (void)sz;
#ifdef FAKE_3802  // the 3802 route's compilers (3802 and 31001): every request says so and fails
  (void)p; fprintf(stderr, "[fake3802] build type %u\n", type); cb(1, NULL, 0, "fake 3802"); return;
#endif
  struct svc *s = alive(p, "BuildRequest");
  atomic_fetch_add(&s->building, 1); atomic_fetch_add(&s->pending, 1); atomic_fetch_add(&builds, 1);
  int now = atomic_fetch_add(&inflight, 1) + 1, m = atomic_load(&maxin);
  while (now > m && !atomic_compare_exchange_weak(&maxin, &m, now)) {}
  void (*hook)(unsigned) = (void (*)(unsigned))dlsym(RTLD_DEFAULT, "nh_fake_build");
  if (hook) hook(type);
  const char *us = getenv("FAKE_SLEEP_US"); if (us) usleep((useconds_t)atoi(us));
  int twice = getenv("FAKE_TWICE") != NULL;
  atomic_fetch_sub(&inflight, 1);
  if (getenv("FAKE_ASYNC")) {
    reply_t c = (reply_t)_Block_copy(cb);  // released after the reply
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 50 * NSEC_PER_MSEC), dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{
      atomic_fetch_sub(&s->pending, 1);  // answered: a Destroy from now on is in order
      c(0, "native", 6, NULL); if (twice) c(0, "native", 6, NULL);
      _Block_release(c); });
    atomic_fetch_sub(&s->building, 1);
    return;
  }
  cb(0, "native", 6, NULL); if (twice) cb(0, "native", 6, NULL);
  atomic_fetch_sub(&s->pending, 1); atomic_fetch_sub(&s->building, 1);
}
// creates, destroys, builds, the most builds at once
void nh_fake_counts(int c[4]) { c[0] = creates; c[1] = destroys; c[2] = builds; c[3] = maxin; }
