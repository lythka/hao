#include <metal_stdlib>
using namespace metal;
// os_log (compiled with -fmetal-enable-logging): a variadic os_log::log around air.os_log
kernel void logged(device float *o [[buffer(0)]], uint i [[thread_position_in_grid]]) {
  os_log_default.log("value %f", o[i]); o[i] = 2.0f; }
