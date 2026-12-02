// Native helper for objcrecord.sh: a class with a variadic format method whose va_list sibling
// (reviewFormat:arguments:) is added only when the guest asks, after the method was first sent.
#import <Foundation/Foundation.h>
#import <objc/runtime.h>
#include <stdarg.h>
#include <dlfcn.h>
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

@interface CategoryFormatter : RecordFormatter
@end
@implementation CategoryFormatter
@end
void loadRecordCategory(const char *path) {
    if (!dlopen(path, RTLD_NOW | RTLD_LOCAL)) { fprintf(stderr, "%s\n", dlerror()); exit(2); }
}

@interface RecordChild : RecordFormatter
@end
@implementation RecordChild
@end

/* One IMP callable with both encodings. Before the override it selects one
 * of two equal integer arguments. Afterward it selects the integer member
 * of a mixed aggregate, passed in x3 on arm64 and rdx on x86_64. */
extern long recordArgument(void);
#if defined(__x86_64__)
__asm__(".text\n_recordArgument: movq %rdx,%rax\nret");
#else
__asm__(".text\n.p2align 2\n_recordArgument: mov x0,x3\nret");
#endif

/* libobjc exports it without a header */
SEL *class_addMethodsBulk(Class, const SEL *, const IMP *, const char **, uint32_t, uint32_t *);

void addRecordEncoding(int child) {
    Class cls = child ? [RecordChild class] : [RecordFormatter class];
    if (child && getenv("OBJCRECORD_BULK")) {   /* the same override through the Bulk form */
        SEL s = @selector(recordArgument:other:); IMP i = (IMP)recordArgument; const char *t = "q@:{Mixed=dq}q";
        uint32_t n = 0;
        SEL *bad = class_addMethodsBulk(cls, &s, &i, &t, 1, &n);
        if (n) abort();
        free(bad);
        return;
    }
    if (!class_addMethod(cls, @selector(recordArgument:other:), (IMP)recordArgument,
                         child ? "q@:{Mixed=dq}q" : "q@:qq")) abort();
}

@interface RecordArray : NSArray
@end
@implementation RecordArray
@end

static BOOL changed;
static IMP original;
static id primary(id self, SEL op, id first, ...) { return @"primary"; }
static id replacement(id self, SEL op, id first, ...) { return @"replacement"; }
static id counted(id self, SEL op, const id *objects, NSUInteger count) {
    return changed ? @"stale" : @"primary";
}

void recordOwner(int phase) {
    SEL op = @selector(arrayWithObjects:);
    Method owner = class_getClassMethod([NSArray class], op);
    if (phase == 0) {
        Class meta = object_getClass([RecordArray class]);
        if (!class_addMethod(meta, op, (IMP)primary, method_getTypeEncoding(owner)) ||
            !class_addMethod(meta, @selector(arrayWithObjects:count:), (IMP)counted,
                             method_getTypeEncoding(class_getClassMethod([NSArray class], @selector(arrayWithObjects:count:))))) abort();
        original = method_setImplementation(owner, (IMP)primary);
    } else if (phase == 1) {
        method_setImplementation(owner, (IMP)replacement);
        changed = YES;
    } else {
        method_setImplementation(owner, original);
    }
}
