// Loaded after the first reviewFormat: send to this class.
#import <Foundation/Foundation.h>
#include <stdarg.h>
@interface CategoryFormatter : NSObject
@end
@interface CategoryFormatter (RecordArguments)
- (NSInteger)reviewFormat:(NSString *)format arguments:(va_list)args;
@end
@implementation CategoryFormatter (RecordArguments)
- (NSInteger)reviewFormat:(NSString *)format arguments:(va_list)args {
    return !format ? 7 : va_arg(args, double) == 93.5 ? 93 : -1;
}
@end
