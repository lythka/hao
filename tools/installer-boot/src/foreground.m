// Recovery opens its utilities window after Aqua launch agents start. Bring
// the installer forward once it is ready; never fight a user's other apps.
#import <AppKit/AppKit.h>

int main(void) {
  @autoreleasepool {
    NSWorkspace *workspace = [NSWorkspace sharedWorkspace];
    NSDate *deadline = [NSDate dateWithTimeIntervalSinceNow:120];
    NSDate *stable = nil;
    BOOL sawRecovery = NO;
    while ([deadline timeIntervalSinceNow] > 0) {
      NSArray *terminals = [NSRunningApplication runningApplicationsWithBundleIdentifier:@"com.apple.Terminal"];
      NSRunningApplication *terminal = terminals.firstObject;
      NSString *front = workspace.frontmostApplication.bundleIdentifier;
      if (terminal.finishedLaunching && [front isEqualToString:@"com.apple.Recovery-Springboard"]) {
        sawRecovery = YES;
        [terminal activateWithOptions:NSApplicationActivateIgnoringOtherApps];
        stable = nil;
      } else if ([front isEqualToString:@"com.apple.Terminal"]) {
        if (stable == nil) stable = [NSDate date];
        if (sawRecovery && -[stable timeIntervalSinceNow] >= 5) return 0;
      } else {
        stable = nil;
      }
      [[NSRunLoop currentRunLoop] runUntilDate:[NSDate dateWithTimeIntervalSinceNow:.2]];
    }
  }
  return 0;
}
