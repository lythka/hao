#include <metal_stdlib>
using namespace metal;
// A constant-space pointer compared with null in a vertex or fragment function (the Intel backend ended the process
// legalizing it: MetalTools' ICB validation vertex functions, CoreRE's fsRectLightSpill). Kernels compile it as it is (crash_kernels.metal).
struct VOut { float4 pos [[position]]; float2 uv; };
struct Scale { float s; float t; };
vertex VOut tri_vertex(device const float2 *pos [[buffer(0)]], constant Scale *k [[buffer(1)]], uint vid [[vertex_id]]) {
  VOut o; float s = k != nullptr ? k->s : 1.0f;
  o.pos = float4(pos[vid] * s, 0.0f, 1.0f); o.uv = pos[vid] * 0.5f + 0.5f; return o; }
fragment float4 solid_fragment(VOut in [[stage_in]], constant Scale *k [[buffer(0)]], constant float4 *c [[buffer(1)]]) {
  return k == nullptr ? float4(in.uv, 0, 1) : c[0] * k->t; }
