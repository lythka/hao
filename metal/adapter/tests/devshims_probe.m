// devshims_probe [--load DRIVER --class CLASS] (x86_64; the installed system, or tests/test_devshims.py on this host):
// the device-side shims a driver loads weakly (the HD 4000 pack: libargbuf, libmetal-framebuffer, libhd4000-planes)
// and whether they work. Prints one JSON object:
//   "driver": the device class's image, and for each LC_LOAD_WEAK_DYLIB it names: loaded or not, the image path dyld
//     loaded, its LC_UUID and current version, the sha256 of that file (to compare with the pack's manifest), and the
//     image answering each selector the shim is known by (a block IMP is attributed to its invoke function's image);
//   "functional" (the default device; not with --class): an argument buffer read and written by a kernel
//     (out[i] = in[i] * 2 + 1 through two buffer members), a fragment function reading its colour attachment
//     ([[color(0)]], cleared to 0.25: 0.5 expected), and plane 1 of a two-plane IOSurface whose planes have different
//     row pitches, read back through a texture of that plane.
// --load DRIVER --class CLASS: dlopen DRIVER and inspect CLASS instead of the default device's class (host test).
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#import <IOSurface/IOSurface.h>
#include <CommonCrypto/CommonDigest.h>
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <objc/runtime.h>

static const struct { const char *leaf, *cls, *sel; } kKnown[] = {
  {"libargbuf.dylib", "device", "newIndirectArgumentEncoderWithLayout:"},
  {"libhd4000-planes.dylib", "device", "newTextureWithDescriptor:iosurface:plane:"},
  {"libmetal-framebuffer.dylib", "device", "newRenderPipelineStateWithDescriptor:options:reflection:error:"},
};

static const struct mach_header_64 *header_named(const char *path, uint32_t *index) {
  for (uint32_t i = 0; i < _dyld_image_count(); i++)
    if (!strcmp(_dyld_get_image_name(i), path)) { if (index) *index = i; return (const void *)_dyld_get_image_header(i); }
  return NULL;
}
static NSString *uuid_of(const struct mach_header_64 *h, uint32_t *version) {
  const uint8_t *p = (const uint8_t *)(h + 1);
  NSString *u = nil;
  for (uint32_t i = 0; i < h->ncmds; i++, p += ((const struct load_command *)p)->cmdsize) {
    const struct load_command *lc = (const void *)p;
    if (lc->cmd == LC_UUID) u = [[[NSUUID alloc] initWithUUIDBytes:((const struct uuid_command *)p)->uuid] UUIDString];
    if (lc->cmd == LC_ID_DYLIB && version) *version = ((const struct dylib_command *)p)->dylib.current_version;
  }
  return u;
}
static NSString *file_sha(NSString *path) {
  NSData *d = [NSData dataWithContentsOfFile:path];
  if (!d) return (id)[NSNull null];
  uint8_t md[CC_SHA256_DIGEST_LENGTH]; CC_SHA256(d.bytes, (CC_LONG)d.length, md);
  NSMutableString *s = [NSMutableString string];
  for (int i = 0; i < CC_SHA256_DIGEST_LENGTH; i++) [s appendFormat:@"%02x", md[i]];
  return s;
}
struct Block { void *isa; int flags, reserved; void *invoke; };
static NSString *owner(Class c, const char *sel) {
  Method m = class_getInstanceMethod(c, sel_registerName(sel));
  if (!m) return (id)[NSNull null];
  IMP imp = method_getImplementation(m);
  id blk = imp_getBlock(imp);
  const void *code = blk ? ((__bridge struct Block *)blk)->invoke : (const void *)imp;
  Dl_info i;
  return dladdr(code, &i) && i.dli_fname ? @(i.dli_fname) : (id)[NSNull null];
}

static NSDictionary *driver(Class cls) {
  const char *img = class_getImageName(cls);
  const struct mach_header_64 *h = img ? header_named(img, NULL) : NULL;
  if (!h) return @{@"class": @(class_getName(cls)), @"image": (id)[NSNull null]};
  NSMutableArray *weak = [NSMutableArray new];
  const uint8_t *p = (const uint8_t *)(h + 1);
  for (uint32_t i = 0; i < h->ncmds; i++, p += ((const struct load_command *)p)->cmdsize) {
    const struct dylib_command *d = (const void *)p;
    if (d->cmd != LC_LOAD_WEAK_DYLIB) continue;
    const char *name = (const char *)p + d->dylib.name.offset;
    NSMutableDictionary *w = [@{@"name": @(name)} mutableCopy];
    void *hd = dlopen(name, RTLD_NOLOAD | RTLD_LAZY);
    w[@"loaded"] = @(hd != NULL);
    if (hd) {
      // the image dyld loaded for that name: the one whose handle it is
      for (uint32_t k = 0; k < _dyld_image_count(); k++) {
        void *o = dlopen(_dyld_get_image_name(k), RTLD_NOLOAD | RTLD_LAZY);
        if (o) dlclose(o);
        if (o != hd) continue;
        uint32_t ver = 0;
        w[@"path"] = @(_dyld_get_image_name(k));
        w[@"uuid"] = uuid_of((const void *)_dyld_get_image_header(k), &ver) ?: (id)[NSNull null];
        w[@"version"] = [NSString stringWithFormat:@"%u.%u.%u", ver >> 16, (ver >> 8) & 0xff, ver & 0xff];
        w[@"sha256"] = file_sha(w[@"path"]);
        break;
      }
      dlclose(hd);
    }
    const char *leaf = strrchr(name, '/') ? strrchr(name, '/') + 1 : name;
    for (size_t k = 0; k < sizeof kKnown / sizeof *kKnown; k++)
      if (!strcmp(leaf, kKnown[k].leaf)) {
        NSString *o = owner(cls, kKnown[k].sel);
        w[@"selector"] = @(kKnown[k].sel);
        w[@"answered_by"] = o;
        w[@"answered_by_it"] = @(w[@"path"] && [o isKindOfClass:NSString.class] && [o isEqualToString:w[@"path"]]);
      }
    [weak addObject:w];
  }
  return @{@"class": @(class_getName(cls)), @"image": @(img), @"weak": weak};
}

static NSString *run(id<MTLCommandBuffer> cb) {
  [cb commit]; [cb waitUntilCompleted];
  return cb.error ? cb.error.localizedDescription : nil;
}
static NSDictionary *argbuf(id<MTLDevice> d, id<MTLCommandQueue> q) {
  NSString *src = @"#include <metal_stdlib>\nusing namespace metal;\n"
                   "struct AB { device const float *in [[id(0)]]; device float *out [[id(1)]]; };\n"
                   "kernel void k(constant AB &ab [[buffer(0)]], uint i [[thread_position_in_grid]]) { ab.out[i] = ab.in[i] * 2 + 1; }\n";
  NSError *e = nil;
  id<MTLLibrary> lib = [d newLibraryWithSource:src options:nil error:&e];
  id<MTLFunction> f = [lib newFunctionWithName:@"k"];
  id<MTLComputePipelineState> ps = f ? [d newComputePipelineStateWithFunction:f error:&e] : nil;
  if (!ps) return @{@"result": @"no-pipeline", @"error": e.localizedDescription ?: @""};
  id<MTLArgumentEncoder> ae = [f newArgumentEncoderWithBufferIndex:0];
  if (!ae) return @{@"result": @"no-encoder"};
  enum { N = 64 };
  float in[N]; for (int i = 0; i < N; i++) in[i] = i;
  id<MTLBuffer> bi = [d newBufferWithBytes:in length:sizeof in options:MTLResourceStorageModeShared];
  id<MTLBuffer> bo = [d newBufferWithLength:sizeof in options:MTLResourceStorageModeShared];
  id<MTLBuffer> ab = [d newBufferWithLength:ae.encodedLength options:MTLResourceStorageModeShared];
  [ae setArgumentBuffer:ab offset:0]; [ae setBuffer:bi offset:0 atIndex:0]; [ae setBuffer:bo offset:0 atIndex:1];
  id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLComputeCommandEncoder> ce = [cb computeCommandEncoder];
  [ce setComputePipelineState:ps]; [ce setBuffer:ab offset:0 atIndex:0];
  [ce useResource:bi usage:MTLResourceUsageRead]; [ce useResource:bo usage:MTLResourceUsageWrite];
  [ce dispatchThreads:MTLSizeMake(N, 1, 1) threadsPerThreadgroup:MTLSizeMake(16, 1, 1)];
  [ce endEncoding];
  NSString *err = run(cb);
  int ok = 0; const float *o = bo.contents;
  for (int i = 0; i < N; i++) ok += o[i] == in[i] * 2 + 1;
  return @{@"result": !err && ok == N ? @"PASS" : @"FAIL", @"exact": @(ok), @"of": @(N), @"error": err ?: @""};
}
static NSDictionary *framebuffer(id<MTLDevice> d, id<MTLCommandQueue> q) {
  NSString *src = @"#include <metal_stdlib>\nusing namespace metal;\n"
                   "vertex float4 v(uint i [[vertex_id]]) { return float4(i == 1 ? 3.0 : -1.0, i == 2 ? 3.0 : -1.0, 0, 1); }\n"
                   "fragment float4 f(float4 c [[color(0)]]) { return c * 2; }\n";
  NSError *e = nil;
  id<MTLLibrary> lib = [d newLibraryWithSource:src options:nil error:&e];
  MTLRenderPipelineDescriptor *pd = [MTLRenderPipelineDescriptor new];
  pd.vertexFunction = [lib newFunctionWithName:@"v"]; pd.fragmentFunction = [lib newFunctionWithName:@"f"];
  pd.colorAttachments[0].pixelFormat = MTLPixelFormatRGBA8Unorm;
  id<MTLRenderPipelineState> ps = lib ? [d newRenderPipelineStateWithDescriptor:pd error:&e] : nil;
  if (!ps) return @{@"result": @"no-pipeline", @"error": e.localizedDescription ?: @""};
  MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA8Unorm width:8 height:8 mipmapped:NO];
  td.usage = MTLTextureUsageRenderTarget; td.storageMode = MTLStorageModeManaged;
  id<MTLTexture> t = [d newTextureWithDescriptor:td];
  MTLRenderPassDescriptor *rp = [MTLRenderPassDescriptor renderPassDescriptor];
  rp.colorAttachments[0].texture = t; rp.colorAttachments[0].loadAction = MTLLoadActionClear;
  rp.colorAttachments[0].clearColor = MTLClearColorMake(0.25, 0.25, 0.25, 0.25); rp.colorAttachments[0].storeAction = MTLStoreActionStore;
  id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLRenderCommandEncoder> re = [cb renderCommandEncoderWithDescriptor:rp];
  [re setRenderPipelineState:ps]; [re drawPrimitives:MTLPrimitiveTypeTriangle vertexStart:0 vertexCount:3]; [re endEncoding];
  id<MTLBlitCommandEncoder> be = [cb blitCommandEncoder]; [be synchronizeResource:t]; [be endEncoding];
  NSString *err = run(cb);
  uint8_t px[8 * 8 * 4]; [t getBytes:px bytesPerRow:32 fromRegion:MTLRegionMake2D(0, 0, 8, 8) mipmapLevel:0];
  int ok = 0; for (int i = 0; i < 64 * 4; i++) ok += px[i] >= 126 && px[i] <= 130;     // 0.25 * 2 = 0.5
  return @{@"result": !err && ok == 256 ? @"PASS" : @"FAIL", @"exact": @(ok), @"of": @256, @"first": @(px[0]), @"error": err ?: @""};
}
static NSDictionary *plane(id<MTLDevice> d) {
  // 2 planes of one byte per element; plane 1 rows padded to 256 bytes, plane 0 to 64: the pitches differ
  NSDictionary *p0 = @{(id)kIOSurfacePlaneWidth: @16, (id)kIOSurfacePlaneHeight: @8, (id)kIOSurfacePlaneBytesPerElement: @1,
                       (id)kIOSurfacePlaneBytesPerRow: @64, (id)kIOSurfacePlaneOffset: @0, (id)kIOSurfacePlaneSize: @(64 * 8)};
  NSDictionary *p1 = @{(id)kIOSurfacePlaneWidth: @16, (id)kIOSurfacePlaneHeight: @8, (id)kIOSurfacePlaneBytesPerElement: @1,
                       (id)kIOSurfacePlaneBytesPerRow: @256, (id)kIOSurfacePlaneOffset: @(4096), (id)kIOSurfacePlaneSize: @(256 * 8)};
  IOSurfaceRef s = IOSurfaceCreate((__bridge CFDictionaryRef)@{(id)kIOSurfaceWidth: @16, (id)kIOSurfaceHeight: @8,
      (id)kIOSurfacePixelFormat: @('L008'), (id)kIOSurfaceAllocSize: @(8192), (id)kIOSurfacePlaneInfo: @[p0, p1]});
  if (!s) return @{@"result": @"no-surface"};
  IOSurfaceLock(s, 0, NULL);
  uint8_t *b1 = IOSurfaceGetBaseAddressOfPlane(s, 1); size_t r1 = IOSurfaceGetBytesPerRowOfPlane(s, 1);
  for (int y = 0; y < 8; y++) for (int x = 0; x < 16; x++) b1[y * r1 + x] = (uint8_t)(y * 16 + x);
  IOSurfaceUnlock(s, 0, NULL);
  MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatR8Unorm width:16 height:8 mipmapped:NO];
  td.usage = MTLTextureUsageShaderRead; td.storageMode = MTLStorageModeManaged;
  id<MTLTexture> t = [d newTextureWithDescriptor:td iosurface:s plane:1];
  if (!t) { CFRelease(s); return @{@"result": @"no-texture", @"rows": @[@(IOSurfaceGetBytesPerRowOfPlane(s, 0)), @(r1)]}; }
  uint8_t px[16 * 8]; [t getBytes:px bytesPerRow:16 fromRegion:MTLRegionMake2D(0, 0, 16, 8) mipmapLevel:0];
  int ok = 0; for (int i = 0; i < 128; i++) ok += px[i] == (uint8_t)i;
  NSDictionary *r = @{@"result": ok == 128 ? @"PASS" : @"FAIL", @"exact": @(ok), @"of": @128,
                      @"rows": @[@(IOSurfaceGetBytesPerRowOfPlane(s, 0)), @(r1)]};
  CFRelease(s);
  return r;
}

int main(int argc, char **argv) {
  @autoreleasepool {
    NSMutableDictionary *R = [NSMutableDictionary new];
    const char *load = NULL, *cls = NULL;
    for (int i = 1; i + 1 < argc; i += 2) {
      if (!strcmp(argv[i], "--load")) load = argv[i + 1];
      else if (!strcmp(argv[i], "--class")) cls = argv[i + 1];
    }
    if (load && !dlopen(load, RTLD_NOW)) { fprintf(stderr, "dlopen: %s\n", dlerror()); return 2; }
    id<MTLDevice> d = cls ? nil : MTLCreateSystemDefaultDevice();
    Class c = cls ? objc_getClass(cls) : [(id)d class];
    if (!c) { fprintf(stderr, "no device or class\n"); return 2; }
    R[@"driver"] = driver(c);
    if (d) {
      R[@"device"] = d.name;
      id<MTLCommandQueue> q = [d newCommandQueue];
      R[@"functional"] = @{@"argbuf": argbuf(d, q), @"framebuffer": framebuffer(d, q), @"plane": plane(d)};
    }
    printf("%s\n", [[[NSString alloc] initWithData:[NSJSONSerialization dataWithJSONObject:R options:NSJSONWritingSortedKeys error:nil]
                                          encoding:NSUTF8StringEncoding] UTF8String]);
  }
  return 0;
}
