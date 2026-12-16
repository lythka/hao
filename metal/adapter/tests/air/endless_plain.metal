// A loop that never exits, without a branch inside it: compiles.
#include <metal_stdlib>
using namespace metal;
kernel void endless_plain(device atomic_uint *o [[buffer(0)]], device const uint *x [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  if (x[t] == 7) { for (;;) { atomic_fetch_add_explicit(o, 1, memory_order_relaxed); } }
  atomic_store_explicit(o + 1, 1u, memory_order_relaxed);
}
