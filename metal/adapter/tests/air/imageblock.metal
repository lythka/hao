// Imageblock data (tile memory) read and written by a fragment function.
#include <metal_stdlib>
using namespace metal;
struct Tile { float depth [[raster_order_group(0)]]; half4 color [[raster_order_group(0)]]; };
struct Out { half4 c [[color(0)]]; Tile t [[imageblock_data]]; };
fragment Out ib_fragment(float4 p [[position]], Tile t [[imageblock_data]]) { Out o; o.c = t.color; o.t = t; o.t.depth = p.z; return o; }
