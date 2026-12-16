#include <metal_stdlib>
using namespace metal;
// Private memory of one or two 16-bit lanes indexed at run time in a vertex or fragment function (the Intel backend
// ended the process loading it: CoreRE's vsSdfFont, a ushort2 corner table indexed by the vertex id). Held in 32-bit
// lanes: a table of ushort2 and half2 constants, of short and ushort values written at run time, a short used as an index.
struct VOut { float4 pos [[position]]; float4 c; };
vertex VOut tri_vertex(device const float2 *pos [[buffer(0)]], constant ushort *w [[buffer(1)]], uint vid [[vertex_id]]) {
  const ushort2 t[6] = {ushort2(0, 1), ushort2(2, 1), ushort2(2, 3), ushort2(0, 1), ushort2(2, 3), ushort2(0, 3)};
  const half2 h[3] = {half2(0.25h, -1.5h), half2(3.0h, 0.125h), half2(-2.0h, 7.5h)};
  ushort2 k = t[(vid + w[0]) % 6]; half2 x = h[(vid + w[1]) % 3];
  // (the table feeds the position, as in vsSdfFont: a table feeding only a varying compiled; depth 0 to 0.6 here)
  VOut o; o.pos = float4(pos[vid], float(k.x + k.y) * 0.1f, 1.0f); o.c = float4(float(k.x), float(k.y), float(x.x), float(x.y)); return o; }
fragment float4 solid_fragment(VOut in [[stage_in]], constant float4 *k [[buffer(0)]], device float4 *out [[buffer(1)]]) {
  uint x = uint(in.pos.x);
  const short s[6] = {0, 2, 3, 1, 2, 0};
  half2 hh[4]; ushort us[4]; short ss[4];
  for (int i = 0; i < 4; i++) {
    float4 v = k[x * 4 + i];
    hh[i] = half2(v.xy); us[i] = ushort(v.z * 1000.0f); ss[i] = short(v.w * 1000.0f) - 2000;
  }
  half2 a = hh[x % 4]; float4 v = k[x];
  out[x] = float4(float(us[(x / 4) % 4]), float(ss[(x / 2) % 4]), v[s[x % 6]], float(a.y));
  return in.c + float4(float(a.x), float(a.y), 0.0f, 0.0f); }
