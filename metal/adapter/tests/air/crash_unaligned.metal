#include <metal_stdlib>
using namespace metal;
// Float stores below 4-byte alignment (packed structs): IGIL split them into bytes with integer operations on the float
// value ("Broken function found": SceneKit's deformer_bezier_build_info_cubic). Half and aligned stores compile.
struct __attribute__((packed)) Packed { char c; float f; packed_float2 v; float4 w; half h; };
kernel void packed_device(device Packed *p [[buffer(0)]], device const float *in [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  float x = in[i];
  p[i].f = x; p[i].v = float2(x, -x); p[i].w = float4(x, x * 2.0f, x * 3.0f, x * 4.0f); p[i].h = half(x);
}
kernel void packed_threadgroup(device float *o [[buffer(0)]], device const float *in [[buffer(1)]], uint i [[thread_position_in_grid]],
                               uint l [[thread_index_in_threadgroup]]) {
  struct __attribute__((packed)) Q { char c; float f; };
  threadgroup Q t[64];
  t[l].f = in[i];
  threadgroup_barrier(mem_flags::mem_threadgroup);
  o[i] = t[l ^ 1].f;
}
