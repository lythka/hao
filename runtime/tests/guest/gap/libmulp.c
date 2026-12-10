// Results of native libm (double): arm64 and x86_64 macOS libm are different
// implementations, and under hao a guest's sin, cos, exp, ... run the x86_64
// one. Both are within their documented error, but the last bits differ: on
// 20,000 inputs in [-3, 11.6] sin differs for 16 %, cos 20 %, tan 8 % (up to
// 3 ulp), lgamma 37 % (up to 768 ulp near its poles); log, log10 and sqrt
// agree. Programs that print full precision (Python, JavaScript engines)
// print other digits than on arm64. Each line: function, input, result bits.
#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
static void show(const char *name, double (*f)(double), double x) {
    double y = f(x);
    uint64_t u;
    memcpy(&u, &y, sizeof u);
    printf("%-6s %-22.17g %016llx\n", name, x, (unsigned long long)u);
}
/* inputs i * 0.000731 - 3.0, as in the scan that found them */
static volatile double step = 0.000731, origin = 3.0;   /* volatile: the compiler must not fold the calls */
#define X(i) ((i) * step - origin)
int main(void) {
    show("sin", sin, X(1));
    show("cos", cos, X(26));
    show("tan", tan, X(26));
    show("exp", exp, X(85));
    show("exp2", exp2, X(1913));
    show("expm1", expm1, X(2237));
    show("log2", log2, X(4801));
    show("atan", atan, X(133));
    show("asin", asin, X(2967));
    show("acos", acos, X(2831));
    show("sinh", sinh, X(1507));
    show("cosh", cosh, X(364));
    show("tanh", tanh, X(76));
    show("cbrt", cbrt, X(3412));
    show("erf", erf, X(3381));
    show("lgamma", lgamma, X(7));
    show("tgamma", tgamma, X(61));
    show("log", log, X(4801));
    show("sqrt", sqrt, X(4801));
    return 0;
}
