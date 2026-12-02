// A Mac Catalyst UIKit program that only starts UIKit and prints a few values (tests/guest/catstart.sh). Loading
// UIKit registers the guest classes of the iOSSupport images; a method there can carry a selector reference that
// is not a selector, which class registration must not read as one.
#import <UIKit/UIKit.h>
#include <stdio.h>

int main(void)
{
    @autoreleasepool {
        CGFloat r = 0, g = 0, b = 0, a = 0;
        [[UIColor colorWithRed:0.25 green:0.5 blue:0.75 alpha:1] getRed:&r green:&g blue:&b alpha:&a];
        printf("color: %.2f %.2f %.2f %.2f\n", r, g, b, a);
        printf("NSStringFromCGRect: %s\n", NSStringFromCGRect(CGRectMake(1, 2, 3, 4)).UTF8String);
        printf("UIActivity: %s\n", NSClassFromString(@"UIActivity") ? "present" : "missing");
        printf("UIView: %s\n", [UIView class] ? "present" : "missing");
    }
    return 0;
}
