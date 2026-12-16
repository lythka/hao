// A kernel's own limit on threads per threadgroup, and one without.
#include <metal_stdlib>
using namespace metal;
[[max_total_threads_per_threadgroup(256)]] kernel void limited256(device float *o [[buffer(0)]], uint t [[thread_position_in_grid]]) { o[t] = 1; }
kernel void unlimited(device float *o [[buffer(0)]], uint t [[thread_position_in_grid]]) { o[t] = 1; }
