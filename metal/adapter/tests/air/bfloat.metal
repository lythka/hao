#include <metal_stdlib>
using namespace metal;
// bfloat storage and arithmetic in the forms 27's toolchain writes (MLX kernels), and a kernel with
// [[max_total_threads_per_threadgroup]]: airpass.c translates both before the 31001 downgrade
kernel void bf_unary(device const bfloat *in [[buffer(0)]], device bfloat *out [[buffer(1)]], device float *f [[buffer(2)]],
                     uint i [[thread_position_in_grid]]) {
  bfloat x = in[i];
  f[i] = float(x);
  out[i] = bfloat(abs(float(x)));
}
kernel void bf_binary(device const bfloat *a [[buffer(0)]], device const bfloat *b [[buffer(1)]], device bfloat *o [[buffer(2)]],
                      device uint *c [[buffer(3)]], uint i [[thread_position_in_grid]]) {
  bfloat x = a[i], y = b[i];
  o[4 * i + 0] = x + y;
  o[4 * i + 1] = x * y;
  o[4 * i + 2] = x - y;
  o[4 * i + 3] = x / y;
  c[i] = (x < y ? 1u : 0u) | (x == y ? 2u : 0u) | (-x > y ? 4u : 0u);
}
kernel void bf_fma(device const bfloat *a [[buffer(0)]], device bfloat *o [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  o[i] = a[3 * i] * a[3 * i + 1] + a[3 * i + 2];
}
kernel void bf_vector(device const bfloat4 *a [[buffer(0)]], device bfloat4 *o [[buffer(1)]], device float4 *f [[buffer(2)]],
                      uint i [[thread_position_in_grid]]) {
  bfloat4 x = a[i];
  f[i] = float4(x);
  o[i] = x * bfloat4(2.0bf) + bfloat4(x.yzwx);
}
kernel void bf_convert(device const int *n [[buffer(0)]], device const half *h [[buffer(1)]], device bfloat *o [[buffer(2)]],
                       device int *r [[buffer(3)]], device half *rh [[buffer(4)]], uint i [[thread_position_in_grid]]) {
  o[2 * i] = bfloat(n[i]);
  o[2 * i + 1] = bfloat(h[i]);
  r[i] = int(o[2 * i]) + (bool(o[2 * i + 1]) ? 1 : 0);
  rh[i] = half(o[2 * i + 1]);
}
kernel void bf_threadgroup(device const bfloat *in [[buffer(0)]], device bfloat *out [[buffer(1)]], uint i [[thread_position_in_grid]],
                           uint l [[thread_position_in_threadgroup]]) {
  threadgroup bfloat t[64];
  t[l] = in[i];
  threadgroup_barrier(mem_flags::mem_threadgroup);
  bfloat s = 0.0bf;
  for (uint k = 0; k < 4; k++) s += t[(l + k) & 63];
  out[i] = s;
}
[[max_total_threads_per_threadgroup(64)]] kernel void wg_limited(device float *o [[buffer(0)]], uint i [[thread_position_in_grid]]) {
  o[i] = float(i) * 2.0f;
}
