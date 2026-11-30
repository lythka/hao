/* A stand-in for ThreadSanitizer's runtime (tests/guest/tsanpc.sh): the shadow stack __tsan_func_entry and
 * __tsan_func_exit keep, the access entries with and without their _pc variants, and an interceptor-like
 * probe. Each records the return addresses the real runtime would report. Built for x86_64 (linked into a
 * test front end, so it is in the process before libhao initializes) and arm64 (inserted natively).
 * tsanpc_probe.c, a separate image, answers the guest's questions about what was recorded. */
#include <pthread.h>
#include <stdint.h>
#include <stdlib.h>
typedef struct { void *pc[256]; int n; } shadow;
static pthread_key_t key;
static __attribute__((constructor)) void init(void) { pthread_key_create(&key, free); }
static shadow *sh(void)
{
    shadow *s = pthread_getspecific(key);
    if (!s) { s = calloc(1, sizeof *s); pthread_setspecific(key, s); }
    return s;
}
static void *last;
void __tsan_init(void) {}
void AnnotateIgnoreSyncBegin(const char *f, int l) { (void)f; (void)l; }
void AnnotateIgnoreSyncEnd(const char *f, int l) { (void)f; (void)l; }
void __tsan_func_entry(void *pc) { shadow *s = sh(); if (s->n < 256) s->pc[s->n] = pc; s->n++; }
void __tsan_func_exit(void) { sh()->n--; }
#define CALLER __builtin_extract_return_addr(__builtin_return_address(0))
void __tsan_write4(void *a) { (void)a; last = CALLER; }
void __tsan_write4_pc(void *a, void *pc) { (void)a; last = pc; }
void __tsan_read_range(void *a, unsigned long n) { (void)a; (void)n; last = CALLER; }
void __tsan_read_range_pc(void *a, unsigned long n, void *pc) { (void)a; (void)n; last = pc; }
/* read by tsanpc_probe.c, natively: the test's own questions are not calls into the runtime's image */
void *tsanpc_rt_last(void) { return last; }
int tsanpc_rt_depth(void) { return sh()->n; }
/* as an interceptor records: its caller, then the shadow stack innermost first */
int tsanpc_where(void **out, int max)
{
    shadow *s = sh();
    int k = 0;
    if (k < max) out[k++] = CALLER;
    for (int j = s->n - 1; j >= 0 && k < max; j--) out[k++] = j < 256 ? s->pc[j] : 0;
    return k;
}
