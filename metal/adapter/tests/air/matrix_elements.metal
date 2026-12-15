#include <metal_stdlib>
using namespace metal;
// a simdgroup_matrix element by index (thread_elements)
kernel void elems(device float *c [[buffer(0)]]) {
  simdgroup_float8x8 m; simdgroup_load(m, c, 8); m.thread_elements()[0] *= 2.0f; simdgroup_store(m, c, 8); }
