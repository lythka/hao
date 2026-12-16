#include <metal_stdlib>
using namespace metal;
// A pointer loaded from device memory in a vertex function (MetalTools' ICB validation reads its pipeline state table
// so): the Intel compiler has no binding for it there; refused. A kernel compiles it as it is (crash_kernels.metal).
struct Table { device const float *data; uint n; };
struct VOut { float4 pos [[position]]; };
vertex VOut tri_vertex(device const Table *t [[buffer(1)]], device const float2 *pos [[buffer(0)]], uint vid [[vertex_id]]) {
  VOut o; o.pos = float4(pos[vid], t[0].data[vid % t[0].n], 1.0f); return o; }
fragment float4 solid_fragment(VOut in [[stage_in]]) { return float4(1, 0, 0, 1); }
