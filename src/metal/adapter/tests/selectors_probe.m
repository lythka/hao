// selectors_probe SHIM FAKE_DRIVER (tests/test_selectors.py; x86_64 under Rosetta): loads the installed shim (which
// refuses this process's Metal, the host's own, and does nothing by itself) and the fake driver image, then calls
// hao_selectors_install with the host's Metal as 27's Metal, makes a device of the fake driver (the attach), and calls
// every selector of the table on the fake driver's objects. Prints one JSON object.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <objc/message.h>
#include <objc/runtime.h>
#include <string.h>

static NSMutableDictionary *R;
static const void *gMetal;
static char *flog;

static const void *metal_header(void) {
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const char *n = _dyld_get_image_name(i);
    size_t l = strlen(n), k = strlen("/Metal.framework/Versions/A/Metal");
    if (l >= k && !strcmp(n + l - k, "/Metal.framework/Versions/A/Metal")) return _dyld_get_image_header(i);
  }
  return NULL;
}
static NSString *where(Class c, const char *sel) {
  Method m = class_getInstanceMethod(c, sel_registerName(sel));
  if (!m) return @"missing";
  Dl_info i;
  if (!dladdr((const void *)method_getImplementation(m), &i)) return @"other";   // a block trampoline
  if (i.dli_fbase == gMetal) return @"metal";
  NSString *p = @(i.dli_fname);
  if ([p containsString:@"FakeGraphicsMTLDriver"]) return @"driver";
  if ([p containsString:@"shim"]) return @"shim";
  return @"other";
}
static NSString *takeLog(void) { NSString *s = @(flog); flog[0] = 0; return s; }
// a call that may raise (27's abstract stubs call doesNotRecognizeSelector:)
static NSString *attempt(void (^b)(void)) {
  @try { b(); return @"ok"; } @catch (NSException *e) { return [@"raised " stringByAppendingString:e.name]; }
}
#define CLS(n) objc_getClass(#n)
#define OBJ(n) class_createInstance(CLS(n), 0)
#define SEND(T, o, s, ...) ((T (*)(id, SEL, ...))objc_msgSend)(o, sel_registerName(s), ##__VA_ARGS__)

static __unsafe_unretained id sets[2];
static NSUInteger offs[2] = {64, 128}, stat[2] = {MTLAttributeStrideStatic, MTLAttributeStrideStatic}, dyn[2] = {16, 16};

static NSDictionary *errInfo(NSError *e) { return e ? @{@"domain": e.domain, @"code": @(e.code)} : (id)[NSNull null]; }

int main(int argc, char **argv) {
  @autoreleasepool {
    R = [NSMutableDictionary new];
    void *shim = dlopen(argv[1], RTLD_NOW);
    void *drv = dlopen(argv[2], RTLD_NOW);
    if (!shim || !drv) { fprintf(stderr, "dlopen: %s\n", dlerror()); return 2; }
    gMetal = metal_header();
    flog = dlsym(drv, "fake_log");
    int (*install)(const void *, void (*)(const char *, ...)) = dlsym(shim, "hao_selectors_install");
    unsigned (*attach)(const char *, const void *) = dlsym(shim, "hao_selectors_attach_image");
    Dl_info di; dladdr(dlsym(drv, "fake_log"), &di);
    const char *drvpath = di.dli_fname;

    NSArray *checks = @[@[@"FakeIGAccelCommandQueue", @"addResidencySet:"], @[@"FakeIGAccelCommandBuffer", @"useResidencySet:"],
                        @[@"FakeIGAccelComputeCommandEncoder", @"useHeap:"], @[@"FakeIGAccelComputeCommandEncoder", @"setBuffer:offset:attributeStride:atIndex:"],
                        @[@"FakeIGAccelRenderCommandEncoder", @"setDepthTestMinBound:maxBound:"], @[@"FakeIGAccelTexture", @"newTextureViewWithDescriptor:"],
                        @[@"FakeIGAccelBuffer", @"sparseBufferTier"], @[@"FakeIGAccelDevice", @"newBufferWithDescriptor:"],
                        @[@"FakeIGAccelParallelRenderCommandEncoder", @"barrierAfterQueueStages:beforeStages:"],
                        @[@"FakeIGAccelDevice", @"targetDeviceArchitecture"], @[@"FakeIGAccelDevice", @"lookupRecompiledBinaryArchive:"],
                        @[@"FakeIGAccelDevice", @"recordBinaryArchiveUsage:"],
                        @[@"FakeIGComputePipelineState", @"forwardProgressUsage"]];
    NSMutableDictionary *before = [NSMutableDictionary new];
    for (NSArray *c in checks) before[[c componentsJoinedByString:@" "]] = where(objc_getClass([c[0] UTF8String]), [c[1] UTF8String]);
    R[@"before"] = before;
    R[@"before_call"] = attempt(^{ SEND(void, OBJ(FakeIGAccelCommandQueue), "addResidencySet:", nil); });

    // another image's answer (libargbuf's useHeap: hook) on the second compute class, before the attach
    class_addMethod(CLS(FakeIGAccelComputeCommandEncoder2), sel_registerName("useHeap:"),
                    imp_implementationWithBlock(^(id s, id h) { (void)s; (void)h; }), "v@:@");
    unsigned dsMethods = 0; free(class_copyMethodList(CLS(FakeIGDepthStencilState), &dsMethods));

    R[@"install"] = @(install(gMetal, NULL));
    flog[0] = 0;
    id dev = [CLS(FakeIGAccelDevice) alloc];
    R[@"device_init"] = attempt(^{ (void)SEND(id, dev, "initWithAcceleratorPort:", 0u); });
    R[@"driver_init_ran"] = @([takeLog() containsString:@"driver init port=0"]);
    if ([R[@"install"] intValue]) R[@"again"] = @(attach(drvpath, gMetal));   // a second attach adds nothing

    NSMutableDictionary *after = [NSMutableDictionary new];
    for (NSArray *c in checks) after[[c componentsJoinedByString:@" "]] = where(objc_getClass([c[0] UTF8String]), [c[1] UTF8String]);
    after[@"FakeIGAccelRenderCommandEncoder useResidencySet:"] = where(CLS(FakeIGAccelRenderCommandEncoder), "useResidencySet:");
    after[@"FakeIGAccelComputeCommandEncoder2 useHeap:"] = where(CLS(FakeIGAccelComputeCommandEncoder2), "useHeap:");
    after[@"FakeIGAccelComputeCommandEncoder2 useHeaps:count:"] = where(CLS(FakeIGAccelComputeCommandEncoder2), "useHeaps:count:");
    unsigned subMethods = 0; free(class_copyMethodList(CLS(FakeIGAccelRenderCommandEncoderSub), &subMethods));
    unsigned dsAfter = 0; free(class_copyMethodList(CLS(FakeIGDepthStencilState), &dsAfter));
    R[@"after"] = after;
    R[@"subclass_methods"] = @(subMethods);
    R[@"depth_stencil_unchanged"] = @(dsAfter == dsMethods);
    R[@"subclass_answers"] = where(CLS(FakeIGAccelRenderCommandEncoderSub), "setVertexBuffer:offset:attributeStride:atIndex:");

    NSMutableDictionary *calls = [NSMutableDictionary new];
    id q = OBJ(FakeIGAccelCommandQueue), cb = OBJ(FakeIGAccelCommandBuffer), re = OBJ(FakeIGAccelRenderCommandEncoder);
    id ce = OBJ(FakeIGAccelComputeCommandEncoder), bl = OBJ(FakeIGAccelBlitCommandEncoder), pe = OBJ(FakeIGAccelParallelRenderCommandEncoder);
    id tx = OBJ(FakeIGAccelTexture), bf = OBJ(FakeIGAccelBuffer), ps = OBJ(FakeIGComputePipelineState), d = OBJ(FakeIGAccelDevice);
    calls[@"queue residency"] = attempt(^{
      SEND(void, q, "addResidencySet:", nil); SEND(void, q, "addResidencySets:count:", sets, 2);
      SEND(void, q, "removeResidencySet:", nil); SEND(void, q, "removeResidencySets:count:", sets, 2); });
    calls[@"command buffer residency"] = attempt(^{ SEND(void, cb, "useResidencySet:", nil); SEND(void, cb, "useResidencySets:count:", sets, 2); });
    calls[@"encoder residency"] = attempt(^{
      SEND(void, ce, "useResidencySet:", nil); SEND(void, ce, "useResidencySets:count:", sets, 2);
      SEND(void, re, "useResidencySets:count:", sets, 2); SEND(void, bl, "useResidencySet:", nil); });
    calls[@"driver residency kept"] = [NSString stringWithFormat:@"%@ %@", attempt(^{ SEND(void, re, "useResidencySet:", nil); }), takeLog()];
    calls[@"barriers"] = attempt(^{
      for (id e in @[re, ce, bl, pe]) SEND(void, e, "barrierAfterQueueStages:beforeStages:", (NSUInteger)MTLStageAll, (NSUInteger)MTLStageAll); });
    calls[@"compute heaps"] = attempt(^{ SEND(void, ce, "useHeap:", nil); SEND(void, ce, "useHeaps:count:", sets, 2); });
    calls[@"depth bounds"] = attempt(^{
      ((void (*)(id, SEL, float, float))objc_msgSend)(re, sel_registerName("setDepthTestMinBound:maxBound:"), 0.0f, 1.0f);
      ((void (*)(id, SEL, float, float))objc_msgSend)(re, sel_registerName("setDepthTestMinBound:maxBound:"), 0.25f, 0.75f); });
    takeLog();
    calls[@"vertex stride"] = [NSString stringWithFormat:@"%@\n%@", attempt(^{
      SEND(void, re, "setVertexBuffer:offset:attributeStride:atIndex:", nil, (NSUInteger)16, MTLAttributeStrideStatic, (NSUInteger)3);
      SEND(void, re, "setVertexBuffers:offsets:attributeStrides:withRange:", sets, offs, stat, NSMakeRange(1, 2));
      SEND(void, re, "setVertexBufferOffset:attributeStride:atIndex:", (NSUInteger)32, (NSUInteger)24, (NSUInteger)4);
      SEND(void, re, "setVertexBytes:length:attributeStride:atIndex:", "abcd", (NSUInteger)4, MTLAttributeStrideStatic, (NSUInteger)5); }), takeLog()];
    calls[@"compute stride"] = [NSString stringWithFormat:@"%@\n%@", attempt(^{
      SEND(void, ce, "setBuffer:offset:attributeStride:atIndex:", nil, (NSUInteger)16, MTLAttributeStrideStatic, (NSUInteger)3);
      SEND(void, ce, "setBuffers:offsets:attributeStrides:withRange:", sets, offs, dyn, NSMakeRange(1, 2));
      SEND(void, ce, "setBufferOffset:attributeStride:atIndex:", (NSUInteger)32, MTLAttributeStrideStatic, (NSUInteger)4);
      SEND(void, ce, "setBytes:length:attributeStride:atIndex:", "abcd", (NSUInteger)4, MTLAttributeStrideStatic, (NSUInteger)5); }), takeLog()];

    MTLTextureViewDescriptor *vd = [MTLTextureViewDescriptor new];
    vd.pixelFormat = MTLPixelFormatBGRA8Unorm; vd.textureType = MTLTextureType2DArray;
    vd.levelRange = NSMakeRange(1, 2); vd.sliceRange = NSMakeRange(3, 4);
    vd.swizzle = MTLTextureSwizzleChannelsMake(MTLTextureSwizzleBlue, MTLTextureSwizzleGreen, MTLTextureSwizzleRed, MTLTextureSwizzleOne);
    __block id view = @"x";
    calls[@"texture view"] = [NSString stringWithFormat:@"%@ %@\n%@", attempt(^{ view = SEND(id, tx, "newTextureViewWithDescriptor:", vd); }),
                              view ? @"object" : @"nil", takeLog()];
    calls[@"compressed view"] = [NSString stringWithFormat:@"%@\n%@", attempt(^{
      (void)SEND(id, tx, "newCompressedTextureViewWithPixelFormat:textureType:level:slice:", (NSUInteger)80, (NSUInteger)2, (NSUInteger)2, (NSUInteger)1); }), takeLog()];
    __block long tier = -1, btier = -1; __block NSUInteger first = 99, tail = 99, fpu = 99;
    calls[@"texture queries"] = attempt(^{
      tier = SEND(long, tx, "sparseTextureTier"); first = SEND(NSUInteger, tx, "firstMipmapInTail"); tail = SEND(NSUInteger, tx, "tailSizeInBytes"); });
    R[@"texture"] = @{@"sparseTextureTier": @(tier), @"firstMipmapInTail": @(first), @"tailSizeInBytes": @(tail)};
    __block NSError *terr = nil; __block id tensor = @"x";
    calls[@"buffer"] = attempt(^{ btier = SEND(long, bf, "sparseBufferTier"); tensor = SEND(id, bf, "newTensorWithDescriptor:offset:error:", nil, (NSUInteger)0, &terr); });
    R[@"buffer"] = @{@"sparseBufferTier": @(btier), @"tensor": tensor ? @"object" : @"nil", @"error": errInfo(terr)};
    calls[@"pipeline"] = attempt(^{ fpu = SEND(NSUInteger, ps, "forwardProgressUsage"); });
    R[@"forwardProgressUsage"] = @(fpu);

    // device
    NSMutableDictionary *dv = [NSMutableDictionary new];
    __block NSError *e1 = nil, *e2 = nil, *e3 = nil, *e4 = nil;
    __block id o1 = @"x", o2 = @"x", o3 = @"x", o4 = @"x", o5 = @"x", o6 = @"x";
    dv[@"call"] = attempt(^{
      o1 = SEND(id, d, "newResidencySetWithDescriptor:error:", [MTLResidencySetDescriptor new], &e1);
      o2 = SEND(id, d, "copyIOSurfaceSharedTextureProperties:", [MTLTextureDescriptor new]);
      o3 = SEND(id, d, "newLibraryWithGraphs:functions:error:", nil, nil, &e2);
      o4 = SEND(id, d, "newLibraryWithCIFiltersForComputePipeline:imageFilterFunctionInfo:error:", nil, nil, &e3);
      o5 = SEND(id, d, "newLibraryWithGraphsSPI:functions:error:", nil, nil, &e4);
      o6 = SEND(id, d, "newTextureWithDescriptor:iosurface:plane:slice:", nil, (void *)0x1234, (NSUInteger)1, (NSUInteger)2); });
    dv[@"nil"] = @(!o1 && !o2 && !o3 && !o4 && !o5 && !o6);
    dv[@"errors"] = @[errInfo(e1), errInfo(e2), errInfo(e3), errInfo(e4)];
    takeLog();
    dv[@"iosurface slice 0"] = [NSString stringWithFormat:@"%@\n%@", attempt(^{
      (void)SEND(id, d, "newTextureWithDescriptor:iosurface:plane:slice:", nil, (void *)0x1234, (NSUInteger)1, (NSUInteger)0); }), takeLog()];
    __block NSUInteger nils = 0;
    dv[@"nil factories"] = attempt(^{
      nils += !SEND(id, d, "newMotionEstimationPipelineWithDescriptor:", nil);
      nils += !SEND(id, d, "newResourceGroupFromResources:count:", sets, (NSUInteger)2);
      nils += !SEND(id, d, "newIndirectArgumentEncoderWithArguments:", @[]);
      nils += !SEND(id, d, "newBufferWithLength:options:gpuAddress:", (NSUInteger)4, (NSUInteger)0, (uint64_t)0);
      nils += !SEND(id, d, "newBufferWithBytes:length:options:gpuAddress:", "a", (NSUInteger)1, (NSUInteger)0, (uint64_t)0);
      nils += !SEND(id, d, "newBufferWithBytesNoCopy:length:options:gpuAddress:deallocator:", (void *)0, (NSUInteger)0, (NSUInteger)0, (uint64_t)0, nil);
      nils += !SEND(id, d, "newTextureWithBytesNoCopy:length:descriptor:deallocator:", (void *)0, (NSUInteger)0, nil, nil);
      nils += !SEND(id, d, "newTextureLayoutWithDescriptor:isHeapOrBufferBacked:", nil, (BOOL)NO); });
    dv[@"nil factory count"] = @(nils);
    // a descriptor that carries length and options (as the SPI buffer descriptor does)
    Class bd = objc_allocateClassPair([NSObject class], "ProbeBufferDescriptor", 0);
    class_addMethod(bd, sel_registerName("length"), imp_implementationWithBlock(^NSUInteger(id s) { (void)s; return 4096; }), "Q@:");
    class_addMethod(bd, sel_registerName("resourceOptions"), imp_implementationWithBlock(^NSUInteger(id s) { (void)s; return 32; }), "Q@:");
    objc_registerClassPair(bd);
    dv[@"buffer descriptor"] = [NSString stringWithFormat:@"%@\n%@", attempt(^{
      (void)SEND(id, d, "newBufferWithDescriptor:", [bd new]); (void)SEND(id, d, "newBufferWithDescriptor:", [NSObject new]); }), takeLog()];
    __block MTLSize ts = {0, 0, 0}, ts2 = {0, 0, 0};
    dv[@"tile size"] = [NSString stringWithFormat:@"%@\n%@", attempt(^{
      ts = ((MTLSize (*)(id, SEL, NSUInteger, NSUInteger, NSUInteger, NSInteger))objc_msgSend_stret)(d,
          sel_registerName("sparseTileSizeWithTextureType:pixelFormat:sampleCount:sparsePageSize:"), 2, 70, 1, 101);
      ts2 = ((MTLSize (*)(id, SEL, NSInteger, NSUInteger, NSUInteger, NSUInteger))objc_msgSend_stret)(d,
          sel_registerName("tileSizeWithSparsePageSize:textureType:pixelFormat:sampleCount:"), 101, 2, 70, 1); }), takeLog()];
    dv[@"tile sizes"] = @[@[@(ts.width), @(ts.height), @(ts.depth)], @[@(ts2.width), @(ts2.height), @(ts2.depth)]];
    // the architecture of zeros (27's slice-ID assert), one object per process; no recompiled-archive lookup or record
    __block id arch = nil, arch2 = nil, found = @"x";
    __block int cpu = -1, sub = -1, combined = -1; __block unsigned long long driver = 1;
    NSURL *au = [NSURL fileURLWithPath:@"/nonexistent/archive.metallib"];
    dv[@"architecture"] = attempt(^{
      arch = SEND(id, d, "targetDeviceArchitecture"); arch2 = SEND(id, d, "targetDeviceArchitecture");
      cpu = SEND(int, arch, "cpuType"); sub = SEND(int, arch, "subType"); combined = SEND(int, arch, "versionCombined");
      driver = SEND(unsigned long long, arch, "driverVersion");
      found = SEND(id, d, "lookupRecompiledBinaryArchive:", au); SEND(void, d, "recordBinaryArchiveUsage:", au); });
    dv[@"architecture values"] = @[arch ? NSStringFromClass([arch class]) : @"nil", @(arch == arch2), @(cpu), @(sub), @(combined),
                                   @(driver), @(found == nil)];
    R[@"device"] = dv;
    R[@"calls"] = calls;
    printf("%s\n", [[[NSString alloc] initWithData:[NSJSONSerialization dataWithJSONObject:R options:NSJSONWritingSortedKeys error:nil]
                                          encoding:NSUTF8StringEncoding] UTF8String]);
  }
  return 0;
}
