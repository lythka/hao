// Runs tests/air/fnptr.metal's kernels on this Mac's GPU (test_fnptr.py) and checks, thread by thread, that the
// function each thread reaches through a table, a taken address or a linked name is the one it chose. Compute only.
//   fnptr_gpu lowered LIB          LIB: the kernels as the compiler stand-in lowered them (src/fnptr.c: every table a
//                                  buffer of u32, [0] its size, [1 + i] entry i's function index; the indices of the
//                                  requests' visible list: twice 1, add_one 2, neg 3, iadd 4, store3 5)
//   fnptr_gpu native KLIB FLIB     27's own function pointers (the control): KLIB the kernels, FLIB the functions;
//                                  pipelines link FLIB's functions (MTLLinkedFunctions), tables hold function handles
// Prints one line per check and exits 0 when every thread got its function's result. A null entry: the lowering's
// dispatcher returns 0; calling one is undefined in Metal, so the control skips those threads.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
static id<MTLDevice> dev; static id<MTLCommandQueue> q; static int lowered, failures;
static id<MTLLibrary> klib, flib;
static NSArray<NSString *> *kVisible;   // the requests' visible list, in index order
enum { N = 64 };

static id<MTLComputePipelineState> pipeline(NSString *kernel) {
  NSError *e = nil;
  id<MTLFunction> f = [klib newFunctionWithName:kernel];
  if (!f) { fprintf(stderr, "no %s\n", kernel.UTF8String); exit(2); }
  if (lowered) {
    id<MTLComputePipelineState> p = [dev newComputePipelineStateWithFunction:f error:&e];
    if (!p) { fprintf(stderr, "%s: %s\n", kernel.UTF8String, e.description.UTF8String); exit(2); }
    return p;
  }
  MTLComputePipelineDescriptor *d = [MTLComputePipelineDescriptor new];
  MTLLinkedFunctions *lf = [MTLLinkedFunctions new];
  NSMutableArray *fs = [NSMutableArray array];
  for (NSString *n in kVisible) [fs addObject:[flib newFunctionWithName:n]];
  lf.functions = fs;
  lf.privateFunctions = @[[flib newFunctionWithName:@"priv_fn"], [flib newFunctionWithName:@"stp_fn"]];
  d.computeFunction = f; d.linkedFunctions = lf;
  id<MTLComputePipelineState> p = [dev newComputePipelineStateWithDescriptor:d options:0 reflection:nil error:&e];
  if (!p) { fprintf(stderr, "%s: %s\n", kernel.UTF8String, e.description.UTF8String); exit(2); }
  return p;
}
// A table of ENTRIES (function names, @"" for none) for pipeline P: the lowering's buffer, or 27's table
static id table(id<MTLComputePipelineState> p, NSArray<NSString *> *entries) {
  if (lowered) {
    id<MTLBuffer> b = [dev newBufferWithLength:4 * (1 + entries.count) options:MTLResourceStorageModeShared];
    uint32_t *w = b.contents; w[0] = (uint32_t)entries.count;
    for (NSUInteger k = 0; k < entries.count; k++) {
      NSUInteger at = [kVisible indexOfObject:entries[k]];
      w[1 + k] = at == NSNotFound ? 0 : (uint32_t)at + 1;
    }
    return b;
  }
  MTLVisibleFunctionTableDescriptor *d = [MTLVisibleFunctionTableDescriptor new]; d.functionCount = entries.count;
  id<MTLVisibleFunctionTable> t = [p newVisibleFunctionTableWithDescriptor:d];
  for (NSUInteger k = 0; k < entries.count; k++)
    if (entries[k].length) [t setFunction:[p functionHandleWithFunction:[flib newFunctionWithName:entries[k]]] atIndex:k];
  return t;
}
static void bind_table(id<MTLComputeCommandEncoder> ce, id t, NSUInteger index) {
  if (lowered || !t) [ce setBuffer:t offset:0 atIndex:index];
  else [ce setVisibleFunctionTable:t atBufferIndex:index];
}
// Runs KERNEL over N threads: a[i] = i, sel[i] = i; TABLES[k] at buffer index TABLE_AT[k]. Returns a (N floats).
static const float *run(NSString *kernel, id<MTLComputePipelineState> p, NSArray *tables, const NSUInteger *table_at) {
  id<MTLBuffer> a = [dev newBufferWithLength:4 * N options:MTLResourceStorageModeShared];
  id<MTLBuffer> s = [dev newBufferWithLength:4 * N options:MTLResourceStorageModeShared];
  for (int i = 0; i < N; i++) { ((float *)a.contents)[i] = (float)i; ((uint32_t *)s.contents)[i] = (uint32_t)i; }
  id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLComputeCommandEncoder> ce = [cb computeCommandEncoder];
  [ce setComputePipelineState:p];
  [ce setBuffer:a offset:0 atIndex:0]; [ce setBuffer:s offset:0 atIndex:2];
  for (NSUInteger k = 0; k < tables.count; k++) bind_table(ce, tables[k] == (id)NSNull.null ? nil : tables[k], table_at[k]);
  if (!lowered) for (id t in tables) if (t != (id)NSNull.null) [ce useResource:t usage:MTLResourceUsageRead];
  [ce dispatchThreads:MTLSizeMake(N, 1, 1) threadsPerThreadgroup:MTLSizeMake(32, 1, 1)];
  [ce endEncoding]; [cb commit]; [cb waitUntilCompleted];
  if (cb.status != MTLCommandBufferStatusCompleted) { fprintf(stderr, "%s: command buffer %ld\n", kernel.UTF8String, (long)cb.status); exit(2); }
  return a.contents;
}
// WANT(i) for every thread; NAN: not checked here
static void check(const char *what, const float *got, float (^want)(int)) {
  int bad = 0, checked = 0, first = -1;
  for (int i = 0; i < N; i++) {
    float w = want(i);
    if (isnan(w)) continue;
    checked++;
    if (got[i] != w) { if (first < 0) first = i; bad++; }
  }
  printf("[fnptr] %s %s checked=%d bad=%d", what, bad ? "FAIL" : "PASS", checked, bad);
  if (first >= 0) printf(" first=%d got=%g want=%g", first, got[first], want(first));
  printf("\n");
  failures += bad != 0;
}

int main(int argc, char **argv) {
  @autoreleasepool {
    if (argc < 3) return 2;
    lowered = !strcmp(argv[1], "lowered");
    if (!lowered && (strcmp(argv[1], "native") || argc != 4)) return 2;
    dev = MTLCreateSystemDefaultDevice(); q = [dev newCommandQueue];
    kVisible = @[@"twice", @"add_one", @"neg", @"iadd", @"store3"];
    NSError *e = nil;
    klib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
    if (!lowered) flib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[3])] error:&e];
    if (!klib || (!lowered && !flib)) { fprintf(stderr, "library: %s\n", e.description.UTF8String); return 2; }
    int nul = lowered;  // a null entry is checked only for the lowering (0)
    {
      id<MTLComputePipelineState> p = pipeline(@"k_table");
      NSUInteger at[] = {1};
      const float *a = run(@"k_table", p, @[table(p, @[@"twice", @"add_one", @"neg", @"", @"twice"])], at);
      check("table", a, ^float(int i) { int s = i % 64; return s >= 5 ? -1.0f : s == 0 || s == 4 ? 2.0f * i : s == 1 ? i + 1.0f : s == 2 ? -(float)i : nul ? 0.0f : NAN; });
    }
    {
      id<MTLComputePipelineState> p = pipeline(@"k_isnull");
      NSUInteger at[] = {1};
      check("size", run(@"k_isnull", p, @[table(p, @[@"twice", @"add_one", @"neg", @"", @"twice"])], at), ^float(int i) { (void)i; return 5.0f; });
      check("null-table", run(@"k_isnull", p, @[NSNull.null], at), ^float(int i) { (void)i; return -2.0f; });
    }
    {
      id<MTLComputePipelineState> p = pipeline(@"k_addr");
      check("address", run(@"k_addr", p, @[], NULL), ^float(int i) { int s = i % 3; return s == 0 ? i + 1.0f : s == 1 ? 2.0f * i : -(float)i; });
    }
    {
      id<MTLComputePipelineState> p = pipeline(@"k_void");
      NSUInteger at[] = {1};
      check("void", run(@"k_void", p, @[table(p, @[@"store3"])], at), ^float(int i) { return 3.0f * i; });
    }
    {
      id<MTLComputePipelineState> p = pipeline(@"k_direct");
      check("private", run(@"k_direct", p, @[], NULL), ^float(int i) { return 5.0f * i + 1.0f; });
    }
    {  // a private function whose parameter points to another version of a struct than the kernel's
      id<MTLComputePipelineState> p = pipeline(@"k_stp");
      check("struct-versions", run(@"k_stp", p, @[], NULL), ^float(int i) { return 4.0f * i + 2.0f; });
    }
    {
      id<MTLComputePipelineState> p = pipeline(@"k_mixed");
      NSUInteger at[] = {1, 3};
      const float *a = run(@"k_mixed", p, @[table(p, @[@"add_one", @"twice"]), table(p, @[@"iadd"])], at);
      check("two-types", a, ^float(int i) { return (i % 2 ? 2.0f * i : i + 1.0f) + (float)(i + 100); });
    }
    printf("[fnptr] %s: %d failing check(s)\n", lowered ? "lowered" : "native", failures);
    return failures ? 1 : 0;
  }
}
