// Textures held in an argument buffer: written (refused) and sampled (compiles).
#include <metal_stdlib>
using namespace metal;
struct Targets { array<texture2d<float, access::write>, 4> t; };
kernel void ab_write(constant Targets &a [[buffer(0)]], device const uint *x [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  a.t[x[t] & 3].write(float4(1), uint2(t, 0));
}
