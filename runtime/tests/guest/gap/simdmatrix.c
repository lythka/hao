// A 4x4 SIMD matrix through a native C function: simd_inverse(simd_float4x4)
// calls the native __invert_f4. On arm64 the matrix is a homogeneous vector
// aggregate in v0-v3 and the result comes back in v0-v3; on x86_64 both are
// in memory (the result through a hidden pointer). Placed by the signature in
// src/gen/vecfn_gen.inc; without it the native function reads a wild pointer.
#include <stdio.h>
#include <simd/simd.h>
int main(void) {
    simd_float4x4 m = simd_matrix(simd_make_float4(2, 0, 0, 0), simd_make_float4(0, 4, 0, 0),
                                  simd_make_float4(0, 0, 8, 0), simd_make_float4(1, 2, 3, 1));
    simd_float4x4 i = simd_inverse(m);
    printf("inverse %.4f %.4f %.4f %.4f %.4f\n", i.columns[0].x, i.columns[1].y, i.columns[2].z,
           i.columns[3].x, i.columns[3].z);
    return 0;
}
