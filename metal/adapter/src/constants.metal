#include <metal_stdlib>
using namespace metal;
// Function-constant cases (metal-adapter-test fc-compute | fc-render): each function is specialized with
// newFunctionWithName:constantValues:, which 27's Metal sends to the compiler as a plugin-less type-15 request before
// the backend (type 1) request. The constants chosen in test.m make the results equal add1's + 2 and render-color's.
constant float fc_add [[function_constant(0)]];
constant bool fc_flag [[function_constant(1)]];
constant float fc_scale [[function_constant(2)]];
constant float4 fc_color [[function_constant(3)]];

kernel void add_fc(device float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) {
  a[i] = a[i] + (fc_flag ? fc_add : 1.0f);
}

struct VOut { float4 pos [[position]]; };
vertex VOut fc_vertex(device const float2 *pos [[buffer(0)]], uint vid [[vertex_id]]) {
  VOut o;
  o.pos = float4(pos[vid] * fc_scale, 0.0f, 1.0f);
  return o;
}
fragment float4 fc_fragment(VOut in [[stage_in]]) { return fc_color; }
