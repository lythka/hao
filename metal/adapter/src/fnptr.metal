// Function pointers (metal-adapter-test fnptr | fnptr-render): visible functions and the stages that call them
// through a visible_function_table or a taken address. The pipelines link the visible functions
// (MTLLinkedFunctions.functions); the tables hold their function handles.
#include <metal_stdlib>
using namespace metal;
[[visible]] float add_one(float x) { return x + 1.0f; }
[[visible]] float twice(float x) { return x * 2.0f; }
[[visible]] float neg(float x) { return -x; }

// a[i] = entry sel[i] of the table applied to a[i]
kernel void fp_table(device float *a [[buffer(0)]], visible_function_table<float(float)> t [[buffer(1)]],
                     device const uint *sel [[buffer(2)]], uint i [[thread_position_in_grid]]) {
  a[i] = t[sel[i]](a[i]);
}
// a[i] = add_one(a[i]) for even i, twice(a[i]) for odd i, through a taken address
kernel void fp_addr(device float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) {
  float (*f)(float) = (i & 1) ? twice : add_one;
  a[i] = f(a[i]);
}

struct FpOut { float4 pos [[position]]; };
vertex FpOut fp_vertex(device const float2 *pos [[buffer(0)]], uint vid [[vertex_id]]) {
  FpOut o;
  o.pos = float4(pos[vid], 0.0f, 1.0f);
  return o;
}
// the colour with its red channel through entry 0 of the table (twice: 0.5 -> 1.0)
fragment float4 fp_fragment(FpOut in [[stage_in]], constant float4 &color [[buffer(0)]],
                            visible_function_table<float(float)> t [[buffer(1)]]) {
  return float4(t[0](color.r * 0.5f), color.g, color.b, color.a);
}
