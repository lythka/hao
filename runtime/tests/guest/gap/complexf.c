// float _Complex results and arguments: arm64 passes and returns them as an HFA
// in s0/s1, SysV packs both halves into xmm0. Native cexpf, csqrtf, cpowf, cabsf
// and cargf are placed by their signatures in src/gen/vecfn_gen.inc ("jf"); without
// them the imaginary part is lost. (double _Complex, d0/d1 against xmm0/xmm1,
// lines up and is checked as well.)
#include <stdio.h>
#include <complex.h>
int main(void) {
    volatile float complex z = 1.0f + 2.0f * I;
    float complex e = cexpf(z), s = csqrtf(z), p = cpowf(z, 2.0f);
    printf("cexpf %.5f %.5f\n", crealf(e), cimagf(e));
    printf("csqrtf %.5f %.5f\n", crealf(s), cimagf(s));
    printf("cpowf %.3f %.3f\n", crealf(p), cimagf(p));
    printf("cabsf %.5f cargf %.5f\n", cabsf(z), cargf(z));
    volatile double complex w = 1.0 + 2.0 * I;
    double complex we = cexp(w);
    printf("cexp %.9f %.9f\n", creal(we), cimag(we));
    return 0;
}
