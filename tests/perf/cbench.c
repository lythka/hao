/*
 * Per-call cost of guest calls of native C functions in a process that links
 * only libSystem (no Foundation, no Swift), as daemons and tools are
 * (tests/perf/run.sh): an import (strlen) and a native function through a
 * pointer (abs). stdout is a checksum (compared with native arm64); stderr has
 * one "cbench SHAPE ns=..." line per shape.
 *   cbench [N]
 */
#include <dlfcn.h>
#include <mach/mach_time.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static double ns_per(uint64_t t0, uint64_t t1, long n)
{
    mach_timebase_info_data_t tb;
    mach_timebase_info(&tb);
    return (double)(t1 - t0) * tb.numer / tb.denom / (double)n;
}

int main(int argc, char **argv)
{
    long n = argc > 1 ? atol(argv[1]) : 200000;
    const char *volatile s = "a native call";
    int (*volatile f)(int) = (int (*)(int))dlsym(RTLD_DEFAULT, "abs");
    unsigned long acc = 0;
    uint64_t t0 = mach_absolute_time();
    for (long i = 0; i < n; i++) acc += strlen(s) + (i & 1);
    uint64_t t1 = mach_absolute_time();
    printf("import %lu\n", acc);
    fprintf(stderr, "cbench import    ns=%.1f\n", ns_per(t0, t1, n));
    acc = 0;
    t0 = mach_absolute_time();
    for (long i = 0; i < n; i++) acc += (unsigned long)f((int)-i);
    t1 = mach_absolute_time();
    printf("pointer %lu\n", acc);
    fprintf(stderr, "cbench pointer   ns=%.1f\n", ns_per(t0, t1, n));
    return 0;
}
