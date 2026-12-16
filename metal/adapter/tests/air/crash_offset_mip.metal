#include <metal_stdlib>
using namespace metal;
// A sample whose texel offset is known only at run time, with a mipmapped constexpr sampler (CoreRE's
// fsOverdrawHeatmap: the viewport index as the offset): the HD 4000 sampler takes offsets as immediates, and the level
// the offset counts texels in is the hardware's choice, so it has no translation; refused.
constexpr sampler sm(filter::linear, mip_filter::nearest);
struct VO { float4 p [[position]]; float2 uv; };
fragment half4 heat(VO in [[stage_in]], uint vp [[viewport_array_index]], texture2d<half> t [[texture(0)]]) {
  return t.sample(sm, in.uv, int2(vp)); }
