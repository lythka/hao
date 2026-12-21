#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>
#import <QuartzCore/QuartzCore.h>
#import <CoreGraphics/CoreGraphics.h>
#import <Metal/Metal.h>
#import <mach-o/dyld.h>
#import <objc/runtime.h>
#import <objc/message.h>
#import <os/log.h>
#import <string.h>

@interface SASCursiveTextPath : NSObject
- (instancetype)initWithURL:(NSURL *)url;
- (float)duration;
- (CGPathRef)pathForTime:(float)time;
- (CGAffineTransform)transformForRect:(CGRect)rect pointSize:(double)pointSize flipped:(BOOL)flipped;
@end

@interface SASCursiveTextView : NSView
+ (NSArray<NSString *> *)languages;
@end

@interface SASBookendCurrentAnimationData : NSObject
- (instancetype)initWithLanguage:(NSString *)language animationDuration:(double)duration;
@end

@interface SASBookendAnimationUpdateUIData : NSObject
- (instancetype)initWithLanguage:(NSString *)language remainingDuration:(double)remaining isInitialDrawing:(BOOL)initial;
@end

@interface SASBookendNextAnimationData : NSObject
- (instancetype)initWithLanguage:(NSString *)language animationDuration:(double)duration delayTillNextAnimation:(double)delay;
@end

@interface SASBookendAnimationFinishedData : NSObject
- (instancetype)initWithCurrentLanguage:(NSString *)language isLastLanguage:(BOOL)isLast nextAnimationData:(id)nextData;
@end

@interface SASBookendCallbackConfiguration : NSObject
@property (copy, nonatomic) void (^onAnimationWillBegin)(id data);
@property (copy, nonatomic) void (^onAnimationDidFinish)(id data);
@property (copy, nonatomic) void (^onAnimationUIUpdateSignal)(id data);
@property (copy, nonatomic) void (^onAnimationError)(NSError *error);
@property (copy, nonatomic) void (^onAnimationWillBeginLegacy)(void);
@property (copy, nonatomic) void (^onAnimationDidFinishLegacy)(void);
@end

// MARK: - Pure CoreGraphics / QuartzCore Hello View

@interface NMHelloFallbackView : NSView
@property (strong, nonatomic) CALayer *bgLayer;
@property (strong, nonatomic) CAShapeLayer *textLayer;
@property (strong, nonatomic) SASCursiveTextPath *currentPath;
@property (assign, nonatomic) float currentTime;
@property (assign, nonatomic) BOOL shouldRenderBackground;
- (void)setBackgroundImage:(NSImage *)image;
- (void)updateStrokeForPath:(SASCursiveTextPath *)path atTime:(float)time;
- (void)setTextOpacity:(float)opacity;
@end

@implementation NMHelloFallbackView

- (instancetype)initWithFrame:(NSRect)frameRect {
    self = [super initWithFrame:frameRect];
    if (self) {
        _shouldRenderBackground = YES;
        self.wantsLayer = YES;
        CALayer *root = self.layer;
        root.backgroundColor = CGColorGetConstantColor(kCGColorClear);
        root.masksToBounds = YES;

        _bgLayer = [CALayer layer];
        _bgLayer.frame = self.bounds;
        _bgLayer.contentsGravity = kCAGravityResizeAspectFill;
        _bgLayer.masksToBounds = YES;
        _bgLayer.backgroundColor = CGColorGetConstantColor(kCGColorClear);
        [root addSublayer:_bgLayer];

        _textLayer = [CAShapeLayer layer];
        _textLayer.frame = self.bounds;
        _textLayer.fillColor = CGColorGetConstantColor(kCGColorWhite);
        _textLayer.strokeColor = NULL;
        _textLayer.shadowColor = CGColorGetConstantColor(kCGColorBlack);
        _textLayer.shadowOpacity = 0.42f;
        _textLayer.shadowRadius = 12.0;
        _textLayer.shadowOffset = CGSizeMake(0.0, -2.0);
        _textLayer.opacity = 1.0f;
        [root addSublayer:_textLayer];
    }
    return self;
}

- (NSSize)intrinsicContentSize {
    return NSMakeSize(NSViewNoIntrinsicMetric, NSViewNoIntrinsicMetric);
}

- (void)syncSublayerFrames {
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    self.bgLayer.frame = self.bounds;
    self.textLayer.frame = self.bounds;
    if (self.currentPath) {
        [self applyPathToLayerLocked];
    }
    [CATransaction commit];
}

- (void)setFrameSize:(NSSize)newSize {
    [super setFrameSize:newSize];
    [self syncSublayerFrames];
}

- (void)viewDidMoveToWindow {
    [super viewDidMoveToWindow];
    [self syncSublayerFrames];
}

- (void)layout {
    [super layout];
    [self syncSublayerFrames];
}

- (void)setBackgroundImage:(NSImage *)image {
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    if (image && self.shouldRenderBackground) {
        CGImageRef cgImg = [image CGImageForProposedRect:NULL context:nil hints:nil];
        self.bgLayer.contents = (__bridge id)cgImg;
        self.bgLayer.hidden = NO;
    } else {
        self.bgLayer.contents = nil;
        self.bgLayer.hidden = YES;
    }
    [CATransaction commit];
}

- (void)setShouldRenderBackground:(BOOL)shouldRenderBackground {
    _shouldRenderBackground = shouldRenderBackground;
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    self.bgLayer.hidden = !shouldRenderBackground || (self.bgLayer.contents == nil);
    [CATransaction commit];
}

- (void)setTextOpacity:(float)opacity {
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    self.textLayer.opacity = opacity;
    [CATransaction commit];
}

- (void)updateStrokeForPath:(SASCursiveTextPath *)path atTime:(float)time {
    self.currentPath = path;
    self.currentTime = time;
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    [self applyPathToLayerLocked];
    [CATransaction commit];
}

- (void)applyPathToLayerLocked {
    if (!self.currentPath) {
        self.textLayer.path = NULL;
        return;
    }
    CGRect bounds = self.bounds;
    if (bounds.size.width < 10.0 || bounds.size.height < 10.0) {
        return;
    }
    CGPathRef rawPath = [self.currentPath pathForTime:self.currentTime];
    if (!rawPath) {
        self.textLayer.path = NULL;
        return;
    }
    CGRect targetRect = CGRectInset(bounds, bounds.size.width * 0.10, bounds.size.height * 0.22);
    double ptSize = MIN(210.0, MAX(96.0, bounds.size.height * 0.22));
    CGAffineTransform xform = [self.currentPath transformForRect:targetRect pointSize:ptSize flipped:NO];
    CGPathRef xformed = CGPathCreateCopyByTransformingPath(rawPath, &xform);
    if (xformed) {
        self.textLayer.path = xformed;
        CGPathRelease(xformed);
    } else {
        self.textLayer.path = rawPath;
    }
}

@end

// MARK: - Per-Provider Non-Metal Animation Controller

@interface NMBookendState : NSObject
@property (strong, nonatomic) NMHelloFallbackView *fallbackView;
@property (strong, nonatomic) id callbacks;
@property (strong, nonatomic) NSMutableArray<NSString *> *languages;
@property (assign, nonatomic) NSUInteger langIndex;
@property (strong, nonatomic) SASCursiveTextPath *activePath;
@property (assign, nonatomic) float activeDuration;
@property (assign, nonatomic) CFTimeInterval phaseStartTime;
@property (assign, nonatomic) CFTimeInterval animationStartTime;
@property (assign, nonatomic) BOOL animating;
@property (assign, nonatomic) BOOL paused;
@property (assign, nonatomic) BOOL uiSignalSentForCurrent;
@property (assign, nonatomic) BOOL isFirstCycle;
@property (assign, nonatomic) BOOL onlyShowProvided;
@property (strong, nonatomic) NSTimer *frameTimer;
- (void)configureLanguages:(NSArray<NSString *> *)firstLangs onlyShow:(BOOL)onlyShow;
- (void)start;
- (void)stop;
- (void)pause;
- (void)advanceToEnd;
- (NSString *)currentLanguage;
- (NSNumber *)totalDurationNumber;
@end

static NSBundle *nm_sasuiBundle(void) {
    static NSBundle *b = nil;
    static dispatch_once_t onceToken;
    dispatch_once(&onceToken, ^{
        Class provCls = objc_getClass("SASBookendViewProvider");
        if (provCls) b = [NSBundle bundleForClass:provCls];
        if (!b) b = [NSBundle bundleWithPath:@"/System/Library/PrivateFrameworks/SetupAssistantSupportUI.framework"];
    });
    return b;
}

static NSURL *nm_urlForLanguage(NSString *lang) {
    NSBundle *b = nm_sasuiBundle();
    if (!b) return nil;
    NSMutableArray<NSString *> *candidates = [NSMutableArray array];
    if (lang.length > 0) {
        [candidates addObject:lang];
        NSString *under = [lang stringByReplacingOccurrencesOfString:@"-" withString:@"_"];
        if (![under isEqualToString:lang]) [candidates addObject:under];
        NSRange sep = [under rangeOfString:@"_"];
        if (sep.location != NSNotFound) {
            [candidates addObject:[under substringToIndex:sep.location]];
        }
    }
    [candidates addObject:@"en"];

    for (NSString *code in candidates) {
        NSURL *u = [b URLForResource:code withExtension:@"json" subdirectory:@"Hello"];
        if (u) return u;
        u = [b URLForResource:code withExtension:@"json" subdirectory:@"HelloText"];
        if (u) return u;
    }
    return nil;
}

@implementation NMBookendState

- (instancetype)init {
    self = [super init];
    if (self) {
        _fallbackView = [[NMHelloFallbackView alloc] initWithFrame:NSMakeRect(0, 0, 1440, 900)];
        _languages = [NSMutableArray arrayWithObject:@"en"];
        _isFirstCycle = YES;
    }
    return self;
}

- (void)dealloc {
    [_frameTimer invalidate];
    _frameTimer = nil;
}

- (void)configureLanguages:(NSArray<NSString *> *)firstLangs onlyShow:(BOOL)onlyShow {
    self.onlyShowProvided = onlyShow;
    NSMutableArray<NSString *> *list = [NSMutableArray array];
    NSMutableSet<NSString *> *seen = [NSMutableSet set];

    for (id item in firstLangs) {
        if ([item isKindOfClass:[NSString class]] && ((NSString *)item).length > 0 && ![seen containsObject:item]) {
            [seen addObject:item];
            [list addObject:item];
        }
    }
    if (!onlyShow) {
        Class ctvCls = objc_getClass("SASCursiveTextView");
        NSArray *defaults = nil;
        if (ctvCls && [ctvCls respondsToSelector:@selector(languages)]) {
            defaults = [ctvCls languages];
        }
        if (defaults.count == 0) {
            defaults = @[@"en", @"es", @"fr", @"de", @"ja", @"zh_CN", @"it", @"pt_BR", @"ko", @"ru"];
        }
        for (id item in defaults) {
            if ([item isKindOfClass:[NSString class]] && ((NSString *)item).length > 0 && ![seen containsObject:item]) {
                [seen addObject:item];
                [list addObject:item];
            }
        }
    }
    if (list.count == 0) [list addObject:@"en"];
    self.languages = list;
    self.langIndex = 0;
}

- (NSString *)currentLanguage {
    if (self.languages.count == 0) return @"en";
    return self.languages[self.langIndex % self.languages.count];
}

- (NSString *)nextLanguage {
    if (self.languages.count == 0) return @"en";
    return self.languages[(self.langIndex + 1) % self.languages.count];
}

- (NSNumber *)totalDurationNumber {
    float d = self.activeDuration > 0.1f ? self.activeDuration : 2.7f;
    return @(d + 1.4f);
}

- (void)loadCurrentLanguage {
    NSString *lang = [self currentLanguage];
    NSURL *url = nm_urlForLanguage(lang);
    Class pathCls = objc_getClass("SASCursiveTextPath");
    SASCursiveTextPath *p = (url && pathCls) ? [[pathCls alloc] initWithURL:url] : nil;
    self.activePath = p;
    float dur = p ? [p duration] : 2.6f;
    if (dur < 0.5f || dur > 15.0f) dur = 2.6f;
    self.activeDuration = dur;
    self.phaseStartTime = CACurrentMediaTime();
    self.uiSignalSentForCurrent = NO;
    [self.fallbackView setTextOpacity:1.0f];
    [self.fallbackView updateStrokeForPath:p atTime:0.0f];
}

- (void)fireWillBegin {
    id cb = self.callbacks;
    if (!cb) return;
    NSString *lang = [self currentLanguage];
    double dur = (double)self.activeDuration;
    if ([cb respondsToSelector:@selector(onAnimationWillBegin)]) {
        void (^blk)(id) = [cb onAnimationWillBegin];
        if (blk) {
            Class dataCls = objc_getClass("SASBookendCurrentAnimationData");
            id data = dataCls ? [[dataCls alloc] initWithLanguage:lang animationDuration:dur] : nil;
            blk(data);
        }
    }
    if ([cb respondsToSelector:@selector(onAnimationWillBeginLegacy)]) {
        void (^lblk)(void) = [cb onAnimationWillBeginLegacy];
        if (lblk) lblk();
    }
}

- (void)fireUIUpdateWithRemaining:(double)remaining {
    id cb = self.callbacks;
    if (!cb) return;
    if ([cb respondsToSelector:@selector(onAnimationUIUpdateSignal)]) {
        void (^blk)(id) = [cb onAnimationUIUpdateSignal];
        if (blk) {
            Class dataCls = objc_getClass("SASBookendAnimationUpdateUIData");
            id data = dataCls ? [[dataCls alloc] initWithLanguage:[self currentLanguage]
                                                remainingDuration:remaining
                                                 isInitialDrawing:self.isFirstCycle] : nil;
            blk(data);
        }
    }
}

- (void)fireDidFinish {
    id cb = self.callbacks;
    if (!cb) return;
    NSString *curLang = [self currentLanguage];
    NSString *nxtLang = [self nextLanguage];
    BOOL isLast = self.onlyShowProvided && (self.langIndex + 1 >= self.languages.count);

    if ([cb respondsToSelector:@selector(onAnimationDidFinish)]) {
        void (^blk)(id) = [cb onAnimationDidFinish];
        if (blk) {
            Class nextCls = objc_getClass("SASBookendNextAnimationData");
            id nextData = (!isLast && nextCls)
                ? [[nextCls alloc] initWithLanguage:nxtLang animationDuration:2.6 delayTillNextAnimation:0.2]
                : nil;
            Class finCls = objc_getClass("SASBookendAnimationFinishedData");
            id finData = finCls
                ? [[finCls alloc] initWithCurrentLanguage:curLang isLastLanguage:isLast nextAnimationData:nextData]
                : nil;
            blk(finData);
        }
    }
    if ([cb respondsToSelector:@selector(onAnimationDidFinishLegacy)]) {
        void (^lblk)(void) = [cb onAnimationDidFinishLegacy];
        if (lblk) lblk();
    }
}

- (void)start {
    dispatch_block_t work = ^{
        if (self.animating && !self.paused) return;
        self.animating = YES;
        self.paused = NO;
        self.animationStartTime = CACurrentMediaTime();
        [self loadCurrentLanguage];
        [self fireWillBegin];

        [self.frameTimer invalidate];
        __weak typeof(self) weakSelf = self;
        self.frameTimer = [NSTimer scheduledTimerWithTimeInterval:(1.0 / 30.0)
                                                          repeats:YES
                                                            block:^(NSTimer * _Nonnull timer) {
            [weakSelf tick];
        }];
        [[NSRunLoop mainRunLoop] addTimer:self.frameTimer forMode:NSRunLoopCommonModes];
    };
    if ([NSThread isMainThread]) work();
    else dispatch_async(dispatch_get_main_queue(), work);
}

- (void)tick {
    if (!self.animating || self.paused) return;

    // Auto-stop once helloWindow is closed/ordered out so no background timer lingers
    CFTimeInterval totalElapsed = CACurrentMediaTime() - self.animationStartTime;
    if (totalElapsed > 3.0 && (self.fallbackView.superview == nil || self.fallbackView.window == nil || !self.fallbackView.window.isVisible)) {
        [self stop];
        return;
    }

    CFTimeInterval elapsed = CACurrentMediaTime() - self.phaseStartTime;
    float drawDur = self.activeDuration;
    float holdDur = 1.1f;
    float fadeDur = 0.4f;

    if (!self.uiSignalSentForCurrent && elapsed >= 0.25) {
        self.uiSignalSentForCurrent = YES;
        double rem = MAX(0.0, (double)(drawDur + holdDur + fadeDur) - elapsed);
        [self fireUIUpdateWithRemaining:rem];
    }

    if (elapsed <= drawDur) {
        [self.fallbackView setTextOpacity:1.0f];
        [self.fallbackView updateStrokeForPath:self.activePath atTime:(float)elapsed];
    } else if (elapsed <= drawDur + holdDur) {
        [self.fallbackView setTextOpacity:1.0f];
        [self.fallbackView updateStrokeForPath:self.activePath atTime:drawDur];
    } else if (elapsed <= drawDur + holdDur + fadeDur) {
        float frac = (float)((elapsed - (drawDur + holdDur)) / fadeDur);
        [self.fallbackView setTextOpacity:MAX(0.0f, 1.0f - frac)];
    } else {
        [self.fallbackView setTextOpacity:0.0f];
        self.isFirstCycle = NO;
        [self fireDidFinish];
        if (!self.animating || self.paused) return;
        if (self.onlyShowProvided && (self.langIndex + 1 >= self.languages.count)) {
            [self stop];
            return;
        }
        self.langIndex = (self.langIndex + 1) % MAX((NSUInteger)1, self.languages.count);
        [self loadCurrentLanguage];
        [self fireWillBegin];
    }
}

- (void)stop {
    dispatch_block_t work = ^{
        self.animating = NO;
        self.paused = NO;
        [self.frameTimer invalidate];
        self.frameTimer = nil;
    };
    if ([NSThread isMainThread]) work();
    else dispatch_async(dispatch_get_main_queue(), work);
}

- (void)pause {
    dispatch_block_t work = ^{ self.paused = YES; };
    if ([NSThread isMainThread]) work();
    else dispatch_async(dispatch_get_main_queue(), work);
}

- (void)advanceToEnd {
    dispatch_block_t work = ^{
        if (!self.activePath) [self loadCurrentLanguage];
        [self.fallbackView setTextOpacity:1.0f];
        [self.fallbackView updateStrokeForPath:self.activePath atTime:self.activeDuration];
        if (!self.uiSignalSentForCurrent) {
            self.uiSignalSentForCurrent = YES;
            [self fireUIUpdateWithRemaining:0.0];
        }
    };
    if ([NSThread isMainThread]) work();
    else dispatch_async(dispatch_get_main_queue(), work);
}

@end

// MARK: - SASBookendViewProvider Non-Metal Swizzling

static const void *kNMBookendStateKey = &kNMBookendStateKey;

static NMBookendState *nm_state(id selfObj) {
    NMBookendState *st = objc_getAssociatedObject(selfObj, kNMBookendStateKey);
    if (!st) {
        st = [[NMBookendState alloc] init];
        objc_setAssociatedObject(selfObj, kNMBookendStateKey, st, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    }
    return st;
}

static IMP orig_initType = NULL;
static IMP orig_initTypeCB = NULL;
static IMP orig_initTypeFirst = NULL;
static IMP orig_initTypeFirstCB = NULL;
static IMP orig_initTypeOnly = NULL;
static IMP orig_initTypeOnlyCB = NULL;

static id swiz_initType(id self, SEL _cmd, NSUInteger t) {
    id obj = ((id (*)(id, SEL, NSUInteger))orig_initType)(self, _cmd, t);
    if (obj) [nm_state(obj) configureLanguages:nil onlyShow:NO];
    return obj;
}

static id swiz_initTypeCB(id self, SEL _cmd, NSUInteger t, id cb) {
    id obj = ((id (*)(id, SEL, NSUInteger, id))orig_initTypeCB)(self, _cmd, t, cb);
    if (obj) {
        NMBookendState *st = nm_state(obj);
        if (cb) st.callbacks = cb;
        [st configureLanguages:nil onlyShow:NO];
    }
    return obj;
}

static id swiz_initTypeFirst(id self, SEL _cmd, NSUInteger t, NSArray *langs) {
    id obj = ((id (*)(id, SEL, NSUInteger, id))orig_initTypeFirst)(self, _cmd, t, langs);
    if (obj) [nm_state(obj) configureLanguages:langs onlyShow:NO];
    return obj;
}

static id swiz_initTypeFirstCB(id self, SEL _cmd, NSUInteger t, NSArray *langs, id cb) {
    id obj = ((id (*)(id, SEL, NSUInteger, id, id))orig_initTypeFirstCB)(self, _cmd, t, langs, cb);
    if (obj) {
        NMBookendState *st = nm_state(obj);
        if (cb) st.callbacks = cb;
        [st configureLanguages:langs onlyShow:NO];
    }
    return obj;
}

static id swiz_initTypeOnly(id self, SEL _cmd, NSUInteger t, NSArray *langs) {
    id obj = ((id (*)(id, SEL, NSUInteger, id))orig_initTypeOnly)(self, _cmd, t, langs);
    if (obj) [nm_state(obj) configureLanguages:langs onlyShow:YES];
    return obj;
}

static id swiz_initTypeOnlyCB(id self, SEL _cmd, NSUInteger t, NSArray *langs, id cb) {
    id obj = ((id (*)(id, SEL, NSUInteger, id, id))orig_initTypeOnlyCB)(self, _cmd, t, langs, cb);
    if (obj) {
        NMBookendState *st = nm_state(obj);
        if (cb) st.callbacks = cb;
        [st configureLanguages:langs onlyShow:YES];
    }
    return obj;
}

static NSView *swiz_view(id self, SEL _cmd) { return nm_state(self).fallbackView; }
static void swiz_setCallbackConfiguration(id self, SEL _cmd, id cb) { nm_state(self).callbacks = cb; }
static void swiz_noop_id(id self, SEL _cmd, id arg) { (void)self; (void)_cmd; (void)arg; }
static id swiz_layerSnapshot(id self, SEL _cmd) { (void)self; (void)_cmd; return nil; }

static void swiz_setBackgroundData(id self, SEL _cmd, NSData *data) {
    NMBookendState *st = nm_state(self);
    NSImage *img = (data.length > 0) ? [[NSImage alloc] initWithData:data] : nil;
    dispatch_async(dispatch_get_main_queue(), ^{
        [st.fallbackView setBackgroundImage:img];
    });
}

static void swiz_shouldRenderBackgroundTexture(id self, SEL _cmd, BOOL flag) {
    NMBookendState *st = nm_state(self);
    dispatch_async(dispatch_get_main_queue(), ^{
        st.fallbackView.shouldRenderBackground = flag;
    });
}

static void swiz_updateLanguages(id self, SEL _cmd, NSArray *langs) {
    NMBookendState *st = nm_state(self);
    [st configureLanguages:langs onlyShow:st.onlyShowProvided];
}

static void swiz_startAnimation(id self, SEL _cmd) { [nm_state(self) start]; }
static void swiz_stopAnimation(id self, SEL _cmd) { [nm_state(self) stop]; }
static void swiz_pauseAnimation(id self, SEL _cmd) { [nm_state(self) pause]; }
static void swiz_advanceToEnd(id self, SEL _cmd) { [nm_state(self) advanceToEnd]; }
static BOOL swiz_isAnimating(id self, SEL _cmd) { return nm_state(self).animating; }
static NSString *swiz_currentLanguage(id self, SEL _cmd) { return [nm_state(self) currentLanguage]; }
static NSNumber *swiz_totalDuration(id self, SEL _cmd) { return [nm_state(self) totalDurationNumber]; }
static BOOL swiz_willAnimateWithLogo(id self, SEL _cmd) { return NO; }
static CGRect swiz_largestRect(id self, SEL _cmd) { return nm_state(self).fallbackView.bounds; }

static IMP nm_replace(Class cls, SEL sel, IMP newImp) {
    Method m = class_getInstanceMethod(cls, sel);
    if (!m) return NULL;
    return method_setImplementation(m, newImp);
}

static void nm_installIfNeeded(void) {
    static BOOL installed = NO;
    if (installed) return;

    Class provCls = objc_getClass("SASBookendViewProvider");
    if (!provCls) return;

    id<MTLDevice> dev = MTLCreateSystemDefaultDevice();
    if (dev != nil) {
        installed = YES;
        return;
    }

    installed = YES;
    orig_initType        = nm_replace(provCls, sel_registerName("initWithBookendType:"), (IMP)swiz_initType);
    orig_initTypeCB      = nm_replace(provCls, sel_registerName("initWithBookendType:callbacks:"), (IMP)swiz_initTypeCB);
    orig_initTypeFirst   = nm_replace(provCls, sel_registerName("initWithBookendType:firstLanguagesToDisplay:"), (IMP)swiz_initTypeFirst);
    orig_initTypeFirstCB = nm_replace(provCls, sel_registerName("initWithBookendType:firstLanguagesToDisplay:callbacks:"), (IMP)swiz_initTypeFirstCB);
    orig_initTypeOnly    = nm_replace(provCls, sel_registerName("initWithBookendType:onlyShowLanguages:"), (IMP)swiz_initTypeOnly);
    orig_initTypeOnlyCB  = nm_replace(provCls, sel_registerName("initWithBookendType:onlyShowLanguages:callbacks:"), (IMP)swiz_initTypeOnlyCB);

    nm_replace(provCls, sel_registerName("view"), (IMP)swiz_view);
    nm_replace(provCls, sel_registerName("animationConstrainingView"), (IMP)swiz_view);
    nm_replace(provCls, sel_registerName("setCallbackConfiguration:"), (IMP)swiz_setCallbackConfiguration);
    nm_replace(provCls, sel_registerName("setBackgroundData:"), (IMP)swiz_setBackgroundData);
    nm_replace(provCls, sel_registerName("setBackgroundTexture:"), (IMP)swiz_noop_id);
    nm_replace(provCls, sel_registerName("setBackgroundTextureDataSource:"), (IMP)swiz_noop_id);
    nm_replace(provCls, sel_registerName("setAnimationConfiguration:"), (IMP)swiz_noop_id);
    nm_replace(provCls, sel_registerName("layerSnapshot"), (IMP)swiz_layerSnapshot);
    nm_replace(provCls, sel_registerName("shouldRenderBackgroundTexture:"), (IMP)swiz_shouldRenderBackgroundTexture);
    nm_replace(provCls, sel_registerName("updateLanguages:"), (IMP)swiz_updateLanguages);
    nm_replace(provCls, sel_registerName("startAnimation"), (IMP)swiz_startAnimation);
    nm_replace(provCls, sel_registerName("stopAnimation"), (IMP)swiz_stopAnimation);
    nm_replace(provCls, sel_registerName("pauseAnimation"), (IMP)swiz_pauseAnimation);
    nm_replace(provCls, sel_registerName("pauseTextAnimation"), (IMP)swiz_pauseAnimation);
    nm_replace(provCls, sel_registerName("advanceToEndOfAnimation"), (IMP)swiz_advanceToEnd);
    nm_replace(provCls, sel_registerName("isAnimating"), (IMP)swiz_isAnimating);
    nm_replace(provCls, sel_registerName("currentLanguage"), (IMP)swiz_currentLanguage);
    nm_replace(provCls, sel_registerName("totalAnimationDuration"), (IMP)swiz_totalDuration);
    nm_replace(provCls, sel_registerName("willAnimateWithLogo"), (IMP)swiz_willAnimateWithLogo);
    nm_replace(provCls, sel_registerName("largestRectForAnimation"), (IMP)swiz_largestRect);

    os_log_info(OS_LOG_DEFAULT, "[NonMetalHelloFix] Installed CoreGraphics SASCursiveTextPath fallback for SASBookendViewProvider");
}

static void nm_imageAdded(const struct mach_header *mh, intptr_t vmaddr_slide) {
    (void)mh; (void)vmaddr_slide;
    if (objc_getClass("SASBookendViewProvider") != Nil) {
        nm_installIfNeeded();
    }
}

__attribute__((constructor))
static void nm_hello_fix_init(void) {
    _dyld_register_func_for_add_image(nm_imageAdded);
    nm_installIfNeeded();
}
