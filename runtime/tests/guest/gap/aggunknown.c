// Native C functions no interface unit or table types (an UNKNOWN route) that take or
// return an aggregate the two ABIs place differently. hao's register bridge passes x0-x7
// and v0-v7 register for register, which is right for integer and pointer arguments but
// not for these:
// - CFGregorianDateIsValid(CFGregorianDate, CFOptionFlags): a 16-byte struct of an int32,
//   four int8 and a double goes in x0/x1 on arm64, in rdi and xmm0 on x86_64;
// - CFAbsoluteTimeGetDifferenceAsGregorianUnits: a 32-byte CFGregorianUnits result through
//   x8 on arm64, through a hidden first argument (rdi) on x86_64;
// - CGAffineTransformMakeWithComponents: a 48-byte struct argument by reference on arm64,
//   on the stack on x86_64, and a 48-byte result as above.
// The same signatures with a unit (CFAbsoluteTimeGetGregorianDate, CGAffineTransformConcat)
// are typed and correct. Found by hao-coverage boundary-diff.
// build: -framework CoreFoundation -framework CoreGraphics
#include <stdio.h>
#include <CoreFoundation/CoreFoundation.h>
#include <CoreGraphics/CoreGraphics.h>
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
int main(void) {
    CFGregorianDate ok = {2026, 12, 1, 13, 45, 30.5}, bad = {2026, 13, 40, 25, 61, 70.0};
    printf("valid ok %d bad %d bad-month-only %d\n", (int)CFGregorianDateIsValid(ok, kCFGregorianAllUnits),
           (int)CFGregorianDateIsValid(bad, kCFGregorianAllUnits), (int)CFGregorianDateIsValid(bad, kCFGregorianUnitsYears));
    CFTimeZoneRef utc = CFTimeZoneCreateWithName(NULL, CFSTR("UTC"), true);
    CFGregorianUnits u = CFAbsoluteTimeGetDifferenceAsGregorianUnits(8.0e8, 1.0e8, utc, kCFGregorianAllUnits);
    printf("difference %d %d %d %d %d %.3f\n", (int)u.years, (int)u.months, (int)u.days, (int)u.hours, (int)u.minutes, u.seconds);
    CGAffineTransformComponents c = {{2.0, 3.0}, 0.25, 0.5, {10.0, -4.0}};
    CGAffineTransform t = CGAffineTransformMakeWithComponents(c);
    printf("components %.6f %.6f %.6f %.6f %.3f %.3f\n", t.a, t.b, t.c, t.d, t.tx, t.ty);
    return 0;
}
