// A texture held in an argument buffer, sampled by a kernel (compiles on the HD 4000; nothing to translate).
#include <metal_stdlib>
using namespace metal;
struct Source { texture2d<float> t; sampler s; };
kernel void ab_sample(constant Source &a [[buffer(0)]], device float4 *o [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  o[t] = a.t.sample(a.s, float2(t, 0));
}
// passed to functions: an argument-buffer texture read in a callee, the kernel's own texture written in one
[[gnu::noinline]] static float4 get(texture2d<float> t, uint2 p) { return t.read(p); }
[[gnu::noinline]] static void put(texture2d<float, access::write> t, uint2 p, float4 v) { t.write(v, p); }
kernel void ab_read_callee(constant Source &a [[buffer(0)]], texture2d<float, access::write> own [[texture(0)]],
                           uint2 p [[thread_position_in_grid]]) {
  put(own, p, get(a.t, p));
}
