// Ray tracing: an intersector with an instance acceleration structure (the device has none).
#include <metal_stdlib>
using namespace metal;
using namespace metal::raytracing;
kernel void rt_intersect(instance_acceleration_structure as [[buffer(0)]], device float *o [[buffer(1)]], uint t [[thread_position_in_grid]]) {
  ray r(float3(0, 0, float(t)), float3(0, 0, 1)); intersector<instancing> i;
  o[t] = i.intersect(r, as).distance;
}
