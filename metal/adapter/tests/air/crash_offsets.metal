#include <metal_stdlib>
using namespace metal;
// A sample whose offset is known only at run time: the Intel backend ended the process (PortraitFilters' cube
// erode/dilate, CoreRE3DGSFoundation's ComputeRefinementWeight). With a pixel-coordinate sampler the offset is added
// to the coordinate.
constexpr sampler px(coord::pixel, filter::nearest, address::clamp_to_edge);
constexpr sampler pxl(coord::pixel, filter::linear, address::clamp_to_edge);
constexpr sampler nrm(coord::normalized, filter::nearest);
kernel void offsets_3d(texture3d<float> t [[texture(0)]], device float4 *o [[buffer(0)]], device const int *r [[buffer(1)]],
                       uint3 g [[thread_position_in_grid]], uint3 n [[threads_per_grid]]) {
  float3 c = float3(g) + 0.5f; float4 acc = 0;
  for (int k = 0; k < r[0]; k++) acc += t.sample(px, c, int3(k, -k, k & 1));
  o[(g.z * n.y + g.y) * n.x + g.x] = acc;
}
kernel void offsets_2d(texture2d<float> t [[texture(0)]], device float4 *o [[buffer(0)]], device const int *r [[buffer(1)]],
                       uint2 g [[thread_position_in_grid]], uint2 n [[threads_per_grid]]) {
  float2 c = float2(g) + 0.25f; float4 acc = 0;
  for (int k = 1; k <= r[0]; k++) acc += t.sample(pxl, c, int2(-k, k - 1)) * float(k);
  o[g.y * n.x + g.x] = acc;
}
kernel void offsets_normalized(texture2d<float> t [[texture(0)]], device float4 *o [[buffer(0)]], device const int *r [[buffer(1)]],
                               uint2 g [[thread_position_in_grid]], uint2 n [[threads_per_grid]]) {
  float2 c = (float2(g) + 0.5f) / float2(n); float4 acc = 0;
  for (int k = 0; k < r[0]; k++) acc += t.sample(nrm, c, int2(k, 0));
  o[g.y * n.x + g.x] = acc;
}
