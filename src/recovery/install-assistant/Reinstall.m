/*
 * Install macOS (recoveryOS): the Recovery's installer button. It looks like Apple's own installer (intro, license,
 * choose the disk, Install, progress, restart) and installs the hao-patcher macOS image this Mac PULLS from one
 * list of sources: an image bundle on any attached drive (USB stick, SSD) or the NetBoot server this Mac started
 * from (HTTP, read-only). Nothing is sent to this Mac unasked and nothing is erased before the user chooses the disk
 * and clicks Install here; ssdinstall's own checks (internal fixed whole disks, never the disk holding the image,
 * every chunk hashed and re-read) still decide.
 *
 * Recovery Springboard's Utilities.plist starts the installer button's Path ("/Install macOS Tahoe.app/Contents/MacOS/
 * InstallAssistant", which rec-reinstall replaces with this program) by path (NSTask, no signature or bundle-ID
 * check), hides its window while the task runs and comes back when it exits. rec-reinstall's edit of that list
 * titles the button "Install macOS Golden Gate" and passes --name "macOS Golden Gate". The pages keep the stock
 * installer's flow and words: Apple's localized strings, license and icon are read from the bundle around this
 * binary at run time. What is ours, in English: the image source on the choose step, the transfer line, errors.
 *
 * Where Apple shows "About 28 minutes remaining", the progress shows the transfer: bytes copied of the total and
 * the rate while writing, chunks verified of the total while verifying.
 *
 * The work is ssdinstall's (bundle or URL -> ssdpush-agent -> the disk, verified, grown, startup disk):
 *   ssdinstall list-images --all   one source list: bundles on attached volumes (source=volume), then those of every
 *                                  NetBoot server found (source=network server=NAME, dhcp=1: the server that gave
 *                                  this Mac its address); an older ssdinstall without --all: list-images, then --find
 *   ssdinstall list-disks          the disks it accepts
 *   ssdinstall install SRC DISK --startup   STEP/PROGRESS/INFO/ERROR lines; from a server first the handshake
 *                                  (CODE: the build Mac shows the same code and its user confirms there), then
 *                                  "ASK erase NAME", answered with NAME: the Install click was the confirmation
 * With hao found (findKitIn: the installer drive's DRIVE/hao and kit, else the release the session fetched from the
 * NetBoot server into /private/var/tmp/hao with the Recovery's Python), the image, a drive's or a server's, goes
 * down through the one way down: waydown.py install SOURCE /dev/diskN --confirm ERASE (tools/hao/src/waydown.py: the
 * same ssdinstall, then the finish the bundle's FINISH.json asks for), its JSON events (write.step, write.progress
 * with bytes, total, rate and chunks, stopped; a server's handshake CODE line as write.output) driving the same
 * pages. Without hao, ssdinstall alone.
 *
 * Build: with that kit, the source list of the choose step has one more choice, building the image on a drive: the
 * drives take the disks' place, then the kit's hao build-image --target mbp92|generic --to DRIVE --log json (this
 * Mac's patch set: MacBookPro9,2, the one model NetBoot starts, else generic), the progress page, and back to the
 * choose step with the bundle it made selected (run.end's "bundle").
 *   InstallAssistant [-RunInOSIEnv] [--name NAME] [--simulate FILE]   --simulate: a file stands in for the disk (tests)
 */
#import <AppKit/AppKit.h>
#import <IOKit/ps/IOPowerSources.h>
#import <IOKit/pwr_mgt/IOPMLib.h>
#import <sys/sysctl.h>

static const int RESTART_SECONDS = 10;
/* what the installer's tasks print, kept for hao report (tools/hao/src/report.py INSTALLER_LOGS), never shown */
static NSString *const LOG_PATH = @"/private/var/log/hao-installer.log";
static FILE *logFile;

static void logLine(NSString *l) {
    if (!logFile) return;
    fprintf(logFile, "%s\n", l.UTF8String);
    fflush(logFile);
}

/* Apple's string from the installer bundle's Localizable.strings (the user's language), else the English key */
static NSString *L(NSString *key) {
    return [NSBundle.mainBundle localizedStringForKey:key value:key table:nil];
}

/* --name NAME: the macOS the image holds; the bundle around this binary is Tahoe's (rec-reinstall's edit of the
 * Recovery's button list passes "macOS Golden Gate") */
static NSString *nameArgument(void) {
    NSArray *a = NSProcessInfo.processInfo.arguments;
    NSUInteger i = [a indexOfObject:@"--name"];
    return i != NSNotFound && i + 1 < a.count ? a[i + 1] : nil;
}

/* "macOS 27 Golden Gate" from the bundle's (unlocalized) display name "Install macOS 27 Golden Gate" */
static NSString *product(void) {
    NSString *n = NSBundle.mainBundle.infoDictionary[@"CFBundleDisplayName"];
    return nameArgument() ?: [n hasPrefix:@"Install "] ? [n substringFromIndex:8] : @"macOS";
}

/* the window and menu name in the user's language ("macOS 27 Golden Gate installieren") */
static NSString *displayName(void) {
    NSString *n = NSBundle.mainBundle.localizedInfoDictionary[@"CFBundleDisplayName"];
    return n.length && !nameArgument() ? n : [@"Install " stringByAppendingString:product()];
}

/* Apple's format strings take the product first ("%@ will be installed on the disk “%%@”."), then a second value */
static NSString *fmt1(NSString *key, NSString *a) {
    return [NSString stringWithFormat:L(key), a];
}

static NSString *human(double b) {
    return [NSByteCountFormatter stringFromByteCount:(long long)b countStyle:NSByteCountFormatterCountStyleDecimal];
}

static NSString *count(double n) {
    return [NSNumberFormatter localizedStringFromNumber:@((long long)n) numberStyle:NSNumberFormatterDecimalStyle];
}

/* Apple's installer window (Tahoe): no title bar, the macOS artwork at the top of every page (larger on the
 * introduction), the page's text under it, its buttons centred at the bottom */
static const CGFloat WIDTH = 800, HEIGHT = 630, ART = 152, INTRO_ART = 256;

/* the bundle's icon (Apple's installer icon, Golden Gate's: rec-reinstall installs it), read from the bundle itself:
 * CFBundleIconFile (InstallAssistant.icns), else CFBundleIconName in its Assets.car. NSWorkspace's icon of the bundle
 * is drawn later by the icon services, which in the Recovery left a blank placeholder in the alert sheets. Run as a
 * bare binary (tests): a system icon. */
static NSImage *appIcon(CGFloat size) {
    NSDictionary *info = NSBundle.mainBundle.infoDictionary;
    NSString *file = info[@"CFBundleIconFile"], *name = info[@"CFBundleIconName"];
    NSString *icns = file ? [NSBundle.mainBundle pathForResource:file.stringByDeletingPathExtension ofType:@"icns"] : nil;
    NSImage *i = icns ? [[NSImage alloc] initWithContentsOfFile:icns] : nil;
    i = i ?: (name ? [NSImage imageNamed:name] : nil);
    i = [i ?: [NSImage imageNamed:NSImageNameComputer] copy];
    i.size = NSMakeSize(size, size);
    return i;
}

/* the macOS artwork of the installer's pages: OSBadge of the bundle's Assets.car (rec-reinstall installs Golden Gate's),
 * in the window's appearance; else the bundle's icon */
static NSImage *artwork(CGFloat size) {
    NSImage *i = [[NSImage imageNamed:@"OSBadge"] copy] ?: appIcon(size);
    i.size = NSMakeSize(size, size);
    return i;
}

static NSImage *diskIcon(void) {
    NSImage *i = [[NSImage alloc] initWithContentsOfFile:
                  @"/System/Library/Extensions/IOStorageFamily.kext/Contents/Resources/Internal.icns"];
    i = i ?: [NSImage imageNamed:NSImageNameComputer];
    i.size = NSMakeSize(64, 64);
    return i;
}

@interface Installer : NSObject <NSApplicationDelegate, NSWindowDelegate>
@property NSWindow *window;
@property NSView *page;
@property NSString *tool, *simulate;
@property NSArray<NSDictionary *> *images, *disks;
@property BOOL searching;
@property NSPopUpButton *sourcePop;
@property NSInteger diskIndex;
@property NSArray<NSButton *> *diskTiles;
@property NSTextField *prompt, *status, *detail;
@property NSString *judgedFor;                       /* the image path self.disks was judged for */
@property NSButton *installButton;
@property NSProgressIndicator *bar;
@property NSTask *task;
@property NSFileHandle *toTask;
@property NSMutableString *outBuf;
@property NSString *phase, *lastError, *startupNote, *code;
@property NSDictionary *image, *disk;
@property double t0, frames;
@property NSMutableArray<NSArray *> *samples;      /* [time, done] of the current phase, for the rate */
@property BOOL running, erasing, cancelled;
@property int countdown;
@property NSTimer *timer;
@property NSDictionary *kit;                        /* {python, hao, waydown, drive} of an attached installer drive */
@property BOOL waydown, building;                   /* the running task: waydown.py's JSON / hao build-image's */
@property NSArray<NSDictionary *> *drives;
@property NSString *built;                          /* the bundle build-image made: chosen on the disk page */
@property NSTextField *reportNote;                  /* the failure page's last line: where the report went */
@end

@implementation Installer

/* ------------------------------------------------------------------ tool */
- (NSString *)findTool {
    NSString *here = [NSBundle.mainBundle.executablePath stringByDeletingLastPathComponent];
    for (NSString *p in @[@"/usr/local/ssdtools/ssdinstall", [here stringByAppendingPathComponent:@"ssdinstall"]])
        if ([NSFileManager.defaultManager isExecutableFileAtPath:p]) return p;
    return nil;
}

- (NSArray<NSDictionary *> *)runList:(NSArray *)args {
    NSTask *t = [NSTask new];
    t.executableURL = [NSURL fileURLWithPath:self.tool];
    t.arguments = args;
    NSPipe *p = [NSPipe pipe];
    t.standardOutput = p;
    t.standardError = [NSFileHandle fileHandleWithNullDevice];
    if (![t launchAndReturnError:nil]) return @[];
    NSData *d = [p.fileHandleForReading readDataToEndOfFile];
    [t waitUntilExit];
    NSMutableArray *rows = [NSMutableArray new];
    for (NSString *l in [[[NSString alloc] initWithData:d encoding:NSUTF8StringEncoding] componentsSeparatedByString:@"\n"]) {
        NSArray *f = [l componentsSeparatedByString:@"\t"];
        if (f.count < 2) continue;
        NSMutableDictionary *r = [@{@"path": f[0]} mutableCopy];
        for (NSUInteger i = 1; i < f.count; i++) {
            NSRange e = [f[i] rangeOfString:@"="];
            if (e.location != NSNotFound) r[[f[i] substringToIndex:e.location]] = [f[i] substringFromIndex:e.location + 1];
            else r[[NSString stringWithFormat:@"f%lu", (unsigned long)i]] = f[i];
        }
        [rows addObject:r];
    }
    return rows;
}

/* one source list, always pulled: attached drives and the NetBoot servers (ssdinstall list-images --all) */
- (NSArray<NSDictionary *> *)findImages {
    NSMutableArray *all = [[self runList:@[@"list-images", @"--all"]] mutableCopy];
    if (!all.count) {                                   /* an ssdinstall without --all prints nothing for it */
        for (NSDictionary *r in [self runList:@[@"list-images"]]) {
            NSMutableDictionary *m = [r mutableCopy]; m[@"source"] = @"volume"; [all addObject:m];
        }
        [all addObjectsFromArray:[self runList:@[@"list-images", @"--find"]]];
    }
    NSSet *have = [NSSet setWithArray:[all valueForKey:@"path"]];
    for (NSDictionary *r in [self waydownSources]) if (![have containsObject:r[@"path"]]) [all addObject:r];
    /* the server this Mac started from first, then the drives, then other servers */
    [all sortWithOptions:NSSortStable usingComparator:^NSComparisonResult(NSDictionary *a, NSDictionary *b) {
        int ra = [a[@"dhcp"] isEqual:@"1"] ? 0 : [a[@"source"] isEqual:@"network"] ? 2 : 1;
        int rb = [b[@"dhcp"] isEqual:@"1"] ? 0 : [b[@"source"] isEqual:@"network"] ? 2 : 1;
        return ra < rb ? NSOrderedAscending : ra > rb ? NSOrderedDescending : NSOrderedSame;
    }];
    return all;
}

/* hao and a Python to run it with, first found of: an attached installer drive (DRIVE/hao + its kit's CPython, the
 * layout hao create-installer writes), then the release the installer session fetched from the NetBoot server and
 * checked (tools/hao/hao in /private/var/tmp/hao/hao or one folder below it) with the Recovery's own Python (rec-python,
 * /usr/local/hao/python), with "server": the server it came from (/private/var/tmp/hao/server). ROOT is "/" (a fixture
 * folder in tests: --find-kit ROOT). nil: neither is there. */
static NSDictionary *findKitIn(NSString *root) {
    NSFileManager *fm = NSFileManager.defaultManager;
    NSString *(^at)(NSString *) = ^(NSString *rel) { return [root stringByAppendingPathComponent:rel]; };
    NSDictionary *(^kit)(NSString *, NSString *, NSString *, NSString *) =
        ^NSDictionary *(NSString *py, NSString *top, NSString *drive, NSString *from) {
            NSString *hao = [top stringByAppendingPathComponent:@"tools/hao/hao"];
            NSString *wd = [top stringByAppendingPathComponent:@"tools/hao/src/waydown.py"];
            if (![fm isExecutableFileAtPath:py] || ![fm fileExistsAtPath:hao]) return nil;
            return @{@"python": py, @"hao": hao, @"waydown": [fm fileExistsAtPath:wd] ? wd : @"", @"drive": drive,
                     @"from": from};
        };
    NSString *volumes = at(@"Volumes");
    for (NSString *v in [[fm contentsOfDirectoryAtPath:volumes error:nil] sortedArrayUsingSelector:@selector(compare:)]) {
        NSString *d = [volumes stringByAppendingPathComponent:v];
        NSDictionary *k = kit([d stringByAppendingPathComponent:@"kit/py-x86_64/bin/python3.12"],
                              [d stringByAppendingPathComponent:@"hao"], d, @"drive");
        if (k) return k;
    }
    NSString *py = at(@"usr/local/hao/python/bin/python3.12"), *net = at(@"private/var/tmp/hao/hao");
    NSString *server = [[NSString stringWithContentsOfFile:at(@"private/var/tmp/hao/server") encoding:NSUTF8StringEncoding
                                                     error:nil]
                        stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
    NSMutableArray *tops = [@[net] mutableCopy];
    for (NSString *n in [[fm contentsOfDirectoryAtPath:net error:nil] sortedArrayUsingSelector:@selector(compare:)])
        [tops addObject:[net stringByAppendingPathComponent:n]];
    for (NSString *top in tops) {
        NSMutableDictionary *k = [kit(py, top, @"", @"network") mutableCopy];
        if (k && [server hasPrefix:@"http://"]) k[@"server"] = server;      /* the session's server (session.sh) */
        if (k) return k;
    }
    return nil;
}

- (NSDictionary *)findKit { return findKitIn(@"/"); }

/* a kit's command: its CPython, -I -B, the script and ARGS; HAO_STICK names the drive, as its launchers do */
- (NSTask *)kitTask:(NSString *)script args:(NSArray *)args {
    NSTask *t = [NSTask new];
    t.executableURL = [NSURL fileURLWithPath:self.kit[@"python"]];
    t.arguments = [@[@"-I", @"-B", script] arrayByAddingObjectsFromArray:args];
    NSMutableDictionary *env = [NSProcessInfo.processInfo.environment mutableCopy];
    if ([self.kit[@"drive"] length]) env[@"HAO_STICK"] = self.kit[@"drive"];
    if ([self.kit[@"server"] length]) {                 /* hao from the NetBoot server: its downloads come from there */
        env[@"HAO_SERVER"] = self.kit[@"server"];
        env[@"HAO_MIRROR"] = [self.kit[@"server"] stringByAppendingString:@"/files/mirror"];
    }
    env[@"PYTHONDONTWRITEBYTECODE"] = @"1";
    t.environment = env;
    return t;
}

/* waydown.py sources: the drives' bundles as it sees them (also each hao-install-* bundle), merged into the list */
- (NSArray<NSDictionary *> *)waydownSources {
    if (![self.kit[@"waydown"] length]) return @[];
    NSTask *t = [self kitTask:self.kit[@"waydown"] args:@[@"sources"]];
    NSPipe *p = [NSPipe pipe];
    t.standardOutput = p; t.standardError = [NSFileHandle fileHandleWithNullDevice];
    if (![t launchAndReturnError:nil]) return @[];
    NSData *d = [p.fileHandleForReading readDataToEndOfFile];
    [t waitUntilExit];
    NSArray *rows = d.length ? [NSJSONSerialization JSONObjectWithData:d options:0 error:nil] : nil;
    NSMutableArray *out = [NSMutableArray new];
    for (NSDictionary *r in [rows isKindOfClass:NSArray.class] ? rows : @[]) {
        NSMutableDictionary *m = [NSMutableDictionary new];
        for (NSString *k in r) m[k] = [r[k] isKindOfClass:NSString.class] ? r[k] : [r[k] description];
        m[@"source"] = @"volume";
        [out addObject:m];
    }
    return out;
}

/* the disks for IMAGE, each {path, size, name, kind, refused}: with hao, every physical whole disk as waydown.py disks
 * judges it for the image (disks.py's size and kind rules: too small, holds the image, ...), a refused one shown dimmed
 * as Apple's installer dims a disk it cannot use; without hao, ssdinstall list-disks' internal disks, refused when
 * smaller than the image's minimum. Names: the volumes on the disk now, else its model, else Untitled. */
- (NSArray<NSDictionary *> *)disksFor:(NSDictionary *)image {
    if (self.simulate) {                        /* the file stands in for the disk */
        unsigned long long sz = [[NSFileManager.defaultManager attributesOfItemAtPath:self.simulate error:nil] fileSize];
        return @[@{@"path": self.simulate, @"size": @(sz), @"name": self.simulate.lastPathComponent, @"kind": @"internal"}];
    }
    NSArray *listed = [self runList:@[@"list-disks"]];  /* PATH SIZE MODEL NAMES ("-": none) */
    double need = [image[@"min_target_size"] doubleValue] ?: [image[@"size"] doubleValue];
    NSArray *judged = image ? [self waydownDisks:image need:need] : nil;
    return diskRows(listed, judged, need);
}

static NSString *nonEmpty(id s) { return [s isKindOfClass:NSString.class] && [s length] && ![s isEqual:@"-"] ? s : nil; }

/* LISTED: ssdinstall list-disks rows; JUDGED: waydown.py disks rows, or nil (then LISTED, judged by NEED alone) */
static NSArray<NSDictionary *> *diskRows(NSArray<NSDictionary *> *listed, NSArray<NSDictionary *> *judged, double need) {
    NSMutableDictionary *names = [NSMutableDictionary new];
    for (NSDictionary *d in listed) if (nonEmpty(d[@"f3"])) names[d[@"path"]] = d[@"f3"];
    NSMutableArray *out = [NSMutableArray new];
    if (judged) {
        for (NSDictionary *r in judged) {
            if (![r isKindOfClass:NSDictionary.class] || !nonEmpty(r[@"disk"])) continue;
            NSString *path = [@"/dev/" stringByAppendingString:r[@"disk"]];
            NSArray *vols = [r[@"names"] isKindOfClass:NSArray.class] ? r[@"names"] : @[];
            NSString *name = names[path] ?: (vols.count ? [vols componentsJoinedByString:@", "] : nonEmpty(r[@"media"]));
            NSMutableDictionary *row = [@{@"path": path, @"size": r[@"size"] ?: @0, @"name": name ?: L(@"Untitled"),
                                          @"kind": nonEmpty(r[@"kind"]) ?: @"internal"} mutableCopy];
            if (nonEmpty(r[@"refused"])) row[@"refused"] = r[@"refused"];
            [out addObject:row];
        }
        return out;
    }
    for (NSDictionary *d in listed) {
        double size = [d[@"f1"] doubleValue];
        NSMutableDictionary *row = [@{@"path": d[@"path"], @"size": @(size),
                                      @"name": nonEmpty(d[@"f3"]) ?: nonEmpty(d[@"f2"]) ?: L(@"Untitled"),
                                      @"kind": @"internal"} mutableCopy];
        if (need > 0 && size < need)
            row[@"refused"] = fmt1(@"An additional %@ of space is needed to install on this disk.", human(need - size));
        [out addObject:row];
    }
    return out;
}

/* waydown.py disks for IMAGE (a bundle on a drive, or a server's image URL with its minimum size), or nil */
- (NSArray *)waydownDisks:(NSDictionary *)image need:(double)need {
    if (![self.kit[@"waydown"] length] || ![image[@"path"] length]) return nil;
    NSMutableArray *args = [@[@"disks", image[@"path"]] mutableCopy];
    if ([image[@"path"] hasPrefix:@"http://"]) [args addObjectsFromArray:@[@"--need", [NSString stringWithFormat:@"%.0f", need]]];
    NSTask *t = [self kitTask:self.kit[@"waydown"] args:args];
    NSPipe *p = [NSPipe pipe];
    t.standardOutput = p; t.standardError = [NSFileHandle fileHandleWithNullDevice];
    if (![t launchAndReturnError:nil]) return nil;
    NSData *d = [p.fileHandleForReading readDataToEndOfFile];
    [t waitUntilExit];
    id rows = t.terminationStatus == 0 && d.length ? [NSJSONSerialization JSONObjectWithData:d options:0 error:nil] : nil;
    return [rows isKindOfClass:NSArray.class] && [rows count] ? rows : nil;
}

- (NSString *)sourceTitle:(NSDictionary *)i {
    NSString *what = [i[@"macos_version"] length]
        ? [NSString stringWithFormat:@"%@ (macOS %@ %@)", i[@"name"], i[@"macos_version"], i[@"macos_build"] ?: @""]
        : i[@"name"];
    if ([i[@"source"] isEqual:@"network"])
        return [NSString stringWithFormat:@"%@ — from %@ over the network%@", what, i[@"server"],
                [i[@"dhcp"] isEqual:@"1"] ? @" (this Mac started from it)" : @""];
    NSArray *c = [i[@"path"] pathComponents];         /* /Volumes/NAME/bundle */
    NSString *vol = c.count > 2 && [c[1] isEqual:@"Volumes"] ? c[2] : [i[@"path"] stringByDeletingLastPathComponent];
    return [NSString stringWithFormat:@"%@ — on the drive “%@”", what, vol];
}

- (NSString *)diskName:(NSDictionary *)d { return d[@"name"] ?: L(@"Untitled"); }

/* the tile of a disk (or a drive to build on): its icon, its name and size; a disk the image cannot go on is dimmed
 * and cannot be chosen, its reason in the tooltip */
- (NSButton *)tile:(NSString *)name detail:(NSString *)detail external:(BOOL)external refused:(NSString *)why tag:(NSInteger)k {
    NSString *icns = external ? @"External.icns" : @"Internal.icns";
    NSImage *icon = [[NSImage alloc] initWithContentsOfFile:[@"/System/Library/Extensions/IOStorageFamily.kext/Contents/Resources/"
                                                             stringByAppendingString:icns]] ?: diskIcon();
    icon.size = NSMakeSize(64, 64);
    NSButton *t = [NSButton buttonWithTitle:@"" image:icon target:self action:@selector(pickDisk:)];
    NSMutableParagraphStyle *ps = [NSMutableParagraphStyle new];
    ps.alignment = NSTextAlignmentCenter;
    ps.lineBreakMode = NSLineBreakByTruncatingTail;
    NSMutableAttributedString *title = [[NSMutableAttributedString alloc] initWithString:[name stringByAppendingString:@"\n"]
        attributes:@{NSFontAttributeName: [NSFont systemFontOfSize:11 weight:NSFontWeightSemibold],
                     NSForegroundColorAttributeName: NSColor.labelColor, NSParagraphStyleAttributeName: ps}];
    [title appendAttributedString:[[NSAttributedString alloc] initWithString:detail attributes:@{
        NSFontAttributeName: [NSFont systemFontOfSize:9], NSForegroundColorAttributeName: NSColor.secondaryLabelColor,
        NSParagraphStyleAttributeName: ps}]];
    t.attributedTitle = title;
    t.imagePosition = NSImageAbove;
    t.bordered = NO;
    [t setButtonType:NSButtonTypePushOnPushOff];
    t.tag = k;
    t.wantsLayer = YES;
    t.layer.cornerRadius = 8;
    if (why) {
        t.enabled = NO;
        t.alphaValue = 0.4;
        t.toolTip = why;
    }
    [t.widthAnchor constraintEqualToConstant:120].active = YES;
    [t.heightAnchor constraintEqualToConstant:118].active = YES;
    return t;
}

/* ------------------------------------------------------------------ layout */
- (NSTextField *)label:(NSString *)s size:(CGFloat)size weight:(NSFontWeight)w {
    NSTextField *t = [NSTextField wrappingLabelWithString:s];
    t.font = [NSFont systemFontOfSize:size weight:w];
    t.alignment = NSTextAlignmentCenter;
    t.selectable = NO;
    return t;
}

- (NSTextField *)note:(NSString *)s {
    NSTextField *t = [self label:s size:12 weight:NSFontWeightRegular];
    t.textColor = NSColor.secondaryLabelColor;
    return t;
}

- (NSButton *)button:(NSString *)title action:(SEL)a {
    NSButton *b = [NSButton buttonWithTitle:title target:self action:a];
    [b.widthAnchor constraintGreaterThanOrEqualToConstant:84].active = YES;
    return b;
}

/* Apple's installer page in the one fixed window: VIEWS stacked from TOP points below the window's top, centred, the
 * BUTTONS centred at the bottom; the layout is complete before the page is shown. DEFAULT is Return's (none: no key). */
- (void)showPage:(NSArray<NSView *> *)views buttons:(NSArray<NSButton *> *)buttons default:(NSButton *)def {
    [self showPage:views buttons:buttons default:def top:88];
}

- (void)showPage:(NSArray<NSView *> *)views buttons:(NSArray<NSButton *> *)buttons default:(NSButton *)def top:(CGFloat)top {
    [self.page removeFromSuperview];
    NSView *c = self.window.contentView;
    NSView *page = [NSView new];
    page.translatesAutoresizingMaskIntoConstraints = NO;
    NSStackView *col = [NSStackView stackViewWithViews:views];
    col.orientation = NSUserInterfaceLayoutOrientationVertical;
    col.alignment = NSLayoutAttributeCenterX;
    col.spacing = 14;
    col.translatesAutoresizingMaskIntoConstraints = NO;
    for (NSView *v in views) {
        if ([v isKindOfClass:NSTextField.class]) {
            [v.widthAnchor constraintEqualToConstant:680].active = YES;     /* Apple's prompt lines fit on one line */
            ((NSTextField *)v).preferredMaxLayoutWidth = 680;
        }
        if ([v isKindOfClass:NSImageView.class]) [col setCustomSpacing:22 afterView:v];
    }
    NSStackView *row = [NSStackView stackViewWithViews:buttons];
    row.spacing = 10;
    row.translatesAutoresizingMaskIntoConstraints = NO;
    [page addSubview:col];
    [page addSubview:row];
    [c addSubview:page];
    [NSLayoutConstraint activateConstraints:@[
        [page.leadingAnchor constraintEqualToAnchor:c.leadingAnchor], [page.trailingAnchor constraintEqualToAnchor:c.trailingAnchor],
        [page.topAnchor constraintEqualToAnchor:c.topAnchor], [page.bottomAnchor constraintEqualToAnchor:c.bottomAnchor],
        [col.topAnchor constraintEqualToAnchor:page.topAnchor constant:top],
        [col.centerXAnchor constraintEqualToAnchor:page.centerXAnchor],
        [col.widthAnchor constraintLessThanOrEqualToAnchor:page.widthAnchor constant:-80],
        [col.bottomAnchor constraintLessThanOrEqualToAnchor:row.topAnchor constant:-16],
        [row.centerXAnchor constraintEqualToAnchor:page.centerXAnchor],
        [row.bottomAnchor constraintEqualToAnchor:page.bottomAnchor constant:-34]]];
    self.page = page;
    for (NSButton *b in buttons) b.keyEquivalent = @"";
    def.keyEquivalent = @"\r";
    [c layoutSubtreeIfNeeded];
}

- (NSImageView *)iconView:(CGFloat)size {
    NSImageView *v = [NSImageView imageViewWithImage:artwork(size)];
    v.imageScaling = NSImageScaleProportionallyUpOrDown;
    [v.widthAnchor constraintEqualToConstant:size].active = YES;
    [v.heightAnchor constraintEqualToConstant:size].active = YES;
    return v;
}

/* the page's heading: the macOS the image holds, as Apple's pages name theirs */
- (NSTextField *)heading { return [self label:product() size:24 weight:NSFontWeightBold]; }

/* ------------------------------------------------------------------ 1. intro */
- (void)applicationDidFinishLaunching:(NSNotification *)n {
    NSArray *args = NSProcessInfo.processInfo.arguments;
    NSUInteger s = [args indexOfObject:@"--simulate"];
    if (s != NSNotFound && s + 1 < args.count) self.simulate = args[s + 1];
    self.window = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, WIDTH, HEIGHT)
                                              styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskFullSizeContentView
                                                backing:NSBackingStoreBuffered defer:NO];
    self.window.title = displayName();                 /* not shown: the Window menu and the Dock name it */
    self.window.titleVisibility = NSWindowTitleHidden;
    self.window.titlebarAppearsTransparent = YES;
    self.window.movable = NO;
    for (NSWindowButton b = NSWindowCloseButton; b <= NSWindowZoomButton; b++)
        [self.window standardWindowButton:b].hidden = YES;
    self.window.delegate = self;
    NSApp.applicationIconImage = appIcon(512);          /* the alerts' icon, as Apple's sheets show it */
    [self.window center];
    [self.window makeKeyAndOrderFront:nil];
    [NSApp activateIgnoringOtherApps:YES];
    self.tool = [self findTool];
    self.diskIndex = -1;
    [self search];                              /* the network search takes a few seconds: it runs while the user reads */
    [self intro:nil];
}

- (void)intro:(id)sender {
    NSButton *go = [self button:L(@"Continue") action:@selector(license:)];
    [self showPage:@[[self iconView:INTRO_ART], [self heading],
                     [self label:fmt1(@"To set up the installation of %@, click Continue.", product()) size:13
                          weight:NSFontWeightRegular]]
           buttons:@[go] default:go top:136];
}

- (void)search {
    if (self.searching || !self.tool) return;
    self.searching = YES;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSDictionary *kit = [self findKit];
        self.kit = kit;
        NSArray *imgs = [self findImages], *disks = [self disksFor:imgs.firstObject];
        dispatch_async(dispatch_get_main_queue(), ^{
            self.images = imgs; self.disks = disks; self.judgedFor = [imgs.firstObject[@"path"] ?: @"" copy];
            self.searching = NO;
            if ([self.page.identifier isEqual:@"choose"]) [self choose:nil];
        });
    });
}

/* ------------------------------------------------------------------ 2. license */
- (void)license:(id)sender {
    NSScrollView *sv = [NSTextView scrollableTextView];
    NSTextView *tv = sv.documentView;
    tv.editable = NO;
    tv.usesAdaptiveColorMappingForDarkAppearance = YES;     /* the RTF's black text, light on the dark window */
    tv.drawsBackground = NO;
    tv.textContainerInset = NSMakeSize(12, 10);
    NSURL *rtf = [NSBundle.mainBundle URLForResource:@"License" withExtension:@"rtf"];
    NSAttributedString *text = rtf ? [[NSAttributedString alloc] initWithURL:rtf options:@{} documentAttributes:nil error:nil] : nil;
    if (text) [tv.textStorage setAttributedString:text];
    else tv.string = @"";
    sv.drawsBackground = NO;
    sv.borderType = NSNoBorder;
    NSBox *box = [NSBox new];                           /* Apple's thin rounded frame around the licence */
    box.boxType = NSBoxCustom;
    box.cornerRadius = 6;
    box.borderWidth = 1;
    box.borderColor = NSColor.separatorColor;
    box.fillColor = NSColor.clearColor;
    box.contentViewMargins = NSZeroSize;
    box.contentView = sv;
    [box.widthAnchor constraintEqualToConstant:580].active = YES;
    [box.heightAnchor constraintEqualToConstant:160].active = YES;
    NSButton *disagree = [self button:L(@"Disagree") action:@selector(intro:)];
    NSButton *agree = [self button:L(@"Agree") action:@selector(agree:)];
    [self showPage:@[[self iconView:ART], [self heading],
                     [self label:L(@"To continue installing the software, you must agree to the terms of the software "
                                   "license agreement.") size:13 weight:NSFontWeightRegular], box]
           buttons:@[disagree, agree] default:nil];
    [tv scrollToBeginningOfDocument:nil];
}

- (void)agree:(id)sender {
    NSAlert *a = [NSAlert new];
    a.messageText = L(@"I have read and agree to the terms of the software license agreement.");
    a.icon = appIcon(64);
    [a addButtonWithTitle:L(@"Agree")];
    [a addButtonWithTitle:L(@"Disagree")];
    a.buttons[0].keyEquivalent = @"";                  /* as Apple's sheet: neither answer is Return's */
    [a beginSheetModalForWindow:self.window completionHandler:^(NSModalResponse r) {
        if (r == NSAlertFirstButtonReturn) [self choose:nil];
    }];
}

/* ------------------------------------------------------------------ 3. the source and the disk */
- (void)choose:(id)sender {
    NSButton *back = [self button:L(@"Back") action:@selector(license:)];
    if (!self.tool) {
        NSButton *quit = [self button:L(@"Quit") action:@selector(quit:)];
        [self showPage:@[[self iconView:ART], [self label:@"The installer tool (ssdinstall) is missing from this Recovery."
                                                     size:13 weight:NSFontWeightRegular]]
               buttons:@[quit] default:quit];
        return;
    }
    if (self.searching) {
        NSProgressIndicator *spin = [NSProgressIndicator new];
        spin.style = NSProgressIndicatorStyleSpinning;
        [spin startAnimation:nil];
        [self showPage:@[[self iconView:ART], [self label:@"Looking for the macOS image on the attached drives and on the network…"
                                                     size:13 weight:NSFontWeightRegular], spin]
               buttons:@[back] default:nil];
        self.page.identifier = @"choose";
        return;
    }
    /* the source list: the images found, and with the installer drive's kit one more choice, building the image */
    BOOL canBuild = self.kit != nil;
    if ((!self.images.count && !canBuild) || !self.disks.count) {
        NSButton *again = [self button:L(@"Try Again") action:@selector(again:)];
        NSString *why = !self.disks.count ? @"No internal disk was found to install on."
            : [NSString stringWithFormat:@"No %@ image was found. Connect the drive that holds the image, or start "
               "this Mac from your build Mac's NetBoot server, then click %@.", product(), L(@"Try Again")];
        [self showPage:@[[self iconView:ART], [self label:why size:13 weight:NSFontWeightRegular]]
               buttons:@[back, again] default:again];
        return;
    }
    if (!self.sourcePop || self.sourcePop.numberOfItems != (NSInteger)self.images.count + canBuild) {
        self.sourcePop = [NSPopUpButton new];
        self.sourcePop.target = self; self.sourcePop.action = @selector(sourceChanged:);
        for (NSDictionary *i in self.images) [self.sourcePop addItemWithTitle:[self sourceTitle:i]];
        if (canBuild) [self.sourcePop addItemWithTitle:[NSString stringWithFormat:@"Build the %@ image now, on a drive",
                                                         product()]];
        NSUInteger built = self.built ? [[self.images valueForKey:@"path"] indexOfObject:self.built] : NSNotFound;
        if (built != NSNotFound) [self.sourcePop selectItemAtIndex:built];      /* the image just built */
    }
    BOOL build = self.sourcePop.indexOfSelectedItem >= (NSInteger)self.images.count;
    if (build) self.drives = [self findDrives];
    else {
        NSDictionary *image = self.images[self.sourcePop.indexOfSelectedItem];
        if (![self.judgedFor isEqual:image[@"path"]]) {          /* judged for another image: the size it needs differs */
            self.disks = [self disksFor:image];
            self.judgedFor = image[@"path"];
        }
    }
    NSArray *targets = build ? self.drives : self.disks;
    if (self.diskIndex >= (NSInteger)targets.count || (self.diskIndex >= 0 && targets[self.diskIndex][@"refused"]))
        self.diskIndex = -1;
    NSIndexSet *open = [targets indexesOfObjectsPassingTest:^BOOL(NSDictionary *d, NSUInteger i, BOOL *stop) {
        return !d[@"refused"]; }];
    if (open.count == 1) self.diskIndex = open.firstIndex;     /* Apple's installer preselects the only disk it can use */
    NSMutableArray *tiles = [NSMutableArray new];
    for (NSUInteger k = 0; k < targets.count; k++) {
        NSDictionary *d = targets[k];
        [tiles addObject:build ? [self tile:d[@"name"] detail:fmt1(@"%@ available", human([d[@"free"] doubleValue]))
                                   external:YES refused:nil tag:k]
                               : [self tile:[self diskName:d] detail:fmt1(@"%@ total", human([d[@"size"] doubleValue]))
                                   external:[d[@"kind"] isEqual:@"external"] refused:d[@"refused"] tag:k]];
    }
    self.diskTiles = tiles;
    NSStackView *row = [NSStackView stackViewWithViews:tiles];
    row.spacing = 4;
    NSTextField *from = [NSTextField labelWithString:@"Install from:"];
    NSStackView *src = [NSStackView stackViewWithViews:@[from, self.sourcePop]];
    [self.sourcePop.widthAnchor constraintEqualToConstant:420].active = YES;
    self.prompt = [self label:@" " size:13 weight:NSFontWeightRegular];
    NSButton *install = [self button:build ? L(@"Continue") : L(@"Install")
                              action:build ? @selector(buildClicked:) : @selector(installClicked:)];
    self.installButton = install;
    [self showPage:@[[self iconView:ART], [self heading], self.prompt, row,
                     [self note:build ? (targets.count ? @"Keep this Mac connected to power and to the internet until the image is built."
                                                       : @"Connect a drive with room for the image.")
                                      : @"Everything on this disk will be erased."], src]
           buttons:@[back, install] default:nil];
    [self markDisk];
}

- (void)sourceChanged:(id)sender { self.diskIndex = -1; [self choose:nil]; }

- (void)pickDisk:(NSButton *)b { self.diskIndex = b.tag; [self markDisk]; }

- (void)markDisk {
    for (NSButton *t in self.diskTiles) {
        BOOL on = t.tag == self.diskIndex;
        t.state = on ? NSControlStateValueOn : NSControlStateValueOff;
        t.layer.backgroundColor = on ? [NSColor.labelColor colorWithAlphaComponent:0.08].CGColor : nil;   /* Apple's grey */
    }
    self.installButton.enabled = self.diskIndex >= 0;
    BOOL build = self.sourcePop.indexOfSelectedItem >= (NSInteger)self.images.count;
    /* Apple's prompt line: what to do, then (a disk chosen) what will happen */
    self.prompt.stringValue = self.diskIndex < 0
        ? (build ? @"Select the drive where you want to build the image." : L(@"Select the disk where you want to install macOS."))
        : build
        ? [NSString stringWithFormat:@"The %@ image for %@ will be built on “%@”.", product(), [self buildTarget][1],
           self.drives[self.diskIndex][@"name"]]
        : [NSString stringWithFormat:fmt1(@"%@ will be installed on the disk \\U201C%%@\\U201D.", product()),
           [self diskName:self.disks[self.diskIndex]]];
}

- (void)again:(id)s { self.images = self.disks = nil; self.judgedFor = nil; self.sourcePop = nil; [self search]; [self choose:nil]; }

- (void)installClicked:(id)sender {
    if (self.diskIndex < 0) return;
    NSDictionary *image = self.images[self.sourcePop.indexOfSelectedItem], *disk = self.disks[self.diskIndex];
    CFStringRef ps = IOPSGetProvidingPowerSourceType(NULL);
    if (self.simulate || (ps && CFEqual(ps, CFSTR(kIOPMACPowerKey)))) { [self install:image on:disk]; return; }
    NSAlert *a = [NSAlert new];
    a.messageText = L(@"Your computer is not connected to a power source.");
    a.informativeText = L(@"Apple recommends that you plug in and connect your power adapter before installing. "
                          "Are you sure you want to continue the installation?");
    [a addButtonWithTitle:L(@"Cancel")];
    [a addButtonWithTitle:L(@"Continue")];
    [a beginSheetModalForWindow:self.window completionHandler:^(NSModalResponse r) {
        if (r == NSAlertSecondButtonReturn) [self install:image on:disk];
    }];
}

/* ------------------------------------------------------------------ 4. install */
/* ssdinstall's "ASK erase NAME": the user chose this disk and clicked Install, so NAME goes back on its stdin */
- (void)askErase:(NSString *)name {
    self.erasing = YES;
    [self progressPage];
    @try { [self.toTask writeData:[[name stringByAppendingString:@"\n"] dataUsingEncoding:NSUTF8StringEncoding]]; }
    @catch (NSException *e) { /* ssdinstall already stopped: finished: shows why */ }
}

/* the handshake with a NetBoot server: the build Mac shows the same code and its user confirms there */
- (void)codePage:(NSString *)code {
    self.code = code;
    NSTextField *c = [self label:code size:44 weight:NSFontWeightBold];
    c.font = [NSFont monospacedDigitSystemFontOfSize:44 weight:NSFontWeightBold];
    NSButton *cancel = [self button:L(@"Cancel") action:@selector(cancel:)];
    [self showPage:@[[self iconView:ART], [self label:@"Confirm on your build Mac" size:20 weight:NSFontWeightSemibold],
                     [self label:[NSString stringWithFormat:@"Your build Mac (%@) asks whether to send the image to this "
                                  "Mac. Check that it shows this code, then confirm there:", self.image[@"server"] ?: @"the server"]
                           size:13 weight:NSFontWeightRegular], c,
                     [self note:@"Nothing is sent before you confirm on the build Mac."]]
           buttons:@[cancel] default:nil];
}

- (void)cancel:(id)s {
    if (!self.running || self.erasing) return;
    self.cancelled = YES;
    [self.task terminate];
}

- (void)progressPage {
    self.status = [self label:L(@"Installing") size:13 weight:NSFontWeightRegular];
    self.detail = [self note:@" "];
    self.detail.font = [NSFont monospacedDigitSystemFontOfSize:12 weight:NSFontWeightRegular];
    self.bar = [NSProgressIndicator new];
    self.bar.indeterminate = YES;
    self.bar.minValue = 0; self.bar.maxValue = 100;
    [self.bar.widthAnchor constraintEqualToConstant:300].active = YES;     /* Apple's bar */
    [self.bar startAnimation:nil];
    NSArray *b = self.erasing ? @[] : @[[self button:L(@"Cancel") action:@selector(cancel:)]];   /* nothing erased yet */
    [self showPage:@[[self iconView:ART], [self heading],
                     self.bar, self.status, self.detail]
           buttons:b default:nil];
}

- (void)install:(NSDictionary *)image on:(NSDictionary *)disk {
    self.image = image; self.disk = disk;
    self.code = nil; self.erasing = self.cancelled = NO; self.frames = 0;
    [self progressPage];
    [self start:image on:disk];
}

- (void)start:(NSDictionary *)image on:(NSDictionary *)disk {
    /* with hao found (findKitIn): the one way down for a drive's or a server's image (ssdinstall, then the bundle's
     * finish); the Install click is the confirmation. Without it: ssdinstall, its ASK erase answered through us. */
    self.waydown = !self.simulate && [self.kit[@"waydown"] length];   /* a drive's image or a server's, finish included */
    self.building = NO;
    if (self.waydown) {
        self.erasing = YES;
        [self progressPage];
        self.task = [self kitTask:self.kit[@"waydown"] args:@[@"install", image[@"path"], disk[@"path"], @"--confirm", @"ERASE"]];
    } else {
        NSMutableArray *args = [@[@"install", image[@"path"], disk[@"path"]] mutableCopy];
        [args addObject:self.simulate ? @"--file" : @"--startup"];
        self.task = [NSTask new];
        self.task.executableURL = [NSURL fileURLWithPath:self.tool];
        self.task.arguments = args;
    }
    [self run];
}

/* the task set up by start: or buildClicked:, its output read line by line */
- (void)run {
    NSPipe *in = [NSPipe pipe], *p = [NSPipe pipe];
    self.task.standardInput = in;
    self.toTask = in.fileHandleForWriting;
    self.task.standardOutput = p;
    self.task.standardError = p;
    self.outBuf = [NSMutableString new];
    self.lastError = self.startupNote = nil;
    self.t0 = NSDate.timeIntervalSinceReferenceDate;
    p.fileHandleForReading.readabilityHandler = ^(NSFileHandle *h) {
        NSData *d = h.availableData;
        if (!d.length) { h.readabilityHandler = nil; return; }
        NSString *s = [[NSString alloc] initWithData:d encoding:NSUTF8StringEncoding] ?: @"";
        dispatch_async(dispatch_get_main_queue(), ^{ [self consume:s]; });
    };
    __weak Installer *w = self;
    self.task.terminationHandler = ^(NSTask *t) {
        dispatch_async(dispatch_get_main_queue(), ^{ [w finished:t.terminationStatus]; });
    };
    NSError *e;
    self.running = [self.task launchAndReturnError:&e];
    if (!self.running) [self failed:e.localizedDescription];
}

- (void)consume:(NSString *)s {
    [self.outBuf appendString:s];
    NSRange r;
    while ((r = [self.outBuf rangeOfString:@"\n"]).location != NSNotFound) {
        NSString *l = [self.outBuf substringToIndex:r.location];
        [self.outBuf deleteCharactersInRange:NSMakeRange(0, r.location + 1)];
        logLine(l);                                                  /* hao report collects it */
        if ([l hasPrefix:@"{"]) { [self event:l]; continue; }        /* waydown.py / hao --log json */
        NSArray *f = [l componentsSeparatedByString:@" "];
        if ([l hasPrefix:@"STEP "]) [self step:f[1]];
        else if ([l hasPrefix:@"PROGRESS "] && f.count == 4) [self progress:f[1] done:[f[2] doubleValue] total:[f[3] doubleValue]];
        else if ([l hasPrefix:@"ERROR "]) self.lastError = [l substringFromIndex:6];
        else if ([l hasPrefix:@"CODE "]) [self codePage:[l substringFromIndex:5]];
        else if ([l hasPrefix:@"ASK erase "]) [self askErase:[l substringFromIndex:10]];
        else if ([l hasPrefix:@"INFO startup: "]) self.startupNote = [l substringFromIndex:14];
        else if ([l hasPrefix:@"INFO image "]) [self framesFrom:l pattern:@"([0-9]+) frames"];
        else if ([l hasPrefix:@"INFO delta: "]) [self framesFrom:l pattern:@"([0-9]+) of [0-9]+ frames differ"];
    }
}

/* how many chunks the verify pass re-reads: the image's frames, or those --delta wrote */
- (void)framesFrom:(NSString *)l pattern:(NSString *)p {
    NSRegularExpression *re = [NSRegularExpression regularExpressionWithPattern:p options:0 error:nil];
    NSTextCheckingResult *m = [re firstMatchInString:l options:0 range:NSMakeRange(0, l.length)];
    if (m) self.frames = [[l substringWithRange:[m rangeAtIndex:1]] doubleValue];
}

- (void)step:(NSString *)s {
    self.phase = s;
    self.samples = [NSMutableArray new];
    if (self.code && !self.erasing && [s isEqual:@"prepare"]) [self progressPage];   /* confirmed on the build Mac */
    if (!self.status) return;
    BOOL net = [self.image[@"source"] isEqual:@"network"];
    NSDictionary *t = @{@"handshake": @"Contacting your build Mac…", @"confirm": @"Waiting for confirmation on your build Mac…",
                        @"prepare": @"Preparing…", @"delta": @"Checking what is already on the disk…",
                        @"write": net ? @"Copying macOS from your build Mac…" : @"Copying macOS from the drive…",
                        @"gpt": @"Writing the partition table…", @"flush": @"Finishing writes…",
                        @"verify": @"Verifying every chunk on the disk…", @"grow": @"Making the whole disk available…",
                        @"finish": @"Finishing the installation…", @"startup": @"Setting the startup disk…",
                        @"done": L(@"Restart Your Mac")};
    self.status.stringValue = t[s] ?: s;
    if (![s isEqual:@"write"] && ![s isEqual:@"verify"] && ![s isEqual:@"delta"]) self.detail.stringValue = @" ";
}

/* the rate over the last ten seconds of this phase */
- (double)rate:(double)done {
    double now = NSDate.timeIntervalSinceReferenceDate;
    [self.samples addObject:@[@(now), @(done)]];
    while (self.samples.count > 2 && now - [self.samples[0][0] doubleValue] > 10) [self.samples removeObjectAtIndex:0];
    double dt = now - [self.samples[0][0] doubleValue];
    return dt > 1 ? (done - [self.samples[0][1] doubleValue]) / dt : 0;
}

/* the overall bar: write 0-80 %, verify 80-98 %, the short steps after; delta (if any) takes write's first 10 %.
 * The line under it is the transfer, in place of Apple's time remaining. */
- (void)progress:(NSString *)phase done:(double)d total:(double)t {
    if (t <= 0) return;
    double f = d / t, lo = 0, hi = 0, rate = [self rate:d];
    if ([phase isEqual:@"delta"]) { lo = 0; hi = 10; }
    else if ([phase isEqual:@"write"]) { lo = 10 * ([self.task.arguments containsObject:@"--delta"]); hi = 80; }
    else if ([phase isEqual:@"verify"]) { lo = 80; hi = 98; }
    self.bar.indeterminate = NO;
    self.bar.doubleValue = lo + (hi - lo) * f;
    NSString *per = rate > 0 ? [NSString stringWithFormat:@"  ·  %@/s", human(rate)] : @"";
    if ([phase isEqual:@"verify"] && self.frames > 0)
        self.detail.stringValue = [NSString stringWithFormat:@"%@ of %@ chunks verified%@", count(round(f * self.frames)),
                                   count(self.frames), per];
    else if ([phase isEqual:@"write"])
        self.detail.stringValue = [NSString stringWithFormat:@"%@ of %@ copied%@%@", human(d), human(t), per,
                                   [self.image[@"source"] isEqual:@"network"] ? @"  ·  each chunk hash-checked" : @""];
    else
        self.detail.stringValue = [NSString stringWithFormat:@"%@ of %@%@", human(d), human(t), per];
}

/* a stop's WHAT and CAUSE as one sentence for the failure page */
static NSString *whatCause(NSString *what, NSString *cause) {
    return what.length && cause.length ? [NSString stringWithFormat:@"%@: %@", what, cause] : what.length ? what : cause ?: @"";
}

/* one JSON event of waydown.py install or hao build-image --log json */
- (void)event:(NSString *)line {
    NSDictionary *e = [NSJSONSerialization JSONObjectWithData:[line dataUsingEncoding:NSUTF8StringEncoding] options:0 error:nil];
    if (![e isKindOfClass:NSDictionary.class]) return;
    NSString *ev = e[@"ev"];
    id (^str)(NSString *) = ^id(NSString *k) { id v = e[k]; return [v isKindOfClass:NSString.class] ? v : nil; };
    if ([ev isEqual:@"write.step"]) [self step:str(@"step") ?: @""];
    else if ([ev isEqual:@"write.progress"]) {
        if ([e[@"chunks_total"] isKindOfClass:NSNumber.class]) self.frames = [e[@"chunks_total"] doubleValue];
        [self progress:str(@"phase") ?: @"" done:[e[@"bytes"] doubleValue] total:[e[@"total"] doubleValue]];
    }
    else if ([ev isEqual:@"write.error"]) self.lastError = str(@"text");
    else if ([ev isEqual:@"write.output"] && [str(@"text") hasPrefix:@"CODE "]) [self codePage:[str(@"text") substringFromIndex:5]];
    else if ([ev isEqual:@"write.info"] && [str(@"text") hasPrefix:@"startup: "]) self.startupNote = [str(@"text") substringFromIndex:9];
    else if ([ev isEqual:@"startup-disk"]) [self step:@"startup"];
    else if ([ev isEqual:@"install-record"]) [self step:@"finish"];
    else if ([ev isEqual:@"stopped"])
        self.lastError = whatCause(str(@"what"), str(@"cause"));
    else if ([ev isEqual:@"step.start"] && self.building) {
        double i = [e[@"index"] doubleValue], of = [e[@"of"] doubleValue];
        self.status.stringValue = str(@"step") ?: @"";
        if (of > 0) { self.bar.indeterminate = NO; self.bar.doubleValue = 100 * MAX(i - 1, 0) / of; }
    }
    else if ([ev isEqual:@"task.start"] && self.building) self.detail.stringValue = str(@"text") ?: @" ";
    else if ([ev isEqual:@"run.end"]) {
        if ([e[@"ok"] boolValue]) self.built = str(@"bundle");
        else self.lastError = whatCause(str(@"what"), str(@"cause"));
    }
}

/* ------------------------------------------------------------------ build an image (hao build-image) */
/* the drives the image can be built on: mounted, writable, not internal (the internal disk is the one installed) */
- (NSArray<NSDictionary *> *)findDrives {
    NSMutableArray *out = [NSMutableArray new];
    NSArray *keys = @[NSURLVolumeNameKey, NSURLVolumeIsInternalKey, NSURLVolumeIsReadOnlyKey,
                      NSURLVolumeAvailableCapacityKey, NSURLVolumeIsRootFileSystemKey];
    for (NSURL *u in [NSFileManager.defaultManager mountedVolumeURLsIncludingResourceValuesForKeys:keys
                                                                                          options:NSVolumeEnumerationSkipHiddenVolumes]) {
        NSDictionary *v = [u resourceValuesForKeys:keys error:nil];
        if ([v[NSURLVolumeIsRootFileSystemKey] boolValue] || [v[NSURLVolumeIsReadOnlyKey] boolValue] ||
            [v[NSURLVolumeIsInternalKey] boolValue] || ![u.path hasPrefix:@"/Volumes/"]) continue;
        [out addObject:@{@"path": u.path, @"name": v[NSURLVolumeNameKey] ?: u.lastPathComponent,
                         @"free": v[NSURLVolumeAvailableCapacityKey] ?: @0}];
    }
    return out;
}

- (NSString *)thisModel {
    char m[64] = ""; size_t n = sizeof m;
    sysctlbyname("hw.model", m, &n, NULL, 0);
    return @(m);
}

/* the patch set: this Mac's when hao has one for it (MacBookPro9,2, the one model NetBoot starts), else generic */
- (NSArray<NSString *> *)buildTarget {
    return [[self thisModel] isEqual:@"MacBookPro9,2"] ? @[@"mbp92", @"MacBookPro9,2"] : @[@"generic", @"other Intel Macs"];
}

- (void)buildClicked:(id)sender {
    if (self.diskIndex < 0) return;
    NSString *target = [self buildTarget][0];
    NSDictionary *drive = self.drives[self.diskIndex];
    self.image = nil; self.code = nil; self.erasing = NO; self.cancelled = NO; self.built = nil;
    self.waydown = NO; self.building = YES;
    [self progressPage];
    self.status.stringValue = @"Preparing…";
    self.task = [self kitTask:self.kit[@"hao"] args:@[@"build-image", @"--target", target, @"--to", drive[@"path"],
                                                      @"--log", @"json"]];
    [self run];
}

/* ------------------------------------------------------------------ 5. restart */
- (void)finished:(int)status {
    self.running = NO;
    [self.toTask closeFile]; self.toTask = nil;
    if (self.building) {
        self.building = NO;
        if (self.cancelled) { [self choose:nil]; return; }
        if (status || !self.built) {
            [self failed:self.lastError ?: [NSString stringWithFormat:@"Building the image stopped (status %d).", status]];
            return;
        }
        self.images = self.disks = nil;         /* look again: the new bundle is on the drive now */
        self.judgedFor = nil;
        self.sourcePop = nil; self.diskIndex = -1;
        [self search];
        [self choose:nil];
        return;
    }
    if (self.cancelled || (status && !self.erasing && [self.lastError isEqual:@"aborted"])) { [self choose:nil]; return; }
    if (status) { [self failed:self.lastError ?: [NSString stringWithFormat:@"The installer stopped (status %d).", status]]; return; }
    if (self.simulate) {
        NSButton *quit = [self button:L(@"Quit") action:@selector(quit:)];
        [self showPage:@[[self iconView:ART], [self heading],
                         [self label:@"Simulation complete: the image was written to the file and verified." size:13
                              weight:NSFontWeightRegular]]
               buttons:@[quit] default:quit];
        return;
    }
    self.countdown = RESTART_SECONDS;
    self.status = [self label:@" " size:13 weight:NSFontWeightRegular];
    if (self.startupNote) logLine([@"startup: " stringByAppendingString:self.startupNote]);   /* the log's, not the page's */
    NSButton *restart = [self button:L(@"Restart") action:@selector(restart:)];
    NSButton *stay = [self button:L(@"Cancel") action:@selector(stay:)];
    [self showPage:@[[self iconView:ART], [self heading], self.status]
           buttons:@[stay, restart] default:restart];
    [self tick:nil];
    self.timer = [NSTimer scheduledTimerWithTimeInterval:1 target:self selector:@selector(tick:) userInfo:nil repeats:YES];
}

/* the restart line: the first line of Apple's countdown string (its second, "may restart more than once during
 * installation", is not so here: the disk is written and finished) */
static NSString *restartLine(int seconds) {
    NSString *s = seconds == 1
        ? L(@"Your computer will restart automatically in 1 second.\nYour computer may restart more than once during installation.")
        : fmt1(@"Your computer will restart automatically in %@ seconds.\nYour computer may restart more than once during installation.",
               count(seconds));
    return [s componentsSeparatedByString:@"\n"].firstObject;
}

- (void)tick:(NSTimer *)t {
    if (self.countdown <= 0) { [self restart:nil]; return; }
    self.status.stringValue = restartLine(self.countdown);
    self.countdown--;
}

- (void)stay:(id)s {
    [self.timer invalidate]; self.timer = nil;
    self.status.stringValue = [NSString stringWithFormat:@"Click Restart to start up from %@.", product()];
}

- (void)failed:(NSString *)why {
    logLine([@"failed: " stringByAppendingString:why ?: @""]);
    NSButton *quit = [self button:L(@"Quit") action:@selector(quit:)];
    NSButton *again = [self button:L(@"Try Again") action:@selector(again:)];
    NSMutableArray *buttons = [@[quit] mutableCopy];
    if (self.kit) [buttons addObject:[self button:@"Save Report" action:@selector(saveReport:)]];
    [buttons addObject:again];
    self.reportNote = [self note:@"Your Mac may not start up from its internal disk until an installation completes. "
                                  "You can try again, or quit to use the other recovery tools."];
    [self showPage:@[[self iconView:ART], [self label:@"The installation failed" size:20 weight:NSFontWeightSemibold],
                     [self label:why size:13 weight:NSFontWeightRegular], self.reportNote]
           buttons:buttons default:again];
}

/* hao report, for a GitHub issue: onto the installer drive (its report launcher, DRIVE/reports), else onto the first
 * attached drive that can take it, else into /private/var/tmp; the page says where */
- (void)saveReport:(NSButton *)b {
    b.enabled = NO;
    self.reportNote.stringValue = @"Saving a report…";
    NSDictionary *kit = self.kit;
    NSArray *drives = [self findDrives];
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSString *stamp = [[NSDate.date description] substringToIndex:19];
        stamp = [[stamp stringByReplacingOccurrencesOfString:@":" withString:@""] stringByReplacingOccurrencesOfString:@" " withString:@"-"];
        NSString *folder = [kit[@"drive"] length] ? [kit[@"drive"] stringByAppendingPathComponent:@"reports"]
                         : drives.count ? drives[0][@"path"] : @"/private/var/tmp";
        [NSFileManager.defaultManager createDirectoryAtPath:folder withIntermediateDirectories:YES attributes:nil error:nil];
        NSString *out = [folder stringByAppendingPathComponent:[NSString stringWithFormat:@"hao-report-%@.txt", stamp]];
        NSTask *t = [self kitTask:kit[@"hao"] args:@[@"report", @"--output", out, @"--quiet"]];
        t.standardOutput = t.standardError = [NSFileHandle fileHandleWithNullDevice];
        BOOL ok = [t launchAndReturnError:nil];
        if (ok) { [t waitUntilExit]; ok = t.terminationStatus == 0 && [NSFileManager.defaultManager fileExistsAtPath:out]; }
        dispatch_async(dispatch_get_main_queue(), ^{
            NSArray *c = out.pathComponents;
            NSString *where = c.count > 2 && [c[1] isEqual:@"Volumes"]
                ? [NSString stringWithFormat:@"on “%@” in %@", c[2], [[c subarrayWithRange:NSMakeRange(3, c.count - 3)] componentsJoinedByString:@"/"]]
                : out;
            self.reportNote.stringValue = ok ? [NSString stringWithFormat:@"A report was saved %@. Attach it to an issue "
                                                "for the developers.", where]
                                             : @"The report could not be saved.";
            logLine([NSString stringWithFormat:@"report %@: %@", ok ? @"saved" : @"failed", out]);
        });
    });
}

- (void)quit:(id)s { [NSApp terminate:nil]; }

- (void)restart:(id)s {
    [self.timer invalidate]; self.timer = nil;
    if (self.simulate) { [NSApp terminate:nil]; return; }
    sync();
    [NSTask launchedTaskWithExecutableURL:[NSURL fileURLWithPath:@"/sbin/shutdown"] arguments:@[@"-r", @"now"] error:nil terminationHandler:nil];
}

- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)a {
    if (self.running && !self.erasing) [self.task terminate];      /* nothing written yet */
    if (!self.running || !self.erasing) return NSTerminateNow;
    NSAlert *x = [NSAlert new];
    x.messageText = L(@"Installing");
    x.informativeText = @"The disk is being written. Quitting now would leave it unusable; wait until the installation is complete.";
    [x beginSheetModalForWindow:self.window completionHandler:nil];
    return NSTerminateCancel;
}
- (BOOL)applicationShouldTerminateAfterLastWindowClosed:(NSApplication *)a { return YES; }
- (BOOL)windowShouldClose:(NSWindow *)w {                       /* as Quit: refused while the disk is written */
    return [self applicationShouldTerminate:NSApp] == NSTerminateNow;
}
@end

int main(int argc, char **argv) {
    signal(SIGPIPE, SIG_IGN);                      /* a write to an ssdinstall that has stopped is not fatal */
    if (argc == 5 && !strcmp(argv[1], "--disk-rows")) {    /* tests: LISTED.json JUDGED.json|- NEED -> the tiles' rows */
        @autoreleasepool {
            id (^json)(const char *) = ^id(const char *f) {
                NSData *d = strcmp(f, "-") ? [NSData dataWithContentsOfFile:@(f)] : nil;
                return d ? [NSJSONSerialization JSONObjectWithData:d options:0 error:nil] : nil;
            };
            NSArray *rows = diskRows(json(argv[2]) ?: @[], json(argv[3]), atof(argv[4]));
            NSData *d = [NSJSONSerialization dataWithJSONObject:rows options:NSJSONWritingSortedKeys error:nil];
            fwrite(d.bytes, 1, d.length, stdout);
            putchar('\n');
        }
        return 0;
    }
    if (argc == 3 && !strcmp(argv[1], "--restart-line")) {  /* tests: the restart page's line for N seconds */
        @autoreleasepool { printf("%s\n", restartLine(atoi(argv[2])).UTF8String); }
        return 0;
    }
    if (argc == 3 && !strcmp(argv[1], "--find-kit")) {     /* tests: the lookup alone, as JSON; no window */
        @autoreleasepool {
            NSDictionary *k = findKitIn(@(argv[2])) ?: @{};
            NSData *d = [NSJSONSerialization dataWithJSONObject:k options:NSJSONWritingSortedKeys error:nil];
            fwrite(d.bytes, 1, d.length, stdout);
            putchar('\n');
        }
        return 0;
    }
    @autoreleasepool {
        logFile = fopen(LOG_PATH.fileSystemRepresentation, "a");
        [NSApplication sharedApplication];
        NSApp.activationPolicy = NSApplicationActivationPolicyRegular;
        NSMenu *bar = [NSMenu new], *app = [NSMenu new];
        NSMenuItem *top = [NSMenuItem new];
        top.submenu = app;
        [bar addItem:top];
        [app addItemWithTitle:L(@"Quit") action:@selector(terminate:) keyEquivalent:@"q"];
        NSMenu *edit = [[NSMenu alloc] initWithTitle:@"Edit"], *window = [[NSMenu alloc] initWithTitle:@"Window"];
        [edit addItemWithTitle:@"Copy" action:@selector(copy:) keyEquivalent:@"c"];
        [edit addItemWithTitle:@"Select All" action:@selector(selectAll:) keyEquivalent:@"a"];
        [window addItemWithTitle:@"Minimize" action:@selector(performMiniaturize:) keyEquivalent:@"m"];
        for (NSMenu *m in @[edit, window]) {
            NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:m.title action:nil keyEquivalent:@""];
            item.submenu = m;
            [bar addItem:item];
        }
        NSApp.mainMenu = bar;
        NSApp.windowsMenu = window;
        Installer *i = [Installer new];
        NSApp.delegate = i;
        [NSApp run];
    }
    return 0;
}
