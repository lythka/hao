// Host probe for useHeap(s) on a compute encoder whose own Metal has only the abstract stub (tests/test_placement_heap.py):
// a class placed like the HD 4000 driver's compute encoder (a direct subclass of the framework's
// MTLIOAccelComputeCommandEncoder, whose useHeap: and useHeaps:count: are doesNotRecognizeSelector: in MetalOld and in
// 27's Metal), hooked by agb_placement_install. A real heap must be a no-op there, an emulated heap useResources.
// Linked against libargbuf; with "raw" the hooks are not installed (27's stub answers). Prints "name value" lines.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#import <dlfcn.h>
#import <objc/runtime.h>
static void logf_(const char *fmt, ...) { va_list a; va_start(a, fmt); vfprintf(stderr, fmt, a); va_end(a); fputc('\n', stderr); }
#define P(name, fmt, ...) printf("%s " fmt "\n", name, ##__VA_ARGS__)
@interface MTLIOAccelComputeCommandEncoder : NSObject @end
@interface FakeIGAccelComputeCommandEncoder : MTLIOAccelComputeCommandEncoder @end
static NSUInteger gUsed;
@implementation FakeIGAccelComputeCommandEncoder
- (void)useResources:(const id<MTLResource> [])r count:(NSUInteger)n usage:(MTLResourceUsage)u { gUsed += n; }
@end
static NSString *attempt(void (^b)(void)) {
    @try { b(); return @"ok"; } @catch (NSException *e) { return [@"raised " stringByAppendingString:e.name]; }
}
int main(int argc, char **argv) { @autoreleasepool {
    id<MTLDevice> d = MTLCreateSystemDefaultDevice(); id<MTLCommandQueue> q = [d newCommandQueue];
    id<MTLCommandBuffer> c0 = [q commandBuffer];
    MTLRenderPassDescriptor *rp0 = [MTLRenderPassDescriptor new];
    MTLTextureDescriptor *t0 = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA8Unorm width:4 height:4 mipmapped:NO];
    t0.usage = MTLTextureUsageRenderTarget; t0.storageMode = MTLStorageModePrivate; rp0.colorAttachments[0].texture = [d newTextureWithDescriptor:t0];
    id<MTLRenderCommandEncoder> re0 = [c0 renderCommandEncoderWithDescriptor:rp0]; Class rc = [(id)re0 class]; [re0 endEncoding];
    Class fake = FakeIGAccelComputeCommandEncoder.class;
    if (argc < 2 || strcmp(argv[1], "raw")) {
        void (*install)(Class, Class, Class, void (*)(const char *, ...)) = dlsym(RTLD_DEFAULT, "agb_placement_install");
        P("libargbuf", "%s", install ? "loaded" : "absent");
        if (install) install([(id)d class], rc, fake, logf_);
    }
    MTLHeapDescriptor *ad = [MTLHeapDescriptor new]; ad.size = 1 << 20; ad.storageMode = MTLStorageModePrivate;
    id<MTLHeap> real = [d newHeapWithDescriptor:ad];
    MTLHeapDescriptor *pd = [MTLHeapDescriptor new]; pd.size = 1 << 20; pd.storageMode = MTLStorageModePrivate; pd.type = MTLHeapTypePlacement;
    id<MTLHeap> placed = [d newHeapWithDescriptor:pd];
    MTLSizeAndAlign sa = [d heapBufferSizeAndAlignWithLength:4096 options:MTLResourceStorageModePrivate];
    id<MTLBuffer> b = [placed newBufferWithLength:4096 options:MTLResourceStorageModePrivate offset:0]; (void)sa;
    P("real_heap", "%s", real && ![NSStringFromClass([(id)real class]) hasPrefix:@"AGB"] ? "yes" : "no");
    P("placement_heap", "%s", NSStringFromClass([(id)placed class]).UTF8String);
    P("placed_buffer", "%s", b ? "yes" : "no");
    id enc = class_createInstance(fake, 0);
    static __unsafe_unretained id<MTLHeap> both[2]; both[0] = real; both[1] = placed;
    P("real_one", "%s", attempt(^{ [enc useHeap:real]; }).UTF8String);
    P("real_many", "%s", attempt(^{ [enc useHeaps:&both[0] count:1]; }).UTF8String);
    P("used_after_real", "%lu", (unsigned long)gUsed);
    P("emulated_one", "%s", attempt(^{ [enc useHeap:placed]; }).UTF8String);
    P("mixed_many", "%s", attempt(^{ [enc useHeaps:both count:2]; }).UTF8String);
    P("used_after_emulated", "%lu", (unsigned long)gUsed);
    [c0 commit];
} return 0; }
