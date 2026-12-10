/*
 * Guest objc_msgSend timing: N messages of each shape, to native methods
 * (integer result, an object argument, a struct result the signature path
 * places, a class method, a super send, a variadic list and a format the
 * runtime rewrites) and to a guest method. Then the same messages after
 * their methods' IMPs change (method_exchangeImplementations,
 * method_setImplementation and back), which must reach the new IMP. stdout
 * is the checksum of every result, compared with native arm64; stderr has
 * one "msgsend SHAPE ns=..." line per shape, informational.
 *   msgsend_bench N
 */
#import <Foundation/Foundation.h>
#include <mach/mach_time.h>
#include <objc/runtime.h>
#include <stdio.h>
#include <stdlib.h>

@interface Guest : NSObject
- (long)value;
@end
@implementation Guest
- (long)value { return 7; }
@end

@interface GuestArray : NSMutableArray
@end
@implementation GuestArray {
    NSMutableArray *_a;
}
- (instancetype)init { if ((self = [super init])) _a = [NSMutableArray new]; return self; }
- (NSUInteger)count { return _a.count; }
- (id)objectAtIndex:(NSUInteger)i { return [_a objectAtIndex:i]; }
- (void)insertObject:(id)o atIndex:(NSUInteger)i { [_a insertObject:o atIndex:i]; }
- (void)removeObjectAtIndex:(NSUInteger)i { [_a removeObjectAtIndex:i]; }
- (void)addObject:(id)o { [_a addObject:o]; }
- (void)removeLastObject { [_a removeLastObject]; }
- (void)replaceObjectAtIndex:(NSUInteger)i withObject:(id)o { [_a replaceObjectAtIndex:i withObject:o]; }
/* a super send to a native method: -[NSObject hash] */
- (NSUInteger)superHash { return [super hash] != 0; }
@end

static unsigned long array_var(void)
{
    @autoreleasepool { return [[NSArray arrayWithObjects:@"a", @"b", @"c", nil] count]; }
}
static unsigned long format(long i)
{
    @autoreleasepool { return [[NSString stringWithFormat:@"%ld-%@", i & 7, @"x"] length]; }
}

static double ns_per(uint64_t t0, uint64_t t1, long n)
{
    mach_timebase_info_data_t tb;
    mach_timebase_info(&tb);
    return (double)(t1 - t0) * tb.numer / tb.denom / (double)n;
}

#define SHAPE(NAME, EXPR)                                         \
    do {                                                          \
        uint64_t t0 = mach_absolute_time();                       \
        unsigned long acc = 0;                                    \
        for (long i = 0; i < n; i++) acc += (unsigned long)(EXPR); \
        uint64_t t1 = mach_absolute_time();                       \
        printf("%s %lu\n", NAME, acc);                            \
        fprintf(stderr, "msgsend %-10s ns=%.1f\n", NAME, ns_per(t0, t1, n)); \
    } while (0)

int main(int argc, char **argv)
{
    long n = argc > 1 ? atol(argv[1]) : 100000;
    @autoreleasepool {
        NSMutableArray *arr = [NSMutableArray arrayWithObjects:@"a", @"b", @"c", nil];
        NSString *str = [NSString stringWithFormat:@"%@-%d-a string long enough not to be tagged", @"x", 42];
        NSValue *pt = [NSValue valueWithPoint:NSMakePoint(1.5, 2.5)];
        NSDictionary *dict = @{@"k" : @"v"};
        Guest *g = [Guest new];
        GuestArray *ga = [GuestArray new];
        SHAPE("count", [arr count]);
        SHAPE("length", [str length]);
        SHAPE("objforkey", [dict objectForKey:@"k"] != nil);
        SHAPE("point", (long)[pt pointValue].y);
        SHAPE("class", [NSString superclass] != nil);
        SHAPE("super", [ga superHash]);
        SHAPE("guest", [g value]);
        long m = n / 10;
        { long n = m; SHAPE("arrayvar", array_var()); }
        { long n = m; SHAPE("format", format(i)); }
        /* the IMP behind a message changes: the next one runs the new IMP */
        Class sc = object_getClass(str);
        Method up = class_getInstanceMethod(sc, @selector(uppercaseString)),
               low = class_getInstanceMethod(sc, @selector(lowercaseString));
        printf("swizzle before %s %s\n", [[str uppercaseString] UTF8String], [[str lowercaseString] UTF8String]);
        method_exchangeImplementations(up, low);
        printf("swizzle exchanged %s %s\n", [[str uppercaseString] UTF8String], [[str lowercaseString] UTF8String]);
        method_exchangeImplementations(up, low);
        printf("swizzle back %s %s\n", [[str uppercaseString] UTF8String], [[str lowercaseString] UTF8String]);
        IMP old = method_setImplementation(up, class_getMethodImplementation(sc, @selector(capitalizedString)));
        printf("swizzle set %s\n", [[str uppercaseString] UTF8String]);
        method_setImplementation(up, old);
        printf("swizzle restored %s\n", [[str uppercaseString] UTF8String]);
    }
    return 0;
}
