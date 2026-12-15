#include <metal_stdlib>
using namespace metal;
// multisample array textures: refused before the downgrade (31001 asserts, 3802 cannot select the read)
kernel void r_2d_ms_array(texture2d_ms_array<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, p.z, 0); }
kernel void r_depth_2d_ms_array(depth2d_ms_array<float> t [[texture(0)]], device float *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, p.z, 0); }
