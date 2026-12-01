// long double in type encodings: @encode(long double) is 'D', 8 bytes on arm64.
// Native Foundation sizes 'D' as the 16-byte x87 type, so NSGetSizeAndAlignment
// answers 16 and an NSValue of a structure that holds a long double refuses the
// guest's 16-byte buffer (an exception). hao answers the guest's size and
// converts NSValue's bytes between the layouts (abi.c hao_ld_value_*).
// build: -framework Foundation
#import <Foundation/Foundation.h>
struct LD { long double a; int b; };
int main(void) {
    @autoreleasepool {
        NSUInteger sz, al;
        NSGetSizeAndAlignment(@encode(long double), &sz, &al);
        printf("D size %lu align %lu\n", (unsigned long)sz, (unsigned long)al);
        struct LD in = { 1.5L, 7 }, out = { 0, 0 };
        NSValue *v = [NSValue valueWithBytes:&in objCType:@encode(struct LD)];
        [v getValue:&out size:sizeof out];
        printf("NSValue %.2Lf %d\n", out.a, out.b);
        printf("objCType kept %d\n", strcmp([v objCType], @encode(struct LD)) == 0);
        NSGetSizeAndAlignment(@encode(struct LD), &sz, &al);
        printf("LD size %lu align %lu\n", (unsigned long)sz, (unsigned long)al);
        long double x = -2.25L, y = 0, arr[3] = {1, 2, 3}, brr[3] = {0, 0, 0};
        NSValue *w = [NSValue value:&x withObjCType:@encode(long double)];
        [w getValue:&y];
        NSValue *u = [[NSValue alloc] initWithBytes:arr objCType:@encode(long double[3])];
        [u getValue:brr size:sizeof brr];
        printf("D %.2Lf array %.1Lf %.1Lf %.1Lf\n", y, brr[0], brr[1], brr[2]);
    }
    return 0;
}
