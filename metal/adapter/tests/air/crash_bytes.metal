#include <metal_stdlib>
using namespace metal;
// A byte store in a fragment function at the buffer plus a fragment input (CoreRE's fsFragmentQuery: a flat query
// index; [[sample_id]] alike): 3802 computes the byte's word, shift and mask in the input register itself and the Intel
// plugin fails the compile. The translation copies the input first (air.max.u.i32(q, 0)). bytes_gpu draws 64 one-pixel
// quads into a 64x1 target, each with its own q, and compares both buffers.
struct VO { float4 p [[position]]; uint q [[flat]]; };
vertex VO vq(uint v [[vertex_id]], uint i [[instance_id]]) {
  float2 c[6] = {float2(0, 0), float2(1, 0), float2(0, 1), float2(1, 0), float2(1, 1), float2(0, 1)};
  VO o; o.p = float4((float(i) + c[v].x) / 32.0 - 1.0, c[v].y * 2.0 - 1.0, 0, 1); o.q = (i * 37u) % 64u; return o; }
fragment void fq(VO in [[stage_in]], device uchar *b [[buffer(0)]]) { b[in.q] = 1; }
fragment void fv(VO in [[stage_in]], uint s [[sample_id]], device uchar *b [[buffer(0)]], device uchar *c [[buffer(1)]]) {
  b[in.q] = uchar(in.p.x * 3.0); c[s] = uchar(in.q + 5); }
