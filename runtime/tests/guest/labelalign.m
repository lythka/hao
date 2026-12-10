// NSTextAlignment through native AppKit-based classes the SDK does not list (tests/guest/labelalign.sh).
// Center and Right are 1 and 2 on arm64, 2 and 1 on x86_64. Each value is set through the class's own
// setter and read back through an independent native path, so a value passed unconverted shows.
#import <AppKit/AppKit.h>
#import <PDFKit/PDFKit.h>
#include <dlfcn.h>
#include <objc/message.h>
#include <objc/runtime.h>

static void label(const char *name)
{
    Class c = objc_getClass(name);
    if (!c) { printf("%s missing\n", name); return; }
    for (long v = 0; v <= 4; v++) {
        id l = [[c alloc] initWithFrame:NSMakeRect(0, 0, 200, 20)];   /* fresh: a label caches its text attributes */
        ((void (*)(id, SEL, long))objc_msgSend)(l, sel_registerName("setTextAlignment:"), v);
        long back = ((long (*)(id, SEL))objc_msgSend)(l, sel_registerName("textAlignment"));
        long other = -1;
        if ([l respondsToSelector:@selector(setText:)]) ((void (*)(id, SEL, id))objc_msgSend)(l, @selector(setText:), [NSString stringWithFormat:@"Loading %ld", v]);
        [l layoutSubtreeIfNeeded];
        if ([l isKindOfClass:[NSControl class]]) other = (long)[(NSControl *)l alignment];
        else {
            Ivar iv = class_getInstanceVariable(c, "_cachedTextAttributes");
            NSDictionary *at = iv ? object_getIvar(l, iv) : nil;
            NSParagraphStyle *ps = at[NSParagraphStyleAttributeName];
            if (ps) other = (long)ps.alignment;
        }
        printf("%s set %ld textAlignment %ld shown %ld\n", name, v, back, other);
    }
}

int main(void)
{
    @autoreleasepool {
        dlopen("/System/Library/Frameworks/MapKit.framework/MapKit", RTLD_NOW);
        printf("center %ld right %ld\n", (long)NSTextAlignmentCenter, (long)NSTextAlignmentRight);
        label("_MKUILabel");
        label("MKMultiPartLabel");
        for (long v = 0; v <= 2; v++) {
            PDFAnnotation *a = [[PDFAnnotation alloc] initWithBounds:NSMakeRect(0, 0, 100, 20)
                                                             forType:PDFAnnotationSubtypeFreeText withProperties:nil];
            a.alignment = (NSTextAlignment)v;
            id q = [a valueForAnnotationKey:PDFAnnotationKeyQuadding];
            printf("PDFAnnotation set %ld alignment %ld /Q %s\n", v, (long)a.alignment, q ? [[q description] UTF8String] : "none");
        }
    }
    return 0;
}
