// planes10_probe.m (host, x86_64 under Rosetta, libhd4000-planes inserted with HD4000_PLANES_HOST=1): 10-bit biplanar
// surfaces as AVFoundation makes them (x420: 16-bit luma, 2x16-bit chroma at half size; x444: chroma at full size),
// the chroma plane's rows padded past plane 0's pitch. The chroma texture (RG16Unorm, plane 1) must read back the
// surface's chroma texels exactly, in a kernel. Prints "NAME: CORRECT|WRONG (...)" and "ALL CORRECT" or "FAILURES".
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#import <IOSurface/IOSurface.h>
static int fails;
static IOSurfaceRef surface(size_t w, size_t h, size_t cw, size_t ch, size_t pad) {
  size_t yrow = w * 2, crow = cw * 4 + pad;   // plane 1's rows longer than plane 0's
  size_t ysize = yrow * h, csize = crow * ch;
  NSDictionary *p0 = @{(id)kIOSurfacePlaneWidth: @(w), (id)kIOSurfacePlaneHeight: @(h), (id)kIOSurfacePlaneBytesPerElement: @2,
                       (id)kIOSurfacePlaneBytesPerRow: @(yrow), (id)kIOSurfacePlaneOffset: @0, (id)kIOSurfacePlaneSize: @(ysize)};
  NSDictionary *p1 = @{(id)kIOSurfacePlaneWidth: @(cw), (id)kIOSurfacePlaneHeight: @(ch), (id)kIOSurfacePlaneBytesPerElement: @4,
                       (id)kIOSurfacePlaneBytesPerRow: @(crow), (id)kIOSurfacePlaneOffset: @(ysize), (id)kIOSurfacePlaneSize: @(csize)};
  return IOSurfaceCreate((__bridge CFDictionaryRef)@{(id)kIOSurfaceWidth: @(w), (id)kIOSurfaceHeight: @(h),
      (id)kIOSurfacePixelFormat: @(0x78343230u), (id)kIOSurfaceAllocSize: @(ysize + csize), (id)kIOSurfacePlaneInfo: @[p0, p1]});
}
static void run(const char *name, id<MTLDevice> d, id<MTLCommandQueue> q, id<MTLComputePipelineState> k, size_t w, size_t h, size_t cw, size_t ch) {
  IOSurfaceRef s = surface(w, h, cw, ch, 64);
  if (!s) { printf("%s: WRONG (no surface)\n", name); fails++; return; }
  IOSurfaceLock(s, 0, NULL);
  uint8_t *base = IOSurfaceGetBaseAddressOfPlane(s, 1); size_t bpr = IOSurfaceGetBytesPerRowOfPlane(s, 1);
  for (size_t y = 0; y < ch; y++) for (size_t x = 0; x < cw; x++) {
    uint16_t *t = (uint16_t *)(base + y * bpr + x * 4); t[0] = (uint16_t)((x * 977 + y * 31) << 6); t[1] = (uint16_t)((x * 13 + y * 601) << 6);
  }
  IOSurfaceUnlock(s, 0, NULL);
  MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRG16Unorm width:cw height:ch mipmapped:NO];
  td.usage = MTLTextureUsageShaderRead;
  id<MTLTexture> t = [d newTextureWithDescriptor:td iosurface:s plane:1];
  id<MTLBuffer> out = [d newBufferWithLength:cw * ch * 4 options:MTLResourceStorageModeShared];
  id<MTLCommandBuffer> cb = [q commandBuffer]; id<MTLComputeCommandEncoder> ce = [cb computeCommandEncoder];
  [ce setComputePipelineState:k]; [ce setTexture:t atIndex:0]; [ce setBuffer:out offset:0 atIndex:0];
  uint32_t wide = (uint32_t)cw; [ce setBytes:&wide length:4 atIndex:1];
  [ce dispatchThreads:MTLSizeMake(cw, ch, 1) threadsPerThreadgroup:MTLSizeMake(8, 8, 1)]; [ce endEncoding]; [cb commit]; [cb waitUntilCompleted];
  size_t bad = 0; const uint16_t *o = out.contents;
  for (size_t y = 0; y < ch; y++) for (size_t x = 0; x < cw; x++) {
    const uint16_t *want = (const uint16_t *)(base + y * bpr + x * 4), *got = o + 2 * (y * cw + x);
    bad += got[0] != want[0] || got[1] != want[1];
  }
  printf("%s: %s (%zux%zu chroma, pitch %zu vs plane 0 %zu; %zu texels differ)\n", name, t && !bad ? "CORRECT" : "WRONG",
         cw, ch, bpr, IOSurfaceGetBytesPerRowOfPlane(s, 0), bad);
  fails += !t || bad;
  CFRelease(s);
}
int main(void) { @autoreleasepool {
  id<MTLDevice> d = MTLCreateSystemDefaultDevice(); id<MTLCommandQueue> q = [d newCommandQueue]; NSError *e = nil;
  id<MTLLibrary> lib = [d newLibraryWithSource:@"#include <metal_stdlib>\nusing namespace metal;\n"
    "kernel void k(texture2d<float, access::read> t [[texture(0)]], device ushort2 *o [[buffer(0)]], constant uint &w [[buffer(1)]],"
    " uint2 g [[thread_position_in_grid]]) { if (g.x < t.get_width() && g.y < t.get_height()) o[g.y * w + g.x] = ushort2(round(t.read(g).rg * 65535.0)); }\n"
    options:nil error:&e];
  id<MTLComputePipelineState> k = [d newComputePipelineStateWithFunction:[lib newFunctionWithName:@"k"] error:&e];
  if (!k) { printf("kernel: %s\n", e.localizedDescription.UTF8String); return 1; }
  run("x420 (chroma half size)", d, q, k, 96, 64, 48, 32);
  run("x444 (chroma full size)", d, q, k, 96, 64, 96, 64);
  printf("%s\n", fails ? "FAILURES" : "ALL CORRECT");
  return fails ? 3 : 0;
}}
