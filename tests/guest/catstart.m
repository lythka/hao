// A Mac Catalyst UIKit program that starts UIKit, prints a few values and messages ShareSheet's UIActivity and
// UIActivityViewController (tests/guest/catstart.sh). Loading UIKit registers the guest classes of the iOSSupport
// images; DocumentManager's classes subclass these two, and DocumentManager is read before ShareSheet, so
// registering a subclass realizes the superclass from ShareSheet's shared-cache class data: its methods must then
// carry their own selectors, type encodings and implementations, and class registration must not read a
// selector that is not one. A UIKitCore category on UIActivityViewController waits for ShareSheet's class and
// is attached when the class is registered.
#import <UIKit/UIKit.h>
#import <objc/runtime.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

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

static int by_name(const void *a, const void *b) { return strcmp(*(char *const *)a, *(char *const *)b); }

/* every instance method of a class, sorted: selector and type encoding */
static void instance_methods(Class c)
{
    unsigned n = 0;
    Method *ms = class_copyMethodList(c, &n);
    char **v = calloc(n + 1, sizeof *v);
    for (unsigned j = 0; j < n; j++) {
        const char *t = method_getTypeEncoding(ms[j]);
        asprintf(&v[j], "%s %s", sel_getName(method_getName(ms[j])), t ? t : "(no types)");
    }
    qsort(v, n, sizeof *v, by_name);
    printf("%s: %u instance methods\n", class_getName(c), n);
    for (unsigned j = 0; j < n; j++) { printf("  %s\n", v[j]); free(v[j]); }
    free(v);
    free(ms);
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
        /* a UIKitCore category on UIActivityViewController, read before ShareSheet */
        printf("UIActivityViewController instancesRespondTo setDismissCompletionHandler: %d\n",
               [UIActivityViewController instancesRespondToSelector:NSSelectorFromString(@"setDismissCompletionHandler:")]);
        instance_methods([UIActivity class]);
        instance_methods([UIActivityViewController class]);
    }
    return 0;
}
