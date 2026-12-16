// Runs vq with fq and with fv of tests/air/crash_bytes.metal from two metallibs (27's own build and airpass.c's
// translation of it) on this Mac's GPU: 64 one-pixel quads into a 64x1 target, both fragment buffers prefilled with the
// same noise; every byte compared. bytes_gpu A.metallib B.metallib; exit 0 when none differ.
#import <Metal/Metal.h>
static id<MTLDevice> d; static id<MTLCommandQueue> q;
static NSData *run(const char *path, NSString *frag) {
  NSError *e = nil; id<MTLLibrary> l = [d newLibraryWithURL:[NSURL fileURLWithPath:@(path)] error:&e];
  MTLRenderPipelineDescriptor *pd = [MTLRenderPipelineDescriptor new];
  pd.vertexFunction = [l newFunctionWithName:@"vq"]; pd.fragmentFunction = [l newFunctionWithName:frag];
  pd.colorAttachments[0].pixelFormat = MTLPixelFormatRGBA8Unorm;
  id<MTLRenderPipelineState> p = [d newRenderPipelineStateWithDescriptor:pd error:&e];
  if (!p) { fprintf(stderr, "%s\n", e.description.UTF8String); exit(2); }
  MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA8Unorm width:64 height:1 mipmapped:NO];
  td.usage = MTLTextureUsageRenderTarget; id<MTLTexture> rt = [d newTextureWithDescriptor:td];
  id<MTLBuffer> b0 = [d newBufferWithLength:256 options:0], b1 = [d newBufferWithLength:256 options:0];
  uint32_t r = 7;
  for (int k = 0; k < 256; k++) { r = r * 1103515245u + 12345u; ((uint8_t *)b0.contents)[k] = r >> 24; ((uint8_t *)b1.contents)[k] = r >> 16; }
  MTLRenderPassDescriptor *rp = [MTLRenderPassDescriptor renderPassDescriptor];
  rp.colorAttachments[0].texture = rt; rp.colorAttachments[0].loadAction = MTLLoadActionClear;
  id<MTLCommandBuffer> cb = [q commandBuffer]; id<MTLRenderCommandEncoder> re = [cb renderCommandEncoderWithDescriptor:rp];
  [re setRenderPipelineState:p]; [re setFragmentBuffer:b0 offset:0 atIndex:0]; [re setFragmentBuffer:b1 offset:0 atIndex:1];
  [re drawPrimitives:MTLPrimitiveTypeTriangle vertexStart:0 vertexCount:6 instanceCount:64]; [re endEncoding];
  [cb commit]; [cb waitUntilCompleted];
  NSMutableData *o = [NSMutableData dataWithBytes:b0.contents length:256]; [o appendBytes:b1.contents length:256];
  return o;
}
int main(int argc, char **argv) { @autoreleasepool {
  if (argc != 3) return 2;
  d = MTLCreateSystemDefaultDevice(); q = [d newCommandQueue]; int bad = 0;
  for (NSString *f in @[@"fq", @"fv"]) {
    NSData *a = run(argv[1], f), *b = run(argv[2], f); const uint8_t *x = a.bytes, *y = b.bytes; int n = 0;
    for (NSUInteger k = 0; k < a.length; k++) n += x[k] != y[k];
    printf("%s: %d of %lu bytes differ\n", f.UTF8String, n, (unsigned long)a.length); bad += n;
  }
  return bad != 0;
}}
