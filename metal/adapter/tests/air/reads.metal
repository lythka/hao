#include <metal_stdlib>
using namespace metal;
kernel void r_1d(texture1d<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.x); }
kernel void r_1d_array(texture1d_array<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.x, p.y); }
kernel void r_2d(texture2d<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy); }
kernel void r_2d_lod(texture2d<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, 1); }
kernel void r_2d_array(texture2d_array<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, p.z); }
kernel void r_3d(texture3d<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p); }
kernel void r_cube(texturecube<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, p.z); }
kernel void r_cube_array(texturecube_array<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, p.z, 1); }
kernel void r_depth_2d(depth2d<float> t [[texture(0)]], device float *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy); }
kernel void r_depth_2d_array(depth2d_array<float> t [[texture(0)]], device float *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, p.z); }
kernel void r_depth_cube(depthcube<float> t [[texture(0)]], device float *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, p.z); }
kernel void r_2d_ms(texture2d_ms<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, 0); }
kernel void r_buffer(texture_buffer<float> t [[texture(0)]], device float4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.x); }
kernel void r_2d_half(texture2d<half> t [[texture(0)]], device half4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(ushort2(p.xy)); }
kernel void r_3d_rw(texture3d<float, access::read_write> t [[texture(0)]], uint3 p [[thread_position_in_grid]]) { t.write(t.read(p) + 1, p); }
kernel void w_3d(texture3d<float, access::write> t [[texture(0)]], uint3 p [[thread_position_in_grid]]) { t.write(float4(1), p); }
kernel void r_depth_2d_ms(depth2d_ms<float> t [[texture(0)]], device float *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p.xy, 0); }
kernel void r_3d_lod(texture3d<half> t [[texture(0)]], device half4 *o [[buffer(0)]], uint3 p [[thread_position_in_grid]]) { o[p.x] = t.read(p, 2); }
