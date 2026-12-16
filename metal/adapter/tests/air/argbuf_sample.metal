// A texture held in an argument buffer, sampled by a kernel (compiles on the HD 4000; nothing to translate).
#include <metal_stdlib>
using namespace metal;
struct Source { texture2d<float> t; sampler s; };
kernel void ab_sample(constant Source &a [[buffer(0)]], device float4 *o [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  o[t] = a.t.sample(a.s, float2(t, 0));
}
