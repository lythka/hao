// A Mac Catalyst UIKit program that starts UIKit, prints a few values and messages ShareSheet's UIActivity and
// UIActivityViewController (tests/guest/catstart.sh). Loading UIKit registers the guest classes of the iOSSupport
// images; DocumentManager's classes subclass these two, and DocumentManager is read before ShareSheet, so
// registering a subclass realizes the superclass from ShareSheet's shared-cache class data: its methods must then
// carry their own selectors, type encodings and implementations, and class registration must not read a
// selector that is not one.
#import <UIKit/UIKit.h>
#import <objc/runtime.h>
#include <stdio.h>

@interface CatActivity : UIActivity
@end
@implementation CatActivity
- (UIActivityType)activityType { return @"cat.activity"; }
- (NSString *)activityTitle { return [@"Cat " stringByAppendingString:[super activityTitle] ?: @"(nil)"]; }
@end

static void method(Class c, SEL s, BOOL meta)
{
    Method m = meta ? class_getClassMethod(c, s) : class_getInstanceMethod(c, s);
    const char *t = m ? method_getTypeEncoding(m) : NULL;
    printf("%s[%s %s]: %s\n", meta ? "+" : "-", class_getName(c), sel_getName(s), m ? (t ? t : "(no types)") : "(missing)");
}

int main(void)
{
    @autoreleasepool {
        CGFloat r = 0, g = 0, b = 0, a = 0;
        [[UIColor colorWithRed:0.25 green:0.5 blue:0.75 alpha:1] getRed:&r green:&g blue:&b alpha:&a];
        printf("color: %.2f %.2f %.2f %.2f\n", r, g, b, a);
        printf("NSStringFromCGRect: %s\n", NSStringFromCGRect(CGRectMake(1, 2, 3, 4)).UTF8String);
        printf("UIActivity: %s\n", NSClassFromString(@"UIActivity") ? "present" : "missing");
        printf("UIView: %s\n", [UIView class] ? "present" : "missing");

        Class doc = NSClassFromString(@"DOCActivity");
        printf("DOCActivity superclass: %s\n", doc ? class_getName(class_getSuperclass(doc)) : "(no class)");
        method([UIActivity class], @selector(activityType), NO);
        method([UIActivity class], @selector(activityTitle), NO);
        method([UIActivity class], @selector(canPerformWithActivityItems:), NO);
        method([UIActivity class], @selector(activityCategory), YES);
        method([UIActivityViewController class], @selector(excludedActivityTypes), NO);
        method([UIActivityViewController class], @selector(setExcludedActivityTypes:), NO);
        printf("+[UIActivity activityCategory]: %ld\n", (long)[UIActivity activityCategory]);
        UIActivity *act = [[UIActivity alloc] init];
        printf("-[UIActivity activityType]: %s\n", act.activityType ? act.activityType.UTF8String : "(nil)");
        printf("-[UIActivity canPerformWithActivityItems:]: %d\n", [act canPerformWithActivityItems:@[@"x"]]);
        printf("-[UIActivity respondsToSelector: performActivity]: %d\n", [act respondsToSelector:@selector(performActivity)]);
        CatActivity *cat = [[CatActivity alloc] init];
        printf("-[CatActivity activityType]: %s\n", cat.activityType.UTF8String);
        printf("-[CatActivity activityTitle]: %s\n", cat.activityTitle.UTF8String);
        printf("UIActivityViewController instancesRespondTo excludedActivityTypes: %d\n",
               [UIActivityViewController instancesRespondToSelector:@selector(excludedActivityTypes)]);
    }
    return 0;
}
