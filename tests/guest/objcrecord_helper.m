// Native helper for objcrecord.sh: a class with a variadic format method whose va_list sibling
// (reviewFormat:arguments:) is added only when the guest asks, after the method was first sent.
#import <Foundation/Foundation.h>
#import <objc/runtime.h>
#include <stdarg.h>
#include <stdlib.h>
@interface RecordFormatter : NSObject
- (NSInteger)reviewFormat:(NSString *)format, ...;
@end
@implementation RecordFormatter
- (NSInteger)reviewFormat:(NSString *)format, ... {
    if (!format) return 7;
    va_list a;
    va_start(a, format);
    NSInteger r = va_arg(a, double) == 93.5 ? 93 : -1;
    va_end(a);
    return r;
}
@end
static NSInteger sibling(id self, SEL cmd, NSString *format, va_list a) {
    (void)self; (void)cmd;
    return !format ? 7 : (va_arg(a, double) == 93.5 ? 93 : -1);
}
void addRecordSibling(void) {
    if (!class_addMethod([RecordFormatter class], @selector(reviewFormat:arguments:), (IMP)sibling, "q@:@^v")) abort();
}
