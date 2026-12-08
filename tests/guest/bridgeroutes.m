/* tests/guest/bridgeroutes.sh: one import per route kind (a plain C function, a struct-typed one, an interposed
 * one, an ObjC message, an alias of another name at the same address) and a second call of each. */
#import <Foundation/Foundation.h>
#include <CoreGraphics/CoreGraphics.h>
#include <math.h>
#include <stdlib.h>
int main(void)
{
    for (int i = 0; i < 2; i++) {
        char *end;
        double d = strtod("1.5x", &end);
        CGRect r = CGRectUnion(CGRectMake(0, 0, 1, 1), CGRectMake(2, 2, 1, 1));
        NSRange g = [@"Hello" rangeOfString:@"l"];
        printf("%g %ld %g %lu %g %g\n", d, (long)(end > (char *)0), r.size.width, (unsigned long)g.location, sin(0.5),
               (double)sinl(0.5));
    }
    return 0;
}
