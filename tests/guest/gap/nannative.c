// NaN results of native math. The sign of a NaN a libm function makes for an
// invalid operation is its implementation's: x86_64 libm mostly gives
// 0xfff8000000000000, arm64 libm mostly 0x7ff8000000000000, but arm64's own asin
// gives a negative NaN for arguments below -1 (where x86_64's is positive). No
// program can rely on that sign, and hao passes native results through
// (docs/ISSUES.md, "NaN results of native libm"). Checked here is what programs
// can rely on, which must match arm64:
//   - an invalid operation in libm gives a quiet NaN that prints as "nan";
//   - a quiet NaN argument comes back with its payload and sign;
//   - guest arithmetic (translated instructions) gives arm64's default NaN.
#include <stdio.h>
#include <stdint.h>
#include <string.h>
#include <math.h>
static double (*volatile f_sqrt)(double) = sqrt;
static double (*volatile f_log)(double) = log;
static double (*volatile f_acos)(double) = acos;
static double (*volatile f_asin)(double) = asin;
static double (*volatile f_pow)(double, double) = pow;
static float (*volatile f_sqrtf)(float) = sqrtf;
static uint64_t bits(double d) { uint64_t u; memcpy(&u, &d, 8); return u; }
static double from(uint64_t u) { double d; memcpy(&d, &u, 8); return d; }
static void invalid(const char *what, double r)
{
    char b[32];
    snprintf(b, sizeof b, "%f", r);
    printf("%s: nan %d quiet %d prints %s\n", what, isnan(r) != 0, isnan(r) && (bits(r) >> 51 & 1), b);
}
int main(void)
{
    invalid("sqrt(-1)", f_sqrt(-1.0));
    invalid("log(-1)", f_log(-1.0));
    invalid("acos(2)", f_acos(2.0));
    invalid("asin(-2)", f_asin(-2.0));
    invalid("pow(-1, 0.5)", f_pow(-1.0, 0.5));
    invalid("sqrtf(-1)", (double)f_sqrtf(-1.0f));
    /* quiet ones: what a signaling NaN gives is the implementation's too (arm64 log returns it unquieted) */
    const uint64_t payloads[] = {0x7ff8000000000123ull, 0xfff8000000000456ull};
    for (int i = 0; i < 2; i++)
        printf("sqrt/log of %016llx: %016llx %016llx\n", (unsigned long long)payloads[i],
               (unsigned long long)bits(f_sqrt(from(payloads[i]))), (unsigned long long)bits(f_log(from(payloads[i]))));
    volatile double z = 0.0, inf = INFINITY, m1 = -1.0;
    printf("guest 0/0 %016llx inf-inf %016llx sqrt(-1) %016llx\n", (unsigned long long)bits(z / z),
           (unsigned long long)bits(inf - inf), (unsigned long long)bits(__builtin_sqrt(m1)));
    return 0;
}
