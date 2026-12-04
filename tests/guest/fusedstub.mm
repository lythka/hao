/*
 * Calls through import stubs (tests/guest/fusedstub.sh): the same call site
 * reaches a native function with the raw or the generic route, a guest
 * function the slot was rebound to, another native function, and the first
 * again; native calls that call back into guest code, release guest blocks,
 * raise ObjC and C++ exceptions through native frames, and are interrupted
 * by a signal whose handler leaves by siglongjmp. Output must equal native
 * arm64 under hao's JIT, interpreter and AOT.
 */
#import <Foundation/Foundation.h>
#include <objc/runtime.h>
#include <setjmp.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/time.h>
#include <stdexcept>

extern "C" id objc_retain(id);
extern "C" void objc_release(id);
extern "C" void *fused_rebind(const char *name, void *to);

static int deallocs, guest_labs_calls, guest_release_calls;

@interface Counted : NSObject
@property int tag;
@end
@implementation Counted
- (void)dealloc { deallocs++; [super dealloc]; }
@end

@interface Thrower : NSObject
@end
@implementation Thrower
- (void)dealloc
{
    [super dealloc];
    @throw [NSException exceptionWithName:@"FromDealloc" reason:@"thrown by -dealloc" userInfo:nil];
}
@end

/* each call site is its own function, so one BL (no tail call) is reached again and again */
#define SITE __attribute__((noinline, disable_tail_calls))
SITE static long call_labs(long x) { return labs(x); }
SITE static void call_release(id o) { objc_release(o); }
SITE static id call_retain(id o) { return objc_retain(o); }

static long guest_labs(long x) { guest_labs_calls++; return x < 0 ? 1000 - x : 1000 + x; }
static void (*real_release)(id);
static void guest_release(id o) { guest_release_calls++; real_release(o); }

static int cmp_throw(const void *a, const void *b)
{
    int x = *(const int *)a, y = *(const int *)b;
    if (x == 42 || y == 42) throw std::runtime_error("comparator saw 42");
    return x < y ? -1 : x > y;
}

static sigjmp_buf jb;
static volatile sig_atomic_t ticks;
static void on_alarm(int sig)
{
    (void)sig;
    if (++ticks == 3) siglongjmp(jb, 1);
}

int main(void)
{
    /* 1. raw and generic routes through the same sites, many times */
    Counted *c = [[Counted alloc] init];
    for (int k = 0; k < 100000; k++) { call_retain(c); call_release(c); }
    printf("1 retain/release: rc=%lu deallocs=%d\n", (unsigned long)[c retainCount], deallocs);
    long s = 0;
    for (long k = -50000; k < 50000; k++) s += call_labs(k);
    printf("1 labs sum=%ld\n", s);

    /* 2. a release that deallocates: guest -dealloc called back from inside the native call */
    for (int k = 0; k < 1000; k++) { Counted *o = [[Counted alloc] init]; call_release(o); }
    call_release(c);
    printf("2 deallocs=%d\n", deallocs);

    /* 3. the slot rebound: native -> guest -> another native -> back */
    void *orig = fused_rebind("_labs", (void *)guest_labs);
    printf("3 rebound=%d guest: %ld %ld calls=%d\n", orig != 0, call_labs(-7), call_labs(7), guest_labs_calls);
    fused_rebind("_labs", (void *)(uintptr_t)llabs);
    printf("3 other native: %ld %ld calls=%d\n", call_labs(-9), call_labs(9), guest_labs_calls);
    fused_rebind("_labs", orig);
    printf("3 restored: %ld %ld calls=%d\n", call_labs(-11), call_labs(11), guest_labs_calls);

    /* 4. objc_release interposed by a guest function that calls the real one, then restored */
    real_release = (void (*)(id))fused_rebind("_objc_release", (void *)guest_release);
    for (int k = 0; k < 100; k++) { Counted *o = [[Counted alloc] init]; call_release(o); }
    fused_rebind("_objc_release", (void *)real_release);
    for (int k = 0; k < 100; k++) { Counted *o = [[Counted alloc] init]; call_release(o); }
    printf("4 interposed=%d deallocs=%d\n", guest_release_calls, deallocs);

    /* 5. guest blocks released by the native runtime: copy and dispose helpers are guest code */
    for (int k = 0; k < 200; k++) {
        Counted *cap = [[Counted alloc] init];
        cap.tag = k;
        int (^blk)(int) = ^(int x) { return x + cap.tag; };
        id heap = (id)Block_copy(blk);
        [cap release];
        if (((int (^)(int))heap)(1) != k + 1) printf("5 block result wrong at %d\n", k);
        call_release(heap);
    }
    printf("5 block deallocs=%d\n", deallocs);

    /* 6. an ObjC exception from -dealloc, raised inside objc_release, caught by the caller */
    int caught = 0;
    for (int k = 0; k < 20; k++) {
        Thrower *t = [[Thrower alloc] init];
        @try { call_release(t); } @catch (NSException *e) { if ([[e name] isEqualToString:@"FromDealloc"]) caught++; }
    }
    printf("6 objc exceptions caught=%d\n", caught);

    /* 7. a C++ exception from a guest comparator, through native qsort */
    int v[64];
    for (int k = 0; k < 64; k++) v[k] = (k * 37) % 64;
    caught = 0;
    for (int k = 0; k < 20; k++) {
        try { qsort(v, 64, sizeof v[0], cmp_throw); } catch (const std::runtime_error &e) { caught += !strcmp(e.what(), "comparator saw 42"); }
    }
    printf("7 c++ exceptions caught=%d\n", caught);

    /* 8. a signal interrupting fused native calls, its handler leaving by siglongjmp */
    signal(SIGALRM, on_alarm);
    struct itimerval it = {{0, 2000}, {0, 2000}};
    volatile long spins = 0;
    if (!sigsetjmp(jb, 1)) {
        setitimer(ITIMER_REAL, &it, NULL);
        Counted *o = [[Counted alloc] init];
        for (;;) { call_retain(o); call_release(o); spins += call_labs(-1); }
    }
    struct itimerval off = {{0, 0}, {0, 0}};
    setitimer(ITIMER_REAL, &off, NULL);
    printf("8 left by siglongjmp after %d signals, spun=%d\n", (int)ticks, spins > 0);
    printf("done %ld\n", call_labs(-3));
    return 0;
}
