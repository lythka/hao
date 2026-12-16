#include <metal_stdlib>
using namespace metal;
// a function of another library taking bfloat: no float version to call, refused
extern bfloat ext_scale(bfloat x);
kernel void bf_external(device bfloat *o [[buffer(0)]], uint i [[thread_position_in_grid]]) { o[i] = ext_scale(o[i]); }
