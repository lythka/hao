// A kernel encoding compute commands into an indirect command buffer (MetalTools' ICB support): refused, the device
// answers supportsCMPIndirectCommandBuffers NO.
#include <metal_stdlib>
using namespace metal;
struct ICBArgs { command_buffer cmds; };
kernel void icb_encode(device ICBArgs &a [[buffer(0)]], device const float *b [[buffer(1)]], uint i [[thread_position_in_grid]]) {
  compute_command c(a.cmds, i);
  c.set_kernel_buffer(b, 0);
  c.concurrent_dispatch_threadgroups(uint3(1), uint3(1));
}
