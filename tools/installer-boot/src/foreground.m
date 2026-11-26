// Recovery opens its utilities window after Aqua launch agents start. Bring
// the installer forward and hide Recovery utilities once it is ready.
#import <AppKit/AppKit.h>
#include <fcntl.h>
#include <sys/file.h>
#include <unistd.h>

int main(int argc, const char **argv) {
  @autoreleasepool {
    int state = open("/private/var/run/hao-installer-foreground", O_CREAT | O_RDWR | O_NOFOLLOW, 0600);
    if (state < 0) return 0;
    if (argc == 2 && strcmp(argv[1], "--restore") == 0) {
      if (flock(state, LOCK_EX) != 0) return 0;
      if (ftruncate(state, 1) != 0) return 0;
      for (NSRunningApplication *recovery in [NSRunningApplication
           runningApplicationsWithBundleIdentifier:@"com.apple.Recovery-Springboard"]) {
        [recovery unhide];
        [recovery activateWithOptions:NSApplicationActivateIgnoringOtherApps];
      }
      return 0;
    }
    NSWorkspace *workspace = [NSWorkspace sharedWorkspace];
    NSDate *deadline = [NSDate dateWithTimeIntervalSinceNow:120];
    NSDate *stable = nil;
    BOOL sawRecovery = NO;
    while ([deadline timeIntervalSinceNow] > 0) {
      if (flock(state, LOCK_EX) != 0) return 0;
      char stopped;
      if (pread(state, &stopped, 1, 0) != 0) return 0;
      NSArray *terminals = [NSRunningApplication runningApplicationsWithBundleIdentifier:@"com.apple.Terminal"];
      NSRunningApplication *terminal = terminals.firstObject;
      NSString *front = workspace.frontmostApplication.bundleIdentifier;
      if (terminal.finishedLaunching) {
        for (NSRunningApplication *recovery in [NSRunningApplication
             runningApplicationsWithBundleIdentifier:@"com.apple.Recovery-Springboard"]) {
          sawRecovery = YES;
          [recovery hide];
        }
      }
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
      flock(state, LOCK_UN);
      [[NSRunLoop currentRunLoop] runUntilDate:[NSDate dateWithTimeIntervalSinceNow:.2]];
    }
  }
  return 0;
}
