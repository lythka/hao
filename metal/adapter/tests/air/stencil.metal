// A fragment writing its stencil value (stencil export; CoreRE's fsSFBStencilBreakthrough, fsSeparateStencil): refused.
#include <metal_stdlib>
using namespace metal;
struct VOut { float4 p [[position]]; float2 uv; };
struct SOut { float4 c [[color(0)]]; uint s [[stencil]]; };
fragment SOut stencil_out(VOut in [[stage_in]]) { SOut o; o.c = float4(in.uv, 0, 1); o.s = uint(in.uv.x * 255); return o; }
