// Runs the functions of tests/air/crash_*.metal from two metallibs (27's own build and airpass.c's translation of it)
// on this Mac's GPU with the same inputs and compares every output byte. Compute functions as kernels; tri_vertex +
// solid_fragment as a render pass into a 64x1 RGBA32Float target (one fragment per x) (and the fragment's device buffer).
//   crash_gpu A.metallib B.metallib CASE...   CASE: a kernel name, or render[:nil] (render:nil binds no buffer where the
//   functions compare a constant pointer with null). Prints "CASE: N of M bytes differ"; exit 0 when none differ.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
static id<MTLDevice> dev; static id<MTLCommandQueue> q;
static uint32_t rng = 2463534242u;
static uint32_t next(void) { rng ^= rng << 13; rng ^= rng >> 17; rng ^= rng << 5; return rng; }
static NSMutableData *noise(size_t n, int kind) {  // 0 bytes, 1 floats in [0, 4), 2 small positive integers
  NSMutableData *d = [NSMutableData dataWithLength:n];
  uint8_t *b = d.mutableBytes;
  for (size_t i = 0; i + 4 <= n; i += 4) {
    uint32_t v = next();
    if (kind == 1) { float f = (float)(v >> 8) / (float)(1u << 22); memcpy(b + i, &f, 4); }
    else if (kind == 2) { v = 1 + v % 6; memcpy(b + i, &v, 4); }
    else memcpy(b + i, &v, 4);
  }
  return d;
}
static id<MTLTexture> texture(MTLTextureType type, NSUInteger w, NSUInteger h, NSUInteger dd) {
  MTLTextureDescriptor *t = [MTLTextureDescriptor new];
  t.textureType = type; t.pixelFormat = MTLPixelFormatRGBA32Float; t.width = w; t.height = h; t.depth = dd;
  t.usage = MTLTextureUsageShaderRead; t.storageMode = MTLStorageModeShared;
  id<MTLTexture> x = [dev newTextureWithDescriptor:t];
  rng = 99;
  for (NSUInteger z = 0; z < dd; z++) {
    NSData *d = noise(w * h * 16, 1);
    [x replaceRegion:MTLRegionMake3D(0, 0, z, w, h, 1) mipmapLevel:0 slice:0 withBytes:d.bytes bytesPerRow:w * 16 bytesPerImage:w * h * 16];
  }
  return x;
}
// One run of CASE from LIB; the bytes of every output, concatenated.
static NSData *run(id<MTLLibrary> lib, const char *c) {
  NSError *e = nil; rng = 12345;
  NSMutableData *all = [NSMutableData data];
  id<MTLCommandBuffer> cb = [q commandBuffer];
  NSMutableArray<id<MTLBuffer>> *outs = [NSMutableArray array];
  if (!strncmp(c, "render", 6)) {
    int nil_ = strstr(c, ":nil") != NULL;
    MTLRenderPipelineDescriptor *pd = [MTLRenderPipelineDescriptor new];
    pd.vertexFunction = [lib newFunctionWithName:@"tri_vertex"]; pd.fragmentFunction = [lib newFunctionWithName:@"solid_fragment"];
    pd.colorAttachments[0].pixelFormat = MTLPixelFormatRGBA32Float;
    id<MTLRenderPipelineState> p = [dev newRenderPipelineStateWithDescriptor:pd error:&e];
    if (!p) { fprintf(stderr, "%s: %s\n", c, e.description.UTF8String); exit(2); }
    MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA32Float width:64 height:1 mipmapped:NO];
    td.usage = MTLTextureUsageRenderTarget; td.storageMode = MTLStorageModeShared;
    id<MTLTexture> rt = [dev newTextureWithDescriptor:td];
    MTLRenderPassDescriptor *rp = [MTLRenderPassDescriptor renderPassDescriptor];
    rp.colorAttachments[0].texture = rt; rp.colorAttachments[0].loadAction = MTLLoadActionClear; rp.colorAttachments[0].storeAction = MTLStoreActionStore;
    id<MTLRenderCommandEncoder> re = [cb renderCommandEncoderWithDescriptor:rp];
    [re setRenderPipelineState:p];
    float tri[6] = {-1, -1, 3, -1, -1, 3};
    [re setVertexBytes:tri length:sizeof tri atIndex:0];
    NSData *w = noise(64, 0), *k = noise(256 * 16, 1);
    id<MTLBuffer> out = [dev newBufferWithLength:64 * 4 * 8 options:0]; memset(out.contents, 0, out.length);
    [re setVertexBuffer:nil_ ? nil : [dev newBufferWithBytes:w.bytes length:w.length options:0] offset:0 atIndex:1];
    [re setFragmentBuffer:nil_ ? nil : [dev newBufferWithBytes:k.bytes length:k.length options:0] offset:0 atIndex:0];
    [re setFragmentBuffer:out offset:0 atIndex:1];
    [re drawPrimitives:MTLPrimitiveTypeTriangle vertexStart:0 vertexCount:3];
    [re endEncoding]; [cb commit]; [cb waitUntilCompleted];
    NSMutableData *px = [NSMutableData dataWithLength:64 * 16];
    [rt getBytes:px.mutableBytes bytesPerRow:64 * 16 fromRegion:MTLRegionMake2D(0, 0, 64, 1) mipmapLevel:0];
    [all appendData:px]; [all appendBytes:out.contents length:out.length];
    return all;
  }
  id<MTLFunction> f = [lib newFunctionWithName:@(c)];
  id<MTLComputePipelineState> p = f ? [dev newComputePipelineStateWithFunction:f error:&e] : nil;
  if (!p) { fprintf(stderr, "%s: %s\n", c, e ? e.description.UTF8String : "no function"); exit(2); }
  id<MTLComputeCommandEncoder> ce = [cb computeCommandEncoder];
  [ce setComputePipelineState:p];
  MTLSize grid = MTLSizeMake(64, 1, 1), tg = MTLSizeMake(64, 1, 1);
  int tex = !strncmp(c, "offsets_", 8);
  if (tex) {
    int three = !strcmp(c, "offsets_3d"), odd = !strcmp(c, "offsets_helper");  // odd: 13x7, offsets / size inexact
    NSUInteger w = odd ? 13 : 16, h = odd ? 7 : 8;
    [ce setTexture:three ? texture(MTLTextureType3D, 8, 8, 8) : texture(MTLTextureType2D, w, h, 1) atIndex:0];
    grid = three ? MTLSizeMake(8, 8, 8) : MTLSizeMake(w, h, 1); tg = three ? MTLSizeMake(8, 8, 1) : MTLSizeMake(w, h, 1);
    [outs addObject:[dev newBufferWithLength:grid.width * grid.height * grid.depth * 16 options:0]];
    int r = 5; [ce setBuffer:outs[0] offset:0 atIndex:0]; [ce setBytes:&r length:4 atIndex:1];
  } else {  // buffer 0: state the kernel changes (noise), buffer 1: an output or inputs (floats)
    NSData *s0 = noise(64 * 32, 0), *s1 = noise(64 * 32, 1);
    [outs addObject:[dev newBufferWithBytes:s0.bytes length:s0.length options:0]];
    [outs addObject:[dev newBufferWithBytes:s1.bytes length:s1.length options:0]];
    [ce setBuffer:outs[0] offset:0 atIndex:0]; [ce setBuffer:outs[1] offset:0 atIndex:1];
    if (!strcmp(c, "mixed")) grid = tg = MTLSizeMake(1, 1, 1);  // one thread: its atomics' order is the program's
  }
  [ce dispatchThreads:grid threadsPerThreadgroup:tg];
  [ce endEncoding]; [cb commit]; [cb waitUntilCompleted];
  for (id<MTLBuffer> b in outs) [all appendBytes:b.contents length:b.length];
  return all;
}
int main(int argc, char **argv) {
  @autoreleasepool {
    if (argc < 4) return 2;
    dev = MTLCreateSystemDefaultDevice();
    if (!dev) return 3;
    q = [dev newCommandQueue];
    NSError *e = nil;
    id<MTLLibrary> la = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[1])] error:&e];
    id<MTLLibrary> lb = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
    if (!la || !lb) { fprintf(stderr, "library: %s\n", e.description.UTF8String); return 2; }
    int bad = 0;
    for (int k = 3; k < argc; k++) {
      NSData *a = run(la, argv[k]), *b = run(lb, argv[k]);
      size_t n = 0, m = a.length < b.length ? a.length : b.length;
      for (size_t i = 0; i < m; i++) n += ((const uint8_t *)a.bytes)[i] != ((const uint8_t *)b.bytes)[i];
      n += a.length > b.length ? a.length - b.length : b.length - a.length;
      printf("%s: %zu of %zu bytes differ\n", argv[k], n, a.length);
      if (n && getenv("CRASH_GPU_DUMP")) {  // both outputs, for a look
        [a writeToFile:[NSString stringWithFormat:@"%s/%s-a.bin", getenv("CRASH_GPU_DUMP"), argv[k]] atomically:NO];
        [b writeToFile:[NSString stringWithFormat:@"%s/%s-b.bin", getenv("CRASH_GPU_DUMP"), argv[k]] atomically:NO];
      }
      bad |= n != 0;
    }
    return bad;
  }
}
