/*
 * HAO_DLSYM misses (hao/dlsym_once.h) against libhao's hao_dlsym_miss:
 *   promote  a library opened RTLD_LOCAL exports the name, so the miss is
 *            not kept: after dlopen RTLD_GLOBAL of the same library the
 *            very next lookup finds it (0 extra calls)
 *   load     a name no loaded image exports is kept as a miss; the first
 *            lookup after dlopen of a library that exports it finds it
 *   kept     a kept miss costs no dlsym: N lookups of an absent name, ns each
 *   dlsym_promotion LIB.dylib LIB2.dylib
 */
#include "hao/dlsym_once.h"
#include <mach/mach_time.h>
#include <stdio.h>

static void *promoted(void) { return HAO_DLSYM("hao_test_promoted_symbol"); }
static void *loaded(void) { return HAO_DLSYM("hao_test_loaded_symbol"); }
static void *absent(void) { return HAO_DLSYM("hao_test_absent_symbol_xyz"); }

int main(int argc, char **argv)
{
    if (argc < 3) return 2;
    int fail = 0;
    void *local = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!local) { printf("FAIL promote: %s\n", dlerror()); return 1; }
    for (int k = 0; k < 2000; k++) if (promoted()) { printf("FAIL promote: found while RTLD_LOCAL\n"); return 1; }
    if (!dlopen(argv[1], RTLD_NOW | RTLD_GLOBAL)) { printf("FAIL promote: %s\n", dlerror()); return 1; }
    void *direct = dlsym(RTLD_DEFAULT, "hao_test_promoted_symbol"), *site = promoted();
    if (direct && site == direct) printf("PASS promote: found on the first call after RTLD_GLOBAL\n");
    else { printf("FAIL promote: direct=%p site=%p\n", direct, site); fail = 1; }

    for (int k = 0; k < 2000; k++) if (loaded()) { printf("FAIL load: found before the load\n"); return 1; }
    if (!dlopen(argv[2], RTLD_NOW | RTLD_LOCAL | RTLD_FIRST)) { printf("FAIL load: %s\n", dlerror()); return 1; }
    /* RTLD_LOCAL: still invisible to RTLD_DEFAULT, and now exported by a loaded image */
    if (loaded()) { printf("FAIL load: found while RTLD_LOCAL\n"); fail = 1; }
    if (!dlopen(argv[2], RTLD_NOW | RTLD_GLOBAL)) { printf("FAIL load: %s\n", dlerror()); return 1; }
    direct = dlsym(RTLD_DEFAULT, "hao_test_loaded_symbol"); site = loaded();
    if (direct && site == direct) printf("PASS load: found on the first call after the load\n");
    else { printf("FAIL load: direct=%p site=%p\n", direct, site); fail = 1; }

    long n = 200000;
    mach_timebase_info_data_t tb;
    mach_timebase_info(&tb);
    absent();
    uint64_t t0 = mach_absolute_time();
    long got = 0;
    for (long i = 0; i < n; i++) got += absent() != NULL;
    double ns = (double)(mach_absolute_time() - t0) * tb.numer / tb.denom / (double)n;
    /* a kept miss is two loads; an unkept one is a dlsym walk of every image (microseconds) */
    if (!got && ns < 200) printf("PASS kept: an absent name costs %.1f ns per lookup\n", ns);
    else { printf("FAIL kept: %.1f ns per lookup, %ld found\n", ns, got); fail = 1; }
    return fail;
}
