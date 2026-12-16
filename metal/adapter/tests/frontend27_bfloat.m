// Runs frontend27_probe.m's bfloat kernels (bf_round, bf_widen, bf_arith, bf_vec) from a metallib on this Mac's GPU
// and writes every output buffer raw into OUT (NAME.out), with the inputs (NAME.inK); test_frontend27.py compares
// them with a CPU model of MSL's bfloat. Inputs: bf_round, 65,536 floats with every upper half and a lower half that
// puts the value below, at and above each rounding tie, and NaNs, infinities and subnormals among them; bf_widen,
// every bfloat bit pattern; bf_arith, every bit pattern against a pseudo-random second operand; bf_vec, every bit
// pattern in fours.
//   frontend27_bfloat LIB.metallib OUT     exit 0 when every kernel ran, 3 no device
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>

static id<MTLDevice> dev; static id<MTLCommandQueue> q;
static void put(NSString *dir, NSString *name, const void *p, size_t n) {
  [[NSData dataWithBytes:p length:n] writeToFile:[dir stringByAppendingPathComponent:name] atomically:NO];
}
static int run(id<MTLLibrary> lib, NSString *dir, NSString *name, NSArray<NSData *> *ins, size_t outBytes, size_t threads) {
  NSError *e = nil;
  id<MTLFunction> f = [lib newFunctionWithName:name];
  id<MTLComputePipelineState> p = f ? [dev newComputePipelineStateWithFunction:f error:&e] : nil;
  if (!p) { fprintf(stderr, "%s: %s\n", name.UTF8String, e ? e.description.UTF8String : "no function"); return 1; }
  NSMutableArray<id<MTLBuffer>> *b = [NSMutableArray array];
  for (NSUInteger k = 0; k < ins.count; k++) {
    [b addObject:[dev newBufferWithBytes:ins[k].bytes length:ins[k].length options:MTLResourceStorageModeShared]];
    put(dir, [NSString stringWithFormat:@"%@.in%lu", name, (unsigned long)k], ins[k].bytes, ins[k].length);
  }
  id<MTLBuffer> o = outBytes ? [dev newBufferWithLength:outBytes options:MTLResourceStorageModeShared] : b[0];
  if (outBytes) { memset(o.contents, 0xa5, outBytes); [b addObject:o]; }
  id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLComputeCommandEncoder> ce = [cb computeCommandEncoder];
  [ce setComputePipelineState:p];
  for (NSUInteger k = 0; k < b.count; k++) [ce setBuffer:b[k] offset:0 atIndex:k];
  [ce dispatchThreads:MTLSizeMake(threads, 1, 1) threadsPerThreadgroup:MTLSizeMake(64, 1, 1)];
  [ce endEncoding]; [cb commit]; [cb waitUntilCompleted];
  if (cb.status != MTLCommandBufferStatusCompleted) { fprintf(stderr, "%s: command buffer %ld\n", name.UTF8String, (long)cb.status); return 1; }
  put(dir, [name stringByAppendingString:@".out"], o.contents, o.length);
  return 0;
}
int main(int argc, char **argv) {
  @autoreleasepool {
    if (argc != 3) return 2;
    dev = MTLCreateSystemDefaultDevice();
    if (!dev) return 3;
    q = [dev newCommandQueue];
    NSError *e = nil;
    id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[1])] error:&e];
    if (!lib) { fprintf(stderr, "library: %s\n", e.description.UTF8String); return 2; }
    NSString *dir = @(argv[2]);
    [[NSFileManager defaultManager] createDirectoryAtPath:dir withIntermediateDirectories:YES attributes:nil error:nil];
    const size_t N = 65536;
    static const uint16_t lows[] = {0x0000, 0x0001, 0x7fff, 0x8000, 0x8001, 0xffff, 0x4000, 0xc000};
    NSMutableData *f = [NSMutableData dataWithLength:N * 4 * 8], *bf = [NSMutableData dataWithLength:N * 2], *b2 = [NSMutableData dataWithLength:N * 2];
    uint32_t *fp = f.mutableBytes; uint16_t *bp = bf.mutableBytes, *b2p = b2.mutableBytes;
    uint32_t r = 12345;
    for (size_t i = 0; i < N; i++) {
      for (size_t k = 0; k < 8; k++) fp[i * 8 + k] = (uint32_t)i << 16 | lows[k];
      bp[i] = (uint16_t)i; r = r * 1664525u + 1013904223u; b2p[i] = (uint16_t)(r >> 8);
    }
    int bad = 0;
    bad |= run(lib, dir, @"bf_round", @[f], N * 8 * 2, N * 8);
    bad |= run(lib, dir, @"bf_widen", @[bf], N * 4, N);
    bad |= run(lib, dir, @"bf_arith", @[bf, b2], N * 2, N);
    bad |= run(lib, dir, @"bf_vec", @[bf], 0, N / 4);
    return bad;
  }
}
