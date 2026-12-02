// Native C functions whose interface-unit records come from tools outside the runtime's own tables: IOKit power
// functions declared in headers IOKit's umbrella header does not include (IOKit/pwr_mgt/IOPMLib.h,
// IOKit/ps/IOPowerSources.h), and WebKit type-ID SPI typed from both slices' code. Covers a call with seven
// pointer arguments and a double (x6 on the SysV stack, d0 in xmm0), guest code pointers handed to native code
// (a run-loop-source callback, a system-power callback) and results compared across calls. Prints values that do
// not change between runs. Also SDK functions no OS program imports, with aggregates the two ABIs place differently
// (kind A records: abi.c): a 16-byte int/char/double struct in x0/x1 (rdi and xmm0), a 24-byte result through x8
// (rdi), a 48-byte struct by reference (on the stack) with a 48-byte result. Values so native arm64 and every hao mode compare line for line (tests/guest/ifunitspot.sh).
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <IOKit/ps/IOPowerSources.h>
#include <IOKit/IOMessage.h>
#include <CoreGraphics/CoreGraphics.h>
#include <stdio.h>
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

extern CFTypeID WKStringGetTypeID(void);
extern CFTypeID WKArrayGetTypeID(void);

static int ps_calls;
static void ps_changed(void *ctx) { ps_calls += ctx == (void *)&ps_calls; }
static void power(void *refcon, io_service_t service, natural_t type, void *arg) { (void)refcon; (void)service; (void)type; (void)arg; }

int main(void)
{
    IOPMAssertionID id = 0;
    // seven pointer arguments and a double: x0-x6 and d0 on arm64; rdi..r9, one stack slot and xmm0 on x86_64
    IOReturn r = IOPMAssertionCreateWithDescription(kIOPMAssertionTypePreventUserIdleSystemSleep, CFSTR("hao ifunitspot"),
                                                    CFSTR("interface unit check"), NULL, NULL, 2.5,
                                                    kIOPMAssertionTimeoutActionRelease, &id);
    printf("IOPMAssertionCreateWithDescription: %s, id %s\n", r == kIOReturnSuccess ? "success" : "failed",
           id ? "set" : "unset");
    printf("IOPMAssertionRelease: %s\n", IOPMAssertionRelease(id) == kIOReturnSuccess ? "success" : "failed");
    printf("IOPMAssertionRelease again: %s\n", IOPMAssertionRelease(id) == kIOReturnSuccess ? "success" : "refused");

    CFTypeRef blob = IOPSCopyPowerSourcesInfo();
    printf("IOPSCopyPowerSourcesInfo: %s\n", blob ? "non-null" : "null");
    if (blob) {
        CFArrayRef list = IOPSCopyPowerSourcesList(blob);
        printf("IOPSCopyPowerSourcesList: %s\n", list && CFGetTypeID(list) == CFArrayGetTypeID() ? "array" : "none");
        if (list) CFRelease(list);
        CFRelease(blob);
    }
    // a guest function and its context handed to native code (mask 0x3)
    CFRunLoopSourceRef src = IOPSNotificationCreateRunLoopSource(ps_changed, &ps_calls);
    printf("IOPSNotificationCreateRunLoopSource: %s\n", src ? "source" : "null");
    if (src) CFRelease(src);

    // refcon, an out port, a guest callback and an out notifier (mask 0x5)
    IONotificationPortRef port = NULL;
    io_object_t notifier = 0;
    io_connect_t root = IORegisterForSystemPower(&ps_calls, &port, power, &notifier);
    printf("IORegisterForSystemPower: %s, port %s, notifier %s\n", root ? "connected" : "failed", port ? "set" : "unset",
           notifier ? "set" : "unset");
    if (root) {
        printf("IODeregisterForSystemPower: %s\n", IODeregisterForSystemPower(&notifier) == kIOReturnSuccess ? "success" : "failed");
        IOServiceClose(root);
        IONotificationPortDestroy(port);
    }

    // SPI typed from code: two type IDs, stable within a process and distinct
    CFTypeID s = WKStringGetTypeID(), a = WKArrayGetTypeID();
    printf("WKStringGetTypeID: %s, WKArrayGetTypeID: %s, distinct %s\n", s && s == WKStringGetTypeID() ? "stable" : "unstable",
           a && a == WKArrayGetTypeID() ? "stable" : "unstable", s != a ? "yes" : "no");

    CFGregorianDate ok = {2026, 12, 1, 13, 45, 30.5}, bad = {2026, 13, 40, 25, 61, 70.0};
    printf("CFGregorianDateIsValid: ok %d bad %d bad-month-only %d\n", (int)CFGregorianDateIsValid(ok, kCFGregorianAllUnits),
           (int)CFGregorianDateIsValid(bad, kCFGregorianAllUnits), (int)CFGregorianDateIsValid(bad, kCFGregorianUnitsYears));
    CFTimeZoneRef utc = CFTimeZoneCreateWithName(NULL, CFSTR("UTC"), true);
    CFGregorianUnits u = CFAbsoluteTimeGetDifferenceAsGregorianUnits(8.0e8, 1.0e8, utc, kCFGregorianAllUnits);
    printf("CFAbsoluteTimeGetDifferenceAsGregorianUnits: %d %d %d %d %d %.3f\n", (int)u.years, (int)u.months, (int)u.days,
           (int)u.hours, (int)u.minutes, u.seconds);
    CFRelease(utc);
    CGAffineTransformComponents c = {{2.0, 3.0}, 0.25, 0.5, {10.0, -4.0}};
    CGAffineTransform t = CGAffineTransformMakeWithComponents(c);
    printf("CGAffineTransformMakeWithComponents: %.6f %.6f %.6f %.6f %.3f %.3f\n", t.a, t.b, t.c, t.d, t.tx, t.ty);
    return 0;
}
