/* A stand-in for ThreadSanitizer's runtime (tests/guest/tsansync.sh): the annotations hao uses, with a
 * per-thread ignore depth, and probes the guest calls natively. Linked into a test front end, so it is in
 * the process before libhao initializes, as an inserted TSan runtime is. */
#include <pthread.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
static pthread_key_t key;
static atomic_long begins, ends, bad_end, bad_nest, probes, probes_ignored, exits_ignored;
static void on_exit_thread(void *v) { if ((long)v) exits_ignored++; }
__attribute__((constructor)) static void init(void) { pthread_key_create(&key, on_exit_thread); }
static long depth(void) { return (long)pthread_getspecific(key); }
void __tsan_init(void) {}
void AnnotateIgnoreSyncBegin(const char *f, int l)
{
    (void)f; (void)l;
    begins++;
    if (depth()) bad_nest++;
    pthread_setspecific(key, (void *)(depth() + 1));
}
void AnnotateIgnoreSyncEnd(const char *f, int l)
{
    (void)f; (void)l;
    ends++;
    if (!depth()) { bad_end++; return; }
    pthread_setspecific(key, (void *)(depth() - 1));
}
/* called by the guest as a native function: synchronization must be observed here */
void tsansync_probe(void) { probes++; if (depth()) probes_ignored++; }
void tsansync_report(void)
{
    printf("tsansync: mode %s, probes %ld ignored %ld, bad end %ld, nested begin %ld, threads ended ignoring %ld\n",
           begins ? "on" : "off", (long)probes, (long)probes_ignored, (long)bad_end, (long)bad_nest, (long)exits_ignored);
}
