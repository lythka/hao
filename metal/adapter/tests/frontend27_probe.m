// Source-request fixtures for src/frontend27.c (x86_64; host replay, as metal-adapter-test: the bundle's Metal27 and
// the replay's fake HD 4000, compile only). Each case compiles MSL at run time (a type-13 request), then makes compute
// pipelines from it (type-1 requests: AIR translation, 31001 downgrade, 3802); one line per step:
//   [probe] library LANG ok|fail ERROR       [probe] pipeline NAME ok|fail ERROR
// and RESULT case=CASE status=PASS|FAIL|NO-LIBRARY. PASS: every step gave what the case expects (with 27's frontend).
//   frontend27_probe CASE
//     version41      MSL 4.1, a kernel that stores __METAL_VERSION__ (the value is read from the request dump)
//     version30      the same at 3.0 (the legacy route with the switch on too)
//     basic41        MSL 4.1, basic arithmetic
//     precise41      MSL 4.1, fast math with precise fp32 functions (sin, exp, pow)
//     bfloat         MSL 4.1, bfloat loads, stores, conversions and arithmetic (four kernels)
//     unused         MSL 4.1, a library holding an ordinary kernel and one with a texture atomic (no HD 4000 form):
//                    the ordinary kernel's pipeline is made, the other's is refused with a reason
//     unreachable    MSL 4.1, one kernel whose texture atomic sits behind a function constant: false gives the
//                    pipeline, true a refusal
//     lib FILE       every kernel of the metallib FILE (a type-13 reply's library made elsewhere): its pipeline
//                    or its refusal, one line each; PASS when none crashed
//     linked         MSL 4.1, a kernel calling a [[visible]] function another source library defines; with an
//                    ordinary definition the pipeline is made, with a texture atomic in it the pipeline is refused
// Env: as metal-adapter-test (HAO_ACCEL_PORT, HAO_DEVICE_CLASS, HAO_DRIVER_BUNDLE, HAO_TIMEOUT).
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <objc/message.h>
#include <signal.h>
#include <unistd.h>

static const char *gCase = "?";
static void on_fatal(int sig) {
  char line[128]; snprintf(line, sizeof line, "RESULT case=%s status=CRASH signal=%d\n", gCase, sig);
  write(1, line, strlen(line)); _exit(128 + sig);
}
static void on_alarm(int sig) {
  (void)sig; char line[128]; snprintf(line, sizeof line, "RESULT case=%s status=TIMEOUT\n", gCase);
  write(1, line, strlen(line)); _exit(124);
}
static id<MTLDevice> device(void) {
  const char *port = getenv("HAO_ACCEL_PORT");
  if (!port) return MTLCreateSystemDefaultDevice();
  NSBundle *b = [NSBundle bundleWithPath:@(getenv("HAO_DRIVER_BUNDLE") ?: "")]; NSError *e = nil;
  if (![b loadAndReturnError:&e]) return nil;
  Class C = NSClassFromString(@(getenv("HAO_DEVICE_CLASS") ?: "MTLIGAccelDevice"));
  id dev = ((id (*)(id, SEL, unsigned))objc_msgSend)([C alloc], sel_registerName("initWithAcceleratorPort:"),
                                                     (unsigned)strtoul(port, NULL, 0));
  static const char *inits[] = {"initLimits", "initFeatureQueries"};
  for (int k = 0; k < 2; k++)
    if ([dev respondsToSelector:sel_registerName(inits[k])]) ((void (*)(id, SEL))objc_msgSend)(dev, sel_registerName(inits[k]));
  return dev;
}
static id<MTLDevice> dev;
static int bad;
static int gNoLibrary;   // a library expected to compile did not (the legacy frontend on a 3.1 construct)
static int gPreciseFast;  // precise41: fast math with precise fp32 functions
static id<MTLLibrary> library(NSString *src, MTLLanguageVersion v, const char *tag, int want) {
  MTLCompileOptions *o = [MTLCompileOptions new];
  o.languageVersion = v; o.mathMode = gPreciseFast ? MTLMathModeFast : MTLMathModeSafe;
  if (gPreciseFast) o.mathFloatingPointFunctions = MTLMathFloatingPointFunctionsPrecise;
  NSError *e = nil;
  id<MTLLibrary> l = [dev newLibraryWithSource:src options:o error:&e];
  fprintf(stdout, "[probe] library %s %s %s\n", tag, l ? "ok" : "fail", e && !l ? e.localizedDescription.UTF8String : "");
  if (!!l != want) { bad++; if (!l) gNoLibrary = 1; }
  return l;
}
// WANT: 1 the pipeline is made; 0 it is refused (a failed compile with an error, never a crash); NEEDLE: the error says it
static void pipeline(id<MTLFunction> f, MTLLinkedFunctions *lf, const char *tag, int want, const char *needle) {
  if (!f) { fprintf(stdout, "[probe] pipeline %s skipped: no function\n", tag); bad++; gNoLibrary = 1; return; }
  NSError *e = nil;
  MTLComputePipelineDescriptor *d = [MTLComputePipelineDescriptor new];
  d.computeFunction = f; if (lf) d.linkedFunctions = lf;
  id<MTLComputePipelineState> p = [dev newComputePipelineStateWithDescriptor:d options:0 reflection:nil error:&e];
  const char *err = e ? e.localizedDescription.UTF8String : "";
  fprintf(stdout, "[probe] pipeline %s %s %s\n", tag, p ? "ok" : "fail", p ? "" : err);
  if (p) fprintf(stdout, "[probe]   threadExecutionWidth=%lu\n", (unsigned long)p.threadExecutionWidth);
  if (!!p != want || (!p && needle && !strstr(err, needle))) bad++;
}

static NSString *const kVersion =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "kernel void version_probe(device int *p [[buffer(0)]]) { p[0] = __METAL_VERSION__;\n"
   "#if __METAL_VERSION__ >= 410\n  p[1] = 1;\n#else\n  p[1] = 2;\n#endif\n}\n";
static NSString *const kBasic =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "kernel void basic41(device float *a [[buffer(0)]], device const int *b [[buffer(1)]], uint i [[thread_position_in_grid]]) {\n"
   "  a[i] = a[i] * 3.0f - float(b[i] >> 1) + sqrt(abs(a[i])); }\n";
// bf_round: float -> bfloat (round to nearest even); bf_widen: bfloat -> float (exact); bf_arith: a * b + c in bfloat
// steps (each rounded); bf_vec: a bfloat4 load, a scale, a store
NSString *const kBfloat =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "kernel void bf_round(device const float *x [[buffer(0)]], device bfloat *y [[buffer(1)]], uint i [[thread_position_in_grid]]) { y[i] = bfloat(x[i]); }\n"
   "kernel void bf_widen(device const bfloat *x [[buffer(0)]], device float *y [[buffer(1)]], uint i [[thread_position_in_grid]]) { y[i] = float(x[i]); }\n"
   "kernel void bf_arith(device const bfloat *a [[buffer(0)]], device const bfloat *b [[buffer(1)]], device bfloat *y [[buffer(2)]], uint i [[thread_position_in_grid]]) {\n"
   "  bfloat t = a[i] * b[i]; y[i] = t + bfloat(0.25f); }\n"
   "kernel void bf_vec(device bfloat4 *v [[buffer(0)]], uint i [[thread_position_in_grid]]) { v[i] = v[i] * bfloat(1.5f); }\n";
static NSString *const kPrecise =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "kernel void precise41(device float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) {\n"
   "  float x = a[i]; a[i] = sin(x) + exp(x) * pow(x, 0.37f) + a[i] * 0.5f + 0.25f; }\n";
static NSString *const kUnused =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "kernel void plain(device uint *a [[buffer(0)]], uint i [[thread_position_in_grid]]) { a[i] = a[i] * 7u + 1u; }\n"
   "kernel void tex_atomic(texture2d<uint, access::read_write> t [[texture(0)]], uint2 c [[thread_position_in_grid]]) {\n"
   "  t.atomic_fetch_add(c, 1u); }\n";
static NSString *const kUnreachable =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "constant bool use_atomic [[function_constant(0)]];\n"
   "kernel void guarded(texture2d<uint, access::read_write> t [[texture(0)]], device uint *a [[buffer(0)]], uint2 c [[thread_position_in_grid]]) {\n"
   "  if (use_atomic) t.atomic_fetch_add(c, 1u); else a[c.x] = c.y + 3u; }\n";
static NSString *const kCaller =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "[[visible]] uint custom_fn(texture2d<uint, access::read_write> t, uint2 c);\n"
   "kernel void caller(texture2d<uint, access::read_write> t [[texture(0)]], device uint *a [[buffer(0)]], uint2 c [[thread_position_in_grid]]) {\n"
   "  a[c.x] = custom_fn(t, c); }\n";
static NSString *const kCalleePlain =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "[[visible]] uint custom_fn(texture2d<uint, access::read_write> t, uint2 c) { return c.x * 2u + c.y; }\n";
static NSString *const kCalleeAtomic =
  @"#include <metal_stdlib>\nusing namespace metal;\n"
   "[[visible]] uint custom_fn(texture2d<uint, access::read_write> t, uint2 c) { return t.atomic_fetch_add(c, 1u).x; }\n";

static id<MTLFunction> specialized(id<MTLLibrary> l, NSString *name, bool v) {
  MTLFunctionConstantValues *cv = [MTLFunctionConstantValues new];
  [cv setConstantValue:&v type:MTLDataTypeBool atIndex:0];
  NSError *e = nil;
  id<MTLFunction> f = [l newFunctionWithName:name constantValues:cv error:&e];
  fprintf(stdout, "[probe] specialize %s %s %s\n", v ? "true" : "false", f ? "ok" : "fail", f ? "" : e.localizedDescription.UTF8String);
  return f;
}

int main(int argc, char **argv) {
  setvbuf(stdout, NULL, _IOLBF, 0);
  if (argc != 2 && !(argc == 3 && !strcmp(argv[1], "lib"))) return 2;
  gCase = argv[1];
  signal(SIGSEGV, on_fatal); signal(SIGBUS, on_fatal); signal(SIGABRT, on_fatal); signal(SIGILL, on_fatal);
  signal(SIGALRM, on_alarm); alarm(getenv("HAO_TIMEOUT") ? (unsigned)atoi(getenv("HAO_TIMEOUT")) : 300);
  @autoreleasepool {
    dev = device();
    if (!dev) { printf("RESULT case=%s status=NO-DEVICE\n", gCase); return 1; }
    fprintf(stdout, "[probe] device %s\n", dev.name.UTF8String);
    NSString *c = @(gCase);
    if ([c isEqualToString:@"version41"] || [c isEqualToString:@"version30"]) {
      int v41 = [c isEqualToString:@"version41"];
      id<MTLLibrary> l = library(kVersion, v41 ? MTLLanguageVersion4_1 : MTLLanguageVersion3_0, v41 ? "4.1" : "3.0", 1);
      pipeline([l newFunctionWithName:@"version_probe"], nil, "version_probe", 1, NULL);
    } else if ([c isEqualToString:@"basic41"]) {
      id<MTLLibrary> l = library(kBasic, MTLLanguageVersion4_1, "4.1", 1);
      pipeline([l newFunctionWithName:@"basic41"], nil, "basic41", 1, NULL);
    } else if ([c isEqualToString:@"lib"]) {
      NSError *e = nil;
      id<MTLLibrary> l = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[2])] error:&e];
      fprintf(stdout, "[probe] library %s %s\n", l ? "ok" : "fail", l ? "" : e.localizedDescription.UTF8String);
      if (!l) { printf("RESULT case=lib status=NO-LIBRARY\n"); return 1; }
      for (NSString *n in [l.functionNames sortedArrayUsingSelector:@selector(compare:)]) {
        id<MTLFunction> f = [l newFunctionWithName:n];
        if (f.functionType != MTLFunctionTypeKernel || f.functionConstantsDictionary.count) continue;
        pipeline(f, nil, n.UTF8String, 1, NULL);
      }
      bad = 0;  // refusals are expected for some kernels; the lines say which
    } else if ([c isEqualToString:@"precise41"]) {
      gPreciseFast = 1;
      id<MTLLibrary> l = library(kPrecise, MTLLanguageVersion4_1, "4.1 fast, precise fp32", 1);
      pipeline([l newFunctionWithName:@"precise41"], nil, "precise41", 1, NULL);
    } else if ([c isEqualToString:@"bfloat"]) {
      id<MTLLibrary> l = library(kBfloat, MTLLanguageVersion4_1, "4.1", 1);
      for (NSString *k in @[@"bf_round", @"bf_widen", @"bf_arith", @"bf_vec"]) pipeline([l newFunctionWithName:k], nil, k.UTF8String, 1, NULL);
    } else if ([c isEqualToString:@"unused"]) {
      id<MTLLibrary> l = library(kUnused, MTLLanguageVersion4_1, "4.1", 1);
      pipeline([l newFunctionWithName:@"plain"], nil, "plain", 1, NULL);
      pipeline([l newFunctionWithName:@"tex_atomic"], nil, "tex_atomic", 0, "texture atomics");
    } else if ([c isEqualToString:@"unreachable"]) {
      id<MTLLibrary> l = library(kUnreachable, MTLLanguageVersion4_1, "4.1", 1);
      pipeline(specialized(l, @"guarded", false), nil, "guarded(false)", 1, NULL);
      pipeline(specialized(l, @"guarded", true), nil, "guarded(true)", 0, "texture atomics");
    } else if ([c isEqualToString:@"linked"]) {
      id<MTLLibrary> l = library(kCaller, MTLLanguageVersion4_1, "4.1 caller", 1);
      id<MTLLibrary> lp = library(kCalleePlain, MTLLanguageVersion4_1, "4.1 callee", 1);
      id<MTLLibrary> la = library(kCalleeAtomic, MTLLanguageVersion4_1, "4.1 callee-atomic", 1);
      MTLLinkedFunctions *p = [MTLLinkedFunctions new], *a = [MTLLinkedFunctions new];
      id<MTLFunction> fp = [lp newFunctionWithName:@"custom_fn"], fa = [la newFunctionWithName:@"custom_fn"];
      p.privateFunctions = fp ? @[fp] : @[]; a.privateFunctions = fa ? @[fa] : @[];
      pipeline([l newFunctionWithName:@"caller"], p, "caller+plain", 1, NULL);
      pipeline([l newFunctionWithName:@"caller"], a, "caller+atomic", 0, "texture atomics");
    } else { printf("RESULT case=%s status=USAGE\n", gCase); return 2; }
  }
  printf("RESULT case=%s status=%s failed_steps=%d\n", gCase, gNoLibrary ? "NO-LIBRARY" : bad ? "FAIL" : "PASS", bad);
  return bad ? 1 : 0;
}
