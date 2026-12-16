// callee_ab_gpu FRAGMENT LIB... : runs FRAGMENT (callee_ab.metal: ab_fragment, ab_direct, ab_merged) of each metallib
// on this Mac's GPU with the same argument buffer, into a 64x1 RGBA32Float target, and compares every output byte
// with the first library's (27's own build; then the module the AIR hook received and the hook's output, from a
// diagnostic wrapper's ARGBUF_IR_DUMP_DIR, each through metal-as and metallib). Exit 0 when none differ; SHOW=1 prints
// the floats that differ. Build callee_ab.metal with -fmetal-math-mode=safe: in fast math 27's compiler contracts the
// three forms differently (last-bit differences, 2026-12-16).
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
static uint32_t rng;
static float rnd(void) { rng ^= rng << 13; rng ^= rng >> 17; rng ^= rng << 5; return (float)(rng >> 8) / (float)(1u << 24) * 4; }
int main(int argc, char **argv) {
  @autoreleasepool {
    id<MTLDevice> dev = MTLCreateSystemDefaultDevice(); id<MTLCommandQueue> q = [dev newCommandQueue]; NSError *e = nil;
    id<MTLLibrary> vlib = [dev newLibraryWithSource:@"#include <metal_stdlib>\nusing namespace metal; struct VOut { float4 pos [[position]]; };"
      "vertex VOut tri_vertex(uint vid [[vertex_id]], constant float2 *p [[buffer(0)]]) { VOut o; o.pos = float4(p[vid], 0, 1); return o; }" options:nil error:&e];
    // resources (same contents for every library)
    rng = 7; float vals[64 * 4], inner[8]; for (int i = 0; i < 256; i++) vals[i] = rnd(); for (int i = 0; i < 8; i++) inner[i] = rnd();
    id<MTLBuffer> bv = [dev newBufferWithBytes:vals length:sizeof vals options:0], bi = [dev newBufferWithBytes:inner length:sizeof inner options:0];
    MTLTextureDescriptor *cd = [MTLTextureDescriptor textureCubeDescriptorWithPixelFormat:MTLPixelFormatRGBA32Float size:4 mipmapped:NO];
    id<MTLTexture> cube = [dev newTextureWithDescriptor:cd];
    for (int s = 0; s < 6; s++) { float px[4 * 4 * 4]; for (int i = 0; i < 64; i++) px[i] = rnd();
      [cube replaceRegion:MTLRegionMake2D(0, 0, 4, 4) mipmapLevel:0 slice:s withBytes:px bytesPerRow:64 bytesPerImage:256]; }
    MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA32Float width:8 height:1 mipmapped:NO];
    id<MTLTexture> tex = [dev newTextureWithDescriptor:td];
    { float px[32]; for (int i = 0; i < 32; i++) px[i] = rnd(); [tex replaceRegion:MTLRegionMake2D(0, 0, 8, 1) mipmapLevel:0 withBytes:px bytesPerRow:128]; }
    MTLSamplerDescriptor *sd = [MTLSamplerDescriptor new]; sd.minFilter = sd.magFilter = MTLSamplerMinMagFilterLinear; sd.supportArgumentBuffers = YES;
    id<MTLSamplerState> smp = [dev newSamplerStateWithDescriptor:sd];
    float k[4] = {0.25f, -0.5f, 1.0f, 2.0f};
    NSData *first = nil; int bad = 0;
    NSString *fn = @(argv[1]); BOOL ab2 = [fn isEqualToString:@"ab_merged"];
    for (int a = 2; a < argc; a++) {
      id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[a])] error:&e];
      if (!lib) { fprintf(stderr, "%s: %s\n", argv[a], e.description.UTF8String); return 2; }
      id<MTLFunction> f = [lib newFunctionWithName:fn];
      MTLRenderPipelineDescriptor *pd = [MTLRenderPipelineDescriptor new];
      pd.vertexFunction = [vlib newFunctionWithName:@"tri_vertex"]; pd.fragmentFunction = f;
      pd.colorAttachments[0].pixelFormat = MTLPixelFormatRGBA32Float;
      id<MTLRenderPipelineState> p = [dev newRenderPipelineStateWithDescriptor:pd error:&e];
      if (!p) { fprintf(stderr, "%s: %s\n", argv[a], e.description.UTF8String); return 2; }
      id<MTLArgumentEncoder> enc = [f newArgumentEncoderWithBufferIndex:0];
      id<MTLBuffer> ab = [dev newBufferWithLength:enc.encodedLength options:0];
      [enc setArgumentBuffer:ab offset:0];
      if (ab2) { [enc setBuffer:bi offset:0 atIndex:0]; [enc setTexture:tex atIndex:1]; [enc setBuffer:bv offset:0 atIndex:2]; memcpy([enc constantDataAtIndex:3], k, 16); }
      else { [enc setBuffer:bv offset:0 atIndex:0]; [enc setTexture:cube atIndex:1]; [enc setTexture:tex atIndex:2];
             [enc setSamplerState:smp atIndex:3]; [enc setBuffer:bi offset:0 atIndex:4]; memcpy([enc constantDataAtIndex:5], k, 16); }
      MTLTextureDescriptor *rd = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA32Float width:64 height:1 mipmapped:NO];
      rd.usage = MTLTextureUsageRenderTarget; rd.storageMode = MTLStorageModeShared;
      id<MTLTexture> rt = [dev newTextureWithDescriptor:rd];
      MTLRenderPassDescriptor *rp = [MTLRenderPassDescriptor renderPassDescriptor];
      rp.colorAttachments[0].texture = rt; rp.colorAttachments[0].loadAction = MTLLoadActionClear; rp.colorAttachments[0].storeAction = MTLStoreActionStore;
      id<MTLCommandBuffer> cb = [q commandBuffer]; id<MTLRenderCommandEncoder> re = [cb renderCommandEncoderWithDescriptor:rp];
      [re setRenderPipelineState:p]; float tri[6] = {-1, -1, 3, -1, -1, 3};
      [re setVertexBytes:tri length:sizeof tri atIndex:0]; [re setFragmentBuffer:ab offset:0 atIndex:0];
      [re useResource:bv usage:MTLResourceUsageRead stages:MTLRenderStageFragment]; [re useResource:bi usage:MTLResourceUsageRead stages:MTLRenderStageFragment];
      [re useResource:cube usage:MTLResourceUsageRead stages:MTLRenderStageFragment]; [re useResource:tex usage:MTLResourceUsageRead stages:MTLRenderStageFragment];
      [re drawPrimitives:MTLPrimitiveTypeTriangle vertexStart:0 vertexCount:3]; [re endEncoding]; [cb commit]; [cb waitUntilCompleted];
      NSMutableData *out = [NSMutableData dataWithLength:64 * 16];
      [rt getBytes:out.mutableBytes bytesPerRow:64 * 16 fromRegion:MTLRegionMake2D(0, 0, 64, 1) mipmapLevel:0];
      const float *o = out.bytes; int nz = 0; for (int i = 0; i < 256; i++) nz += o[i] != 0;
      if (!first) { first = out; printf("%s: reference (%d of 256 floats nonzero; x=0..3: %g %g %g %g | %g %g %g %g | %g %g %g %g | %g %g %g %g)\n", argv[a], nz,
                                       o[0], o[1], o[2], o[3], o[4], o[5], o[6], o[7], o[8], o[9], o[10], o[11], o[12], o[13], o[14], o[15]); continue; }
      int d = 0; for (NSUInteger i = 0; i < out.length; i++) d += ((const uint8_t *)out.bytes)[i] != ((const uint8_t *)first.bytes)[i];
      printf("%s: %d of %lu bytes differ\n", argv[a], d, (unsigned long)out.length); bad += d != 0;
      if (getenv("SHOW")) for (int i = 0; i < 256; i++) if (o[i] != ((const float *)first.bytes)[i]) printf("  x=%d c=%d: %.9g vs %.9g\n", i / 4, i % 4, o[i], ((const float *)first.bytes)[i]);
    }
    return bad ? 1 : 0;
  }
}
