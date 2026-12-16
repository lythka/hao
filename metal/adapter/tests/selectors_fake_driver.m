// A stand-in for OCLP's HD 4000 driver image (tests/test_selectors.py): classes named and placed like the driver's
// (each a direct subclass of the 27 base class the real one subclasses), built into
// AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/ (or another importer's bundle folder) and loaded under Rosetta into a process whose Metal is the host's own
// x86_64 27 Metal. Each class answers the Metal 306 selectors the shim forwards to and records the call in fake_log.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <objc/message.h>
#include <stdarg.h>
#include <stdio.h>

__attribute__((visibility("default"))) char fake_log[16384];
static void rec(const char *fmt, ...) {
  size_t n = strlen(fake_log);
  va_list a; va_start(a, fmt);
  vsnprintf(fake_log + n, sizeof fake_log - n, fmt, a);
  va_end(a);
  n = strlen(fake_log);
  if (n + 1 < sizeof fake_log) { fake_log[n] = '\n'; fake_log[n + 1] = 0; }
}

// 27's base classes (exported by Metal; the SDK's Metal.tbd lists them)
@interface MTLIOAccelDevice : NSObject - (id)initWithAcceleratorPort:(unsigned int)port; @end
@interface MTLIOAccelCommandQueue : NSObject @end
@interface MTLIOAccelCommandBuffer : NSObject @end
@interface MTLIOAccelRenderCommandEncoder : NSObject @end
@interface MTLIOAccelComputeCommandEncoder : NSObject @end
@interface MTLIOAccelBlitCommandEncoder : NSObject @end
@interface MTLIOAccelParallelRenderCommandEncoder : NSObject @end
@interface MTLIOAccelTexture : NSObject @end
@interface MTLIOAccelBuffer : NSObject @end
@interface MTLIOAccelHeap : NSObject @end
@interface _MTLComputePipelineState : NSObject @end
@interface _MTLRenderPipelineState : NSObject @end
@interface _MTLDepthStencilState : NSObject @end
@interface _MTLSamplerState : NSObject @end

@interface FakeIGAccelBuffer : MTLIOAccelBuffer { void *_bytes; NSUInteger _length; }
- (id)initWithLength:(NSUInteger)l;
@end
@interface FakeIGAccelDevice : MTLIOAccelDevice @end
@implementation FakeIGAccelDevice
- (id)initWithAcceleratorPort:(unsigned int)port {
  rec("driver init port=%u", port);
  id s = [super initWithAcceleratorPort:port];
  rec("driver init super=%s", s ? "object" : "nil");
  return s;
}
- (void)dealloc { rec("driver dealloc"); [super dealloc]; }
- (id)newTextureWithDescriptor:(id)d iosurface:(void *)s plane:(NSUInteger)p { rec("newTextureWithDescriptor:iosurface:plane: %p %lu", s, (unsigned long)p); return nil; }
- (MTLSize)sparseTileSizeWithTextureType:(NSUInteger)t pixelFormat:(NSUInteger)f sampleCount:(NSUInteger)c {
  rec("sparseTileSizeWithTextureType:pixelFormat:sampleCount: %lu %lu %lu", (unsigned long)t, (unsigned long)f, (unsigned long)c);
  return (MTLSize){11, 22, 33};
}
// a buffer only with FAKE_BUFFERS=1 (tests/fnptr_shim_probe.m; =nocontents: a buffer whose contents are NULL)
- (id)newBufferWithLength:(NSUInteger)l options:(NSUInteger)o {
  rec("newBufferWithLength:options: %lu %lu", (unsigned long)l, (unsigned long)o);
  const char *e = getenv("FAKE_BUFFERS");
  if (!e) return nil;
  return [[FakeIGAccelBuffer alloc] initWithLength:(strcmp(e, "nocontents") ? l : 0)];
}
- (long)llvmVersion { const char *e = getenv("FAKE_LLVM"); return e ? atol(e) : 0; }
// capabilities: none unless FAKE_CAPABLE=1 (then ray tracing and sparse textures, and the driver's own size answers)
static BOOL capable(void) { const char *e = getenv("FAKE_CAPABLE"); return e && !strcmp(e, "1"); }
- (BOOL)supportsRaytracing { return capable(); }
- (BOOL)supportsSparseTextures { return capable(); }
- (BOOL)supportsDynamicLibraries { return NO; }
- (NSArray *)counterSets { return nil; }
- (MTLAccelerationStructureSizes)accelerationStructureSizesWithDescriptor:(id)d { rec("accelerationStructureSizesWithDescriptor:"); return (MTLAccelerationStructureSizes){1, 2, 3}; }
- (MTLSizeAndAlign)heapAccelerationStructureSizeAndAlignWithSize:(NSUInteger)size { rec("heapAccelerationStructureSizeAndAlignWithSize: %lu", (unsigned long)size); return (MTLSizeAndAlign){size, 256}; }
- (NSUInteger)sparseTileSizeInBytes { rec("sparseTileSizeInBytes"); return 65536; }
- (BOOL)supportsCounterSampling:(MTLCounterSamplingPoint)p { rec("supportsCounterSampling: %lu", (unsigned long)p); return YES; }
@end

@interface FakeIGAccelCommandQueue : MTLIOAccelCommandQueue @end
@implementation FakeIGAccelCommandQueue @end
@interface FakeIGAccelCommandBuffer : MTLIOAccelCommandBuffer @end
@implementation FakeIGAccelCommandBuffer
- (void)commit { rec("commit"); }
@end

@interface FakeIGAccelRenderCommandEncoder : MTLIOAccelRenderCommandEncoder @end
@implementation FakeIGAccelRenderCommandEncoder
- (void)setVertexBuffer:(id)b offset:(NSUInteger)o atIndex:(NSUInteger)i { rec("setVertexBuffer:offset:atIndex: %lu %lu", (unsigned long)o, (unsigned long)i); }
- (void)setVertexBuffers:(const id *)b offsets:(const NSUInteger *)o withRange:(NSRange)r { rec("setVertexBuffers:offsets:withRange: %lu %lu %lu", (unsigned long)o[0], (unsigned long)r.location, (unsigned long)r.length); }
- (void)setVertexBufferOffset:(NSUInteger)o atIndex:(NSUInteger)i { rec("setVertexBufferOffset:atIndex: %lu %lu", (unsigned long)o, (unsigned long)i); }
- (void)setVertexBytes:(const void *)b length:(NSUInteger)l atIndex:(NSUInteger)i { rec("setVertexBytes:length:atIndex: %lu %lu", (unsigned long)l, (unsigned long)i); }
// the driver's own answer: never replaced
- (void)useResidencySet:(id)s { rec("driver useResidencySet:"); }
@end
@interface FakeIGAccelRenderCommandEncoderSub : FakeIGAccelRenderCommandEncoder @end
@implementation FakeIGAccelRenderCommandEncoderSub @end

@interface FakeIGAccelComputeCommandEncoder : MTLIOAccelComputeCommandEncoder @end
@implementation FakeIGAccelComputeCommandEncoder
- (void)setBuffer:(id)b offset:(NSUInteger)o atIndex:(NSUInteger)i { rec("setBuffer:offset:atIndex: %lu %lu", (unsigned long)o, (unsigned long)i); }
- (void)setBuffers:(const id *)b offsets:(const NSUInteger *)o withRange:(NSRange)r { rec("setBuffers:offsets:withRange: %lu %lu %lu", (unsigned long)o[0], (unsigned long)r.location, (unsigned long)r.length); }
- (void)setBufferOffset:(NSUInteger)o atIndex:(NSUInteger)i { rec("setBufferOffset:atIndex: %lu %lu", (unsigned long)o, (unsigned long)i); }
- (void)setBytes:(const void *)b length:(NSUInteger)l atIndex:(NSUInteger)i { rec("setBytes:length:atIndex: %lu %lu", (unsigned long)l, (unsigned long)i); }
@end
// a second compute encoder class: the probe gives it a useHeap: of its own before the attach (as libargbuf does)
@interface FakeIGAccelComputeCommandEncoder2 : MTLIOAccelComputeCommandEncoder @end
@implementation FakeIGAccelComputeCommandEncoder2 @end

@interface FakeIGAccelBlitCommandEncoder : MTLIOAccelBlitCommandEncoder @end
@implementation FakeIGAccelBlitCommandEncoder @end
@interface FakeIGAccelParallelRenderCommandEncoder : MTLIOAccelParallelRenderCommandEncoder @end
@implementation FakeIGAccelParallelRenderCommandEncoder @end

@interface FakeIGAccelTexture : MTLIOAccelTexture @end
@implementation FakeIGAccelTexture
- (NSUInteger)mipmapLevelCount { return 5; }
- (id)newTextureViewWithPixelFormat:(MTLPixelFormat)f textureType:(MTLTextureType)t levels:(NSRange)l slices:(NSRange)s {
  rec("newTextureViewWithPixelFormat:textureType:levels:slices: %lu %lu %lu+%lu %lu+%lu", (unsigned long)f, (unsigned long)t,
      (unsigned long)l.location, (unsigned long)l.length, (unsigned long)s.location, (unsigned long)s.length);
  return nil;
}
- (id)newTextureViewWithPixelFormat:(MTLPixelFormat)f textureType:(MTLTextureType)t levels:(NSRange)l slices:(NSRange)s swizzle:(MTLTextureSwizzleChannels)z {
  rec("newTextureViewWithPixelFormat:textureType:levels:slices:swizzle: %lu %lu %lu+%lu %lu+%lu %u%u%u%u", (unsigned long)f,
      (unsigned long)t, (unsigned long)l.location, (unsigned long)l.length, (unsigned long)s.location, (unsigned long)s.length,
      z.red, z.green, z.blue, z.alpha);
  return nil;
}
@end

@implementation FakeIGAccelBuffer
- (id)initWithLength:(NSUInteger)l { _bytes = l ? calloc(1, l) : NULL; _length = l; return self; }
- (void *)contents { return _bytes; }
- (NSUInteger)length { return _length; }
- (uint64_t)gpuAddress { return 0x10000; }
// never initialized by 27's MTLIOAccelBuffer: freed as the NSObject it is
- (void)dealloc {
  rec("buffer dealloc"); free(_bytes);
  struct objc_super s = {self, [NSObject class]};
  ((void (*)(struct objc_super *, SEL))objc_msgSendSuper)(&s, @selector(dealloc));
}
@end
@interface FakeIGAccelHeap : MTLIOAccelHeap @end
@implementation FakeIGAccelHeap @end
// the HD 4000 driver's compute pipeline: its own maximum (1024) from storeCompilerOutput:, its descriptor; the variant
// maps the compiler output (FakeIGFunctionVariant: bytes set by the probe)
@interface FakeIGPipelineDescriptor : NSObject @property NSUInteger maxTotalThreadsPerThreadgroup; @end
@implementation FakeIGPipelineDescriptor @end
@interface FakeIGFunctionVariant : NSObject @property (copy) NSData *output; @end
@implementation FakeIGFunctionVariant
- (const void *)getCompilerOutputData { return self.output.bytes; }
- (unsigned long)getCompilerOutputSize { return self.output.length; }
@end
@interface FakeIGComputePipelineState : _MTLComputePipelineState { NSUInteger _max; } @property (strong) id descriptor; @property (strong) id device; @end
@implementation FakeIGComputePipelineState
- (void)storeCompilerOutput:(id)variant { rec("storeCompilerOutput:"); _max = 1024; }
- (NSUInteger)maxTotalThreadsPerThreadgroup { return _max; }
@end
@interface FakeIGRenderPipelineState : _MTLRenderPipelineState @end
@implementation FakeIGRenderPipelineState @end
@interface FakeIGDepthStencilState : _MTLDepthStencilState @end
@implementation FakeIGDepthStencilState @end
// no table entry: nothing is added
@interface FakeIGSamplerState : _MTLSamplerState @end
@implementation FakeIGSamplerState @end
