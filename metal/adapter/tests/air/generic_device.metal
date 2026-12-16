// The generic address space from device memory: refused.
#include <metal_stdlib>
using namespace metal;
struct Ray { float3 o, d; bool valid() const; };
__attribute__((noinline)) bool Ray::valid() const { return all(isfinite(o)) && length(d) > 0; }
kernel void generic_device(device Ray *rays [[buffer(0)]], device float *o [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  o[t] = rays[t].valid() ? 1 : 0;
}
