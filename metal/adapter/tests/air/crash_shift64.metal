#include <metal_stdlib>
using namespace metal;
// 64-bit shifts by an amount known at run time in vertex and fragment functions, in the module or in the runtime's
// float to 64-bit integer blocks ("Cannot select: shl_parts": MagnifierSupport's person fragments). Kernels compile them (crash_kernels.metal).
struct VOut { float4 pos [[position]]; float2 uv; };
vertex VOut tri_vertex(device const float2 *pos [[buffer(0)]], device const ulong *w [[buffer(1)]], uint vid [[vertex_id]]) {
  VOut o; ulong x = w[vid] << (vid + 30); long y = long(w[vid]) >> (vid + 1);
  o.pos = float4(pos[vid], float(x & 0xff) * 1e-3f, 1.0f); o.uv = float2(float(y & 0xff), float(ulong(abs(pos[vid].x) * 4e9f) >> 33)); return o; }
fragment float4 solid_fragment(VOut in [[stage_in]], constant float4 *lut [[buffer(0)]], device ulong *out [[buffer(1)]]) {
  float f = in.uv.x * 255.0f;
  ulong u = ulong(f); long s = long(-f * 3e10f); ulong h = ulong(half(in.uv.y * 1000.0f));
  uint i = uint(in.pos.x);
  ulong2 v = ulong2(float2(in.uv) * 1e12f);
  out[4 * i] = u >> (i & 63); out[4 * i + 1] = ulong(s >> (i & 31)); out[4 * i + 2] = h << (i & 15); out[4 * i + 3] = v.x ^ v.y;
  return lut[u & 255];
}
