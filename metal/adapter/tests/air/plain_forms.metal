// Calls the Intel runtime has no block for that are plain operations on the HD 4000 (airpass.c air_plain_forms):
// coherent(device) loads and stores, and a rasterization rate map's decoder (the device draws without rate maps).
#include <metal_stdlib>
using namespace metal;
kernel void coherent_copy(coherent(device) device int *a [[buffer(0)]], coherent(device) device float *f [[buffer(1)]],
                          uint i [[thread_position_in_grid]]) {
  a[i + 1] = a[i] + 1;
  f[i + 1] = f[i] * 2.0f;
}
struct VOut { float4 p [[position]]; };
fragment float4 rate_map_frag(VOut in [[stage_in]], constant rasterization_rate_map_data &rm [[buffer(0)]]) {
  rasterization_rate_map_decoder d(rm);
  float2 s = d.map_physical_to_screen_coordinates(in.p.xy);
  return float4(d.map_screen_to_physical_coordinates(s), 0, 1);
}
