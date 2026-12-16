// A value written at a lane known only at run time, into vectors of 8- and 16-bit integers (and, left alone, 32-bit).
#include <metal_stdlib>
using namespace metal;
kernel void ins_ushort4(device ushort4 *o [[buffer(0)]], device const uint *x [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  ushort4 v = o[t]; v[x[t] & 3] = ushort(t); o[t] = v;
}
kernel void ins_uchar3(device packed_uchar3 *o [[buffer(0)]], device const uint *x [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  uchar3 v = uchar3(o[t]); v[x[t] % 3] = uchar(t); o[t] = packed_uchar3(v);
}
kernel void ins_bool4(device uint *o [[buffer(0)]], device const uint *x [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  bool4 v = bool4(o[t] & 1, o[t] & 2, o[t] & 4, o[t] & 8); v[x[t] & 3] = true; o[t] = uint(v.x) | uint(v.y) << 1 | uint(v.z) << 2 | uint(v.w) << 3;
}
kernel void ins_uint4(device uint4 *o [[buffer(0)]], device const uint *x [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  uint4 v = o[t]; v[x[t] & 3] = t; o[t] = v;
}
kernel void scan_ushort4(device ushort4 *o [[buffer(0)]], device const uint *x [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  ushort4 v = 0; v[x[t] & 3] = 1; o[t] = simd_prefix_exclusive_sum(v);
}
