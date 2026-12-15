// census27 partners: the vertex stage given to every fragment function, and a kernel to attach binary archives to.
#include <metal_stdlib>
using namespace metal;

vertex float4 census_vertex(uint vid [[vertex_id]]) {
  return float4(float(vid & 1) * 2.0 - 1.0, float(vid >> 1) * 2.0 - 1.0, 0.0, 1.0);
}

kernel void census_kernel(device uint *out [[buffer(0)]], uint id [[thread_position_in_grid]]) {
  out[id] = id;
}

fragment half4 census_fragment() {
  return half4(0.0h, 0.5h, 1.0h, 1.0h);
}
