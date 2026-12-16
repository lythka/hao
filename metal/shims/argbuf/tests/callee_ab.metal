// Argument-buffer reads in a function a fragment function calls (VFX's linked lighting functions; the AIR hook's
// callee rule, ../README.md). The callee is still a function when the AIR hook runs; 3802 inlines it later.
//   ab_fragment: the buffer reached through a struct in thread memory and read under conditions, so 31001 does not
//                move the reads into the caller: pointer loads in the callee ended the process (IGILair_ldst_handling)
//   ab_direct:   the buffer passed as an argument, read unconditionally: the same
//   ab_merged:   as ab_direct with another layout, whose pointer loads 3802 merges into one vector load: compiled,
//                with 4-byte member offsets (members at 0, 8, 16 read at 0, 4, 8)
// tri_vertex is the vertex function. callee_ab_gpu.m compares the fragments' output on this Mac's GPU.
#include <metal_stdlib>
using namespace metal;
struct Inner { float4 a; float4 b; };
struct AB {
  constant float4 *vals [[id(0)]];
  texturecube<float> cube [[id(1)]];
  texture2d<float> tex [[id(2)]];
  sampler smp [[id(3)]];
  constant Inner *inner [[id(4)]];
  float4 k [[id(5)]];
};
struct Params { constant AB *ab; float3 dir; uint i; };
struct VOut { float4 pos [[position]]; };
vertex VOut tri_vertex(uint vid [[vertex_id]], constant float2 *p [[buffer(0)]]) { VOut o; o.pos = float4(p[vid], 0, 1); return o; }
__attribute__((noinline)) float4 shade(thread const Params &p) {
  constant AB &ab = *p.ab;
  float4 r = ab.k;
  if (p.i & 1) r += ab.vals[p.i] * ab.inner->a + ab.inner->b;
  if (p.i & 2) r += ab.cube.sample(ab.smp, p.dir);
  if (p.i & 4) r += ab.tex.read(uint2(p.i, 0));
  return r;
}
fragment float4 ab_fragment(VOut v [[stage_in]], constant AB &ab [[buffer(0)]]) {
  Params p = { &ab, normalize(float3(v.pos.x - 4, 1, 0.5)), uint(v.pos.x) % 8 };
  return shade(p);
}
__attribute__((noinline)) float4 shade_direct(constant AB &ab, uint i) {
  return ab.k + ab.vals[i] * ab.inner->a + ab.inner->b + ab.tex.read(uint2(i, 0));
}
fragment float4 ab_direct(VOut v [[stage_in]], constant AB &ab [[buffer(0)]]) { return shade_direct(ab, uint(v.pos.x) % 8); }
struct AB2 {
  constant Inner *inner [[id(0)]];
  texture2d<float> tex [[id(1)]];
  constant float4 *vals [[id(2)]];
  float4 k [[id(3)]];
};
__attribute__((noinline)) float4 shade_merged(constant AB2 &ab, uint i) {
  constant Inner *in = ab.inner;
  return in->a * ab.vals[i] + in->b + ab.k + ab.tex.read(uint2(i, 0));
}
fragment float4 ab_merged(VOut v [[stage_in]], constant AB2 &ab [[buffer(0)]]) { return shade_merged(ab, uint(v.pos.x) % 8); }
