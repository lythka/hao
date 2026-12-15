#include <metal_stdlib>
using namespace metal;
// simdgroup_matrix through load, multiply_accumulate and store only (device and threadgroup memory)
kernel void gemm(device const float *a [[buffer(0)]], device const float *b [[buffer(1)]], device float *c [[buffer(2)]], constant uint &n [[buffer(3)]]) {
  simdgroup_float8x8 acc = make_filled_simdgroup_matrix<float, 8, 8>(0.0f);
  for (uint k = 0; k < n; k += 8) { simdgroup_float8x8 x, y; simdgroup_load(x, a + k, n); simdgroup_load(y, b + k * 8, 8); simdgroup_multiply_accumulate(acc, x, y, acc); }
  simdgroup_store(acc, c, 8); }
kernel void tg(device float *c [[buffer(0)]], uint t [[thread_index_in_threadgroup]]) {
  threadgroup half s[64]; s[t % 64] = half(c[t]); threadgroup_barrier(mem_flags::mem_threadgroup);
  simdgroup_half8x8 m; simdgroup_load(m, s, 8, ulong2(0, 0), true); simdgroup_store(m, s, 8); threadgroup_barrier(mem_flags::mem_threadgroup); c[t] = s[t % 64]; }
