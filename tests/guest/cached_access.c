/* Adjacent cached-result tests: exact guest state and observable slow path. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <signal.h>
#include <sys/time.h>
#include <sys/ucontext.h>
#include <time.h>

static volatile unsigned resolves;
__attribute__((used, noinline)) uint64_t cached_resolve(uint64_t *slot)
{
    resolves++;
    return *slot = 0x2468;
}
extern char cached_tag[], cached_return[];
__attribute__((naked, noinline)) uint64_t cached_access(uint64_t *slot)
{
    __asm__("stp x19, x20, [sp, #-32]!\n"
            "stp x29, x30, [sp, #16]\nadd x29, sp, #16\n"
            "mov x19, x0\nldr x0, [x0]\ncbz x0, 1f\n"
            ".globl _cached_tag\n_cached_tag:\ntbz w0, #0, 2f\n"
            "1: mov x0, x19\nbl _cached_resolve\n"
            "2:\n.globl _cached_return\n_cached_return:\n"
            "ldp x29, x30, [sp, #16]\nldp x19, x20, [sp], #32\nret");
}
/* No callee writes flags on the cached path. Capture before C can clobber them. */
typedef struct { uint64_t value, flags; } answer;
__attribute__((naked, noinline)) static answer flagged(uint64_t *slot, uint64_t flags)
{
    __asm__("stp x29, x30, [sp, #-16]!\nmsr nzcv, x1\nbl _cached_access\n"
            "mrs x1, nzcv\nldp x29, x30, [sp], #16\nret");
}
__attribute__((naked, noinline)) static answer dirty_pair(uint64_t value)
{
    __asm__("cmp x0, #2\ncbz x0, 1f\ntbz w0, #0, 2f\n"
            "1: mov x0, #0x2468\n2: mrs x1, nzcv\nret");
}
/* Deliberately not the admitted pair: a 32-bit null test has different
 * behavior when only the high half is nonzero. */
__attribute__((naked, noinline)) static uint64_t narrow_pair(uint64_t value)
{
    __asm__("cbz w0, 1f\ntbz w0, #0, 2f\n1: mov x0, #0x2468\n2: ret");
}
static uint64_t ns(void)
{
    struct timespec t; clock_gettime(CLOCK_MONOTONIC, &t);
    return (uint64_t)t.tv_sec * 1000000000 + t.tv_nsec;
}
static volatile sig_atomic_t edited, edits, tag_edits;
static void sample(int sig, siginfo_t *info, void *context)
{
    (void)sig; (void)info;
    ucontext_t *uc = context;
    uintptr_t pc = __darwin_arm_thread_state64_get_pc(uc->uc_mcontext->__ss);
    /* Rosetta may expose no interrupt point in the tiny tag test. Keep its
     * count separate, and also sample the cached return's two stack loads. */
    if (pc != (uintptr_t)cached_tag && pc != (uintptr_t)cached_return && pc != (uintptr_t)cached_return+4) return;
    if (pc == (uintptr_t)cached_tag) tag_edits++;
    uc->uc_mcontext->__ss.__x[0] = 0x4320;
    /* Edit x19 only at the tag test, before any instruction restores it.
     * Existing translated epilogues can report an LDP PC after its stores
     * have committed; editing its destination then is a separate precise-
     * restart problem. x0 is untouched throughout both return instructions. */
    if (pc == (uintptr_t)cached_tag) uc->uc_mcontext->__ss.__x[19] = 0x7650;
    edited = 1; edits++;
}
int main(int argc, char **argv)
{
    unsigned mode = argc > 1 ? (unsigned)strtoul(argv[1], 0, 0) : 0;
    unsigned n = argc > 2 ? (unsigned)strtoul(argv[2], 0, 0) : 100000;
    if (!n || n > 1000000000 || mode > 3) return 2;
    if (!mode) {
        uint64_t values[] = {0, 1, 2, 0x100000000ull, UINT64_MAX, UINT64_MAX-1};
        for (unsigned i=0; i<sizeof values/sizeof *values; i++) {
            uint64_t slot=values[i], want=(!slot || (slot&1)) ? 0x2468 : slot;
            unsigned before=resolves;
            if (cached_access(&slot)!=want || slot!=want || resolves-before!=(!values[i] || (values[i]&1))) return 1;
        }
        for (unsigned f=0; f<16; f++) {
            uint64_t slot=0x8000000000000002ull; answer a=flagged(&slot,(uint64_t)f<<28);
            if (a.value!=slot || a.flags!=((uint64_t)f<<28)) return 1;
        }
        for (unsigned i=0; i<sizeof values/sizeof *values; i++) {
            uint64_t v=values[i], diff=v-2;
            uint64_t flags=((diff>>63)<<31) | ((uint64_t)(!diff)<<30) |
                ((uint64_t)(v>=2)<<29) | ((((v^2)&(v^diff))>>63)<<28);
            answer a=dirty_pair(v);
            if (a.value!=(!v || (v&1) ? 0x2468 : v) || a.flags!=flags) return 1;
            if (narrow_pair(v)!=(!(uint32_t)v || (v&1) ? 0x2468 : v)) return 1;
        }
        puts("cached access: values, slow-path effects and NZCV match"); return 0;
    }
    if (mode==3) {
        struct sigaction sa={0}; sa.sa_sigaction=sample; sa.sa_flags=SA_SIGINFO; sigemptyset(&sa.sa_mask);
        if (sigaction(SIGALRM,&sa,0)) return 2;
        struct itimerval timer={{0,1000},{0,1000}};
        if (setitimer(ITIMER_REAL,&timer,0)) return 2;
        uint64_t slot=0x2468; unsigned lost=0;
        for (unsigned i=0; i<n; i++) {
            edited=0; uint64_t v=cached_access(&slot);
            if (v!=(edited ? 0x4320u : 0x2468u)) lost++;
        }
        timer=(struct itimerval){{0,0},{0,0}}; setitimer(ITIMER_REAL,&timer,0);
        fprintf(stderr,"sampled cached-path edits=%d tag_edits=%d lost=%u\n",edits,tag_edits,lost);
        if (!edits || lost) return 1;
        puts("cached access: signal register edits preserved"); return 0;
    }
    uint64_t slot=0x2468, sum=0, start=ns();
    for (unsigned i=0; i<n; i++) {
        if (mode==2) slot=(i&1); /* both slow-path predicates, with observable writes */
        sum+=cached_access(&slot);
    }
    uint64_t elapsed=ns()-start;
    printf("%u %llu %u\n",mode,(unsigned long long)sum,resolves);
    fprintf(stderr,"%.3f ns/call\n",(double)elapsed/n);
    return 0;
}
