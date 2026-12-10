// Integer enums with different arm64 and x86_64 values (NSTextAlignment: Center and Right are 1 and 2 on arm64, 2
// and 1 on x86_64; NSImageResizingMode: Tile and Stretch are 0 and 1 on arm64, 1 and 0 on x86_64) through the
// methods src/gen/enumabi_gen.inc lists, the C functions it lists and guest overrides native code calls
// (tests/guest/enumabi.sh). Each value is set through one method and read back through another native path, so a
// value passed unconverted, or converted twice, shows.
#import <AppKit/AppKit.h>
#include <dlfcn.h>
#include <objc/message.h>
#include <objc/runtime.h>

// AppKit exports both (UIKit's NSText.h declares them; the macOS SDK only names them in AppKit.apinotes)
extern uint8_t NSTextAlignmentToCTTextAlignment(NSTextAlignment a);
extern NSTextAlignment NSTextAlignmentFromCTTextAlignment(uint8_t a);

static long ps_align(NSAttributedString *s)
{
    NSParagraphStyle *ps = s.length ? [s attribute:NSParagraphStyleAttributeName atIndex:0 effectiveRange:NULL] : nil;
    return ps ? (long)ps.alignment : -1;
}

/* a cell whose alignment native NSControl code sets and reads */
@interface GCell : NSTextFieldCell
@property long setSeen, getSeen;
@end
@implementation GCell
- (void)setAlignment:(NSTextAlignment)a { _setSeen = (long)a; [super setAlignment:a]; }
- (NSTextAlignment)alignment { NSTextAlignment a = [super alignment]; _getSeen = (long)a; return a; }
@end

/* a cell that answers its own alignment: native code asking it gets the guest's value */
@interface GFixedCell : NSTextFieldCell
@end
@implementation GFixedCell
- (NSTextAlignment)alignment { return NSTextAlignmentRight; }
@end

/* a paragraph style answering Center: native copies read it */
@interface GStyle : NSParagraphStyle
@end
@implementation GStyle
- (NSTextAlignment)alignment { return NSTextAlignmentCenter; }
@end

/* an image whose resizing mode native code may read */
@interface GImage : NSImage
@end
@implementation GImage
- (NSImageResizingMode)resizingMode { return NSImageResizingModeStretch; }
@end

static void methods(void)
{
    printf("center %ld right %ld tile %ld stretch %ld\n", (long)NSTextAlignmentCenter, (long)NSTextAlignmentRight,
           (long)NSImageResizingModeTile, (long)NSImageResizingModeStretch);
    for (long v = 0; v <= 4; v++) {
        NSMutableAttributedString *as = [[NSMutableAttributedString alloc] initWithString:@"abc"];
        [as setAlignment:(NSTextAlignment)v range:NSMakeRange(0, 3)];
        NSMutableParagraphStyle *ps = [NSMutableParagraphStyle new];
        ps.alignment = (NSTextAlignment)v;
        NSAttributedString *ps_as = [[NSAttributedString alloc] initWithString:@"x" attributes:@{NSParagraphStyleAttributeName: ps}];
        NSTextTab *tab = [[NSTextTab alloc] initWithTextAlignment:(NSTextAlignment)v location:10 options:@{}];
        printf("attributed %ld: setAlignment:range: %ld, paragraph style %ld (copy %ld), text tab %ld\n", v,
               ps_align(as), (long)ps.alignment, ps_align(ps_as), (long)tab.alignment);

        NSTextField *f = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 100, 20)];
        f.stringValue = @"abc";
        f.alignment = (NSTextAlignment)v;
        NSTextFieldCell *cell = [NSTextFieldCell new];
        cell.stringValue = @"abc";
        cell.alignment = (NSTextAlignment)v;
        long tfa = -1;
        if ([f respondsToSelector:@selector(setTextAlignment:)]) {
            NSTextField *g = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 100, 20)];
            ((void (*)(id, SEL, long))objc_msgSend)(g, @selector(setTextAlignment:), v);
            tfa = (long)g.alignment;
        }
        printf("control %ld: field %ld, its cell %ld, value %ld; cell %ld, value %ld; setTextAlignment: %ld\n", v,
               (long)f.alignment, (long)[f.cell alignment], ps_align(f.attributedStringValue), (long)cell.alignment,
               ps_align(cell.attributedStringValue), tfa);

        NSForm *form = [[NSForm alloc] initWithFrame:NSMakeRect(0, 0, 200, 40)];
        [form addEntry:@"title"];
        [form setTitleAlignment:(NSTextAlignment)v];
        [form setTextAlignment:(NSTextAlignment)v];
        NSFormCell *fc = [[NSFormCell alloc] initTextCell:@"t"];
        fc.titleAlignment = (NSTextAlignment)v;
        NSSegmentedControl *seg = [NSSegmentedControl new];
        seg.segmentCount = 2;
        [seg setAlignment:(NSTextAlignment)v forSegment:1];
        printf("form %ld: title %ld, text %ld; form cell title %ld; segment %ld\n", v,
               (long)[[form cellAtIndex:0] titleAlignment], (long)[[form cellAtIndex:0] alignment], (long)fc.titleAlignment,
               (long)[seg alignmentForSegment:1]);

        NSTextView *tv = [[NSTextView alloc] initWithFrame:NSMakeRect(0, 0, 200, 40)];
        tv.string = @"abc";
        [tv setAlignment:(NSTextAlignment)v range:NSMakeRange(0, 3)];
        long range_a = ps_align(tv.textStorage);
        tv.alignment = (NSTextAlignment)v;
        printf("text view %ld: setAlignment:range: %ld, alignment %ld, typing %ld\n", v, range_a, (long)tv.alignment,
               (long)[(NSParagraphStyle *)tv.typingAttributes[NSParagraphStyleAttributeName] alignment]);
    }
    for (long v = 0; v <= 1; v++) {
        NSImage *img = [[NSImage alloc] initWithSize:NSMakeSize(4, 4)];
        img.resizingMode = (NSImageResizingMode)v;
        NSImage *copy = [img copy];
        printf("image %ld: resizingMode %ld, copy %ld\n", v, (long)img.resizingMode, (long)copy.resizingMode);
    }
}

static void functions(void)
{
    uint8_t (*to)(NSTextAlignment) = (uint8_t (*)(NSTextAlignment))dlsym(RTLD_DEFAULT, "NSTextAlignmentToCTTextAlignment");
    NSTextAlignment (*from)(uint8_t) = (NSTextAlignment (*)(uint8_t))dlsym(RTLD_DEFAULT, "NSTextAlignmentFromCTTextAlignment");
    for (long v = 0; v <= 4; v++)
        printf("function %ld: to CT %d (by pointer %d), from CT %ld (by pointer %ld)\n", v,
               NSTextAlignmentToCTTextAlignment((NSTextAlignment)v), to ? to((NSTextAlignment)v) : -1,
               (long)NSTextAlignmentFromCTTextAlignment((uint8_t)v), from ? (long)from((uint8_t)v) : -1);
}

static void callbacks(void)
{
    for (long v = 0; v <= 4; v++) {
        NSTextField *f = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 100, 20)];
        GCell *c = [GCell new];
        f.cell = c;
        f.stringValue = @"abc";
        c.setSeen = c.getSeen = -1;
        f.alignment = (NSTextAlignment)v;          /* NSControl hands it to the cell's setAlignment: */
        long set = c.setSeen;
        long got = (long)f.alignment;               /* NSControl asks the cell */
        printf("override %ld: cell set %ld, field %ld (cell read %ld), value %ld\n", v, set, got, c.getSeen,
               ps_align(f.attributedStringValue));
    }
    NSTextField *f = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 100, 20)];
    f.cell = [GFixedCell new];
    f.stringValue = @"abc";
    printf("fixed cell: field %ld, value %ld\n", (long)f.alignment, ps_align(f.attributedStringValue));
    GStyle *gs = [GStyle new];
    NSMutableParagraphStyle *m = [NSMutableParagraphStyle new];
    [m setParagraphStyle:gs];
    NSMutableParagraphStyle *mc = [gs mutableCopy];
    NSAttributedString *as = [[NSAttributedString alloc] initWithString:@"x" attributes:@{NSParagraphStyleAttributeName: gs}];
    NSMutableAttributedString *mas = [as mutableCopy];
    [mas addAttribute:NSFontAttributeName value:[NSFont systemFontOfSize:12] range:NSMakeRange(0, 1)];
    printf("guest style: setParagraphStyle: %ld, mutableCopy %ld, equal to a center style %d\n", (long)m.alignment,
           (long)mc.alignment, [gs isEqual:({ NSMutableParagraphStyle *c = [NSMutableParagraphStyle new]; c.alignment = NSTextAlignmentCenter; c; })]);
    GImage *gi = [[GImage alloc] initWithSize:NSMakeSize(4, 4)];
    NSImage *gic = [gi copy];
    printf("guest image: resizingMode %ld, copy %ld\n", (long)gi.resizingMode, (long)gic.resizingMode);
}

int main(int argc, char **argv)
{
    @autoreleasepool {
        const char *only = argc > 1 ? argv[1] : "";
        if (!*only || !strcmp(only, "methods")) methods();
        if (!*only || !strcmp(only, "functions")) functions();
        if (!*only || !strcmp(only, "callbacks")) callbacks();
    }
    return 0;
}
