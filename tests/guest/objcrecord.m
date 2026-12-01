// objcrecord.sh's guest: a message that warms hao's per-(class, selector, IMP) record, then the same
// message after the class gained a va_list sibling. Prints what each returned.
#import <Foundation/Foundation.h>
#include <stdio.h>
@interface RecordFormatter : NSObject
- (NSInteger)reviewFormat:(NSString *)format, ...;
@end
extern void addRecordSibling(void);
int main(void) {
    @autoreleasepool {
        RecordFormatter *f = [RecordFormatter new];
        printf("warm %ld\n", (long)[f reviewFormat:nil]);
        addRecordSibling();
        NSMutableString *fmt = [NSMutableString stringWithString:@"%"];
        [fmt appendString:@"f"];
        printf("after %ld\n", (long)[f reviewFormat:fmt, 93.5]);
        printf("again %ld\n", (long)[f reviewFormat:fmt, 93.5]);
    }
    return 0;
}
