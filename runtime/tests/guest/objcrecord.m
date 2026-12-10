// objcrecord.sh's guest: messages that warm hao's per-(class, selector, IMP, encoding) record, then the
// same messages after a sibling, a category, an owner IMP and a same-IMP override with other types
// changed what they reach. Prints what each returned; exits nonzero unless the values are native's.
#import <Foundation/Foundation.h>
#import <objc/message.h>
#include <stdio.h>

@interface RecordFormatter : NSObject
- (long)reviewFormat:(NSString *)format, ...;
@end
@interface CategoryFormatter : RecordFormatter
@end
@interface RecordChild : RecordFormatter
@end
@interface RecordArray : NSArray
@end

extern void loadRecordCategory(const char *path);
extern void addRecordSibling(void);
extern void addRecordEncoding(int child);
extern void recordOwner(int phase);
typedef struct { double d; long i; } Mixed;

int main(int argc, char **argv) {
    if (argc != 2) return 2;
    @autoreleasepool {
        RecordFormatter *f = [RecordFormatter new];
        long warm = [f reviewFormat:nil];
        CategoryFormatter *category = [CategoryFormatter new];
        long catWarm = [category reviewFormat:nil];
        NSMutableString *fmt = [NSMutableString stringWithString:@"%"];
        [fmt appendString:@"f"];
        loadRecordCategory(argv[1]);
        long catAfter = [category reviewFormat:fmt, 93.5];
        addRecordSibling();
        long after = [f reviewFormat:fmt, 93.5];
        long again = [f reviewFormat:fmt, 93.5];
        SEL op = @selector(recordArgument:other:);
        id child = [RecordChild new];
        addRecordEncoding(0);
        long base = ((long (*)(id, SEL, long, long))objc_msgSend)(child, op, 5, 5);
        addRecordEncoding(1);
        long override = ((long (*)(id, SEL, Mixed, long))objc_msgSend)(child, op, (Mixed){3.5, 79}, 101);
        recordOwner(0);
        id inherited = [RecordArray arrayWithObjects:@"x", nil];
        recordOwner(1);
        id retained = [RecordArray arrayWithObjects:@"x", nil];
        recordOwner(2);
        BOOL beforeOwner = [inherited isEqual:@"primary"], afterOwner = [retained isEqual:@"primary"];
        printf("warm %ld\nafter %ld\nagain %ld\ncategory %ld %ld\nencoding %ld %ld, owner %d %d\n", warm, after, again, catWarm, catAfter, base, override, beforeOwner, afterOwner);
        return !(catWarm == 7 && catAfter == 93 && warm == 7 && after == 93 && again == 93 && base == 5 && override == 79 && beforeOwner && afterOwner);
    }
}
