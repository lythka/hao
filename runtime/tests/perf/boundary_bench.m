/*
 * Per-call cost of hao's native boundary, one shape at a time (tests/perf/run.sh):
 * guest calls of native C functions (plain, through a function pointer, a
 * native IMP called bare), native calls back into guest code (a qsort
 * comparator, a CFArray applier), native invokes of guest blocks (an NSArray
 * enumeration, dispatch_sync), enum-converting messages and a guest override
 * native code calls with one, and guest invokes of native blocks. stdout is a
 * checksum of every result (compared with native arm64); stderr has one
 * "boundary SHAPE ns=..." line per shape, per call or per element.
 *   boundary_bench [N] [SHAPE|all] [segvmask]
 */
#import <AppKit/AppKit.h>
#include <CoreFoundation/CoreFoundation.h>
#include <dispatch/dispatch.h>
#include <dlfcn.h>
#include <signal.h>
#include <unistd.h>
#include <mach/mach_time.h>
#include <objc/message.h>
#include <objc/runtime.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static double ns_per(uint64_t t0, uint64_t t1, long n)
{
    mach_timebase_info_data_t tb;
    mach_timebase_info(&tb);
    return (double)(t1 - t0) * tb.numer / tb.denom / (double)n;
}

static const char *only;
#define UNPAREN(...) __VA_ARGS__
#define SHAPE(NAME, PER, SETUP, EXPR)                                            \
    do {                                                                         \
        if (only && strcmp(only, "all") && strcmp(only, NAME)) break;                                \
        UNPAREN SETUP;                                                           \
        uint64_t t0 = mach_absolute_time();                                      \
        unsigned long acc = 0;                                                   \
        for (long i = 0; i < n; i++) acc += (unsigned long)(EXPR);               \
        uint64_t t1 = mach_absolute_time();                                      \
        printf("%s %lu\n", NAME, acc);                                           \
        fprintf(stderr, "boundary %-12s ns=%.1f\n", NAME, ns_per(t0, t1, n * (long)(PER))); \
    } while (0)

static int cmp_long(const void *a, const void *b)
{
    long x = *(const long *)a, y = *(const long *)b;
    return (x > y) - (x < y);
}
static void applier(const void *value, void *ctx) { *(long *)ctx += (long)value; }
static void on_segv(int sig) { (void)sig; _exit(3); }
/* a guest cell answering its own alignment: NSControl's alignment calls it */
@interface BenchCell : NSTextFieldCell
@end
@implementation BenchCell
- (NSTextAlignment)alignment { return NSTextAlignmentRight; }
@end

int main(int argc, char **argv)
{
    long n = argc > 1 ? atol(argv[1]) : 100000;
    only = argc > 2 ? argv[2] : NULL;
    /* a crash handler with every signal in its mask (sigfillset), as crash reporters install */
    if (argc > 3 && !strcmp(argv[3], "segvmask")) {
        struct sigaction sa = {0};
        sa.sa_handler = on_segv;
        sigfillset(&sa.sa_mask);
        sigaction(SIGSEGV, &sa, NULL);
    }
    @autoreleasepool {
        /* a native C function bound by import */
        SHAPE("cfunc", 1, (CFStringRef s = CFSTR("boundary")), CFStringGetLength(s) + (i & 1));
        /* a native function through a pointer the guest got from dlsym: the bare-address path */
        SHAPE("cfuncptr", 1, (size_t (*volatile f)(const char *) = (size_t (*)(const char *))dlsym(RTLD_DEFAULT, "strlen")),
              f("boundary") + (i & 1));
        /* a native IMP the guest calls directly (methodForSelector): plan typed by the ObjC runtime */
        SHAPE("impbare", 1,
              (NSArray *a = @[ @1, @2, @3 ];
              NSUInteger (*volatile imp)(id, SEL) = (NSUInteger (*)(id, SEL))[a methodForSelector:@selector(count)]),
              imp(a, @selector(count)));
        /* the same IMP called with another selector than the one it was typed by */
        SHAPE("impothersel", 1,
              (NSArray *a = @[ @1, @2, @3 ];
              NSUInteger (*volatile imp)(id, SEL) = (NSUInteger (*)(id, SEL))[a methodForSelector:@selector(count)];
              (void)imp(a, @selector(count))),
              imp(a, (i & 1) ? @selector(count) : @selector(hash)) != 0);
        /* native code calling a guest function pointer: 8 elements, about 17 comparisons per sort */
        SHAPE("qsortcb", 17,
              (long v[8]),
              (memcpy(v, (long[8]){5, 3, 7, 1, 8, 2, 6, 4}, sizeof v), qsort(v, 8, sizeof(long), cmp_long), v[0] + v[7]));
        /* CFArrayApplyFunction: one guest call per element */
        SHAPE("applier", 16,
              (CFMutableArrayRef arr = CFArrayCreateMutable(NULL, 16, NULL);
              for (long k = 0; k < 16; k++) CFArrayAppendValue(arr, (const void *)(k + 1))),
              ({ long sum = 0; CFArrayApplyFunction(arr, CFRangeMake(0, 16), applier, &sum); sum; }));
        /* native enumeration invoking a guest block per element */
        SHAPE("enumblock", 16,
              (NSMutableArray *arr = [NSMutableArray array];
              for (long k = 0; k < 16; k++)[arr addObject:@(k)]),
              ({ __block long sum = 0; [arr enumerateObjectsUsingBlock:^(id o, NSUInteger idx, BOOL *stop) { sum += idx; }]; sum; }));
        /* dispatch_sync of a guest block onto a serial queue */
        SHAPE("dispatchsync", 1, (dispatch_queue_t q = dispatch_queue_create("bench", NULL)),
              ({ __block long r = 0; dispatch_sync(q, ^{ r = i & 3; }); r; }));
        /* a message whose selector has an enum argument or result hao converts (NSTextAlignment) */
        SHAPE("enumsel", 1, (NSParagraphStyle *ps = [NSParagraphStyle defaultParagraphStyle]), (long)[ps alignment] + 1);
        /* a native call of a guest override whose result hao converts (NSControl's alignment asks the guest cell) */
        SHAPE("enumcb", 1, (NSTextField *tf = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 10, 10)]; tf.cell = [BenchCell new]),
              (long)[tf alignment] + 1);
        /* a non-variadic message whose selector has a Format: keyword (decided per message as a variadic candidate) */
        SHAPE("formatsel", 1, (NSDateFormatter *df = [NSDateFormatter new]; NSString *f = @"yyyy"),
              ([df setDateFormat:f], 1));
        /* a guest invoke of a native block (libdispatch's wrapper around a guest block) */
        SHAPE("nativeblock", 1,
              (__block long hits = 0;
              dispatch_block_t blk = dispatch_block_create(0, ^{ hits++; })),
              (blk(), hits));
    }
    return 0;
}
