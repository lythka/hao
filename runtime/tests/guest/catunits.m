// Mac Catalyst UIKit C functions typed by interface-unit records from the Mac Catalyst SDK headers, checked against
// both binaries (tests/guest/catunits.sh): CGRect, CGSize and CGPoint by value (Apple arm64 homogeneous
// floating-point aggregates in v0-v3; SysV xmm pairs or memory), a BOOL and a double after an aggregate, aggregate
// results. Prints values only, so native arm64 and every hao mode compare line for line.
#import <UIKit/UIKit.h>
#include <stdio.h>
#include <string.h>

static void pixels(const char *what, CGContextRef cg, int w, int h)
{
    const unsigned char *p = CGBitmapContextGetData(cg);
    size_t row = CGBitmapContextGetBytesPerRow(cg);
    unsigned long sum = 0;
    int lit = 0;
    for (int y = 0; y < h; y++)
        for (int x = 0; x < w; x++) {
            const unsigned char *q = p + y * row + x * 4;
            sum = sum * 31 + q[0] + q[1] * 3 + q[2] * 5 + q[3] * 7;
            if (q[3]) lit++;
        }
    printf("%s: %d of %d pixels set, sum %lu\n", what, lit, w * h, sum);
}

int main(void)
{
    @autoreleasepool {
        CGPoint pt = CGPointFromString(@"{12.5, -3.25}");
        printf("CGPointFromString: %.3f %.3f\n", pt.x, pt.y);
        CGSize sz = CGSizeFromString(@"{7, 9.5}");
        printf("CGSizeFromString: %.3f %.3f\n", sz.width, sz.height);
        printf("NSStringFromCGPoint: %s\n", NSStringFromCGPoint(CGPointMake(1.5, 2.25)).UTF8String);
        printf("NSStringFromCGSize: %s\n", NSStringFromCGSize(CGSizeMake(640, 480.5)).UTF8String);

        // a 16x12 bitmap at scale 1, not opaque: CGSize in v0/v1 (xmm0/xmm1), BOOL in w0 (edi), scale in d2 (xmm2)
        UIGraphicsBeginImageContextWithOptions(CGSizeMake(16, 12), NO, 1.0);
        CGContextRef cg = UIGraphicsGetCurrentContext();
        printf("context: %s\n", cg ? "yes" : "no");
        if (!cg) return 1;
        printf("context size: %zu x %zu\n", CGBitmapContextGetWidth(cg), CGBitmapContextGetHeight(cg));
        CGContextSetRGBFillColor(cg, 1.0, 0.5, 0.25, 1.0);
        // a CGRect by value: v0-v3 on arm64, memory on x86_64
        UIRectFill(CGRectMake(2, 3, 5, 4));
        pixels("after UIRectFill(2,3,5,4)", cg, 16, 12);
        UIRectFill(CGRectMake(10.5, 0, 3, 12));
        pixels("after UIRectFill(10.5,0,3,12)", cg, 16, 12);
        UIImage *img = UIGraphicsGetImageFromCurrentImageContext();
        printf("image: %.0f x %.0f scale %.1f\n", img.size.width, img.size.height, img.scale);
        UIGraphicsEndImageContext();
        printf("context after end: %s\n", UIGraphicsGetCurrentContext() ? "yes" : "no");

        UIGraphicsBeginImageContext(CGSizeMake(3, 2));
        printf("UIGraphicsBeginImageContext: %zu x %zu\n", CGBitmapContextGetWidth(UIGraphicsGetCurrentContext()),
               CGBitmapContextGetHeight(UIGraphicsGetCurrentContext()));
        UIGraphicsEndImageContext();
        NSData *png = UIImagePNGRepresentation(img);
        printf("PNG: %s\n", png.length > 8 && !memcmp(png.bytes, "\x89PNG", 4) ? "valid" : "invalid");
    }
    return 0;
}
