// A texture held in an argument buffer, passed to a function that writes it (CoreComposite's copy and blur kernels):
// refused as the inlined write is.
#include <metal_stdlib>
using namespace metal;
struct Targets { texture2d<float, access::write> dst; };
[[gnu::noinline]] static void put(texture2d<float, access::write> t, uint2 p) { t.write(float4(1), p); }
kernel void ab_write_callee(constant Targets &a [[buffer(0)]], uint2 p [[thread_position_in_grid]]) { put(a.dst, p); }
