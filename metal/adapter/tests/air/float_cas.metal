#include <metal_stdlib>
using namespace metal;
// atomic<float> compare-and-exchange: airpass.c gives it the i32 form (a bitwise compare); OCLP's f32 runtime blocks
// compare and store the values converted to integers
kernel void cas_add(device atomic_float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) {
  device atomic_float *p = &a[i % 4];
  float old = atomic_load_explicit(p, memory_order_relaxed);
  while (!atomic_compare_exchange_weak_explicit(p, &old, old + 1.5f, memory_order_relaxed, memory_order_relaxed)) {
  }
}
// a[i] holds -0.0 or a NaN: a compare with +0.0 (equal as floats, not as bits) or with the same NaN bits
kernel void cas_bits(device atomic_float *a [[buffer(0)]], device float *seen [[buffer(1)]], device uint *ok [[buffer(2)]],
                     uint i [[thread_position_in_grid]]) {
  float expected = (i & 1) ? as_type<float>(0x7fc00001u) : 0.0f;
  ok[i] = atomic_compare_exchange_weak_explicit(&a[i], &expected, 2.5f, memory_order_relaxed, memory_order_relaxed) ? 1u : 0u;
  seen[i] = expected;
}
