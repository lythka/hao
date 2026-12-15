// The linked case's kernel (test.m): it calls a function this library only declares. The pipeline binds the
// definition from another library by name (MTLLinkedFunctions.privateFunctions), the way MPS binds its kernels' helpers
// (MPSNDArray's convolution kernels and custom_fn).
#include <metal_stdlib>
using namespace metal;
[[visible]] float custom_fn(float x);
kernel void linked_kernel(device float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) { a[i] = custom_fn(a[i]); }
