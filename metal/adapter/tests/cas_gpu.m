// Runs tests/air/float_cas.metal's kernels from a metallib on this Mac's GPU and checks MSL's results: 4,096 threads
// adding 1.5 through a compare-and-exchange loop into 4 floats (1,536 each), and compares that succeed only on equal
// bits (-0.0 against +0.0 fails; a NaN against the same NaN bits succeeds).
//   cas_gpu LIB.metallib     exit 0 when every result is MSL's, 3 without a Metal device
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
static id<MTLDevice> dev; static id<MTLCommandQueue> q;
static void run(id<MTLLibrary> lib, NSString *name, NSArray<id<MTLBuffer>> *bufs, NSUInteger n) {
  NSError *e = nil;
  id<MTLComputePipelineState> p = [dev newComputePipelineStateWithFunction:[lib newFunctionWithName:name] error:&e];
  if (!p) { fprintf(stderr, "%s: %s\n", name.UTF8String, e.description.UTF8String); exit(2); }
  id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLComputeCommandEncoder> ce = [cb computeCommandEncoder];
  [ce setComputePipelineState:p];
  for (NSUInteger k = 0; k < bufs.count; k++) [ce setBuffer:bufs[k] offset:0 atIndex:k];
  [ce dispatchThreads:MTLSizeMake(n, 1, 1) threadsPerThreadgroup:MTLSizeMake(64, 1, 1)];
  [ce endEncoding]; [cb commit]; [cb waitUntilCompleted];
}
int main(int argc, char **argv) {
  @autoreleasepool {
    if (argc != 2) return 2;
    if (!(dev = MTLCreateSystemDefaultDevice())) return 3;
    q = [dev newCommandQueue];
    NSError *e = nil;
    id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[1])] error:&e];
    if (!lib) { fprintf(stderr, "%s\n", e.description.UTF8String); return 2; }
    int bad = 0;
    id<MTLBuffer> sums = [dev newBufferWithLength:16 options:0];
    memset(sums.contents, 0, 16);
    run(lib, @"cas_add", @[sums], 4096);
    for (int k = 0; k < 4; k++) if (((float *)sums.contents)[k] != 1536.0f) { printf("cas_add[%d] = %g\n", k, ((float *)sums.contents)[k]); bad++; }
    const NSUInteger n = 64;
    id<MTLBuffer> a = [dev newBufferWithLength:n * 4 options:0], seen = [dev newBufferWithLength:n * 4 options:0],
                  ok = [dev newBufferWithLength:n * 4 options:0];
    for (NSUInteger i = 0; i < n; i++) ((uint32_t *)a.contents)[i] = (i & 1) ? 0x7fc00001u : 0x80000000u;
    run(lib, @"cas_bits", @[a, seen, ok], n);
    for (NSUInteger i = 0; i < n; i++) {
      uint32_t want_a = (i & 1) ? 0x40200000u : 0x80000000u, got_a = ((uint32_t *)a.contents)[i];
      uint32_t want_ok = (i & 1) ? 1 : 0, got_ok = ((uint32_t *)ok.contents)[i];
      uint32_t want_seen = (i & 1) ? 0x7fc00001u : 0x80000000u, got_seen = ((uint32_t *)seen.contents)[i];
      if (got_a != want_a || got_ok != want_ok || got_seen != want_seen) {
        if (bad < 6) printf("cas_bits[%lu]: memory %08x ok %u expected %08x\n", (unsigned long)i, got_a, got_ok, got_seen);
        bad++;
      }
    }
    printf("cas: %d result(s) differ from MSL's\n", bad);
    return bad ? 1 : 0;
  }
}
