/*
 * Per-call cost of calls that a guest image from the arm64e dyld shared cache
 * makes into native-backed libraries (tests/perf/run.sh): strcount() of
 * /usr/lib/rdma/libccan.dylib (an ARM-only cache library, run as guest code)
 * calls strstr() through the cache's stub island, which hao redirects to the
 * native function. "direct" first calls strstr directly from the main image,
 * so the native function already has its own entry in the thread's target
 * cache when strcount first reaches it (the case of objc_retain, swift_retain
 * or CF functions that every guest image also imports). stdout is a checksum (compared with
 * native arm64); stderr has one "dsc SHAPE ns=..." line per shape, the cost of
 * one strcount() call with two strstr() calls; "threads" is the wall time of
 * four threads doing "direct" at once, per call of one thread.
 *   dscbench [N]
 */
#include <mach/mach_time.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

size_t strcount(const char *h, const char *n);

static double ns_per(uint64_t t0, uint64_t t1, long n)
{
    mach_timebase_info_data_t tb;
    mach_timebase_info(&tb);
    return (double)(t1 - t0) * tb.numer / tb.denom / (double)n;
}

static void run(const char *shape, long n)
{
    const char *volatile h = "xabyx";
    const char *volatile k = "ab";
    unsigned long acc = 0;
    uint64_t t0 = mach_absolute_time();
    for (long i = 0; i < n; i++) acc += strcount(h, k) + (i & 1);
    uint64_t t1 = mach_absolute_time();
    printf("%s %lu\n", shape, acc);
    fprintf(stderr, "dsc %-8s ns=%.1f\n", shape, ns_per(t0, t1, n));
}

static long per_thread;
static void *worker(void *arg)
{
    (void)arg;
    const char *volatile h = "xabyx";
    unsigned long acc = strstr(h, "ab") != NULL;   /* the direct entry, per thread */
    for (long i = 0; i < per_thread; i++) acc += strcount(h, "ab");
    return (void *)acc;
}

int main(int argc, char **argv)
{
    long n = argc > 1 ? atol(argv[1]) : 100000;
    const char *volatile h = "xaby";
    printf("strstr %d\n", strstr(h, "ab") != NULL);   /* strstr reached directly before strcount calls it */
    run("direct", n);
    /* four threads at once: a process-wide lock on this path would serialize them */
    pthread_t th[3];
    per_thread = n;
    uint64_t t0 = mach_absolute_time();
    for (int k = 0; k < 3; k++) pthread_create(&th[k], NULL, worker, NULL);
    unsigned long acc = (unsigned long)worker(NULL);   /* the main thread is the fourth */
    for (int k = 0; k < 3; k++) { void *r; pthread_join(th[k], &r); acc += (unsigned long)r; }
    uint64_t t1 = mach_absolute_time();
    printf("threads %lu\n", acc);
    fprintf(stderr, "dsc %-8s ns=%.1f\n", "threads", ns_per(t0, t1, n));
    return 0;
}
