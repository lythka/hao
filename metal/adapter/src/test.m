// metal-adapter-test (x86_64): one compute kernel on the GPU checked against a CPU reference, or one draw read back.
//   metal-adapter-test KERNEL METALLIB      KERNEL = add1 | saxpy_long_name | source (MSL compiled at run time)
//                                                  | render-color | render-texture | render-source (see run_render)
//                                                  | fc-compute | fc-render (function constants: lib constants-*.metallib)
//                                                  | fc-coredisplay (METALLIB = CoreDisplay's default.metallib)
//                                                  | fc-all (every function of METALLIB with function constants,
//                                                    specialized with all constants 0; compile only)
//                                                  | stitch (METALLIB = stitch-27.metallib: a stitched function,
//                                                    mulf(addf(a, b), c); a type-14 request; compile only)
//                                                  | stitch-kernel (stitch-27.metallib: CoreImage's form, a stitched
//                                                    kernel with an early return, run and read back)
//                                                  | linked (linked-27.metallib: a kernel that calls a function linked
//                                                    from linkedfn-27.metallib, MTLLinkedFunctions.privateFunctions)
//                                                  | fnptr (fnptr-27.metallib: function pointers, a kernel calling
//                                                    through a visible function table and one through taken
//                                                    addresses; MTLLinkedFunctions.functions, function handles)
//                                                  | fnptr-render (fnptr-27.metallib: a fragment stage calling
//                                                    through a table, as render-color otherwise)
//                                                  | stitch-reflect (stitch-27.metallib: the return type and arguments
//                                                    of a [[stitchable]] function, a reflection-only type-10 request)
//                                                  | binary-archive (METALLIB = a binary archive file, RenderBox's
//                                                    archive.metallib: -newBinaryArchiveWithDescriptor:error:)
//                                                  | device-info (METALLIB unused: the device's family and
//                                                    capability answers, one line each)
//                                                  | async (METALLIB = render-27.metallib: 8 libraries from source
//                                                    and their compute pipelines with completion handlers, 2 render
//                                                    pipelines with one, and 8 compute pipelines made at once from 8
//                                                    threads; compile only)
//      fc-*: HAO_FC_SPECIALIZED=1 specializes with a specializedName, as QuartzCore does (new_specialized)
// Whatever Metal the process links (/System/.../Metal) is used: OCLP's wrapper + MetalOld normally, the bundle's
// Metal27 when DYLD_FRAMEWORK_PATH points at the bundle's fw/. Prints the Metal images loaded, the device, the
// pipeline (threadExecutionWidth, maxTotalThreadsPerThreadgroup) and one line
//   RESULT kernel=K status=PASS|FAIL|COMPILE-OK|UNSUPPORTED|SETUP-ERROR|NO-DEVICE|NO-LIBRARY|NO-PIPELINE|GPU-ERROR|CRASH|TIMEOUT ...
// then releases everything and prints TEARDOWN kernel=K status=OK|CRASH|TIMEOUT.
// Env: HAO_DEVICE=auto (default: MTLCreateSystemDefaultDevice, then manual) | default | manual
//      (manual = load the IOAccelerator's MetalPluginName bundle and -initWithAcceleratorPort: on the service).
//      Host replay only: HAO_ACCEL_PORT (fake port), HAO_DEVICE_CLASS, HAO_DRIVER_BUNDLE.
//      HAO_COMPILE_ONLY=1 stops after the pipeline. HAO_TIMEOUT seconds (default 120).
//      HAO_TEST_MAX_THREADS=N: a compute kernel's pipeline from a descriptor whose maxTotalThreadsPerThreadgroup is N.
//      HAO_EXPECT=adapter|control: SETUP-ERROR unless the bundle shim is (adapter) / is not (control) loaded.
// Crashes and timeouts are caught and reported (no crash report is written); exit 0 only on PASS / COMPILE-OK.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#import <CoreImage/CoreImage.h>
#import <IOKit/IOKitLib.h>
#include <dlfcn.h>
#include <execinfo.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <math.h>
#include <objc/message.h>
#include <objc/runtime.h>
#include <signal.h>
#include <sys/ucontext.h>
#include <unistd.h>

static const char *gKernel = "?";
static volatile int gTeardown;  // set once RESULT is printed: what follows is releasing the objects
static void say(const char *s) { write(2, s, strlen(s)); }
// the faulting thread's frames from the signal context (backtrace() from the handler stops at _sigtramp under Rosetta)
static void context_frames(void *ucv) {
#if defined(__x86_64__)
  ucontext_t *uc = ucv; char line[512]; Dl_info i;
  uintptr_t pc = uc->uc_mcontext->__ss.__rip, *fp = (uintptr_t *)uc->uc_mcontext->__ss.__rbp;
  if (!pc && uc->uc_mcontext->__ss.__rsp) {   // a call through a null pointer: the caller is at the top of the stack
    say("[test]   #- 0x0 (a call to address 0)\n");
    pc = *(uintptr_t *)uc->uc_mcontext->__ss.__rsp;
  }
  for (int n = 0; n < 32 && pc; n++) {
    int k = dladdr((void *)pc, &i);
    snprintf(line, sizeof line, "[test]   #%d %#lx %s %s + %#lx\n", n, (unsigned long)pc, k && i.dli_fname ? i.dli_fname : "?",
             k && i.dli_sname ? i.dli_sname : "?", k ? (unsigned long)(pc - (uintptr_t)(i.dli_saddr ? i.dli_saddr : i.dli_fbase)) : 0UL);
    say(line);
    if (!fp || ((uintptr_t)fp & 7)) break;
    pc = fp[1]; fp = (uintptr_t *)fp[0];
  }
#else
  (void)ucv;
#endif
}
static void on_fatal_ctx(int sig, siginfo_t *si, void *uc) {
  char line[256];
  snprintf(line, sizeof line, "[test] CRASH signal %d (%s)%s at %p\n", sig, strsignal(sig), gTeardown ? " during teardown" : "",
           si ? si->si_addr : NULL); say(line);
  context_frames(uc);
  if (gTeardown) snprintf(line, sizeof line, "TEARDOWN kernel=%s status=CRASH signal=%d\n", gKernel, sig);
  else snprintf(line, sizeof line, "RESULT kernel=%s status=CRASH signal=%d\n", gKernel, sig);
  write(1, line, strlen(line));
  _exit(gTeardown ? 100 + sig : 128 + sig);
}
static void on_alarm(int sig) {
  (void)sig; char line[256];
  if (gTeardown) snprintf(line, sizeof line, "TEARDOWN kernel=%s status=TIMEOUT\n", gKernel);
  else snprintf(line, sizeof line, "RESULT kernel=%s status=TIMEOUT\n", gKernel);
  write(1, line, strlen(line));
  _exit(124);
}
static int result(const char *status, NSString *detail) {
  char line[2048];
  snprintf(line, sizeof line, "RESULT kernel=%s status=%s %s\n", gKernel, status, detail ? detail.UTF8String : "");
  fflush(stderr); printf("%s", line); fflush(stdout);
  gTeardown = 1;
  return (!strcmp(status, "PASS") || !strcmp(status, "COMPILE-OK")) ? 0 : 1;
}

static void uuid_of(const struct mach_header *h, char out[37]) {
  const uint8_t *p = (const uint8_t *)((const struct mach_header_64 *)h + 1); out[0] = 0;
  for (uint32_t i = 0; i < h->ncmds; i++) {
    const struct load_command *lc = (const void *)p;
    if (lc->cmd == LC_UUID) { const uint8_t *u = ((const struct uuid_command *)lc)->uuid;
      snprintf(out, 37, "%02X%02X%02X%02X-%02X%02X-%02X%02X-%02X%02X-%02X%02X%02X%02X%02X%02X", u[0], u[1], u[2], u[3], u[4],
               u[5], u[6], u[7], u[8], u[9], u[10], u[11], u[12], u[13], u[14], u[15]); return; }
    p += lc->cmdsize; }
}
static void print_images(const char *when) {
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const char *n = _dyld_get_image_name(i);
    if (!n || !(strstr(n, "/Metal.framework/") || strstr(n, "MetalOld") || strstr(n, "HaoMetalShim") ||
                strstr(n, "MTLCompiler") || strstr(n, "GPUCompiler.framework/Versions/3802/Libraries/libLLVM") ||
                strstr(n, "GPUCompiler.framework/Versions/31001/Libraries/libLLVM") || strstr(n, "MTLDriver") ||
                strstr(n, "libMTLIntelCompilerPlugin") || strstr(n, "libigdmd")))
      continue;
    char u[37]; uuid_of(_dyld_get_image_header(i), u);
    fprintf(stderr, "[test] image(%s) %s uuid %s\n", when, n, u);
  }
}

static id<MTLDevice> manual_device(void) {
  const char *portEnv = getenv("HAO_ACCEL_PORT");
  io_service_t svc = 0; NSString *bundlePath = nil, *className = nil;
  if (portEnv) {  // host replay: a fake port served by the replay interposer
    svc = (io_service_t)strtoul(portEnv, NULL, 0);
    bundlePath = @(getenv("HAO_DRIVER_BUNDLE") ?: ""); className = @(getenv("HAO_DEVICE_CLASS") ?: "MTLIGAccelDevice");
  } else {
    io_iterator_t it = 0;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, IOServiceMatching("IOAccelerator"), &it) != KERN_SUCCESS) {
      fprintf(stderr, "[test] manual: no IOAccelerator services\n"); return nil; }
    io_service_t s;
    while ((s = IOIteratorNext(it))) {
      CFTypeRef pn = IORegistryEntryCreateCFProperty(s, CFSTR("MetalPluginName"), kCFAllocatorDefault, 0);
      CFTypeRef pc = IORegistryEntryCreateCFProperty(s, CFSTR("MetalPluginClassName"), kCFAllocatorDefault, 0);
      io_name_t cls = ""; IOObjectGetClass(s, cls);
      fprintf(stderr, "[test] manual: IOAccelerator %s MetalPluginName=%s MetalPluginClassName=%s\n", cls,
              pn ? [(__bridge NSString *)pn UTF8String] : "-", pc ? [(__bridge NSString *)pc UTF8String] : "-");
      if (!svc && pn && pc && CFGetTypeID(pn) == CFStringGetTypeID() && CFGetTypeID(pc) == CFStringGetTypeID()) {
        svc = s; bundlePath = [NSString stringWithFormat:@"/System/Library/Extensions/%@.bundle", (__bridge NSString *)pn];
        className = [(__bridge NSString *)pc copy];
      } else IOObjectRelease(s);
      if (pn) CFRelease(pn);
      if (pc) CFRelease(pc);
    }
    IOObjectRelease(it);
    if (!svc) { fprintf(stderr, "[test] manual: no IOAccelerator with a Metal plugin\n"); return nil; }
  }
  NSBundle *b = [NSBundle bundleWithPath:bundlePath]; NSError *e = nil;
  if (![b loadAndReturnError:&e]) { fprintf(stderr, "[test] manual: bundle %s: %s\n", bundlePath.UTF8String, e.description.UTF8String); return nil; }
  Class C = NSClassFromString(className);
  fprintf(stderr, "[test] manual: bundle %s class %s -> %p, port %#x\n", bundlePath.UTF8String, className.UTF8String, (__bridge void *)C, svc);
  if (!C) return nil;
  id dev = ((id (*)(id, SEL, unsigned))objc_msgSend)([C alloc], sel_registerName("initWithAcceleratorPort:"), svc);
  if (!dev) { fprintf(stderr, "[test] manual: initWithAcceleratorPort: returned nil\n"); return nil; }
  static const char *inits[] = {"initLimits", "initFeatureQueries"};
  for (int k = 0; k < 2; k++)
    if ([dev respondsToSelector:sel_registerName(inits[k])]) ((void (*)(id, SEL))objc_msgSend)(dev, sel_registerName(inits[k]));
  fprintf(stderr, "[test] manual: device created, initLimits + initFeatureQueries called\n");
  return dev;
}

static id<MTLDevice> make_device(NSString **how) {
  const char *mode = getenv("HAO_DEVICE") ?: "auto";
  if (getenv("HAO_ACCEL_PORT")) mode = "manual";
  if (strcmp(mode, "manual")) {
    id<MTLDevice> d = MTLCreateSystemDefaultDevice();
    fprintf(stderr, "[test] MTLCreateSystemDefaultDevice -> %p\n", (__bridge void *)d);
    if (d) { *how = @"default"; return d; }
    NSArray *all = MTLCopyAllDevices();
    fprintf(stderr, "[test] MTLCopyAllDevices -> %lu device(s)\n", (unsigned long)all.count);
    if (all.count) { *how = @"copyall"; return all[0]; }
    if (!strcmp(mode, "default")) return nil;
  }
  *how = @"manual";
  return manual_device();
}

static NSString *const kSource =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "kernel void scale2(device float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) { a[i] = a[i] * 2.0f + 0.5f; }\n";

static int run(char **argv);
int main(int argc, char **argv) {
  setvbuf(stdout, NULL, _IOLBF, 0);
  if (argc < 3) { fprintf(stderr, "usage: metal-adapter-test add1|saxpy_long_name|source|render-color|render-texture|render-source METALLIB\n"); return 2; }
  gKernel = argv[1];
  static char altstack[1 << 16]; stack_t ss = {.ss_sp = altstack, .ss_size = sizeof altstack};
  sigaltstack(&ss, NULL);
  struct sigaction sa = {.sa_sigaction = on_fatal_ctx, .sa_flags = SA_ONSTACK | SA_RESETHAND | SA_SIGINFO};
  static const int sigs[] = {SIGSEGV, SIGBUS, SIGILL, SIGABRT, SIGFPE, SIGTRAP, SIGSYS};
  for (int k = 0; k < 7; k++) sigaction(sigs[k], &sa, NULL);
  signal(SIGALRM, on_alarm);
  alarm(getenv("HAO_TIMEOUT") ? (unsigned)atoi(getenv("HAO_TIMEOUT")) : 120);

  fprintf(stderr, "[test] pid %d kernel %s metallib %s\n", getpid(), argv[1], argv[2]);
  static const char *envs[] = {"DYLD_FRAMEWORK_PATH", "DYLD_INSERT_LIBRARIES", "HAO_METAL27_INTERNAL",
                               "MTL_MONOLITHIC_COMPILER", "HAO_DEVICE", "HAO_DOWNGRADE_TEMPLATE"};
  for (int k = 0; k < 6; k++) fprintf(stderr, "[test] env %s=%s\n", envs[k], getenv(envs[k]) ?: "(unset)");
  print_images("start");
  int rc;
  @autoreleasepool { rc = run(argv); }  // pipeline, library, queue, buffers and device are released here
  printf("TEARDOWN kernel=%s status=OK\n", gKernel);
  return rc;
}

static int image_loaded(const char *needle) {
  for (uint32_t i = 0; i < _dyld_image_count(); i++) { const char *n = _dyld_get_image_name(i); if (n && strstr(n, needle)) return 1; }
  return 0;
}
static int compile_only(void) { const char *c = getenv("HAO_COMPILE_ONLY"); return c && *c; }

// MTLStorageModeManaged and synchronizeResource: are deprecated in the macOS 27 SDK (no effect on Apple silicon); on
// the Intel GPU they are the way to read a texture back.
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
// HAO_REFLECTION=1: create pipelines with MTLPipelineOptionArgumentInfo and print the argument reflection, one line
// per argument (the image's libmetal-framebuffer hook asks for it on every render pipeline, as many apps do). 27's
// Metal parses the reflection 3802 returns only when it is asked for.
static int want_reflection(void) { const char *r = getenv("HAO_REFLECTION"); return r && *r && strcmp(r, "0"); }
static void reflect(const char *stage, NSArray<MTLArgument *> *args) {
  fprintf(stderr, "[test] reflection %s %s%lu arguments\n", stage, args ? "" : "(nil) ", (unsigned long)args.count);
  for (MTLArgument *a in args)
    fprintf(stderr, "[test] reflection %s name=%s type=%ld index=%lu active=%d access=%ld bufferAlignment=%lu "
            "bufferDataSize=%lu bufferDataType=%ld textureType=%ld textureDataType=%ld arrayLength=%lu\n", stage,
            a.name.UTF8String, (long)a.type, (unsigned long)a.index, a.isActive, (long)a.access,
            a.type == MTLArgumentTypeBuffer ? (unsigned long)a.bufferAlignment : 0,
            a.type == MTLArgumentTypeBuffer ? (unsigned long)a.bufferDataSize : 0,
            a.type == MTLArgumentTypeBuffer ? (long)a.bufferDataType : 0,
            a.type == MTLArgumentTypeTexture ? (long)a.textureType : 0,
            a.type == MTLArgumentTypeTexture ? (long)a.textureDataType : 0, (unsigned long)a.arrayLength);
}
// ---- render: one draw into a 64x64 RGBA8 texture, read back and checked pixel by pixel
//   render-color    lib's tri_vertex + solid_fragment: the lower-left half triangle (px < py) in the constant colour
//                   (setFragmentBytes), the rest the clear colour; the diagonal px == py is not checked
//   render-texture  tri_vertex + tex_fragment: a triangle covering the target samples a 4x4 texture (nearest,
//                   setFragmentTexture + setFragmentSamplerState): pixel (x, y) = texel (x / 16, y / 16)
//   render-source   as render-color, with the shaders compiled from MSL at run time
static NSString *const kRenderSource =
  @"#include <metal_stdlib>\nusing namespace metal;\nstruct VOut { float4 pos [[position]]; };\n"
   "vertex VOut src_vertex(device const float2 *pos [[buffer(0)]], uint vid [[vertex_id]]) {\n"
   "  VOut o; o.pos = float4(pos[vid], 0.0f, 1.0f); return o; }\n"
   "fragment float4 src_fragment(VOut in [[stage_in]], constant float4 &color [[buffer(0)]]) { return color; }\n";
enum { RW = 64, RH = 64, TW = 4 };
static void texel(unsigned x, unsigned y, uint8_t out[4]) {
  out[0] = (uint8_t)(20 + 60 * x); out[1] = (uint8_t)(20 + 60 * y); out[2] = (uint8_t)(200 - 25 * (x + y)); out[3] = 255;
}

// HAO_FC_SPECIALIZED=1: specialize through an MTLFunctionDescriptor with a specializedName (NAME_hao_spec), as
// QuartzCore's load_shader_function does, and require the function to carry that name; else newFunctionWithName:
// constantValues:error:.
static id<MTLFunction> new_specialized(id<MTLLibrary> lib, NSString *name, MTLFunctionConstantValues *cv, NSError **e) {
  const char *sp = getenv("HAO_FC_SPECIALIZED");
  if (!sp || strcmp(sp, "1")) return [lib newFunctionWithName:name constantValues:cv error:e];
  MTLFunctionDescriptor *d = [MTLFunctionDescriptor functionDescriptor];
  d.name = name;
  d.specializedName = [name stringByAppendingString:@"_hao_spec"];
  d.constantValues = cv;
  id<MTLFunction> f = [lib newFunctionWithDescriptor:d error:e];
  if (f && ![f.name isEqualToString:d.specializedName]) {
    fprintf(stderr, "[test] %s specialized as %s, not %s\n", name.UTF8String, f.name.UTF8String, d.specializedName.UTF8String);
    return nil;
  }
  return f;
}

// fc-compute, fc-render: the functions of constants.metal specialized with these values (fc_add 3, fc_flag true,
// fc_scale 1, fc_color render-color's colour), so fc-compute gives a[i] = i + 3 and fc-render render-color's pixels.
static id<MTLFunction> specialized(id<MTLLibrary> lib, NSString *name) {
  MTLFunctionConstantValues *cv = [MTLFunctionConstantValues new];
  const float add = 3.0f, scale = 1.0f, color[4] = {1.0f, 0.2f, 0.6f, 1.0f}; const bool flag = true;
  [cv setConstantValue:&add type:MTLDataTypeFloat atIndex:0];
  [cv setConstantValue:&flag type:MTLDataTypeBool atIndex:1];
  [cv setConstantValue:&scale type:MTLDataTypeFloat atIndex:2];
  [cv setConstantValue:color type:MTLDataTypeFloat4 atIndex:3];
  NSError *e = nil;
  id<MTLFunction> f = new_specialized(lib, name, cv, &e);
  fprintf(stderr, "[test] specialized %s %s error=%s\n", name.UTF8String, f ? "OK" : "FAIL", e ? e.localizedDescription.UTF8String : "-");
  return f;
}

// fc-coredisplay: WindowServer's first pipeline (CoreDisplay::MetalDevice::GetGPUPassRenderPipelineState): the
// system's CoreDisplay default.metallib, ViewportToNDC + GPUPass specialized with its two uint constants
// availableFeatures (0) and optionalFeatures (1), from HAO_FC_AVAILABLE and HAO_FC_OPTIONAL (default 0). Compile only:
// nothing is drawn (HAO_COMPILE_ONLY is implied).
static id<MTLFunction> gpupass(id<MTLLibrary> lib) {
  MTLFunctionConstantValues *cv = [MTLFunctionConstantValues new];
  const char *a = getenv("HAO_FC_AVAILABLE"), *o = getenv("HAO_FC_OPTIONAL");
  uint32_t av = a ? (uint32_t)strtoul(a, NULL, 0) : 0, op = o ? (uint32_t)strtoul(o, NULL, 0) : 0;
  [cv setConstantValue:&av type:MTLDataTypeUInt atIndex:0];
  [cv setConstantValue:&op type:MTLDataTypeUInt atIndex:1];
  NSError *e = nil;
  id<MTLFunction> f = new_specialized(lib, @"GPUPass", cv, &e);
  fprintf(stderr, "[test] specialized GPUPass available=%#x optional=%#x %s error=%s\n", av, op, f ? "OK" : "FAIL",
          e ? e.localizedDescription.UTF8String : "-");
  return f;
}

static const char *obj(id o);
static unsigned long long handle_id(id h);
static int run_render(id<MTLDevice> dev, NSString *how, char **argv) {
  const char *k = argv[1];
  int tex = !strcmp(k, "render-texture"), src = !strcmp(k, "render-source"), fc = !strcmp(k, "fc-render"),
      cd = !strcmp(k, "fc-coredisplay"), fp = !strcmp(k, "fnptr-render");
  if (!tex && !src && !fc && !cd && !fp && strcmp(k, "render-color")) return result("SETUP-ERROR", @"unknown render case");
  NSError *e = nil;
  id<MTLLibrary> lib = src ? [dev newLibraryWithSource:kRenderSource options:nil error:&e]
                           : [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
  fprintf(stderr, "[test] library %s error=%s\n", lib ? "OK" : "FAIL", e ? e.localizedDescription.UTF8String : "-");
  if (!lib) return result("NO-LIBRARY", e.localizedDescription);
  NSString *vn = src ? @"src_vertex" : fc ? @"fc_vertex" : cd ? @"ViewportToNDC" : fp ? @"fp_vertex" : @"tri_vertex",
           *fn = src ? @"src_fragment" : fc ? @"fc_fragment" : cd ? @"GPUPass" : tex ? @"tex_fragment" : fp ? @"fp_fragment" : @"solid_fragment";
  id<MTLFunction> vf = fc ? specialized(lib, vn) : [lib newFunctionWithName:vn],
                  ff = fc ? specialized(lib, fn) : cd ? gpupass(lib) : [lib newFunctionWithName:fn];
  if (!vf || !ff) return result("NO-LIBRARY", [NSString stringWithFormat:@"no function %@", vf ? fn : vn]);
  MTLRenderPipelineDescriptor *pd = [MTLRenderPipelineDescriptor new];
  pd.vertexFunction = vf; pd.fragmentFunction = ff;
  pd.colorAttachments[0].pixelFormat = cd ? MTLPixelFormatBGRA8Unorm : MTLPixelFormatRGBA8Unorm;
  if (fp) {  // the fragment stage links the visible functions its table may hold
    MTLLinkedFunctions *lf = [MTLLinkedFunctions new];
    lf.functions = @[[lib newFunctionWithName:@"twice"], [lib newFunctionWithName:@"add_one"]];
    pd.fragmentLinkedFunctions = lf;
  }
  e = nil;
  MTLRenderPipelineReflection *rr = nil;
  id<MTLRenderPipelineState> pso = want_reflection()
    ? [dev newRenderPipelineStateWithDescriptor:pd options:MTLPipelineOptionArgumentInfo reflection:&rr error:&e]
    : [dev newRenderPipelineStateWithDescriptor:pd error:&e];
  if (want_reflection()) { reflect("vertex", rr.vertexArguments); reflect("fragment", rr.fragmentArguments); }
  print_images("pipeline");
  if (!pso) return result("NO-PIPELINE", e.localizedDescription);
  fprintf(stderr, "[test] pipeline OK class=%s\n", class_getName([(id)pso class]));
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ pipeline=%s", dev.name, how, class_getName([(id)pso class])];
  id<MTLVisibleFunctionTable> ft = nil;
  if (fp) {  // entry 0: twice, from the fragment stage's own handle
    id<MTLFunctionHandle> h = [pso functionHandleWithFunction:[lib newFunctionWithName:@"twice"] stage:MTLRenderStageFragment];
    MTLVisibleFunctionTableDescriptor *vd = [MTLVisibleFunctionTableDescriptor new]; vd.functionCount = 1;
    ft = [pso newVisibleFunctionTableWithDescriptor:vd stage:MTLRenderStageFragment];
    fprintf(stderr, "[test] fnptr fragment handle=%s index=%llu table=%s\n", obj(h), handle_id(h), obj(ft));
    if (!h && !dev.supportsFunctionPointersFromRender)  // the device has none from render stages, and says so
      return result("UNSUPPORTED", [props stringByAppendingString:@" supportsFunctionPointersFromRender=0, no function handle"]);
    if (!h || !ft) return result("NO-PIPELINE", [props stringByAppendingString:@" no function handle or table"]);
    [ft setFunction:h atIndex:0];
    props = [props stringByAppendingFormat:@" handle=%llu", handle_id(h)];
  }
  if (compile_only() || cd) return result("COMPILE-OK", props);

  MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA8Unorm width:RW height:RH mipmapped:NO];
  td.usage = MTLTextureUsageRenderTarget | MTLTextureUsageShaderRead; td.storageMode = MTLStorageModeManaged;
  id<MTLTexture> target = [dev newTextureWithDescriptor:td];
  if (!target) return result("GPU-ERROR", [props stringByAppendingString:@" no render target"]);
  id<MTLTexture> st = nil; id<MTLSamplerState> ss = nil;
  if (tex) {
    MTLTextureDescriptor *sd = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA8Unorm width:TW height:TW mipmapped:NO];
    sd.usage = MTLTextureUsageShaderRead; sd.storageMode = MTLStorageModeManaged;
    st = [dev newTextureWithDescriptor:sd];
    uint8_t px[TW * TW * 4];
    for (unsigned y = 0; y < TW; y++) for (unsigned x = 0; x < TW; x++) texel(x, y, px + (y * TW + x) * 4);
    [st replaceRegion:MTLRegionMake2D(0, 0, TW, TW) mipmapLevel:0 withBytes:px bytesPerRow:TW * 4];
    MTLSamplerDescriptor *smp = [MTLSamplerDescriptor new];
    smp.minFilter = smp.magFilter = MTLSamplerMinMagFilterNearest;
    smp.sAddressMode = smp.tAddressMode = MTLSamplerAddressModeClampToEdge;
    ss = [dev newSamplerStateWithDescriptor:smp];
    if (!st || !ss) return result("GPU-ERROR", [props stringByAppendingString:@" no texture or sampler"]);
  }
  id<MTLCommandQueue> q = [dev newCommandQueue];
  if (!q) return result("GPU-ERROR", [props stringByAppendingString:@" no command queue"]);
  MTLRenderPassDescriptor *rp = [MTLRenderPassDescriptor renderPassDescriptor];
  rp.colorAttachments[0].texture = target;
  rp.colorAttachments[0].loadAction = MTLLoadActionClear;
  rp.colorAttachments[0].storeAction = MTLStoreActionStore;
  rp.colorAttachments[0].clearColor = MTLClearColorMake(0.0, 0.0, 1.0, 1.0);  // (0, 0, 255, 255)
  id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLRenderCommandEncoder> enc = [cb renderCommandEncoderWithDescriptor:rp];
  [enc setRenderPipelineState:pso];
  static const float half[6] = {-1, -1, 1, -1, -1, 1}, full[6] = {-1, -1, 3, -1, -1, 3};
  [enc setVertexBytes:tex ? full : half length:sizeof half atIndex:0];
  const float color[4] = {1.0f, 0.2f, 0.6f, 1.0f};                           // (255, 51, 153, 255)
  if (tex) { [enc setFragmentTexture:st atIndex:0]; [enc setFragmentSamplerState:ss atIndex:0]; }
  else [enc setFragmentBytes:color length:sizeof color atIndex:0];
  if (fp) { [enc setFragmentVisibleFunctionTable:ft atBufferIndex:1]; [enc useResource:ft usage:MTLResourceUsageRead stages:MTLRenderStageFragment]; }
  [enc drawPrimitives:MTLPrimitiveTypeTriangle vertexStart:0 vertexCount:3];
  [enc endEncoding];
  id<MTLBlitCommandEncoder> bl = [cb blitCommandEncoder];
  [bl synchronizeResource:target];
  [bl endEncoding];
  [cb commit];
  [cb waitUntilCompleted];
  fprintf(stderr, "[test] command buffer status=%ld error=%s\n", (long)cb.status, cb.error ? cb.error.description.UTF8String : "-");
  if (cb.status != MTLCommandBufferStatusCompleted || cb.error)
    return result("GPU-ERROR", [NSString stringWithFormat:@"%@ cbstatus=%ld error=\"%@\"", props, (long)cb.status, cb.error.localizedDescription]);

  static uint8_t out[RW * RH * 4];
  [target getBytes:out bytesPerRow:RW * 4 fromRegion:MTLRegionMake2D(0, 0, RW, RH) mipmapLevel:0];
  NSUInteger bad = 0, checked = 0, fx = 0, fy = 0, inside = 0; int maxd = 0; uint8_t got[4] = {0}, want0[4] = {0};
  for (unsigned y = 0; y < RH; y++) for (unsigned x = 0; x < RW; x++) {
    uint8_t want[4];
    if (tex) texel(x / (RW / TW), y / (RH / TW), want);
    else if (x == y) continue;  // on the triangle's edge: either colour is right
    else if (x < y) { want[0] = 255; want[1] = 51; want[2] = 153; want[3] = 255; inside++; }
    else { want[0] = 0; want[1] = 0; want[2] = 255; want[3] = 255; }
    const uint8_t *p = out + (y * RW + x) * 4; int d = 0;
    for (int c = 0; c < 4; c++) { int dc = abs((int)p[c] - (int)want[c]); if (dc > d) d = dc; }
    checked++;
    if (d > maxd) maxd = d;
    if (d > 1) { if (!bad) { fx = x; fy = y; memcpy(got, p, 4); memcpy(want0, want, 4); } bad++; }
  }
  fprintf(stderr, "[test] pixel(0,63)=%u,%u,%u,%u pixel(63,0)=%u,%u,%u,%u\n", out[(63 * RW) * 4], out[(63 * RW) * 4 + 1],
          out[(63 * RW) * 4 + 2], out[(63 * RW) * 4 + 3], out[63 * 4], out[63 * 4 + 1], out[63 * 4 + 2], out[63 * 4 + 3]);
  NSString *check = [NSString stringWithFormat:@"%@ checked=%lu bad=%lu maxdiff=%d%@", props, (unsigned long)checked,
                     (unsigned long)bad, maxd, tex ? @"" : [NSString stringWithFormat:@" inside=%lu", (unsigned long)inside]];
  if (bad) return result("FAIL", [check stringByAppendingFormat:@" first_bad=%lu,%lu got=%u,%u,%u,%u want=%u,%u,%u,%u",
                                  (unsigned long)fx, (unsigned long)fy, got[0], got[1], got[2], got[3], want0[0], want0[1], want0[2], want0[3]]);
  return result("PASS", check);
}

// fc-all: every function of METALLIB that has function constants, specialized (a type-15 request each) with every
// constant 0, or every byte HAO_FC_FILL (QuartzCore's and CoreDisplay's libraries: what WindowServer specializes at first boot). Each reply's
// thread is checked against the caller's: Metal's reply handler unlocks locks the calling thread holds.
static int run_fc_all(id<MTLDevice> dev, NSString *how, char **argv) {
  NSError *e = nil;
  id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
  if (!lib) return result("NO-LIBRARY", e.localizedDescription);
  const char *lim = getenv("HAO_FC_LIMIT");
  NSUInteger ok = 0, fail = 0, tried = 0, limit = lim ? strtoul(lim, NULL, 0) : NSUIntegerMax;
  static uint8_t zero[64];  // HAO_FC_FILL: the byte every constant is made of (default 0)
  const char *fill = getenv("HAO_FC_FILL");
  memset(zero, fill ? (int)strtoul(fill, NULL, 0) : 0, sizeof zero);
  for (NSString *n in [lib.functionNames sortedArrayUsingSelector:@selector(compare:)]) {
    id<MTLFunction> plain = [lib newFunctionWithName:n];
    NSDictionary<NSString *, MTLFunctionConstant *> *fcs = plain.functionConstantsDictionary;
    if (!fcs.count) continue;
    if (tried++ >= limit) break;
    MTLFunctionConstantValues *cv = [MTLFunctionConstantValues new];
    for (MTLFunctionConstant *c in fcs.allValues) [cv setConstantValue:zero type:c.type atIndex:c.index];
    e = nil;
    id<MTLFunction> f = new_specialized(lib, n, cv, &e);
    if (f) ok++; else { fail++; fprintf(stderr, "[test] fc-all %s FAIL %s\n", n.UTF8String, e.localizedDescription.UTF8String); }
  }
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ specialized=%lu failed=%lu", dev.name, how,
                     (unsigned long)ok, (unsigned long)fail];
  return result(tried && !fail ? "COMPILE-OK" : "NO-LIBRARY", props);
}

// stitch: one function stitching graph over stitch.metal's [[stitchable]] functions, mulf(addf(a, b), c), made into a
// library with newLibraryWithStitchedDescriptor (27's Metal sends it as a type-14 request). Compile only.
static int run_stitch(id<MTLDevice> dev, NSString *how, char **argv) {
  NSError *e = nil;
  id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
  if (!lib) return result("NO-LIBRARY", e.localizedDescription);
  id<MTLFunction> add = [lib newFunctionWithName:@"addf"], mul = [lib newFunctionWithName:@"mulf"];
  if (!add || !mul) return result("NO-LIBRARY", @"no addf/mulf");
  MTLFunctionStitchingInputNode *a = [[MTLFunctionStitchingInputNode alloc] initWithArgumentIndex:0];
  MTLFunctionStitchingInputNode *b = [[MTLFunctionStitchingInputNode alloc] initWithArgumentIndex:1];
  MTLFunctionStitchingInputNode *c = [[MTLFunctionStitchingInputNode alloc] initWithArgumentIndex:2];
  MTLFunctionStitchingFunctionNode *n1 = [[MTLFunctionStitchingFunctionNode alloc] initWithName:@"addf" arguments:@[a, b]
                                                                                controlDependencies:@[]];
  MTLFunctionStitchingFunctionNode *n2 = [[MTLFunctionStitchingFunctionNode alloc] initWithName:@"mulf" arguments:@[n1, c]
                                                                                controlDependencies:@[]];
  MTLFunctionStitchingGraph *g = [[MTLFunctionStitchingGraph alloc] initWithFunctionName:@"stitched" nodes:@[n1]
                                                                               outputNode:n2 attributes:@[]];
  MTLStitchedLibraryDescriptor *d = [MTLStitchedLibraryDescriptor new];
  d.functionGraphs = @[g]; d.functions = @[add, mul];
  e = nil;
  id<MTLLibrary> st = [dev newLibraryWithStitchedDescriptor:d error:&e];
  if (!st) return result("NO-LIBRARY", e.localizedDescription ?: @"stitched library nil");
  id<MTLFunction> f = [st newFunctionWithName:@"stitched"];
  if (!f) return result("NO-LIBRARY", @"no function stitched in the stitched library");
  return result("COMPILE-OK", [NSString stringWithFormat:@"device=\"%@\" via=%@ stitched=%@", dev.name, how, f.name]);
}

// dynamic-library: a dynamic Metal library (MTLLibraryTypeDynamic) compiled from source, then made a
// MTLDynamicLibrary for the device (its machine code; 27's compiler asks the plugin for AIRNTEmitDylibImageWithModuleRef)
static int run_dynamic_library(id<MTLDevice> dev, NSString *how) {
  MTLCompileOptions *o = [MTLCompileOptions new];
  o.libraryType = MTLLibraryTypeDynamic; o.installName = @"@executable_path/hao-dylib.metallib";
  NSError *e = nil;
  id<MTLLibrary> lib = [dev newLibraryWithSource:@"#include <metal_stdlib>\nusing namespace metal;\n"
                                                  "float hao_scale(float x) { return x * 3.0f; }\n" options:o error:&e];
  fprintf(stderr, "[test] dynamic library source %s error=%s\n", lib ? "OK" : "FAIL", e ? e.localizedDescription.UTF8String : "-");
  if (!lib) return result("NO-LIBRARY", e.localizedDescription);
  e = nil;
  id<MTLDynamicLibrary> dl = [dev newDynamicLibrary:lib error:&e];
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ supportsDynamicLibraries=%d", dev.name, how,
                     dev.supportsDynamicLibraries];
  if (!dl) return result("NO-DYLIB", [NSString stringWithFormat:@"%@ error=%@/%ld %@", props, e.domain, (long)e.code,
                                       e.localizedDescription]);
  return result("COMPILE-OK", [props stringByAppendingFormat:@" dylib=%@", dl.installName]);
}

// stitch-kernel: CoreImage's form of stitching (CI::StitchableFunctionDAGDescriptor): a kernel graph
// (MTLFunctionStitchingGraphSPI, private) over stitch.metal's stop and writePixel: the thread position in the grid, a
// texture bind, and stop as an early return (MTLFunctionStitchingFunctionNodeSPI isEarlyReturn), so threads 0-3 write
// x + 7 and threads 4-7 return without writing. The graph is the one the shader-cache capture work replayed
// (replay-private-kernel). The stitched library is a type-14 request, its kernel's pipeline a type-1 request; the
// pipeline runs on 8 threads and the texture is read back (HAO_COMPILE_ONLY=1 stops after the pipeline).
#define SMSG(T, ...) ((T)objc_msgSend)(__VA_ARGS__)
static int run_stitch_kernel(id<MTLDevice> dev, NSString *how, char **argv) {
  NSError *e = nil;
  id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
  if (!lib) return result("NO-LIBRARY", e.localizedDescription);
  id<MTLFunction> stopf = [lib newFunctionWithName:@"stop"], writef = [lib newFunctionWithName:@"writePixel"];
  Class cPos = NSClassFromString(@"MTLFunctionStitchingBuiltinThreadPositionInGrid"),
        cTex = NSClassFromString(@"MTLFunctionStitchingInputTexture"),
        cFn = NSClassFromString(@"MTLFunctionStitchingFunctionNodeSPI"), cGraph = NSClassFromString(@"MTLFunctionStitchingGraphSPI");
  if (!stopf || !writef || !cPos || !cTex || !cFn || !cGraph) return result("NO-LIBRARY", @"stitching functions or classes missing");
  id pos = [cPos new];
  id tex = SMSG(id (*)(id, SEL, NSUInteger), [cTex alloc], sel_registerName("initWithBindIndex:"), 0);
  id stop = SMSG(id (*)(id, SEL, id, id, id, BOOL), [cFn alloc], sel_registerName("initWithName:arguments:controlDependencies:isEarlyReturn:"),
                 @"stop", @[pos], @[], YES);
  id write = [[MTLFunctionStitchingFunctionNode alloc] initWithName:@"writePixel" arguments:@[tex, pos] controlDependencies:@[stop]];
  id graph = SMSG(id (*)(id, SEL, id, id, id, id), [cGraph alloc], sel_registerName("initWithFunctionName:nodes:outputNode:attributes:"),
                  @"stitchedKernel", @[stop, write], nil, @[]);
  MTLStitchedLibraryDescriptor *d = [MTLStitchedLibraryDescriptor new];
  d.functionGraphs = @[graph]; d.functions = @[stopf, writef];
  e = nil;
  id<MTLLibrary> st = [dev newLibraryWithStitchedDescriptor:d error:&e];
  if (!st) return result("NO-LIBRARY", e.localizedDescription ?: @"stitched library nil");
  id<MTLFunction> f = [st newFunctionWithName:@"stitchedKernel"];
  if (!f) return result("NO-LIBRARY", @"no stitchedKernel in the stitched library");
  id<MTLComputePipelineState> ps = [dev newComputePipelineStateWithFunction:f error:&e];
  if (!ps) return result("NO-PIPELINE", e.localizedDescription);
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ threadExecutionWidth=%lu", dev.name, how,
                     (unsigned long)ps.threadExecutionWidth];
  if (getenv("HAO_COMPILE_ONLY")) return result("COMPILE-OK", props);
  MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatR32Uint width:8 height:1 mipmapped:NO];
  td.storageMode = MTLStorageModeManaged; td.usage = MTLTextureUsageShaderWrite | MTLTextureUsageShaderRead;
  id<MTLTexture> t = [dev newTextureWithDescriptor:td];
  uint32_t init[8]; for (int k = 0; k < 8; k++) init[k] = 0xabcdef12;
  [t replaceRegion:MTLRegionMake2D(0, 0, 8, 1) mipmapLevel:0 withBytes:init bytesPerRow:sizeof init];
  id<MTLCommandQueue> q = [dev newCommandQueue]; id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLComputeCommandEncoder> enc = [cb computeCommandEncoder];
  [enc setComputePipelineState:ps]; [enc setTexture:t atIndex:0];
  [enc dispatchThreadgroups:MTLSizeMake(1, 1, 1) threadsPerThreadgroup:MTLSizeMake(8, 1, 1)]; [enc endEncoding];
  id<MTLBlitCommandEncoder> bl = [cb blitCommandEncoder]; [bl synchronizeResource:t]; [bl endEncoding];
  [cb commit]; [cb waitUntilCompleted];
  if (cb.status != MTLCommandBufferStatusCompleted) return result("GPU-ERROR", cb.error.localizedDescription);
  uint32_t got[8]; [t getBytes:got bytesPerRow:sizeof got fromRegion:MTLRegionMake2D(0, 0, 8, 1) mipmapLevel:0];
  for (unsigned k = 0; k < 8; k++)
    if (got[k] != (k < 4 ? k + 7 : 0xabcdef12u))
      return result("FAIL", [props stringByAppendingFormat:@" pixel %u = %#x", k, got[k]]);
  return result("PASS", [props stringByAppendingString:@" pixels 7,8,9,10 then 4 untouched"]);
}

// coreimage: CoreImage on this device (what Language Chooser's first draw does): a small filter chain rendered to a
// bitmap through a CIContext made on the device; CoreImage compiles it as stitched kernels (type-14 requests), then
// their pipelines. PASS when the bitmap has the expected colour (on a real GPU); the host replay reaches the render.
static int run_coreimage(id<MTLDevice> dev, NSString *how) {
  CIContext *ctx = [CIContext contextWithMTLDevice:dev options:@{kCIContextWorkingColorSpace: [NSNull null],
                                                                   kCIContextCacheIntermediates: @NO}];
  CIImage *img = [[CIImage imageWithColor:[CIColor colorWithRed:0.2 green:0.4 blue:0.6]] imageByCroppingToRect:CGRectMake(0, 0, 8, 8)];
  CIFilter *f = [CIFilter filterWithName:@"CIColorControls"];
  [f setValue:img forKey:kCIInputImageKey]; [f setValue:@1.0 forKey:kCIInputSaturationKey];
  [f setValue:@0.1 forKey:kCIInputBrightnessKey]; [f setValue:@1.0 forKey:kCIInputContrastKey];
  CIImage *out = f.outputImage;
  uint8_t px[8 * 8 * 4] = {0};
  [ctx render:out toBitmap:px rowBytes:8 * 4 bounds:CGRectMake(0, 0, 8, 8) format:kCIFormatRGBA8 colorSpace:nil];
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ pixel0=%u,%u,%u,%u", dev.name, how, px[0], px[1], px[2], px[3]];
  int ok = abs((int)px[0] - 77) <= 2 && abs((int)px[1] - 128) <= 2 && abs((int)px[2] - 179) <= 2 && px[3] == 255;
  return result(ok ? "PASS" : (getenv("HAO_COMPILE_ONLY") ? "COMPILE-OK" : "FAIL"), props);
}

// stitch-reflect: what CoreImage's CIKernelReflection does with a kernel made from a source string (Photo Booth's
// effects): the return type and the arguments of a [[stitchable]] function, -[_MTLFunctionInternal returnType] and
// -arguments. Metal asks the compiler for them with a reflection-only stateless request (type 10) for the function,
// and its completion block releases the answer without testing it: a failed request ends the process.
// METALLIB = stitch-27.metallib (addf: float(float, float)). PASS: both calls returned.
static int run_stitch_reflect(id<MTLDevice> dev, NSString *how, char **argv) {
  NSError *e = nil;
  id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
  if (!lib) return result("NO-LIBRARY", e.localizedDescription);
  const char *fname = getenv("HAO_STITCH_FUNCTION") ?: "addf";
  static id<MTLFunction> fn;
  fn = [lib newFunctionWithName:@(fname)];
  if (!fn) return result("NO-LIBRARY", [NSString stringWithFormat:@"no %s", fname]);
  SEL rt = sel_registerName("returnType"), ar = sel_registerName("arguments");
  if (![(id)fn respondsToSelector:rt] || ![(id)fn respondsToSelector:ar]) return result("FAIL", @"the function answers no returnType/arguments");
  id type = ((id (*)(id, SEL))objc_msgSend)((id)fn, rt);
  NSArray *args = ((id (*)(id, SEL))objc_msgSend)((id)fn, ar);
  long dt = [type respondsToSelector:sel_registerName("dataType")] ? ((long (*)(id, SEL))objc_msgSend)(type, sel_registerName("dataType")) : -1;
  NSMutableString *names = [NSMutableString new];
  for (id a in args) [names appendFormat:@"%s%@", names.length ? "," : "", [a respondsToSelector:@selector(name)] ? [a name] : @"?"];
  fprintf(stderr, "[test] stitch-reflect %s: returnType %s dataType %ld, %lu argument(s) %s\n", fname,
          type ? class_getName([type class]) : "nil", dt, (unsigned long)args.count, names.UTF8String);
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ function=%s returnType=%ld arguments=%lu", dev.name, how, fname,
                     dt, (unsigned long)args.count];
  // 3802 knows no stitching reflection: its answer for a function alone is empty, and Metal then gives no return
  // type and no arguments (the caller reads the function's signature another way). What matters is the answer:
  // 27's Metal ends the process on a failed one.
  return result("PASS", props);
}

// binary-archive: -newBinaryArchiveWithDescriptor:error: with METALLIB as the archive's URL, what RenderBox does with
// its archive.metallib for a custom-shader library (iconservicesagent, the Dock's extra service, Siri). No slice of an
// Apple archive is the HD 4000's: an archive (MetalOld's answer), or nil with an error, is a PASS; 27's Metal aborted.
// HAO_ARCHIVE_KERNELS=LIB (a kernels-*.metallib): then add1's compute pipeline with that archive in binaryArchives
// (it must compile as without one), and the same pipeline added to a new archive that is serialized into TMPDIR, as
// an application with its own pipeline cache does (reported; a device may refuse either, not abort).
static int run_binary_archive(id<MTLDevice> dev, NSString *how, char **argv) {
  MTLBinaryArchiveDescriptor *d = [MTLBinaryArchiveDescriptor new];
  if (argv[2] && strcmp(argv[2], "-")) d.url = [NSURL fileURLWithPath:@(argv[2])];
  NSError *e = nil;
  id<MTLBinaryArchive> a = [dev newBinaryArchiveWithDescriptor:d error:&e];
  SEL tda = sel_registerName("targetDeviceArchitecture");
  int arch = [(id)dev respondsToSelector:tda] && ((id (*)(id, SEL))objc_msgSend)((id)dev, tda) != nil;
  NSMutableString *props = [NSMutableString stringWithFormat:@"device=\"%@\" via=%@ url=%d archive=%d error=%@/%ld architecture=%d",
                            dev.name, how, d.url != nil, a != nil, e ? e.domain : @"-", e ? (long)e.code : 0L, arch];
  if (e) fprintf(stderr, "[test] binary archive error: %s\n", e.localizedDescription.UTF8String);
  int ok = a || e;
  const char *kernels = getenv("HAO_ARCHIVE_KERNELS");
  if (ok && kernels && *kernels) {
    NSError *e1 = nil, *e2 = nil, *e3 = nil, *e4 = nil, *e5 = nil;
    id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(kernels)] error:&e1];
    id<MTLFunction> fn = [lib newFunctionWithName:@"add1"];
    if (!fn) return result("NO-LIBRARY", [NSString stringWithFormat:@"%@ %@", props, e1.localizedDescription]);
    MTLComputePipelineDescriptor *pd = [MTLComputePipelineDescriptor new];
    pd.computeFunction = fn;
    if (a) pd.binaryArchives = @[a];
    static id<MTLComputePipelineState> pso;   // released with the process: the result is printed first
    pso = [dev newComputePipelineStateWithDescriptor:pd options:0 reflection:nil error:&e2];
    [props appendFormat:@" pipeline=%d", pso != nil];
    if (!pso) { fprintf(stderr, "[test] pipeline error: %s\n", e2.localizedDescription.UTF8String); ok = 0; }
    static id<MTLBinaryArchive> made;
    made = [dev newBinaryArchiveWithDescriptor:[MTLBinaryArchiveDescriptor new] error:&e3];
    pd.binaryArchives = nil;
    BOOL added = made && [made addComputePipelineFunctionsWithDescriptor:pd error:&e4];
    NSURL *to = [NSURL fileURLWithPath:[NSTemporaryDirectory() stringByAppendingPathComponent:@"hao-test-archive.metallib"]];
    BOOL wrote = made && [made serializeToURL:to error:&e5];
    [props appendFormat:@" new=%d add=%d serialize=%d", made != nil, added, wrote];
    for (NSError *x in @[e3 ?: (id)NSNull.null, e4 ?: (id)NSNull.null, e5 ?: (id)NSNull.null])
      if (x != (id)NSNull.null) fprintf(stderr, "[test] archive step error: %s/%ld %s\n", x.domain.UTF8String, (long)x.code, x.localizedDescription.UTF8String);
  }
  return result(ok ? "PASS" : "FAIL", props);
}

// device-info, second part: the size, alignment and object queries whose answer depends on a capability the device
// reports (ray tracing, sparse textures, rasterization rate maps, counters, dynamic libraries, tensors, Metal 4,
// log states), one "[test] query NAME ANSWER" line each; an exception is printed as the answer. (No IO command queue:
// the host replay's device makes no command queue.)
#define Q(label, fmt, ...) do { @try { fprintf(stderr, "[test] query %s " fmt "\n", label, __VA_ARGS__); } \
  @catch (NSException *x) { fprintf(stderr, "[test] query %s raised %s\n", label, x.name.UTF8String); } } while (0)
#define RESPONDS(sel) [(id)dev respondsToSelector:sel_registerName(sel)]
static const char *obj(id o) { return o ? object_getClassName(o) : "nil"; }
static const char *err(NSError *e) {
  static char b[256];
  if (!e) return "-";
  snprintf(b, sizeof b, "%s/%ld", e.domain.UTF8String, (long)e.code);
  return b;
}
static void device_queries(id<MTLDevice> dev) {
  MTLPrimitiveAccelerationStructureDescriptor *as = [MTLPrimitiveAccelerationStructureDescriptor descriptor];
  MTLAccelerationStructureTriangleGeometryDescriptor *tri = [MTLAccelerationStructureTriangleGeometryDescriptor descriptor];
  tri.triangleCount = 1;
  as.geometryDescriptors = @[tri];
  if (RESPONDS("accelerationStructureSizesWithDescriptor:")) {
    MTLAccelerationStructureSizes z = {0};
    @try { z = [dev accelerationStructureSizesWithDescriptor:as]; } @catch (NSException *x) { fprintf(stderr, "[test] query accelerationStructureSizes raised %s\n", x.name.UTF8String); }
    fprintf(stderr, "[test] query accelerationStructureSizes %lu %lu %lu\n", (unsigned long)z.accelerationStructureSize,
            (unsigned long)z.buildScratchBufferSize, (unsigned long)z.refitScratchBufferSize);
  }
  if (RESPONDS("heapAccelerationStructureSizeAndAlignWithSize:")) {
    MTLSizeAndAlign a = {0}, b = {0};
    @try { a = [dev heapAccelerationStructureSizeAndAlignWithSize:4096]; b = [dev heapAccelerationStructureSizeAndAlignWithDescriptor:as]; }
    @catch (NSException *x) { fprintf(stderr, "[test] query heapAccelerationStructureSizeAndAlign raised %s\n", x.name.UTF8String); }
    fprintf(stderr, "[test] query heapAccelerationStructureSizeAndAlignWithSize %lu %lu\n", (unsigned long)a.size, (unsigned long)a.align);
    fprintf(stderr, "[test] query heapAccelerationStructureSizeAndAlignWithDescriptor %lu %lu\n", (unsigned long)b.size, (unsigned long)b.align);
  }
  Q("newAccelerationStructureWithSize", "%s", obj([dev newAccelerationStructureWithSize:4096]));
  Q("newAccelerationStructureWithDescriptor", "%s", obj([dev newAccelerationStructureWithDescriptor:as]));
  Q("sparseTileSizeInBytesForSparsePageSize16", "%lu", (unsigned long)[dev sparseTileSizeInBytesForSparsePageSize:MTLSparsePageSize16]);
  Q("sparseTileSizeInBytesForSparsePageSize64", "%lu", (unsigned long)[dev sparseTileSizeInBytesForSparsePageSize:MTLSparsePageSize64]);
  Q("sparseTileSizeInBytesForSparsePageSize256", "%lu", (unsigned long)[dev sparseTileSizeInBytesForSparsePageSize:MTLSparsePageSize256]);
  Q("supportsRasterizationRateMapWithLayerCount1", "%d", [dev supportsRasterizationRateMapWithLayerCount:1]);
  MTLRasterizationRateMapDescriptor *rr = [MTLRasterizationRateMapDescriptor rasterizationRateMapDescriptorWithScreenSize:MTLSizeMake(64, 64, 0)];
  const float q[2] = {1.0f, 0.5f};
  MTLRasterizationRateLayerDescriptor *layer = [[MTLRasterizationRateLayerDescriptor alloc] initWithSampleCount:MTLSizeMake(2, 2, 0) horizontal:q vertical:q];
  [rr setLayer:layer atIndex:0];
  Q("newRasterizationRateMapWithDescriptor", "%s", obj([dev newRasterizationRateMapWithDescriptor:rr]));
  for (int i = 0; i < 5; i++) {
    char n[64]; snprintf(n, sizeof n, "supportsCounterSampling%d", i);
    Q(n, "%d", [dev supportsCounterSampling:(MTLCounterSamplingPoint)i]);
  }
  Q("supportsVertexAmplificationCount2", "%d", [dev supportsVertexAmplificationCount:2]);
  for (NSUInteger c = 1; c <= 8; c *= 2) {
    char n[64]; snprintf(n, sizeof n, "supportsTextureSampleCount%lu", (unsigned long)c);
    Q(n, "%d", [dev supportsTextureSampleCount:c]);
  }
  NSError *e = nil;
  Q("newDynamicLibraryWithURL", "%s %s", obj([dev newDynamicLibraryWithURL:[NSURL fileURLWithPath:@"/nonexistent.metallib"] error:&e]), err(e));
  MTLTensorDescriptor *td = [MTLTensorDescriptor new];
  td.dimensions = [[MTLTensorExtents alloc] initWithRank:1 values:(const NSInteger[]){16}];
  td.dataType = MTLTensorDataTypeFloat32;
  MTLSizeAndAlign ts = {0};
  @try { ts = [dev tensorSizeAndAlignWithDescriptor:td]; } @catch (NSException *x) { fprintf(stderr, "[test] query tensorSizeAndAlign raised %s\n", x.name.UTF8String); }
  fprintf(stderr, "[test] query tensorSizeAndAlignWithDescriptor %lu %lu\n", (unsigned long)ts.size, (unsigned long)ts.align);
  e = nil;
  Q("newTensorWithDescriptor", "%s %s", obj([dev newTensorWithDescriptor:td error:&e]), err(e));
  Q("newMTL4CommandQueue", "%s", obj([dev newMTL4CommandQueue]));
  Q("newCommandAllocator", "%s", obj([dev newCommandAllocator]));
  Q("newArgumentTableWithDescriptor", "%s", obj([dev newArgumentTableWithDescriptor:[MTL4ArgumentTableDescriptor new] error:&e]));
  e = nil;
  Q("newCompilerWithDescriptor", "%s %s", obj([dev newCompilerWithDescriptor:[MTL4CompilerDescriptor new] error:&e]), err(e));
  Q("sizeOfCounterHeapEntryTimestamp", "%lu", (unsigned long)[dev sizeOfCounterHeapEntry:MTL4CounterHeapTypeTimestamp]);
  e = nil;
  MTL4CounterHeapDescriptor *ch = [MTL4CounterHeapDescriptor new];
  ch.type = MTL4CounterHeapTypeTimestamp;
  ch.count = 4;
  Q("newCounterHeapWithDescriptor", "%s %s", obj([dev newCounterHeapWithDescriptor:ch error:&e]), err(e));
  e = nil;
  MTLCounterSampleBufferDescriptor *cs = [MTLCounterSampleBufferDescriptor new];
  cs.sampleCount = 4;
  Q("newCounterSampleBufferWithDescriptor", "%s %s", obj([dev newCounterSampleBufferWithDescriptor:cs error:&e]), err(e));
  e = nil;
  Q("newLogStateWithDescriptor", "%s %s", obj([dev newLogStateWithDescriptor:[MTLLogStateDescriptor new] error:&e]), err(e));
  e = nil;
  Q("newResidencySetWithDescriptor", "%s %s", obj([dev newResidencySetWithDescriptor:[MTLResidencySetDescriptor new] error:&e]), err(e));
  MTLIndirectCommandBufferDescriptor *icb = [MTLIndirectCommandBufferDescriptor new];
  icb.commandTypes = MTLIndirectCommandTypeConcurrentDispatch;
  Q("newIndirectCommandBufferWithDescriptor", "%s", obj([dev newIndirectCommandBufferWithDescriptor:icb maxCommandCount:4 options:0]));
  Q("maxThreadgroupMemoryLength", "%lu", (unsigned long)dev.maxThreadgroupMemoryLength);
  Q("maximumConcurrentCompilationTaskCount", "%lu", (unsigned long)dev.maximumConcurrentCompilationTaskCount);
  Q("queryTimestampFrequency", "%llu", (unsigned long long)[dev queryTimestampFrequency]);
  Q("maxBufferLength", "%lu", (unsigned long)dev.maxBufferLength);
  // last: the 11.7.10 driver's own method asserts ("not yet implemented") and ends the process
  MTLSize t = {0};
  @try { t = [dev sparseTileSizeWithTextureType:MTLTextureType2D pixelFormat:MTLPixelFormatRGBA8Unorm sampleCount:1]; }
  @catch (NSException *x) { fprintf(stderr, "[test] query sparseTileSize raised %s\n", x.name.UTF8String); }
  fprintf(stderr, "[test] query sparseTileSizeWithTextureType %lu %lu %lu\n", (unsigned long)t.width, (unsigned long)t.height, (unsigned long)t.depth);
}

// device-info: what 27's Metal (or MetalOld) answers for this device: each GPU family, and the capabilities that gate
// the paths the driver has no code for. One line each; PASS when the device answers them all without raising.
static int run_device_info(id<MTLDevice> dev, NSString *how) {
  static const struct { const char *name; long family; } fam[] = {
      {"Apple1", 1001}, {"Apple2", 1002}, {"Apple3", 1003}, {"Apple4", 1004}, {"Apple5", 1005}, {"Apple6", 1006},
      {"Apple7", 1007}, {"Apple8", 1008}, {"Apple9", 1009}, {"Apple10", 1010}, {"Mac1", 2001}, {"Mac2", 2002},
      {"Common1", 3001}, {"Common2", 3002}, {"Common3", 3003}, {"MacCatalyst1", 4001}, {"MacCatalyst2", 4002},
      {"Metal3", 5001}, {"Metal4", 5002}};
  static const char *caps[] = {"supportsFunctionPointers", "supportsFunctionPointersFromRender", "supportsBinaryFunctionPointers",
      "supportsDynamicLibraries", "supportsRenderDynamicLibraries", "supportsStatefulDynamicLibraries", "supportsBinaryArchives",
      "supportsBinaryLibraries", "supportsRaytracing", "supportsRaytracingFromRender", "supportsPrimitiveMotionBlur",
      "supportsDynamicAttributeStride", "supportsPullModelInterpolation", "supportsShaderBarycentricCoordinates",
      "supportsQueryTextureLOD", "supportsBCTextureCompression", "supports32BitFloatFiltering", "supports32BitMSAA",
      "supportsGFXIndirectCommandBuffers", "supportsCMPIndirectCommandBuffers", "supportsMeshShaders",
      "supportsStackOverflowErrorCode", "supportsPlacementHeaps", "supportsSparseHeaps", "supportsLateEvalEvent",
      "supportsFunctionStitching", "supportsPipelineLibraries", "areProgrammableSamplePositionsSupported",
      "areRasterOrderGroupsSupported", "hasUnifiedMemory", "isLowPower", "isHeadless", "isRemovable", "supportsSparseTextures"};
  static const char *nums[] = {"argumentBuffersSupport", "readWriteTextureSupport", "featureProfile", "maxArgumentBufferSamplerCount",
      "maxBufferLength", "recommendedMaxWorkingSetSize", "sparseTileSizeInBytes", "counterSets"};
  @try {
    NSMutableString *yes = [NSMutableString new];
    for (size_t i = 0; i < sizeof fam / sizeof *fam; i++) {
      BOOL s = [dev supportsFamily:(MTLGPUFamily)fam[i].family];
      fprintf(stderr, "[test] family %s %d\n", fam[i].name, s);
      if (s) [yes appendFormat:@"%s%s", yes.length ? "," : "", fam[i].name];
    }
    for (size_t i = 0; i < sizeof caps / sizeof *caps; i++) {
      SEL sel = sel_registerName(caps[i]);
      if (![(id)dev respondsToSelector:sel]) { fprintf(stderr, "[test] capability %s unanswered\n", caps[i]); continue; }
      fprintf(stderr, "[test] capability %s %d\n", caps[i], ((BOOL (*)(id, SEL))objc_msgSend)((id)dev, sel));
    }
    for (size_t i = 0; i < sizeof nums / sizeof *nums; i++) {
      SEL sel = sel_registerName(nums[i]);
      if (![(id)dev respondsToSelector:sel]) { fprintf(stderr, "[test] value %s unanswered\n", nums[i]); continue; }
      fprintf(stderr, "[test] value %s %#lx\n", nums[i], ((unsigned long (*)(id, SEL))objc_msgSend)((id)dev, sel));
    }
    device_queries(dev);
    return result("PASS", [NSString stringWithFormat:@"device=\"%@\" via=%@ families=%@", dev.name, how, yes]);
  } @catch (NSException *x) {
    return result("FAIL", [NSString stringWithFormat:@"raised %@: %@", x.name, x.reason]);
  }
}

// A function handle's resource ID, 0 when the handle has none (OCLP's 12.5 drivers' handles predate gpuResourceID)
static unsigned long long handle_id(id h) {
  return h && [h respondsToSelector:@selector(gpuResourceID)] ? ((id<MTLFunctionHandle>)h).gpuResourceID._impl : 0;
}
// fnptr: fp_table with a table of [twice, add_one, neg, twice] and sel[i] = i % 4, and fp_addr (add_one for even i,
// twice for odd), each pipeline linking add_one, twice and neg (MTLLinkedFunctions.functions). Prints the handles'
// resource IDs (on the HD 4000 route: the functions' indices) and the table's words when it is a buffer; checks every
// output against the function its thread chose.
static int run_fnptr(id<MTLDevice> dev, NSString *how, char **argv) {
  NSError *e = nil;
  id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
  if (!lib) return result("NO-LIBRARY", e.localizedDescription);
  NSArray *names = @[@"add_one", @"twice", @"neg"];
  NSMutableArray *fns = [NSMutableArray array];
  for (NSString *n in names) { id f = [lib newFunctionWithName:n]; if (!f) return result("NO-LIBRARY", n); [fns addObject:f]; }
  id<MTLComputePipelineState> ps[2];
  const char *kn[2] = {"fp_table", "fp_addr"};
  for (int k = 0; k < 2; k++) {
    MTLComputePipelineDescriptor *pd = [MTLComputePipelineDescriptor new];
    MTLLinkedFunctions *lf = [MTLLinkedFunctions new]; lf.functions = fns;
    pd.computeFunction = [lib newFunctionWithName:@(kn[k])]; pd.linkedFunctions = lf;
    e = nil;
    ps[k] = [dev newComputePipelineStateWithDescriptor:pd options:0 reflection:nil error:&e];
    fprintf(stderr, "[test] fnptr %s pipeline %s error=%s\n", kn[k], obj(ps[k]), e ? e.localizedDescription.UTF8String : "-");
    if (!ps[k]) return result("NO-PIPELINE", [NSString stringWithFormat:@"%s: %@", kn[k], e.localizedDescription]);
  }
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ functionPointers=%d", dev.name, how, dev.supportsFunctionPointers];
  id<MTLFunctionHandle> h[3];
  for (int k = 0; k < 3; k++) {
    h[k] = [ps[0] functionHandleWithFunction:fns[k]];
    fprintf(stderr, "[test] fnptr handle %s %s id=%llu\n", [names[k] UTF8String], obj(h[k]), handle_id(h[k]));
    if (!h[k]) return result("NO-PIPELINE", [props stringByAppendingFormat:@" no handle for %@", names[k]]);
    props = [props stringByAppendingFormat:@" %@=%llu", names[k], handle_id(h[k])];
  }
  MTLVisibleFunctionTableDescriptor *td = [MTLVisibleFunctionTableDescriptor new]; td.functionCount = 4;
  id<MTLVisibleFunctionTable> t = [ps[0] newVisibleFunctionTableWithDescriptor:td];
  if (!t) return result("NO-PIPELINE", [props stringByAppendingString:@" no table"]);
  const int entry[4] = {1, 0, 2, 1};   // twice, add_one, neg, twice
  for (int k = 0; k < 4; k++) [t setFunction:h[entry[k]] atIndex:k];
  if ([(id)t respondsToSelector:NSSelectorFromString(@"hao_metal27_fn_table")]) {  // the shim's table: a buffer of indices
    const uint32_t *w = [(id<MTLBuffer>)t contents];
    fprintf(stderr, "[test] fnptr table %s words %u %u %u %u %u\n", obj(t), w[0], w[1], w[2], w[3], w[4]);
    props = [props stringByAppendingFormat:@" table=%u,%u,%u,%u,%u", w[0], w[1], w[2], w[3], w[4]];
  }
  if (compile_only()) return result("COMPILE-OK", props);
  id<MTLCommandQueue> q = [dev newCommandQueue];
  if (!q) return result("GPU-ERROR", [props stringByAppendingString:@" no command queue"]);
  const NSUInteger N = 256;
  id<MTLBuffer> a[2], sel = [dev newBufferWithLength:N * 4 options:MTLResourceStorageModeShared];
  for (NSUInteger i = 0; i < N; i++) ((uint32_t *)sel.contents)[i] = (uint32_t)(i % 4);
  id<MTLCommandBuffer> cb = [q commandBuffer];
  for (int k = 0; k < 2; k++) {
    a[k] = [dev newBufferWithLength:N * 4 options:MTLResourceStorageModeShared];
    for (NSUInteger i = 0; i < N; i++) ((float *)a[k].contents)[i] = (float)i;
    id<MTLComputeCommandEncoder> enc = [cb computeCommandEncoder];
    [enc setComputePipelineState:ps[k]];
    [enc setBuffer:a[k] offset:0 atIndex:0];
    if (!k) { [enc setVisibleFunctionTable:t atBufferIndex:1]; [enc setBuffer:sel offset:0 atIndex:2]; [enc useResource:t usage:MTLResourceUsageRead]; }
    [enc dispatchThreadgroups:MTLSizeMake(N / 64, 1, 1) threadsPerThreadgroup:MTLSizeMake(64, 1, 1)];
    [enc endEncoding];
  }
  [cb commit]; [cb waitUntilCompleted];
  if (cb.status != MTLCommandBufferStatusCompleted || cb.error)
    return result("GPU-ERROR", [NSString stringWithFormat:@"%@ cbstatus=%ld error=\"%@\"", props, (long)cb.status, cb.error.localizedDescription]);
  NSUInteger bad = 0, first = NSUIntegerMax; float got0 = 0, want0 = 0;
  for (int k = 0; k < 2; k++) for (NSUInteger i = 0; i < N; i++) {
    float x = (float)i, got = ((const float *)a[k].contents)[i];
    int f = k ? (i & 1 ? 1 : 0) : entry[i % 4];
    float want = f == 0 ? x + 1.0f : f == 1 ? x * 2.0f : -x;
    if (got != want) { if (first == NSUIntegerMax) { first = k * N + i; got0 = got; want0 = want; } bad++; }
  }
  NSString *check = [props stringByAppendingFormat:@" checked=%lu bad=%lu", (unsigned long)(2 * N), (unsigned long)bad];
  if (bad) return result("FAIL", [check stringByAppendingFormat:@" first_bad=%lu got=%g want=%g", (unsigned long)first, got0, want0]);
  return result("PASS", check);
}

// async: every compile distinct (no cache answers one for another), all in flight together; each completion handler
// must be called once. Counts what compiled, and the pipelines' threadExecutionWidth.
static int run_async(id<MTLDevice> dev, NSString *how, char **argv) {
  enum { NA = 8, NT = 8 };
  dispatch_group_t g = dispatch_group_create();
  __block int libs = 0, computes = 0, renders = 0, threads = 0, calls = 0, width = 0;
  NSLock *m = [NSLock new];
  uint64_t t0 = clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
  for (int i = 0; i < NA; i++) {
    NSString *src = [NSString stringWithFormat:@"#include <metal_stdlib>\nusing namespace metal;\n"
                     "kernel void async%d(device float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) "
                     "{ a[i] = a[i] * %d.0f + %d.0f; }\n", i, i + 2, i];
    dispatch_group_enter(g);
    [dev newLibraryWithSource:src options:nil completionHandler:^(id<MTLLibrary> lib, NSError *e) {
      [m lock]; calls++; if (lib) libs++; [m unlock];
      if (e && !lib) fprintf(stderr, "[test] async library %d error=%s\n", i, e.localizedDescription.UTF8String);
      id<MTLFunction> f = [lib newFunctionWithName:[NSString stringWithFormat:@"async%d", i]];
      if (!f) { dispatch_group_leave(g); return; }
      // not from inside the handler: with the in-process compiler (MTL_MONOLITHIC_COMPILER) 27's Metal calls it on
      // its compile queue, and a compile started there dispatch_syncs onto that queue (libdispatch traps, SIGILL)
      dispatch_async(dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{
        [dev newComputePipelineStateWithFunction:f completionHandler:^(id<MTLComputePipelineState> p, NSError *e2) {
          [m lock]; calls++; if (p) { computes++; width = (int)p.threadExecutionWidth; } [m unlock];
          if (!p) fprintf(stderr, "[test] async pipeline %d error=%s\n", i, e2.localizedDescription.UTF8String);
          dispatch_group_leave(g);
        }];
      });
    }];
  }
  NSError *e = nil;
  id<MTLLibrary> rl = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
  for (int k = 0; rl && k < 2; k++) {
    MTLRenderPipelineDescriptor *d = [MTLRenderPipelineDescriptor new];
    d.vertexFunction = [rl newFunctionWithName:@"tri_vertex"];
    d.fragmentFunction = [rl newFunctionWithName:k ? @"tex_fragment" : @"solid_fragment"];
    d.colorAttachments[0].pixelFormat = MTLPixelFormatRGBA8Unorm;
    dispatch_group_enter(g);
    [dev newRenderPipelineStateWithDescriptor:d completionHandler:^(id<MTLRenderPipelineState> p, NSError *e2) {
      [m lock]; calls++; if (p) renders++; [m unlock];
      if (!p) fprintf(stderr, "[test] async render %d error=%s\n", k, e2.localizedDescription.UTF8String);
      dispatch_group_leave(g);
    }];
  }
  dispatch_apply(NT, dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^(size_t i) {
    NSError *e3 = nil;
    NSString *src = [NSString stringWithFormat:@"#include <metal_stdlib>\nusing namespace metal;\n"
                     "kernel void sync%zu(device float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) "
                     "{ a[i] = a[i] - %zu.0f; }\n", i, i + 1];
    id<MTLLibrary> lib = [dev newLibraryWithSource:src options:nil error:&e3];
    id<MTLFunction> f = [lib newFunctionWithName:[NSString stringWithFormat:@"sync%zu", i]];
    id<MTLComputePipelineState> p = f ? [dev newComputePipelineStateWithFunction:f error:&e3] : nil;
    if (!p) fprintf(stderr, "[test] thread %zu error=%s\n", i, e3 ? e3.localizedDescription.UTF8String : "-");
    [m lock]; if (p) threads++; [m unlock];
  });
  long late = dispatch_group_wait(g, dispatch_time(DISPATCH_TIME_NOW, 100 * NSEC_PER_SEC));
  double ms = (clock_gettime_nsec_np(CLOCK_UPTIME_RAW) - t0) / 1e6;
  usleep(200000);   // a second completion would show in calls
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ libraries=%d/%d compute=%d/%d render=%d/2 "
                     "threads=%d/%d handlers=%d/%d threadExecutionWidth=%d ms=%.0f", dev.name, how, libs, NA, computes,
                     NA, renders, threads, NT, calls, 2 * NA + 2, width, ms];
  int ok = !late && libs == NA && computes == NA && renders == 2 && threads == NT && calls == 2 * NA + 2;
  return result(late ? "TIMEOUT" : ok ? "COMPILE-OK" : "FAIL", props);
}

static int run(char **argv) {
  // HAO_EXPECT=adapter|control: refuse to report a result from the wrong Metal (e.g. DYLD_* stripped on the way)
  const char *expect = getenv("HAO_EXPECT");
  // the shim: the bundle's libHaoMetalShim.dylib or the installed libHaoMetal.dylib
  int shim = image_loaded("/libHaoMetal"), old = image_loaded("MetalOld");
  fprintf(stderr, "[test] setup: shim %s, MetalOld %s, expect %s\n", shim ? "loaded" : "absent", old ? "loaded" : "absent", expect ?: "-");
  if (expect && !strcmp(expect, "adapter") && (!shim || old))
    return result("SETUP-ERROR", @"adapter run without the bundle's Metal27 + shim (or with MetalOld)");
  if (expect && !strcmp(expect, "control") && shim)
    return result("SETUP-ERROR", @"control run with the bundle's shim loaded");
  NSString *how = nil;
  id<MTLDevice> dev = make_device(&how);
  print_images("device");
  if (!dev) return result("NO-DEVICE", nil);
  fprintf(stderr, "[test] device name=\"%s\" class=%s via=%s registryID=%#llx lowPower=%d unifiedMemory=%d "
          "maxThreadsPerThreadgroup=%lux%lux%lu\n", dev.name.UTF8String, class_getName([(id)dev class]), how.UTF8String,
          (unsigned long long)dev.registryID, dev.isLowPower, dev.hasUnifiedMemory, (unsigned long)dev.maxThreadsPerThreadgroup.width,
          (unsigned long)dev.maxThreadsPerThreadgroup.height, (unsigned long)dev.maxThreadsPerThreadgroup.depth);
  if ([(id)dev respondsToSelector:sel_registerName("llvmVersion")])
    fprintf(stderr, "[test] device llvmVersion %ld\n", (long)((NSInteger (*)(id, SEL))objc_msgSend)((id)dev, sel_registerName("llvmVersion")));
  if (!strncmp(argv[1], "render-", 7) || !strcmp(argv[1], "fc-render") || !strcmp(argv[1], "fc-coredisplay") ||
      !strcmp(argv[1], "fnptr-render"))
    return run_render(dev, how, argv);
  if (!strcmp(argv[1], "fc-all")) return run_fc_all(dev, how, argv);
  if (!strcmp(argv[1], "stitch")) return run_stitch(dev, how, argv);
  if (!strcmp(argv[1], "stitch-kernel")) return run_stitch_kernel(dev, how, argv);
  if (!strcmp(argv[1], "coreimage")) return run_coreimage(dev, how);
  if (!strcmp(argv[1], "stitch-reflect")) return run_stitch_reflect(dev, how, argv);
  if (!strcmp(argv[1], "binary-archive")) return run_binary_archive(dev, how, argv);
  if (!strcmp(argv[1], "device-info")) return run_device_info(dev, how);
  if (!strcmp(argv[1], "dynamic-library")) return run_dynamic_library(dev, how);
  if (!strcmp(argv[1], "fnptr")) return run_fnptr(dev, how, argv);
  if (!strcmp(argv[1], "async")) return run_async(dev, how, argv);
  int fc = !strcmp(argv[1], "fc-compute"), linked = !strcmp(argv[1], "linked");

  NSError *e = nil;
  id<MTLLibrary> lib = nil; NSString *fname = @(argv[1]);
  if (!strcmp(argv[1], "source")) {
    lib = [dev newLibraryWithSource:kSource options:nil error:&e]; fname = @"scale2";
  } else {
    lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
  }
  fprintf(stderr, "[test] library %s error=%s\n", lib ? "OK" : "FAIL", e ? e.localizedDescription.UTF8String : "-");
  if (!lib) return result("NO-LIBRARY", e.localizedDescription);
  if (fc) fname = @"add_fc";
  if (linked) fname = @"linked_kernel";
  id<MTLFunction> fn = fc ? specialized(lib, fname) : [lib newFunctionWithName:fname];
  if (!fn) return result("NO-LIBRARY", [@"no function " stringByAppendingString:fname]);
  e = nil;
  MTLComputePipelineReflection *cr = nil;
  id<MTLComputePipelineState> pso = nil;
  if (linked) {
    // linked: the kernel calls custom_fn, which its library only declares; the definition comes from the library
    // beside it (linkedfn-*.metallib) and is bound by name, MTLLinkedFunctions.privateFunctions (no function pointer)
    NSString *other = [@(argv[2]) stringByReplacingOccurrencesOfString:@"/linked-" withString:@"/linkedfn-"];
    id<MTLLibrary> flib = [dev newLibraryWithURL:[NSURL fileURLWithPath:other] error:&e];
    id<MTLFunction> ffn = [flib newFunctionWithName:@"custom_fn"];
    if (!ffn) return result("NO-LIBRARY", [NSString stringWithFormat:@"no custom_fn in %@: %@", other, e.localizedDescription]);
    MTLComputePipelineDescriptor *pd = [MTLComputePipelineDescriptor new];
    MTLLinkedFunctions *lf = [MTLLinkedFunctions new];
    lf.privateFunctions = @[ffn]; pd.computeFunction = fn; pd.linkedFunctions = lf;
    pso = [dev newComputePipelineStateWithDescriptor:pd options:0 reflection:nil error:&e];
  } else if (getenv("HAO_TEST_MAX_THREADS")) {  // a descriptor with its own maxTotalThreadsPerThreadgroup
    MTLComputePipelineDescriptor *pd = [MTLComputePipelineDescriptor new];
    pd.computeFunction = fn; pd.maxTotalThreadsPerThreadgroup = (NSUInteger)atol(getenv("HAO_TEST_MAX_THREADS"));
    pso = [dev newComputePipelineStateWithDescriptor:pd options:0 reflection:nil error:&e];
  } else pso = want_reflection()
    ? [dev newComputePipelineStateWithFunction:fn options:MTLPipelineOptionArgumentInfo reflection:&cr error:&e]
    : [dev newComputePipelineStateWithFunction:fn error:&e];
  if (want_reflection()) reflect("compute", cr.arguments);
  print_images("pipeline");
  if (!pso) return result("NO-PIPELINE", e.localizedDescription);
  NSUInteger tew = pso.threadExecutionWidth, maxT = pso.maxTotalThreadsPerThreadgroup;
  fprintf(stderr, "[test] pipeline OK class=%s threadExecutionWidth=%lu maxTotalThreadsPerThreadgroup=%lu\n",
          class_getName([(id)pso class]), (unsigned long)tew, (unsigned long)maxT);
  NSString *props = [NSString stringWithFormat:@"device=\"%@\" via=%@ threadExecutionWidth=%lu maxTotalThreadsPerThreadgroup=%lu",
                     dev.name, how, (unsigned long)tew, (unsigned long)maxT];
  if (compile_only()) return result("COMPILE-OK", props);

  NSUInteger tg = 64; while (tg > 1 && tg > maxT) tg >>= 1;
  id<MTLCommandQueue> q = [dev newCommandQueue];
  if (!q) return result("GPU-ERROR", [props stringByAppendingString:@" no command queue"]);
  id<MTLCommandBuffer> cb = [q commandBuffer];
  id<MTLComputeCommandEncoder> enc = [cb computeCommandEncoder];
  [enc setComputePipelineState:pso];
  const NSUInteger N = 1024, N4 = 256; const float A = 2.5f;
  id<MTLBuffer> b0 = nil, b1 = nil;
  if (!strcmp(argv[1], "saxpy_long_name")) {
    b0 = [dev newBufferWithLength:N4 * 16 options:MTLResourceStorageModeShared];
    b1 = [dev newBufferWithLength:N4 * 16 options:MTLResourceStorageModeShared];
    float *x = b0.contents, *y = b1.contents;
    for (NSUInteger i = 0; i < N4 * 4; i++) { x[i] = (float)((int)(i % 37) - 18) * 0.125f; y[i] = (float)(i % 11) - 5.0f; }
    [enc setBuffer:b0 offset:0 atIndex:0]; [enc setBuffer:b1 offset:0 atIndex:1]; [enc setBytes:&A length:4 atIndex:2];
    [enc dispatchThreadgroups:MTLSizeMake(N4 / tg, 1, 1) threadsPerThreadgroup:MTLSizeMake(tg, 1, 1)];
  } else {
    b0 = [dev newBufferWithLength:N * 4 options:MTLResourceStorageModeShared];
    float *a = b0.contents; for (NSUInteger i = 0; i < N; i++) a[i] = (float)i;
    [enc setBuffer:b0 offset:0 atIndex:0];
    [enc dispatchThreadgroups:MTLSizeMake(N / tg, 1, 1) threadsPerThreadgroup:MTLSizeMake(tg, 1, 1)];
  }
  [enc endEncoding];
  [cb commit];
  [cb waitUntilCompleted];
  fprintf(stderr, "[test] command buffer status=%ld error=%s (threadgroup %lu)\n", (long)cb.status,
          cb.error ? cb.error.description.UTF8String : "-", (unsigned long)tg);
  if (cb.status != MTLCommandBufferStatusCompleted || cb.error)
    return result("GPU-ERROR", [NSString stringWithFormat:@"%@ cbstatus=%ld error=\"%@\"", props, (long)cb.status, cb.error.localizedDescription]);

  NSUInteger bad = 0, first = NSUIntegerMax; double maxerr = 0; double got0 = 0, want0 = 0;
  if (!strcmp(argv[1], "saxpy_long_name")) {
    const float *y = b1.contents;
    for (NSUInteger i = 0; i < N4 * 4; i++) {
      double x = (double)((int)(i % 37) - 18) * 0.125, y0 = (double)(i % 11) - 5.0;
      double want = fma((double)A, x, y0) + sin(x) * 0.5, err = fabs(y[i] - want);
      if (err > maxerr) maxerr = err;
      if (err > 2e-3 * (1 + fabs(want))) { if (first == NSUIntegerMax) { first = i; got0 = y[i]; want0 = want; } bad++; }
    }
  } else {
    const float *a = b0.contents;
    for (NSUInteger i = 0; i < N; i++) {
      double want = !strcmp(argv[1], "source") ? (double)i * 2.0 + 0.5 : linked ? (double)i * 2.0 + 1.0 : (double)i + (fc ? 3.0 : 1.0);
      double err = fabs(a[i] - want);
      if (err > maxerr) maxerr = err;
      if (a[i] != (float)want) { if (first == NSUIntegerMax) { first = i; got0 = a[i]; want0 = want; } bad++; }
    }
    fprintf(stderr, "[test] out[0..3] = %g %g %g %g\n", a[0], a[1], a[2], a[3]);
  }
  NSUInteger total = !strcmp(argv[1], "saxpy_long_name") ? N4 * 4 : N;
  NSString *check = [NSString stringWithFormat:@"%@ checked=%lu bad=%lu maxerr=%.3g", props, (unsigned long)total, (unsigned long)bad, maxerr];
  if (bad) return result("FAIL", [check stringByAppendingFormat:@" first_bad=%lu got=%g want=%g", (unsigned long)first, got0, want0]);
  return result("PASS", check);
}

#ifdef HOST_R38_EXPORTS
// Host-only build (never in the bundle): the r38 replay runtime's patched MetalOld dlsym()s these from the main
// executable for its in-process compiler; forward them to $RP_MTLCOMPILER (as src/cache/shaders' replay does).
#include <dlfcn.h>
static void *gMC; static void *mc(const char *s) { if (!gMC) gMC = dlopen(getenv("RP_MTLCOMPILER"), RTLD_NOW | RTLD_GLOBAL); return gMC ? dlsym(gMC, s) : NULL; }
__attribute__((visibility("default"), used)) void *MTLCodeGenServiceCreate(void) { return ((void *(*)(void))mc("MTLCodeGenServiceCreate"))(); }
__attribute__((visibility("default"), used)) void MTLCodeGenServiceDestroy(void *s) { ((void (*)(void *))mc("MTLCodeGenServiceDestroy"))(s); }
__attribute__((visibility("default"), used)) int MTLCodeGenServiceSetPluginPath(void *s, const char *p, const void *t, size_t n) { return ((int (*)(void *, const char *, const void *, size_t))mc("MTLCodeGenServiceSetPluginPath"))(s, p, t, n); }
__attribute__((visibility("default"), used)) void MTLCodeGenServiceBuildRequest(void *s, unsigned a, unsigned b, const void *d, size_t n, void (^cb)(unsigned, const void *, size_t, const char *)) {
  ((void (*)(void *, unsigned, unsigned, const void *, size_t, void (^)(unsigned, const void *, size_t, const char *)))mc("MTLCodeGenServiceBuildRequest"))(s, a, b, d, n, cb); }
#endif
