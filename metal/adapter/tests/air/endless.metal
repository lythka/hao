// A loop that never exits with a branch inside it (refused after the downgrade), and one without (compiles).
#include <metal_stdlib>
using namespace metal;
kernel void endless_branch(device uint *o [[buffer(0)]], device const uint *x [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  if (x[0] == 7) { for (;;) { if (t < x[1]) o[t] = o[t + 1]; } }
  o[t] = 1;
}
