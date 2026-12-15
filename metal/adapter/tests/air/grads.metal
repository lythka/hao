#include <metal_stdlib>
using namespace metal;
// sample_compare with gradients (and min_lod_clamp) for the four depth shapes, in the render-color case's functions
struct VOut { float4 pos [[position]]; float2 uv; };
vertex VOut tri_vertex(device const float2 *pos [[buffer(0)]], uint vid [[vertex_id]]) {
  VOut o; o.pos = float4(pos[vid], 0.0f, 1.0f); o.uv = pos[vid] * 0.5f + 0.5f; return o; }
fragment float4 solid_fragment(VOut in [[stage_in]], depth2d<float> d [[texture(0)]], depth2d_array<float> a [[texture(1)]],
                               depthcube<float> c [[texture(2)]], depthcube_array<float> ca [[texture(3)]], sampler s [[sampler(0)]]) {
  float3 p = float3(in.uv, 1.0f);
  return float4(d.sample_compare(s, in.uv, 0.5f, gradient2d(dfdx(in.uv), dfdy(in.uv))),
                a.sample_compare(s, in.uv, 2, 0.5f, gradient2d(dfdx(in.uv), dfdy(in.uv)), min_lod_clamp(1.5f)),
                c.sample_compare(s, p, 0.5f, gradientcube(dfdx(p), dfdy(p))),
                ca.sample_compare(s, p, 3, 0.5f, gradientcube(dfdx(p), dfdy(p))));
}
