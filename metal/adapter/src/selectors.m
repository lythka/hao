// selectors.m (part of libHaoMetalShim.dylib): the Metal selectors macOS 27.2.1's Metal sends to the objects of OCLP's
// 11.7.10 HD 4000 driver that the driver does not answer, added to the driver's classes with the answer a device
// without the feature gives. 27's base classes answer many of these with an abstract stub (doesNotRecognizeSelector:,
// so respondsToSelector: says YES and the call ends the process) or answer nothing; MetalOld's equivalents are in
// src/shims/metalold-selectors, whose rules this file follows (README "Selectors").
//
// When: the first time 27's -[MTLIOAccelDevice initWithAcceleratorPort:] runs for a device class of a managed driver
// image (shim.c hao_device_admission) that is admitted (the driver's -initWithAcceleratorPort: calls it through
// super), every class of that image is attached, before
// any queue, buffer or encoder of the device exists. dyld tells add-image callbacks about an image before the
// Objective-C runtime has its classes, and the runtime's own load-image callback holds its lock, so neither can add
// methods.
// What: for each class of the driver image whose superclass is outside it, every donor method of every 27 base class
// in its superclass chain (kTable) is added, unless the class already answers the selector with code outside 27's
// Metal (the driver's own method, or another fix such as libargbuf or metalold-selectors): only a missing selector or
// 27's own answer is replaced, and a 27 answer is replaced only for the selectors listed here, each checked against
// 27.2.1's code. HAO_METAL27_SELECTORS=0 turns it off.
#include <CoreFoundation/CoreFoundation.h>
#include <dlfcn.h>
#include <objc/message.h>
#include <objc/runtime.h>
#include <os/log.h>
#include <pthread.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct _NSRange { unsigned long location, length; } HaoRange;            // NSRange
typedef struct { unsigned long width, height, depth; } HaoSize;                  // MTLSize
typedef struct { uint8_t red, green, blue, alpha; } HaoSwizzle;                  // MTLTextureSwizzleChannels
static const unsigned long kStrideStatic = ~0ul;                                 // MTLAttributeStrideStatic
static const long kFeatureUnsupported = 3328;                                    // NSFeatureUnsupportedError

// What the donors forward to: Metal 306 / 27 selectors the driver answers, declared so the compiler emits the right
// call (objc_msgSend_stret for MTLSize).
@protocol HaoSelForward
- (void)setVertexBuffer:(id)buffer offset:(unsigned long)offset atIndex:(unsigned long)index;
- (void)setVertexBuffers:(const id *)buffers offsets:(const unsigned long *)offsets withRange:(HaoRange)range;
- (void)setVertexBufferOffset:(unsigned long)offset atIndex:(unsigned long)index;
- (void)setVertexBytes:(const void *)bytes length:(unsigned long)length atIndex:(unsigned long)index;
- (void)setBuffer:(id)buffer offset:(unsigned long)offset atIndex:(unsigned long)index;
- (void)setBuffers:(const id *)buffers offsets:(const unsigned long *)offsets withRange:(HaoRange)range;
- (void)setBufferOffset:(unsigned long)offset atIndex:(unsigned long)index;
- (void)setBytes:(const void *)bytes length:(unsigned long)length atIndex:(unsigned long)index;
- (id)newBufferWithLength:(unsigned long)length options:(unsigned long)options;
- (unsigned long)length;
- (unsigned long)resourceOptions;
- (id)newTextureWithDescriptor:(id)descriptor iosurface:(void *)iosurface plane:(unsigned long)plane;
- (HaoSize)sparseTileSizeWithTextureType:(unsigned long)type pixelFormat:(unsigned long)format sampleCount:(unsigned long)samples;
- (id)newTextureViewWithPixelFormat:(unsigned long)format textureType:(unsigned long)type levels:(HaoRange)levels slices:(HaoRange)slices;
- (id)newTextureViewWithPixelFormat:(unsigned long)format textureType:(unsigned long)type levels:(HaoRange)levels slices:(HaoRange)slices swizzle:(HaoSwizzle)swizzle;
- (unsigned long)mipmapLevelCount;
- (void)commit;
// MTLTextureViewDescriptor
- (unsigned long)pixelFormat;
- (unsigned long)textureType;
- (HaoRange)levelRange;
- (HaoRange)sliceRange;
- (HaoSwizzle)swizzle;
@end
#define FWD(x) ((id<HaoSelForward>)(x))

static BOOL answers(id self, SEL sel) { return self && class_respondsToSelector(object_getClass(self), sel); }

static os_log_t sel_log(void) {
  static os_log_t l;
  static dispatch_once_t once;
  dispatch_once(&once, ^{ l = os_log_create("org.hao.metal27", "selectors"); });
  return l;
}
static void (*gSay)(const char *, ...);

// A call this device cannot honour as asked: once per selector and process, to the unified log.
enum { R_VSTRIDE, R_CSTRIDE, R_DEPTHBOUNDS, R_ICB, R_COUNTERS, R_MESH, R_FUNCTIONS, R_TENSOR, R_ATTACHMAP, R_RESIDENCY,
       R_BARRIER, R_COUNT };
static void report(int which, SEL sel, const char *what) {
  static int done[R_COUNT];
  if (__atomic_exchange_n(&done[which], 1, __ATOMIC_RELAXED)) return;
  os_log_error(sel_log(), "%{public}s in %{public}s: %{public}s (reported once)", sel_getName(sel), getprogname(), what);
  if (gSay) gSay("[shim] selectors: %s: %s\n", sel_getName(sel), what);
}

// nil, with NSCocoaErrorDomain / NSFeatureUnsupportedError where the call takes an NSError ** (a CFError: toll-free
// bridged, so the shim needs no Foundation link).
static id unsupported(id *error, SEL sel) {
  if (!error) return nil;
  char msg[256];
  snprintf(msg, sizeof msg, "%s is not supported by this Metal device", sel_getName(sel));
  CFStringRef s = CFStringCreateWithCString(NULL, msg, kCFStringEncodingUTF8);
  const void *k[] = {kCFErrorLocalizedDescriptionKey}, *v[] = {s};
  CFDictionaryRef info = CFDictionaryCreate(NULL, k, v, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
  CFErrorRef e = CFErrorCreate(NULL, CFSTR("NSCocoaErrorDomain"), kFeatureUnsupported, info);
  CFRelease(info);
  CFRelease(s);
  *error = (id)CFAutorelease(e);
  return nil;
}

// ---- device (_MTLDevice) -------------------------------------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27SelDevice @end
@implementation HaoMetal27SelDevice
// 27's base: allocResidencySet answers nil, so this returned nil without an error; callers that test the error
// (Swift's throwing import does) get one now.
- (id)newResidencySetWithDescriptor:(id)descriptor error:(id *)error { (void)descriptor; return unsupported(error, _cmd); }
// 27's -[_MTLDevice newSharedTextureWithDescriptor:] sends this to the device, unguarded, for a private-storage
// descriptor and uses the answer as the IOSurface's properties; no answer (nil) makes it return nil, as for a device
// that cannot share textures. The driver has no IOSurface-backed private textures to offer.
- (id)copyIOSurfaceSharedTextureProperties:(id)descriptor { (void)descriptor; return nil; }
// slices of an IOSurface are a later addition; the driver binds a plane of a 2D surface only (27: abstract stub)
- (id)newTextureWithDescriptor:(id)descriptor iosurface:(void *)iosurface plane:(unsigned long)plane slice:(unsigned long)slice {
  if (slice != 0 || !answers(self, @selector(newTextureWithDescriptor:iosurface:plane:))) return nil;
  return [FWD(self) newTextureWithDescriptor:descriptor iosurface:iosurface plane:plane];
}
// Function pointers: the driver answers supportsFunctionPointers NO and has no function tables; 27's base raises.
- (id)functionHandleWithFunction:(id)function { (void)function; return nil; }
- (id)functionHandleWithFunction:(id)function resourceIndex:(unsigned long)index { (void)function; (void)index; return nil; }
// Indirect command buffers: 27's -[MTLIOAccelDevice newIndirectCommandBufferWithDescriptor:maxCommandCount:options:]
// makes one, but nothing can run it here: the render encoder's executeCommandsInBuffer: calls are abstract stubs in
// 27 (and in MetalOld) and the compute ones do nothing; the device answers supportsGFXIndirectCommandBuffers and
// supportsCMPIndirectCommandBuffers NO. No buffer is made, as the API allows (nullable), so a caller takes its
// direct-draw path instead of encoding commands that are never drawn.
- (id)newIndirectCommandBufferWithDescriptor:(id)descriptor maxCommandCount:(unsigned long)count options:(unsigned long)options {
  (void)descriptor; (void)count; (void)options;
  report(R_ICB, _cmd, "indirect command buffers cannot be executed on this device: none made");
  return nil;
}
// 27's -[_MTLDevice targetDeviceArchitecture] is nil unless the driver overrides it (11.7.10 does not), and 27's
// +[MTLLoader sliceIDForDevice:legacyDriverVersion:airntDriverVersion:] asserts on nil ("Target device architecture is
// nil"): every load or serialization of a binary archive ends the process (RenderBox's archive.metallib in
// iconservicesagent, the Dock's extra service and Siri). OCLP's MetalOld has that assert's branch replaced by nops, so
// its slice ID is 0 (messages to nil) and the archive loads without a slice for this GPU. The same answer without a
// code patch: an architecture of zeros. Every other reader in 27 takes cpuType, subType or versionCombined from it
// (0, as from nil); the two that test it for nil are below.
- (id)targetDeviceArchitecture {
  static id arch;
  static dispatch_once_t once;
  dispatch_once(&once, ^{
    Class c = objc_getClass("MTLTargetDeviceArchitecture");
    if (c) arch = ((id (*)(id, SEL))objc_msgSend)(((id (*)(id, SEL))objc_msgSend)((id)c, sel_registerName("alloc")), sel_registerName("init"));
  });
  return arch;
}
// 27 looks an archive's URL up in, and records it to, the per-application stores of archives recompiled for this
// GPU's architecture, when the device has one. It has none to name: as with nil, no lookup and no record.
- (id)lookupRecompiledBinaryArchive:(id)url { (void)url; return nil; }
- (void)recordBinaryArchiveUsage:(id)url { (void)url; }
// metalold-selectors' answers for the device SPI nobody answers under 27 (object kinds this stack does not have)
- (id)newLibraryWithCIFiltersForComputePipeline:(id)pipeline imageFilterFunctionInfo:(id)info error:(id *)error { (void)pipeline; (void)info; return unsupported(error, _cmd); }
- (id)newLibraryWithGraphs:(id)graphs functions:(id)functions error:(id *)error { (void)graphs; (void)functions; return unsupported(error, _cmd); }
- (id)newLibraryWithGraphsSPI:(id)graphs functions:(id)functions error:(id *)error { (void)graphs; (void)functions; return unsupported(error, _cmd); }
- (id)newMotionEstimationPipelineWithDescriptor:(id)descriptor { (void)descriptor; return nil; }
- (id)newResourceGroupFromResources:(const id *)resources count:(unsigned long)count { (void)resources; (void)count; return nil; }
- (id)newIndirectArgumentEncoderWithArguments:(id)arguments { (void)arguments; return nil; }
- (id)newBufferWithLength:(unsigned long)length options:(unsigned long)options gpuAddress:(uint64_t)address { (void)length; (void)options; (void)address; return nil; }
- (id)newBufferWithBytes:(const void *)bytes length:(unsigned long)length options:(unsigned long)options gpuAddress:(uint64_t)address { (void)bytes; (void)length; (void)options; (void)address; return nil; }
- (id)newBufferWithBytesNoCopy:(void *)bytes length:(unsigned long)length options:(unsigned long)options gpuAddress:(uint64_t)address deallocator:(id)deallocator { (void)bytes; (void)length; (void)options; (void)address; (void)deallocator; return nil; }
- (id)newTextureWithBytesNoCopy:(void *)bytes length:(unsigned long)length descriptor:(id)descriptor deallocator:(id)deallocator { (void)bytes; (void)length; (void)descriptor; (void)deallocator; return nil; }
- (id)newTextureLayoutWithDescriptor:(id)descriptor isHeapOrBufferBacked:(BOOL)backed { (void)descriptor; (void)backed; return nil; }
// a buffer from a descriptor (driver SPI, CMImaging/CMCapture): the length and options the descriptor carries
- (id)newBufferWithDescriptor:(id)descriptor {
  if (!answers(descriptor, @selector(length)) || !answers(descriptor, @selector(resourceOptions)) ||
      !answers(self, @selector(newBufferWithLength:options:)))
    return nil;
  return [FWD(self) newBufferWithLength:[FWD(descriptor) length] options:[FWD(descriptor) resourceOptions]];
}
@end

// ---- residency sets. The device makes none (newResidencySetWithDescriptor:error: nil and an error), so the only set
// these can be handed is nil, or one of another device, which Metal does not allow on this one: nothing to make
// resident (the driver makes a command buffer's resources resident from the resources it is told of: useResource(s),
// bound resources). A set that is not nil is reported once.
#define RESIDENCY_SET(x) do { if (x) report(R_RESIDENCY, _cmd, "a residency set this device did not make: ignored"); } while (0)
static BOOL any_set(const id *sets, unsigned long count) {
  for (unsigned long i = 0; sets && i < count; i++) if (sets[i]) return YES;
  return NO;
}
__attribute__((objc_root_class)) @interface HaoMetal27SelCommandQueue @end
@implementation HaoMetal27SelCommandQueue
- (void)addResidencySet:(id)set { RESIDENCY_SET(set); }
- (void)addResidencySets:(const id *)sets count:(unsigned long)count { RESIDENCY_SET(any_set(sets, count)); }
- (void)removeResidencySet:(id)set { RESIDENCY_SET(set); }
- (void)removeResidencySets:(const id *)sets count:(unsigned long)count { RESIDENCY_SET(any_set(sets, count)); }
@end

// ---- command buffer (_MTLCommandBuffer) ----------------------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27SelCommandBuffer @end
@implementation HaoMetal27SelCommandBuffer
- (void)useResidencySet:(id)set { RESIDENCY_SET(set); }
- (void)useResidencySets:(const id *)sets count:(unsigned long)count { RESIDENCY_SET(any_set(sets, count)); }
// SPI: a commit with a presentation deadline (mach time) for the scheduler. The driver has no deadline scheduling.
- (void)commitWithDeadline:(uint64_t)deadline { (void)deadline; if (answers(self, @selector(commit))) [FWD(self) commit]; }
// SPI: resource group dashboards (27's base is an abstract stub). The device makes no resource groups
// (newResourceGroupFromResources:count: answers nil), so there is nothing to tag or finalize.
- (void)encodeDashboardTagForResourceGroup:(id)group { (void)group; }
- (void)encodeDashboardFinalizeForResourceGroup:(id)group dashboard:(unsigned long)dashboard value:(unsigned long)value forIndex:(unsigned long)index {
  (void)group; (void)dashboard; (void)value; (void)index;
}
- (void)encodeDashboardFinalizeForResourceGroup:(id)group dashboard:(unsigned long)dashboard values:(const unsigned long *)values
                                        indices:(const unsigned long *)indices count:(unsigned long)count {
  (void)group; (void)dashboard; (void)values; (void)indices; (void)count;
}
@end

// ---- every encoder (_MTLCommandEncoder: render, compute, blit) ------------------------------------------------------
// barrierAfterQueueStages:beforeStages: orders this pass after earlier passes of the queue. What holds without it on
// this device: Metal's own hazard tracking for tracked resources (the default; 27's MTLIOAccel classes hand the
// driver each command buffer's resources), which orders dependent passes whatever the caller asks. Nothing here can
// add ordering the driver does not give: 27's own barrier on this device class (-[MTLIOAccelComputeCommandEncoder
// memoryBarrierWithScope:]) only posts a notification, and the 11.7.10 driver's own barriers act inside one render
// pass. Untracked resources across passes rely on the driver's pass boundaries alone: not proven (a laptop proof,
// metal/adapter README "Ordering"). A no-op, reported once so a trace shows who asks.
#define BARRIER() report(R_BARRIER, _cmd, "queue barrier: ordering left to Metal's hazard tracking and the driver's pass boundaries")
__attribute__((objc_root_class)) @interface HaoMetal27SelCommandEncoder @end
@implementation HaoMetal27SelCommandEncoder
- (void)useResidencySet:(id)set { RESIDENCY_SET(set); }
- (void)useResidencySets:(const id *)sets count:(unsigned long)count { RESIDENCY_SET(any_set(sets, count)); }
- (void)barrierAfterQueueStages:(unsigned long)after beforeStages:(unsigned long)before { (void)after; (void)before; BARRIER(); }
// SPI: ends the current pass's command stream at this point on a tile-based GPU. Nothing to split here.
- (void)insertSplit {}
// Counter sampling: the device has no counter sets (counterSets is nil), so no sample buffer of it exists.
- (void)sampleCountersInBuffer:(id)buffer atSampleIndex:(unsigned long)index withBarrier:(BOOL)barrier {
  (void)index; (void)barrier;
  if (buffer) report(R_COUNTERS, _cmd, "counter sampling not supported: ignored");
}
@end
// _MTLParallelRenderCommandEncoder is not a _MTLCommandEncoder and answers nothing for it
__attribute__((objc_root_class)) @interface HaoMetal27SelParallelEncoder @end
@implementation HaoMetal27SelParallelEncoder
- (void)barrierAfterQueueStages:(unsigned long)after beforeStages:(unsigned long)before { (void)after; (void)before; BARRIER(); }
- (void)insertSplit {}
@end

// ---- blit encoder (MTLIOAccelBlitCommandEncoder) ---------------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27SelBlitEncoder @end
@implementation HaoMetal27SelBlitEncoder
- (void)resolveCounters:(id)buffer inRange:(HaoRange)range destinationBuffer:(id)destination destinationOffset:(unsigned long)offset {
  (void)range; (void)destination; (void)offset;
  if (buffer) report(R_COUNTERS, _cmd, "counter sampling not supported: ignored");
}
// tensors: no buffer or device of this driver makes one (newTensorWithDescriptor:… answers nil), so nothing to copy
- (void)copyFromTensor:(id)source sourceOrigin:(id)sourceOrigin sourceDimensions:(id)sourceDimensions sourcePlane:(long)sourcePlane
              toTensor:(id)destination destinationOrigin:(id)destinationOrigin destinationDimensions:(id)destinationDimensions
      destinationPlane:(long)destinationPlane {
  (void)sourceOrigin; (void)sourceDimensions; (void)sourcePlane; (void)destinationOrigin; (void)destinationDimensions; (void)destinationPlane;
  if (source || destination) report(R_TENSOR, _cmd, "tensors not supported: ignored");
}
@end

// ---- render encoder (MTLIOAccelRenderCommandEncoder) ----------------------------------------------------------------
// Dynamic attribute stride: the device answers supportsDynamicAttributeStride NO (27 asks supportsFamily:Mac2; the
// driver's featureProfile 10000 gives Common1, Common2, Mac1), so a conforming caller passes MTLAttributeStrideStatic
// and the call is exactly the static one. Another stride is bound with the pipeline's own layout stride, and reported.
__attribute__((objc_root_class)) @interface HaoMetal27SelRenderEncoder @end
@implementation HaoMetal27SelRenderEncoder
- (void)setVertexBuffer:(id)buffer offset:(unsigned long)offset attributeStride:(unsigned long)stride atIndex:(unsigned long)index {
  if (stride != kStrideStatic) report(R_VSTRIDE, _cmd, "dynamic attribute stride: bound with the pipeline's stride");
  if (answers(self, @selector(setVertexBuffer:offset:atIndex:))) [FWD(self) setVertexBuffer:buffer offset:offset atIndex:index];
}
- (void)setVertexBuffers:(const id *)buffers offsets:(const unsigned long *)offsets attributeStrides:(const unsigned long *)strides withRange:(HaoRange)range {
  for (unsigned long i = 0; strides && i < range.length; i++)
    if (strides[i] != kStrideStatic) { report(R_VSTRIDE, _cmd, "dynamic attribute stride: bound with the pipeline's stride"); break; }
  if (answers(self, @selector(setVertexBuffers:offsets:withRange:))) [FWD(self) setVertexBuffers:buffers offsets:offsets withRange:range];
}
- (void)setVertexBufferOffset:(unsigned long)offset attributeStride:(unsigned long)stride atIndex:(unsigned long)index {
  if (stride != kStrideStatic) report(R_VSTRIDE, _cmd, "dynamic attribute stride: bound with the pipeline's stride");
  if (answers(self, @selector(setVertexBufferOffset:atIndex:))) [FWD(self) setVertexBufferOffset:offset atIndex:index];
}
- (void)setVertexBytes:(const void *)bytes length:(unsigned long)length attributeStride:(unsigned long)stride atIndex:(unsigned long)index {
  if (stride != kStrideStatic) report(R_VSTRIDE, _cmd, "dynamic attribute stride: bound with the pipeline's stride");
  if (answers(self, @selector(setVertexBytes:length:atIndex:))) [FWD(self) setVertexBytes:bytes length:length atIndex:index];
}
// Depth bounds testing: the device answers supportsDepthBoundsTesting NO. [0, 1] is "off" (the default); other
// bounds cannot be honoured and are reported.
- (void)setDepthTestMinBound:(float)minBound maxBound:(float)maxBound {
  if (minBound != 0.0f || maxBound != 1.0f) report(R_DEPTHBOUNDS, _cmd, "depth bounds test not supported: ignored");
}
// Indirect command buffers: the device makes none (above); 27's answers here are abstract stubs.
- (void)executeCommandsInBuffer:(id)buffer withRange:(HaoRange)range {
  (void)range;
  if (buffer) report(R_ICB, _cmd, "indirect command buffers cannot be executed on this device: nothing drawn");
}
- (void)executeCommandsInBuffer:(id)buffer indirectBuffer:(id)rangeBuffer indirectBufferOffset:(unsigned long)offset {
  (void)rangeBuffer; (void)offset;
  if (buffer) report(R_ICB, _cmd, "indirect command buffers cannot be executed on this device: nothing drawn");
}
// Mesh shaders: the device answers supportsMeshShaders NO and no pipeline of it has an object or mesh stage, so
// state for those stages is never read. Ignored (reported once when something is bound).
#define MESH_BOUND(x) do { if (x) report(R_MESH, _cmd, "mesh shaders not supported: object/mesh stage state ignored"); } while (0)
- (void)setObjectBytes:(const void *)bytes length:(unsigned long)length atIndex:(unsigned long)index { (void)length; (void)index; MESH_BOUND(bytes); }
- (void)setObjectBuffer:(id)buffer offset:(unsigned long)offset atIndex:(unsigned long)index { (void)offset; (void)index; MESH_BOUND(buffer); }
- (void)setObjectBufferOffset:(unsigned long)offset atIndex:(unsigned long)index { (void)offset; (void)index; }
- (void)setObjectBuffers:(const id *)buffers offsets:(const unsigned long *)offsets withRange:(HaoRange)range { (void)offsets; MESH_BOUND(buffers && range.length); }
- (void)setObjectTexture:(id)texture atIndex:(unsigned long)index { (void)index; MESH_BOUND(texture); }
- (void)setObjectTextures:(const id *)textures withRange:(HaoRange)range { MESH_BOUND(textures && range.length); }
- (void)setObjectSamplerState:(id)sampler atIndex:(unsigned long)index { (void)index; MESH_BOUND(sampler); }
- (void)setObjectSamplerStates:(const id *)samplers withRange:(HaoRange)range { MESH_BOUND(samplers && range.length); }
- (void)setObjectSamplerState:(id)sampler lodMinClamp:(float)lo lodMaxClamp:(float)hi atIndex:(unsigned long)index { (void)lo; (void)hi; (void)index; MESH_BOUND(sampler); }
- (void)setObjectSamplerStates:(const id *)samplers lodMinClamps:(const float *)lo lodMaxClamps:(const float *)hi withRange:(HaoRange)range { (void)lo; (void)hi; MESH_BOUND(samplers && range.length); }
- (void)setObjectThreadgroupMemoryLength:(unsigned long)length atIndex:(unsigned long)index { (void)index; MESH_BOUND(length); }
- (void)setObjectAccelerationStructure:(id)structure atBufferIndex:(unsigned long)index { (void)index; MESH_BOUND(structure); }
- (void)setObjectVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index { (void)index; MESH_BOUND(table); }
- (void)setObjectVisibleFunctionTables:(const id *)tables withBufferRange:(HaoRange)range { MESH_BOUND(tables && range.length); }
- (void)setMeshBytes:(const void *)bytes length:(unsigned long)length atIndex:(unsigned long)index { (void)length; (void)index; MESH_BOUND(bytes); }
- (void)setMeshBuffer:(id)buffer offset:(unsigned long)offset atIndex:(unsigned long)index { (void)offset; (void)index; MESH_BOUND(buffer); }
- (void)setMeshBufferOffset:(unsigned long)offset atIndex:(unsigned long)index { (void)offset; (void)index; }
- (void)setMeshBuffers:(const id *)buffers offsets:(const unsigned long *)offsets withRange:(HaoRange)range { (void)offsets; MESH_BOUND(buffers && range.length); }
- (void)setMeshTexture:(id)texture atIndex:(unsigned long)index { (void)index; MESH_BOUND(texture); }
- (void)setMeshTextures:(const id *)textures withRange:(HaoRange)range { MESH_BOUND(textures && range.length); }
- (void)setMeshSamplerState:(id)sampler atIndex:(unsigned long)index { (void)index; MESH_BOUND(sampler); }
- (void)setMeshSamplerStates:(const id *)samplers withRange:(HaoRange)range { MESH_BOUND(samplers && range.length); }
- (void)setMeshSamplerState:(id)sampler lodMinClamp:(float)lo lodMaxClamp:(float)hi atIndex:(unsigned long)index { (void)lo; (void)hi; (void)index; MESH_BOUND(sampler); }
- (void)setMeshSamplerStates:(const id *)samplers lodMinClamps:(const float *)lo lodMaxClamps:(const float *)hi withRange:(HaoRange)range { (void)lo; (void)hi; MESH_BOUND(samplers && range.length); }
- (void)setMeshAccelerationStructure:(id)structure atBufferIndex:(unsigned long)index { (void)index; MESH_BOUND(structure); }
- (void)setMeshVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index { (void)index; MESH_BOUND(table); }
- (void)setMeshVisibleFunctionTables:(const id *)tables withBufferRange:(HaoRange)range { MESH_BOUND(tables && range.length); }
// Visible function tables: no pipeline of this device makes one (function pointers NO); a table bound here is
// another device's or nil. Ignored.
#define TABLE_BOUND(x) do { if (x) report(R_FUNCTIONS, _cmd, "function pointers not supported: function table ignored"); } while (0)
- (void)setVertexVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index { (void)index; TABLE_BOUND(table); }
- (void)setVertexVisibleFunctionTables:(const id *)tables withBufferRange:(HaoRange)range { TABLE_BOUND(tables && range.length); }
- (void)setFragmentVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index { (void)index; TABLE_BOUND(table); }
- (void)setFragmentVisibleFunctionTables:(const id *)tables withBufferRange:(HaoRange)range { TABLE_BOUND(tables && range.length); }
- (void)setTileVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index { (void)index; TABLE_BOUND(table); }
- (void)setTileVisibleFunctionTables:(const id *)tables withBufferRange:(HaoRange)range { TABLE_BOUND(tables && range.length); }
// Metal 4's logical-to-physical colour attachment map: the device is in no Metal 4 family, so attachments keep their
// own indices (the identity map); a map is reported once
- (void)setColorAttachmentMap:(id)map { if (map) report(R_ATTACHMAP, _cmd, "colour attachment map not supported: attachments keep their indices"); }
// SPI for GPU tools' dispatch buffers: nothing here reads one
- (void)setToolsDispatchBufferSPI:(unsigned long)buffer atIndex:(unsigned long)index stages:(unsigned long)stages { (void)buffer; (void)index; (void)stages; }
@end

// ---- compute encoder (MTLIOAccelComputeCommandEncoder) ---------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27SelComputeEncoder @end
@implementation HaoMetal27SelComputeEncoder
- (void)setBuffer:(id)buffer offset:(unsigned long)offset attributeStride:(unsigned long)stride atIndex:(unsigned long)index {
  if (stride != kStrideStatic) report(R_CSTRIDE, _cmd, "dynamic attribute stride: bound with the pipeline's stride");
  if (answers(self, @selector(setBuffer:offset:atIndex:))) [FWD(self) setBuffer:buffer offset:offset atIndex:index];
}
- (void)setBuffers:(const id *)buffers offsets:(const unsigned long *)offsets attributeStrides:(const unsigned long *)strides withRange:(HaoRange)range {
  for (unsigned long i = 0; strides && i < range.length; i++)
    if (strides[i] != kStrideStatic) { report(R_CSTRIDE, _cmd, "dynamic attribute stride: bound with the pipeline's stride"); break; }
  if (answers(self, @selector(setBuffers:offsets:withRange:))) [FWD(self) setBuffers:buffers offsets:offsets withRange:range];
}
- (void)setBufferOffset:(unsigned long)offset attributeStride:(unsigned long)stride atIndex:(unsigned long)index {
  if (stride != kStrideStatic) report(R_CSTRIDE, _cmd, "dynamic attribute stride: bound with the pipeline's stride");
  if (answers(self, @selector(setBufferOffset:atIndex:))) [FWD(self) setBufferOffset:offset atIndex:index];
}
- (void)setBytes:(const void *)bytes length:(unsigned long)length attributeStride:(unsigned long)stride atIndex:(unsigned long)index {
  if (stride != kStrideStatic) report(R_CSTRIDE, _cmd, "dynamic attribute stride: bound with the pipeline's stride");
  if (answers(self, @selector(setBytes:length:atIndex:))) [FWD(self) setBytes:bytes length:length atIndex:index];
}
// 27's -[MTLIOAccelRenderCommandEncoder useHeap(s):] is a no-op; the compute one is an abstract stub. The same no-op
// (libargbuf, when it hooks these first, still turns its emulated heaps into useResources).
- (void)useHeap:(id)heap { (void)heap; }
- (void)useHeaps:(const id *)heaps count:(unsigned long)count { (void)heaps; (void)count; }
// visible function tables: as on the render encoder
- (void)setVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index { (void)index; TABLE_BOUND(table); }
- (void)setVisibleFunctionTables:(const id *)tables withBufferRange:(HaoRange)range { TABLE_BOUND(tables && range.length); }
// SPI: threadgroup packing is a scheduling hint, and GPU tools' dispatch buffers are read by nothing here
- (void)setThreadgroupPackingDisabled:(BOOL)disabled { (void)disabled; }
- (void)setToolsDispatchBufferSPI:(unsigned long)buffer atIndex:(unsigned long)index { (void)buffer; (void)index; }
@end

// ---- textures (MTLIOAccelTexture) --------------------------------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27SelTexture @end
@implementation HaoMetal27SelTexture
// MTLTextureViewDescriptor (macOS 26): the same view through the driver's swizzle variant
- (id)newTextureViewWithDescriptor:(id)d {
  if (!d) return nil;
  if (answers(self, @selector(newTextureViewWithPixelFormat:textureType:levels:slices:swizzle:)))
    return [FWD(self) newTextureViewWithPixelFormat:[FWD(d) pixelFormat] textureType:[FWD(d) textureType]
                                               levels:[FWD(d) levelRange] slices:[FWD(d) sliceRange] swizzle:[FWD(d) swizzle]];
  if (answers(self, @selector(newTextureViewWithPixelFormat:textureType:levels:slices:)))
    return [FWD(self) newTextureViewWithPixelFormat:[FWD(d) pixelFormat] textureType:[FWD(d) textureType]
                                               levels:[FWD(d) levelRange] slices:[FWD(d) sliceRange]];
  return nil;
}
// no sparse textures on this device: no tail; the first level "in the tail" is one past the last level
- (long)sparseTextureTier { return 0; }                                      // MTLTextureSparseTierNone
- (unsigned long)firstMipmapInTail { return answers(self, @selector(mipmapLevelCount)) ? [FWD(self) mipmapLevelCount] : 0; }
- (unsigned long)tailSizeInBytes { return 0; }
- (unsigned long)sparseSurfaceDefaultValue { return 0; }                     // SPI; nobody answers it in 27's base
// textures are never losslessly compressed here, so the plain view of that level and slice is the compressed view
- (id)newCompressedTextureViewWithPixelFormat:(unsigned long)format textureType:(unsigned long)type level:(unsigned long)level slice:(unsigned long)slice {
  if (!answers(self, @selector(newTextureViewWithPixelFormat:textureType:levels:slices:))) return nil;
  return [FWD(self) newTextureViewWithPixelFormat:format textureType:type levels:(HaoRange){level, 1} slices:(HaoRange){slice, 1}];
}
@end

// ---- buffers (MTLIOAccelBuffer) ----------------------------------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27SelBuffer @end
@implementation HaoMetal27SelBuffer
- (long)sparseBufferTier { return 0; }                                       // MTLBufferSparseTierNone
- (id)newTensorWithDescriptor:(id)descriptor offset:(unsigned long)offset error:(id *)error { (void)descriptor; (void)offset; return unsupported(error, _cmd); }
@end

// ---- compute pipeline states (_MTLComputePipelineState) ----------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27SelComputePipeline @end
@implementation HaoMetal27SelComputePipeline
- (long)forwardProgressUsage { return 0; }                                   // MTLForwardProgressUsageAutomatic
// persistent threadgroups (Metal 4): one threadgroup; a persistent kernel loops over its work by the grid it is given
- (unsigned long)recommendedPersistentThreadgroupsPerGridForThreadsPerThreadgroup:(HaoSize)size { (void)size; return 1; }
// Function pointers (function handles, pipelines extended with binary functions, per-function reflection): the device
// has none, and 27's answers raise or report a failure. nil, with the error where the call takes one.
- (id)functionHandleWithFunction:(id)function { (void)function; return nil; }
- (id)functionHandleWithName:(id)name { (void)name; return nil; }
- (id)functionHandleWithBinaryFunction:(id)function { (void)function; return nil; }
- (id)functionReflectionWithFunctionDescriptor:(id)descriptor { (void)descriptor; return nil; }
- (id)newComputePipelineStateWithAdditionalBinaryFunctions:(id)functions error:(id *)error { (void)functions; return unsupported(error, _cmd); }
- (id)newComputePipelineStateWithAdditionalBinaryFunctions:(id)functions resourceIndices:(const unsigned long *)indices error:(id *)error { (void)functions; (void)indices; return unsupported(error, _cmd); }
- (id)newComputePipelineStateWithBinaryFunctions:(id)functions error:(id *)error { (void)functions; return unsupported(error, _cmd); }
@end

// ---- render pipeline states (_MTLRenderPipelineState) ------------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27SelRenderPipeline @end
@implementation HaoMetal27SelRenderPipeline
// 27's -functionHandleWithFunction:stage: asks the per-stage hooks below, which only report a failure in the base
- (id)vertexFunctionHandleWithFunction:(id)function { (void)function; return nil; }
- (id)fragmentFunctionHandleWithFunction:(id)function { (void)function; return nil; }
- (id)tileFunctionHandleWithFunction:(id)function { (void)function; return nil; }
- (id)objectFunctionHandleWithFunction:(id)function { (void)function; return nil; }
- (id)meshFunctionHandleWithFunction:(id)function { (void)function; return nil; }
- (id)functionHandleWithName:(id)name stage:(unsigned long)stage { (void)name; (void)stage; return nil; }
- (id)functionHandleWithBinaryFunction:(id)function stage:(unsigned long)stage { (void)function; (void)stage; return nil; }
- (id)functionReflectionWithFunctionDescriptor:(id)descriptor stage:(unsigned long)stage { (void)descriptor; (void)stage; return nil; }
- (id)reflectionForFunctionDescriptor:(id)descriptor { (void)descriptor; return nil; }
- (id)newRenderPipelineStateWithAdditionalBinaryFunctions:(id)functions fragmentAdditionalBinaryFunctions:(id)fragment error:(id *)error { (void)functions; (void)fragment; return unsupported(error, _cmd); }
- (id)newTileRenderPipelineStateWithAdditionalBinaryFunctions:(id)functions error:(id *)error { (void)functions; return unsupported(error, _cmd); }
- (id)newRenderPipelineStateWithBinaryFunctions:(id)descriptor error:(id *)error { (void)descriptor; return unsupported(error, _cmd); }
// unspecialized pipelines (Metal 4): none here, so no descriptor to specialize
- (id)newRenderPipelineDescriptorForSpecialization { return nil; }
@end

// ---- depth-stencil states (_MTLDepthStencilState): 27's base answers these three with abstract stubs; the 11.7.10
// driver's state predates them. No argument buffer holds one here (metalold-selectors' answer: resource ID 0); the
// identifier only has to be unique among live objects.
typedef struct { uint64_t impl; } HaoResourceID;                                    // MTLResourceID
__attribute__((objc_root_class)) @interface HaoMetal27SelDepthStencil @end
@implementation HaoMetal27SelDepthStencil
- (HaoResourceID)gpuResourceID { return (HaoResourceID){0}; }
- (unsigned long)resourceIndex { return 0; }
- (unsigned long)uniqueIdentifier { return (unsigned long)(uintptr_t)self; }
@end

// ---- heaps (MTLIOAccelHeap): optional SPI that 27's base answers with abstract stubs; no heap backing is replaced here
__attribute__((objc_root_class)) @interface HaoMetal27SelHeap @end
@implementation HaoMetal27SelHeap
- (BOOL)detachBacking { return NO; }
- (BOOL)replaceBackingWithRanges:(id)ranges readOnly:(BOOL)readOnly { (void)ranges; (void)readOnly; return NO; }
@end

// ---- answers that follow the device's own capability answers ----------------------------------------------------------
// 27's _MTLDevice computes sizes for features the device reports it does not have (host replay of the HD 4000 device,
// which answers supportsRaytracing NO: accelerationStructureSizesWithDescriptor: 1536/6400/512 for one triangle,
// heapAccelerationStructureSizeAndAlignWithSize: 4096/4; sparse tile sizes of 16, 64 and 256 KB with no sparse
// textures; supportsCounterSampling: YES at draw, dispatch and blit boundaries with no counter set), and the 11.7.10
// driver's own sparseTileSizeWithTextureType:pixelFormat:sampleCount: asserts ("not yet implemented") and ends the
// process. For these selectors the answer follows the capability, whoever answered before (27's base or the driver):
// a device with the capability keeps that answer; one without gets what 27 itself answers for a feature it lacks
// (tensorSizeAndAlignWithDescriptor: 0/0 on this device): sizes 0, no object, NO, and an error where the call takes
// one. Added to every device and heap class of a driver image, in place of whatever it inherited or defined.
enum { C_RAYTRACING, C_SPARSE, C_COUNTERS, C_DYLIBS };
static BOOL capable(id device, int which) {
  static const char *const sel[] = {"supportsRaytracing", "supportsSparseTextures", "counterSets", "supportsDynamicLibraries"};
  SEL s = sel_registerName(sel[which]);
  if (!device || !answers(device, s)) return NO;
  if (which == C_COUNTERS) {
    id sets = ((id (*)(id, SEL))objc_msgSend)(device, s);
    return sets && ((unsigned long (*)(id, SEL))objc_msgSend)(sets, sel_registerName("count")) > 0;
  }
  return ((BOOL (*)(id, SEL))objc_msgSend)(device, s);
}
// What answered before (the driver's or 27's), per class: the capable device keeps it.
static struct { Class cls; SEL sel; IMP prev; } gPrev[256];
static int gNPrev;
static IMP prev_imp(id self, SEL sel) {
  int n = __atomic_load_n(&gNPrev, __ATOMIC_ACQUIRE);
  for (Class c = object_getClass(self); c; c = class_getSuperclass(c))
    for (int i = 0; i < n; i++)
      if (gPrev[i].cls == c && gPrev[i].sel == sel) return gPrev[i].prev;
  return NULL;
}
#define PREV(type, ...) ((type)prev_imp(self, _cmd))(self, _cmd, ##__VA_ARGS__)
__attribute__((visibility("hidden"))) IMP hao_gated_prev(id self, SEL sel) { return prev_imp(self, sel); }   // fnptr.m
typedef struct { unsigned long size, scratch, refit; } HaoASSizes;                // MTLAccelerationStructureSizes
typedef struct { unsigned long size, align; } HaoSizeAndAlign;                    // MTLSizeAndAlign

__attribute__((objc_root_class)) @interface HaoMetal27GatedDevice @end
@implementation HaoMetal27GatedDevice
- (HaoASSizes)accelerationStructureSizesWithDescriptor:(id)descriptor {
  if (capable(self, C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(HaoASSizes (*)(id, SEL, id), descriptor);
  return (HaoASSizes){0, 0, 0};
}
- (HaoSizeAndAlign)heapAccelerationStructureSizeAndAlignWithSize:(unsigned long)size {
  if (capable(self, C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(HaoSizeAndAlign (*)(id, SEL, unsigned long), size);
  return (HaoSizeAndAlign){0, 0};
}
- (HaoSizeAndAlign)heapAccelerationStructureSizeAndAlignWithDescriptor:(id)descriptor {
  if (capable(self, C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(HaoSizeAndAlign (*)(id, SEL, id), descriptor);
  return (HaoSizeAndAlign){0, 0};
}
- (id)newAccelerationStructureWithSize:(unsigned long)size {
  if (capable(self, C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, unsigned long), size);
  return nil;
}
- (id)newAccelerationStructureWithDescriptor:(id)descriptor {
  if (capable(self, C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, id), descriptor);
  return nil;
}
- (HaoSize)sparseTileSizeWithTextureType:(unsigned long)type pixelFormat:(unsigned long)format sampleCount:(unsigned long)samples {
  if (capable(self, C_SPARSE) && prev_imp(self, _cmd)) return PREV(HaoSize (*)(id, SEL, unsigned long, unsigned long, unsigned long), type, format, samples);
  return (HaoSize){0, 0, 0};
}
// the page-size forms: nobody answers them under 27 (metalold-selectors' rule): a capable device's tile for its one
// page size, the three-argument answer
- (HaoSize)sparseTileSizeWithTextureType:(unsigned long)type pixelFormat:(unsigned long)format sampleCount:(unsigned long)samples sparsePageSize:(long)pageSize {
  if (!capable(self, C_SPARSE)) return (HaoSize){0, 0, 0};
  if (prev_imp(self, _cmd))
    return PREV(HaoSize (*)(id, SEL, unsigned long, unsigned long, unsigned long, long), type, format, samples, pageSize);
  return [FWD(self) sparseTileSizeWithTextureType:type pixelFormat:format sampleCount:samples];
}
- (HaoSize)tileSizeWithSparsePageSize:(long)pageSize textureType:(unsigned long)type pixelFormat:(unsigned long)format sampleCount:(unsigned long)samples {
  if (!capable(self, C_SPARSE)) return (HaoSize){0, 0, 0};
  if (prev_imp(self, _cmd))
    return PREV(HaoSize (*)(id, SEL, long, unsigned long, unsigned long, unsigned long), pageSize, type, format, samples);
  return [FWD(self) sparseTileSizeWithTextureType:type pixelFormat:format sampleCount:samples];
}
- (unsigned long)sparseTileSizeInBytes {
  if (capable(self, C_SPARSE) && prev_imp(self, _cmd)) return PREV(unsigned long (*)(id, SEL));
  return 0;
}
- (unsigned long)sparseTileSizeInBytesForSparsePageSize:(long)pageSize {
  if (capable(self, C_SPARSE) && prev_imp(self, _cmd)) return PREV(unsigned long (*)(id, SEL, long), pageSize);
  return 0;
}
- (BOOL)supportsCounterSampling:(unsigned long)point {
  if (capable(self, C_COUNTERS) && prev_imp(self, _cmd)) return PREV(BOOL (*)(id, SEL, unsigned long), point);
  return NO;
}
- (id)newCounterSampleBufferWithDescriptor:(id)descriptor error:(id *)error {
  if (capable(self, C_COUNTERS) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, id, id *), descriptor, error);
  return unsupported(error, _cmd);
}
- (id)newDynamicLibrary:(id)library error:(id *)error {
  if (capable(self, C_DYLIBS) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, id, id *), library, error);
  return unsupported(error, _cmd);
}
- (id)newDynamicLibraryWithURL:(id)url error:(id *)error {
  if (capable(self, C_DYLIBS) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, id, id *), url, error);
  return unsupported(error, _cmd);
}
@end

// heaps: an acceleration structure only on a device that has them (the heap's device answers)
static id heap_device(id heap) {
  SEL d = sel_registerName("device");
  return answers(heap, d) ? ((id (*)(id, SEL))objc_msgSend)(heap, d) : nil;
}
__attribute__((objc_root_class)) @interface HaoMetal27GatedHeap @end
@implementation HaoMetal27GatedHeap
- (id)newAccelerationStructureWithSize:(unsigned long)size {
  if (capable(heap_device(self), C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, unsigned long), size);
  return nil;
}
- (id)newAccelerationStructureWithDescriptor:(id)descriptor {
  if (capable(heap_device(self), C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, id), descriptor);
  return nil;
}
- (id)newAccelerationStructureWithSize:(unsigned long)size offset:(unsigned long)offset {
  if (capable(heap_device(self), C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, unsigned long, unsigned long), size, offset);
  return nil;
}
- (id)newAccelerationStructureWithDescriptor:(id)descriptor offset:(unsigned long)offset {
  if (capable(heap_device(self), C_RAYTRACING) && prev_imp(self, _cmd)) return PREV(id (*)(id, SEL, id, unsigned long), descriptor, offset);
  return nil;
}
@end

// A compute pipeline's maxTotalThreadsPerThreadgroup: the HD 4000 driver answers min(1024, SIMD width x 64) from its
// binary (-[MTLIGComputePipelineState storeCompilerOutput:]) and consults neither the kernel's own limit
// ([[max_total_threads_per_threadgroup(N)]], which the compiler stand-in drops from the module because IGIL refuses it)
// nor the descriptor's maxTotalThreadsPerThreadgroup. The answer here is the minimum of the three, as 27's Metal gives
// on its own GPUs: N comes in the compiler's output, a trailer the stand-in puts after the kernel binary ("HAOMTPTG",
// u32 N, u32 1; airpass.c air_limit_reply), read from the variant the driver stores (getCompilerOutputData/Size);
// the descriptor's from the pipeline's descriptor. Kept per pipeline (an associated number), applied by the getter.
static char kLimitKey;
void hao_fnptr_store(id pipeline, id variant, int stage);   // fnptr.m: the visible functions' names in the output
static unsigned long variant_limit(id variant) {
  SEL d = sel_registerName("getCompilerOutputData"), z = sel_registerName("getCompilerOutputSize");
  if (!answers(variant, d) || !answers(variant, z)) return 0;
  const uint8_t *p = ((const uint8_t *(*)(id, SEL))objc_msgSend)(variant, d);
  unsigned long n = ((unsigned long (*)(id, SEL))objc_msgSend)(variant, z);
  if (!p || n < 16 || memcmp(p + n - 16, "HAOMTPTG", 8)) return 0;
  uint32_t t[2]; memcpy(t, p + n - 8, 8);
  return t[1] == 1 ? t[0] : 0;
}
__attribute__((objc_root_class)) @interface HaoMetal27GatedComputePipeline @end
@implementation HaoMetal27GatedComputePipeline
- (void)storeCompilerOutput:(id)variant {
  if (prev_imp(self, _cmd)) PREV(void (*)(id, SEL, id), variant);
  hao_fnptr_store(self, variant, 0);
  unsigned long lim = variant_limit(variant), dl = 0;
  SEL ds = sel_registerName("descriptor"), ms = sel_registerName("maxTotalThreadsPerThreadgroup");
  id desc = answers(self, ds) ? ((id (*)(id, SEL))objc_msgSend)(self, ds) : nil;
  if (desc && answers(desc, ms)) dl = ((unsigned long (*)(id, SEL))objc_msgSend)(desc, ms);
  if (dl && (!lim || dl < lim)) lim = dl;
  if (!lim) return;
  CFNumberRef v = CFNumberCreate(NULL, kCFNumberLongType, &lim);
  objc_setAssociatedObject(self, &kLimitKey, (id)v, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
  CFRelease(v);
}
- (unsigned long)maxTotalThreadsPerThreadgroup {
  unsigned long n = prev_imp(self, _cmd) ? PREV(unsigned long (*)(id, SEL)) : 0;
  CFNumberRef v = (CFNumberRef)objc_getAssociatedObject(self, &kLimitKey);
  long lim = 0;
  if (v && CFNumberGetValue(v, kCFNumberLongType, &lim) && lim > 0 && (!n || (unsigned long)lim < n)) return (unsigned long)lim;
  return n;
}
@end

// Puts GATED's methods on CLS, keeping what CLS answered before (its own method or an inherited one) for the capable.
static unsigned attach_gated(Class cls, Class gated) {
  unsigned n = 0, added = 0;
  Method *ms = class_copyMethodList(gated, &n);
  for (unsigned i = 0; i < n; i++) {
    SEL sel = method_getName(ms[i]);
    Method have = class_getInstanceMethod(cls, sel);
    IMP mine = method_getImplementation(ms[i]);
    if (have && method_getImplementation(have) == mine) continue;               // already gated (a second attach)
    if (gNPrev == (int)(sizeof gPrev / sizeof *gPrev)) break;
    gPrev[gNPrev].cls = cls;
    gPrev[gNPrev].sel = sel;
    gPrev[gNPrev].prev = have ? method_getImplementation(have) : NULL;
    __atomic_store_n(&gNPrev, gNPrev + 1, __ATOMIC_RELEASE);
    class_replaceMethod(cls, sel, mine, method_getTypeEncoding(ms[i]));
    added++;
  }
  free(ms);
  return added;
}

// ---- attach ----------------------------------------------------------------------------------------------------------
// 27 base class (in the driver class's superclass chain) -> donor
static const struct { const char *base, *donor; } kTable[] = {
    {"_MTLDevice", "HaoMetal27SelDevice"},
    {"_MTLCommandQueue", "HaoMetal27SelCommandQueue"},
    {"_MTLCommandBuffer", "HaoMetal27SelCommandBuffer"},
    {"_MTLCommandEncoder", "HaoMetal27SelCommandEncoder"},
    {"_MTLParallelRenderCommandEncoder", "HaoMetal27SelParallelEncoder"},
    {"MTLIOAccelRenderCommandEncoder", "HaoMetal27SelRenderEncoder"},
    {"MTLIOAccelComputeCommandEncoder", "HaoMetal27SelComputeEncoder"},
    {"MTLIOAccelBlitCommandEncoder", "HaoMetal27SelBlitEncoder"},
    {"MTLIOAccelTexture", "HaoMetal27SelTexture"},
    {"MTLIOAccelBuffer", "HaoMetal27SelBuffer"},
    {"_MTLComputePipelineState", "HaoMetal27SelComputePipeline"},
    {"_MTLRenderPipelineState", "HaoMetal27SelRenderPipeline"},
    {"_MTLDepthStencilState", "HaoMetal27SelDepthStencil"},
    {"MTLIOAccelHeap", "HaoMetal27SelHeap"},
    {"_MTLFunctionHandle", "HaoMetal27SelFunctionHandle"},   // fnptr.m
};

// 27 base class -> the answers that follow the device's capabilities (attach_gated)
static const struct { const char *base, *donor; } kGated[] = {
    {"_MTLDevice", "HaoMetal27GatedDevice"},
    {"MTLIOAccelHeap", "HaoMetal27GatedHeap"},
    {"_MTLComputePipelineState", "HaoMetal27GatedComputePipeline"},
    // function pointers lowered by the compiler stand-in (fnptr.m)
    {"_MTLDevice", "HaoMetal27FnDevice"},
    {"_MTLComputePipelineState", "HaoMetal27FnComputePipeline"},
    {"_MTLRenderPipelineState", "HaoMetal27FnRenderPipeline"},
    {"MTLIOAccelComputeCommandEncoder", "HaoMetal27FnComputeEncoder"},
    {"MTLIOAccelRenderCommandEncoder", "HaoMetal27FnRenderEncoder"},
};

static const void *gStub;            // 27's Metal: an answer whose code is here may be replaced
static pthread_mutex_t gLock = PTHREAD_MUTEX_INITIALIZER;

static int in_image(const void *p, const void *header) {
  Dl_info i;
  return p && header && dladdr(p, &i) && i.dli_fbase == header;
}

static unsigned attach_donor(Class cls, Class donor, const void *stub) {
  unsigned n = 0, added = 0;
  Method *ms = class_copyMethodList(donor, &n);
  for (unsigned i = 0; i < n; i++) {
    SEL sel = method_getName(ms[i]);
    Method have = class_getInstanceMethod(cls, sel);
    if (have && !in_image((const void *)method_getImplementation(have), stub)) continue;   // answered outside 27: keep
    if (class_addMethod(cls, sel, method_getImplementation(ms[i]), method_getTypeEncoding(ms[i]))) added++;
  }
  free(ms);
  return added;
}

// Every class of the image PATH whose superclass is outside it gets the donors of the 27 base classes above it.
// STUB is 27's Metal (its mach header). Returns the number of methods added. Exported for the host test.
__attribute__((visibility("default"))) unsigned hao_selectors_attach_image(const char *path, const void *stub) {
  unsigned n = 0, total = 0, classes = 0;
  const char **names = objc_copyClassNamesForImage(path, &n);
  for (unsigned i = 0; i < n; i++) {
    Class cls = objc_getClass(names[i]), sup = cls ? class_getSuperclass(cls) : Nil;
    if (!sup) continue;
    const char *simg = class_getImageName(sup);
    if (simg && !strcmp(simg, path)) continue;                                  // a subclass inherits from its parent
    unsigned added = 0;
    for (Class a = sup; a; a = class_getSuperclass(a)) {
      for (size_t k = 0; k < sizeof kTable / sizeof *kTable; k++)
        if (!strcmp(class_getName(a), kTable[k].base)) {
          Class donor = objc_getClass(kTable[k].donor);
          if (donor) added += attach_donor(cls, donor, stub);
        }
      for (size_t k = 0; k < sizeof kGated / sizeof *kGated; k++)
        if (!strcmp(class_getName(a), kGated[k].base)) {
          Class gated = objc_getClass(kGated[k].donor);
          if (gated) added += attach_gated(cls, gated);
        }
    }
    if (added) {
      classes++;
      if (gSay) gSay("[shim] selectors: %s: %u added\n", names[i], added);
    }
    total += added;
  }
  free(names);
  os_log_info(sel_log(), "%u selectors added to %u classes of %{public}s", total, classes, path);
  if (gSay) gSay("[shim] selectors: %u added to %u classes of %s\n", total, classes, path);
  return total;
}

int hao_device_admission(const char *path);   // shim.c: 1 admitted, 0 refused (logged once), -1 not managed

// Each driver image's verdict, made at its first device and kept: admitted (its classes get the selectors once),
// refused (every device of it fails), or not managed (left alone).
static struct { const char *img; int verdict; } gSeen[16];
static int gNSeen;
static int gAttach;                  // selectors are added to admitted images (HAO_METAL27_SELECTORS)
static int admit_once(Class cls) {
  const char *img = cls ? class_getImageName(cls) : NULL;
  Dl_info i;
  if (!img || !gStub || (dladdr(gStub, &i) && i.dli_fname && !strcmp(i.dli_fname, img))) return -1;   // 27's own class
  pthread_mutex_lock(&gLock);
  int k = 0;
  while (k < gNSeen && strcmp(gSeen[k].img, img)) k++;
  int v;
  if (k < gNSeen) v = gSeen[k].verdict;
  else {
    v = hao_device_admission(img);
    if (v == 1 && gAttach) hao_selectors_attach_image(img, gStub);
    if (gNSeen < (int)(sizeof gSeen / sizeof *gSeen)) { gSeen[gNSeen].img = strdup(img); gSeen[gNSeen].verdict = v; gNSeen++; }
    else if (v == 1) v = 0;          // no room to remember an attach: refuse rather than attach twice (17+ driver images)
  }
  pthread_mutex_unlock(&gLock);
  return v;
}

typedef id (*InitIMP)(id, SEL, uint64_t);
static InitIMP gOrigInit;
// A refused device: what 27's own initializer does when the accelerator cannot be opened (its IOAccel device ref is
// NULL): -[_MTLDevice init] has run, then the object is released and nil returned. The driver's initializer sees nil
// from super and returns nil (11.7.10's -[MTLIGAccelDevice initWithAcceleratorPort:] tests it), so the caller gets no
// device and the alloc'd object is released exactly once, by its own class's dealloc.
static id refuse_device(id self) {
  Class base = objc_getClass("MTLIOAccelDevice");
  struct objc_super sup = {self, base ? class_getSuperclass(base) : Nil};
  id s = sup.super_class ? ((id (*)(struct objc_super *, SEL))objc_msgSendSuper)(&sup, sel_registerName("init")) : self;
  if (s) ((void (*)(id, SEL))objc_msgSend)(s, sel_registerName("release"));
  return nil;
}
static id device_init(id self, SEL cmd, uint64_t port) {
  if (self && admit_once(object_getClass(self)) == 0) return refuse_device(self);
  return gOrigInit(self, cmd, port);
}

static int hook_device_init(const void *metal, void (*say)(const char *, ...)) {
  pthread_mutex_lock(&gLock);
  int done = gOrigInit != NULL;
  pthread_mutex_unlock(&gLock);
  if (done) return 1;
  Class dev = objc_getClass("MTLIOAccelDevice");
  Method m = dev ? class_getInstanceMethod(dev, sel_registerName("initWithAcceleratorPort:")) : NULL;
  if (!m || !metal || !in_image((const void *)method_getImplementation(m), metal)) {
    os_log_error(sel_log(), "no -[MTLIOAccelDevice initWithAcceleratorPort:] in this Metal: no device admission");
    if (say) say("[shim] selectors: no -[MTLIOAccelDevice initWithAcceleratorPort:] in this Metal; not installed\n");
    return 0;
  }
  pthread_mutex_lock(&gLock);
  if (!gOrigInit) {
    gStub = metal;
    gOrigInit = (InitIMP)method_setImplementation(m, (IMP)device_init);
  }
  pthread_mutex_unlock(&gLock);
  return 1;
}

// Called by the shim's constructor when this process's Metal is refused (installed build): only the admission hook,
// which refuses every managed driver's devices (hao_device_admission) and leaves every other device alone.
__attribute__((visibility("default"))) int hao_selectors_guard(const void *metal, void (*say)(const char *, ...)) {
  gSay = say;
  gAttach = 0;
  return hook_device_init(metal, say);
}

// Called by the shim's constructor once Metal27 is recognised (STUB: its mach header). Returns 1 when the selectors
// will be added at the first admitted device of a driver image. The admission hook is installed whatever
// HAO_METAL27_SELECTORS says (that switch only leaves the selectors out). Exported for the host test (STUB: the host's
// Metal).
__attribute__((visibility("default"))) int hao_selectors_install(const void *stub, void (*say)(const char *, ...)) {
  const char *off = getenv("HAO_METAL27_SELECTORS");
  gSay = say;
  gAttach = !(off && !strcmp(off, "0"));
  if (!gAttach && say) say("[shim] selectors: off (HAO_METAL27_SELECTORS=0)\n");
  if (!hook_device_init(stub, say)) return 0;
  if (gAttach && say) say("[shim] selectors: attach at the first device of a driver image\n");
  return gAttach;
}
