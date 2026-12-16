// A kernel's own texture array indexed by a value read from a device buffer (the IGIL target keeps the handles in a
// private table), beside device data kept in another private array (calcSIFTDescriptor's form)
#include <metal_stdlib>
using namespace metal;
kernel void own_texture_table(array<texture2d<float>, 4> texs [[texture(0)]], device const uint *sel [[buffer(0)]],
                              device const float *vals [[buffer(1)]], device float4 *out [[buffer(2)]],
                              uint gid [[thread_position_in_grid]]) {
  float tmp[8];
  for (uint k = 0; k < 8; k++) tmp[k] = vals[gid * 8 + k];
  uint s = sel[gid];
  out[gid] = texs[s & 3].read(uint2(gid, 0)) * tmp[(s >> 2) & 7];
}
