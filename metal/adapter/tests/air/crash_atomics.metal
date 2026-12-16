#include <metal_stdlib>
using namespace metal;
// 27's atomics (a memory-flags operand before the volatile flag). The exchange ended 3802's process (IGIL's uniformity
// analysis on the call through a cast of the runtime's legacy block): CoreOCModules' voxel hashing.
kernel void xchg_global(device atomic_uint *a [[buffer(0)]], device uint *o [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  uint old = atomic_exchange_explicit(&a[i], i + 1, memory_order_relaxed);
  if (old == 0) o[i] = 7; else o[i] = old;
}
kernel void xchg_local(device uint *o [[buffer(1)]], uint i [[thread_position_in_grid]], uint l [[thread_index_in_threadgroup]]) {
  threadgroup atomic_int t[64];
  atomic_store_explicit(&t[l], int(l), memory_order_relaxed);
  threadgroup_barrier(mem_flags::mem_threadgroup);
  o[i] = uint(atomic_exchange_explicit(&t[l ^ 1], -1, memory_order_relaxed));
}
kernel void xchg_float(device atomic_float *a [[buffer(0)]], device float *o [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  o[i] = atomic_exchange_explicit(&a[i], 1.5f, memory_order_relaxed);
}
kernel void mixed(device atomic_uint *a [[buffer(0)]], device uint *o [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  uint e = atomic_load_explicit(&a[i], memory_order_relaxed);
  bool ok = atomic_compare_exchange_weak_explicit(&a[i], &e, e * 3 + 1, memory_order_relaxed, memory_order_relaxed);
  o[i] = atomic_fetch_add_explicit(&a[0], ok ? 1u : 2u, memory_order_relaxed) + atomic_fetch_max_explicit(&a[1], i, memory_order_relaxed);
  atomic_store_explicit(&a[2], i, memory_order_relaxed);
}
