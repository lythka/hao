#include <metal_stdlib>
using namespace metal;
// atomic_thread_fence: air.atomic.fence(flags, order, scope), void, in 27's AIR
kernel void fence_device(device uint *a [[buffer(0)]], uint i [[thread_position_in_grid]]) {
  a[i] = 1; atomic_thread_fence(mem_flags::mem_device, memory_order_seq_cst, thread_scope_device); a[i + 1] = 2; }
kernel void fence_threadgroup(device uint *a [[buffer(0)]], uint i [[thread_position_in_grid]]) {
  a[i] = 1; atomic_thread_fence(mem_flags::mem_threadgroup, memory_order_seq_cst, thread_scope_threadgroup); }
