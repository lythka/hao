#include <metal_stdlib>
using namespace metal;
// The forms translated or refused only in vertex and fragment functions, in kernels: 3802 compiles them as they are,
// and the translation leaves them alone.
struct Table { device const float *data; uint n; };
kernel void null_kernel(constant float *p [[buffer(0)]], device float *o [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  o[i] = p != nullptr ? p[i] : -1.0f; }
kernel void shift_kernel(device ulong *w [[buffer(0)]], device const float *in [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  w[i] = (w[i] << (i & 63)) ^ ulong(in[i] * 3e9f); }
kernel void device_pointer_kernel(device const Table *t [[buffer(0)]], device float *o [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  o[i] = t[0].data[i % t[0].n]; }
kernel void table_kernel(device float2 *o [[buffer(0)]], uint i [[thread_position_in_grid]]) {
  const ushort2 t[6] = {ushort2(0, 1), ushort2(2, 1), ushort2(2, 3), ushort2(0, 1), ushort2(2, 3), ushort2(0, 3)};
  o[i] = float2(t[i % 6]); }
