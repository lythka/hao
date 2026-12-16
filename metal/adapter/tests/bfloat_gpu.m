// Runs tests/air/bfloat.metal's kernels from two metallibs (27's own and airpass.c's translation) on this Mac's GPU
// with the same inputs and compares the outputs bit for bit (a NaN matches any NaN). Compute only.
//   bfloat_gpu A.metallib B.metallib [--fast]   exit 0 when every output matches; --fast (a fast-math build, where 27's
//   compiler may contract bf_fma's multiply and add into one rounding, and the translation rounds twice): bf_fma's
//   differences are counted, not failed
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <math.h>
static id<MTLDevice> dev; static id<MTLCommandQueue> q;
static int isnan16(uint16_t v) { return (v & 0x7fff) > 0x7f80; }
static uint32_t rng = 12345;
static uint32_t next(void) { rng = rng * 1664525u + 1013904223u; return rng >> 8; }
typedef struct { const char *name; size_t n; size_t in[6], out[6]; int nin, nout; size_t outel[6]; } kcase;
static void run(id<MTLLibrary> lib, const char *name, NSArray<id<MTLBuffer>> *bufs, size_t threads, size_t tg) {
  NSError *e = nil;
  id<MTLFunction> f = [lib newFunctionWithName:@(name)];
  id<MTLComputePipelineState> p = [dev newComputePipelineStateWithFunction:f error:&e];
  if (!p) { fprintf(stderr, "%s: %s\n", name, e.description.UTF8String); exit(2); }
  id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLComputeCommandEncoder> ce = [cb computeCommandEncoder];
  [ce setComputePipelineState:p];
  for (NSUInteger k = 0; k < bufs.count; k++) [ce setBuffer:bufs[k] offset:0 atIndex:k];
  [ce dispatchThreads:MTLSizeMake(threads, 1, 1) threadsPerThreadgroup:MTLSizeMake(tg, 1, 1)];
  [ce endEncoding]; [cb commit]; [cb waitUntilCompleted];
}
int main(int argc, char **argv) {
  @autoreleasepool {
    if (argc != 3 && argc != 4) return 2;
    int fast = argc == 4 && !strcmp(argv[3], "--fast");
    dev = MTLCreateSystemDefaultDevice();
    if (!dev) return 3;
    q = [dev newCommandQueue];
    NSError *e = nil;
    id<MTLLibrary> la = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[1])] error:&e];
    id<MTLLibrary> lb = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
    if (!la || !lb) { fprintf(stderr, "library: %s\n", e.description.UTF8String); return 2; }
    const size_t N = 65536;
    // inputs: every bfloat bit pattern; a second set shuffled; integers; halves
    NSMutableData *in0 = [NSMutableData dataWithLength:N * 2], *in1 = [NSMutableData dataWithLength:N * 2];
    NSMutableData *in3 = [NSMutableData dataWithLength:N * 3 * 2], *ints = [NSMutableData dataWithLength:N * 4], *halves = [NSMutableData dataWithLength:N * 2];
    uint16_t *a = in0.mutableBytes, *b = in1.mutableBytes, *c = in3.mutableBytes, *h = halves.mutableBytes; int32_t *ni = ints.mutableBytes;
    for (size_t i = 0; i < N; i++) { a[i] = (uint16_t)i; b[i] = (uint16_t)next(); h[i] = (uint16_t)i; ni[i] = (int32_t)(next() ^ (next() << 8)) >> (i % 31); }
    for (size_t i = 0; i < 3 * N; i++) c[i] = (uint16_t)next();
    struct { const char *k; size_t threads, tg; NSArray *ins; size_t outs[5]; } cases[] = {
      {"bf_unary", N, 64, @[in0], {N * 2, N * 4}},
      {"bf_binary", N, 64, @[in0, in1], {N * 8, N * 4}},
      {"bf_fma", N, 64, @[in3], {N * 2}},
      {"bf_vector", N / 4, 64, @[in0], {N * 2, N * 4}},
      {"bf_convert", N, 64, @[ints, halves], {N * 4, N * 4, N * 2}},
      {"bf_threadgroup", N, 64, @[in1], {N * 2}},
    };
    int bad = 0;
    for (size_t k = 0; k < sizeof cases / sizeof *cases; k++) {
      NSMutableArray *ba = [NSMutableArray array], *bb = [NSMutableArray array];
      for (NSData *d in cases[k].ins) { [ba addObject:[dev newBufferWithBytes:d.bytes length:d.length options:0]]; [bb addObject:[dev newBufferWithBytes:d.bytes length:d.length options:0]]; }
      size_t first = ba.count, nout = 0;
      for (int j = 0; j < 5 && cases[k].outs[j]; j++, nout++) {
        [ba addObject:[dev newBufferWithLength:cases[k].outs[j] options:0]]; [bb addObject:[dev newBufferWithLength:cases[k].outs[j] options:0]];
        memset([ba.lastObject contents], 0xa5, cases[k].outs[j]); memset([bb.lastObject contents], 0xa5, cases[k].outs[j]);
      }
      run(la, cases[k].k, ba, cases[k].threads, cases[k].tg);
      run(lb, cases[k].k, bb, cases[k].threads, cases[k].tg);
      size_t diff = 0, total = 0;
      for (size_t j = 0; j < nout; j++) {
        const uint16_t *x = [ba[first + j] contents], *y = [bb[first + j] contents];
        size_t n16 = cases[k].outs[j] / 2;
        for (size_t i = 0; i < n16; i++, total++)
          if (x[i] != y[i] && !(isnan16(x[i]) && isnan16(y[i]))) {
            if (diff < 4) fprintf(stderr, "%s out%zu[%zu]: %04x vs %04x\n", cases[k].k, j, i, x[i], y[i]);
            diff++;
          }
      }
      printf("%s: %zu of %zu 16-bit words differ\n", cases[k].k, diff, total);
      bad += diff != 0 && !(fast && !strcmp(cases[k].k, "bf_fma"));
    }
    return bad ? 1 : 0;
  }
}
