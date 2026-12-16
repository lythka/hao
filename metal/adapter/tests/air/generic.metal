// MSL 4's generic address space: `this` of a member function declared without an address space.
#include <metal_stdlib>
using namespace metal;
struct Ray { float3 o, d; bool valid() const; };
__attribute__((noinline)) bool Ray::valid() const { return all(isfinite(o)) && length(d) > 0; }
kernel void generic_this(device float4 *io [[buffer(0)]], uint t [[thread_position_in_grid]]) {
  Ray r; r.o = io[t].xyz; r.d = io[t + 1].xyz; io[t].w = r.valid() ? 1 : 0;
}
