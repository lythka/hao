// The stitch case's functions (test.m run_stitch): [[stitchable]] functions joined by a function stitching graph,
// the way CoreImage builds its filters (newLibraryWithStitchedDescriptor: a type-14 request).
#include <metal_stdlib>
using namespace metal;
[[stitchable]] float addf(float a, float b) { return a + b; }
[[stitchable]] float mulf(float a, float b) { return a * b; }
// stitch-kernel: CoreImage's form, a kernel graph (MTLFunctionStitchingGraphSPI) with the thread position, a texture
// and an early return (the functions of replay-private-kernel, shader-cache capture work)
[[stitchable]] bool stop(uint3 p) { return p.x >= 4; }
[[stitchable]] void writePixel(texture2d<uint, access::write> out, uint3 p) { out.write(uint4(p.x + 7), p.xy); }
