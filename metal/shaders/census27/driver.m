// census27-driver (x86_64 under the host replay, or native as a control): every function of every library in a list,
// through whatever Metal the process links (the bundle's Metal27 + shim when DYLD_FRAMEWORK_PATH points at it).
//   census27-driver LIBLIST FIRST_LIB FIRST_FN PARTNERS [load-only]
// LIBLIST: one library per line: its absolute path, optionally TAB and the names (0x1f-separated) of its functions with
// no stage (MTLB type 3), which are reported SKIP without asking Metal for them; then TAB and fragment partner hints;
// then TAB and FROM:TO, the part of its functions (by sorted name) the line covers. FIRST_LIB/FIRST_FN: where to start.
// PARTNERS: a metallib with census_vertex (position only, the vertex stage given to fragment functions), census_fragment
// (no input, the fragment stage given to vertex functions) and census_kernel (a pipeline to attach binary archives to).
// Per library: newLibraryWithURL:; a library with no function is also tried as a binary archive
// (newBinaryArchiveWithDescriptor:, then a compute pipeline of the partners' census_kernel with it attached).
// Per function (functionNames, sorted): specialized with every constant 0 when it has constants (then 1, then the
// required ones 0, when Metal refuses that; after an endless-loop refusal, numbers 1 and booleans false), then
//   kernel -> newComputePipelineStateWithFunction:error:
//   vertex -> render pipeline with census_fragment (rasterization off for a void vertex function), every active
//             stage_in attribute in one buffer (index 30)
//   fragment -> render pipeline with census_vertex, BGRA8 colour attachment 0
//   visible, intersection, mesh, object -> not a pipeline stage on this device: SKIP
// A stage Metal answers "unresolved visible function reference: NAME" is compiled again with NAME linked, as an app
// links what its stage names (MTLLinkedFunctions.functions of that stage): the library's own NAME, else the library
// that defines NAME as a visible function (CENSUS_VISIBLE: lines NAME TAB PATH; of several, the one whose path shares
// the most with the stage's library), specialized like the stage; at most 16 names. A [census] LINK line names each.
// Lines on stdout (one per event, newline-free text):
//   [census] LIB i status=OK functions=N | status=FAIL err=...   [census] ARCHIVE i status=OK|FAIL err=...
//   [census] BEGIN i j name   [census] FN i j type=T constants=C   [census] END i j status=OK|FAIL|SKIP stage=S err=...
//   [census] LINK i j NAME from=same|PATH
//   [census] VARIANT i j spec=MODE partner=NAME raster=0|1 topology=T color=F,... depth=F layout=L   (before END: the
//            variant the stage's last attempt used: constants, partner stage, descriptors)
//   [census] CRASH i j signal=N   [census] TIMEOUT i j   [census] DONE
// Env (host replay): HAO_ACCEL_PORT, HAO_DEVICE_CLASS, HAO_DRIVER_BUNDLE; CENSUS_TIMEOUT seconds per function (120).
// Host-only diagnostic tool: makes no texture or buffer, draws nothing, calls no display API.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <execinfo.h>
#include <objc/message.h>
#include <signal.h>
#include <limits.h>
#include <unistd.h>

static long gLib = -1, gFn = -1;
static void say(const char *s) { write(1, s, strlen(s)); }
static volatile int gCrashed;
static void on_fatal(int sig) {
  char line[160];
  snprintf(line, sizeof line, "[census] CRASH %ld %ld signal=%d\n", gLib, gFn, sig); say(line);
  gCrashed = 1; alarm(10);  // the backtrace can block (a crash inside malloc): end the process then

  void *a[48]; int k = backtrace(a, 48); backtrace_symbols_fd(a, k, 2);
  _exit(128 + sig);
}
static void on_alarm(int sig) {
  (void)sig; char line[160];
  if (gCrashed) _exit(128 + SIGABRT);
  snprintf(line, sizeof line, "[census] TIMEOUT %ld %ld\n", gLib, gFn); say(line);
  _exit(124);
}
// Pipelines are never released: on the host replay the fake device's pipeline teardown aborts in the driver
// (freeKernelPrivateDataAndHeaps), which says nothing about the compile.
static id keep(id p) { if (p) CFBridgingRetain(p); return p; }
static NSString *flat(NSString *s) {
  if (!s) return @"-";
  NSString *t = [[s componentsSeparatedByCharactersInSet:NSCharacterSet.newlineCharacterSet] componentsJoinedByString:@" | "];
  return t.length > 1500 ? [t substringToIndex:1500] : t;
}
static NSString *errtext(NSError *e) {
  if (!e) return @"-";
  return flat([NSString stringWithFormat:@"%@/%ld %@", e.domain, (long)e.code, e.localizedDescription]);
}

static id<MTLDevice> make_device(void) {
  const char *port = getenv("HAO_ACCEL_PORT");
  if (!port) return MTLCreateSystemDefaultDevice();  // native control
  NSBundle *b = [NSBundle bundleWithPath:@(getenv("HAO_DRIVER_BUNDLE") ?: "")]; NSError *e = nil;
  if (![b loadAndReturnError:&e]) return nil;
  Class C = NSClassFromString(@(getenv("HAO_DEVICE_CLASS") ?: "MTLIGAccelDevice"));
  if (!C) return nil;
  id dev = ((id (*)(id, SEL, unsigned))objc_msgSend)([C alloc], sel_registerName("initWithAcceleratorPort:"),
                                                     (unsigned)strtoul(port, NULL, 0));
  static const char *inits[] = {"initLimits", "initFeatureQueries"};
  for (int k = 0; dev && k < 2; k++)
    if ([dev respondsToSelector:sel_registerName(inits[k])]) ((void (*)(id, SEL))objc_msgSend)(dev, sel_registerName(inits[k]));
  return dev;
}

// The specializations the census tries: every constant 0; every constant 1 of its type (1, 1.0, true in every
// element); numbers 1 and booleans false; only the required constants, 0 (an optional constant, one the source tests
// with is_function_constant_defined, keeps the library's own default).
enum { ZERO, ONE, NUMBERS_ONE, REQUIRED_ZERO };
static const char *const kModes[] = {"0", "1", "numbers-1", "required-0"};
static id<MTLFunction> specialized(id<MTLLibrary> lib, id<MTLFunction> f, int mode, NSError **e) {
  MTLFunctionConstantValues *cv = [MTLFunctionConstantValues new];
  for (MTLFunctionConstant *c in f.functionConstantsDictionary.allValues) {
    if (mode == REQUIRED_ZERO && !c.required) continue;
    uint8_t v[64] = {0}; MTLDataType t = c.type;
    unsigned n = 1, size = 4, fl = 0;  // elements, element size, float kind (1 float, 2 half)
    if (t >= MTLDataTypeFloat && t <= MTLDataTypeFloat4) { n = (unsigned)(t - MTLDataTypeFloat) + 1; fl = 1; }
    else if (t >= MTLDataTypeHalf && t <= MTLDataTypeHalf4) { n = (unsigned)(t - MTLDataTypeHalf) + 1; size = 2; fl = 2; }
    else if (t >= MTLDataTypeInt && t <= MTLDataTypeUInt4) n = (unsigned)(t - MTLDataTypeInt) % 4 + 1;
    else if (t >= MTLDataTypeShort && t <= MTLDataTypeUShort4) { n = (unsigned)(t - MTLDataTypeShort) % 4 + 1; size = 2; }
    else if (t >= MTLDataTypeChar && t <= MTLDataTypeBool4) { n = (unsigned)(t - MTLDataTypeChar) % 4 + 1; size = 1; }
    else if (t >= MTLDataTypeLong && t <= MTLDataTypeULong4) { n = (unsigned)(t - MTLDataTypeLong) % 4 + 1; size = 8; }
    BOOL boolean = t == MTLDataTypeBool || (t >= MTLDataTypeBool2 && t <= MTLDataTypeBool4);
    BOOL one = mode == ONE || (mode == NUMBERS_ONE && !boolean);
    for (unsigned k = 0; one && k < n; k++) {
      if (fl == 1) { float x = 1; memcpy(v + 4 * k, &x, 4); } else if (fl == 2) v[2 * k + 1] = 0x3c; else v[size * k] = 1;
    }
    [cv setConstantValue:v type:t atIndex:c.index];
  }
  return [lib newFunctionWithName:f.name constantValues:cv error:e];
}
// F specialized, the first of gModes Metal accepts (else the last refusal): a [census] RETRY line names each refusal and the next try. Some
// libraries compute argument locations from their constants (MPS: a texture at index MPSMaxBatchSize; VideoToolbox's
// and PencilKit's texture and attachment indices), so a uniform value can be a specialization Metal's own compiler
// refuses ("invalid location", "duplicated attachment index").
static const int kFirst[] = {ZERO, ONE, REQUIRED_ZERO, -1};
// the retry of a function the stand-in refused as an endless loop: counts and strides 1, switches as before
static const int kLoop[] = {NUMBERS_ONE, ONE, -1};
static const int *gModes = kFirst;
static const char *gMode = "none";   // the specialization zero_specialized last made ("none": no constants, "-": refused)
static id<MTLFunction> zero_specialized(id<MTLLibrary> lib, id<MTLFunction> f, NSUInteger *count, NSError **e) {
  NSDictionary *constants = f.functionConstantsDictionary;
  *count = constants.count;
  gMode = "none";
  if (!constants.count) return f;
  NSError *last = nil;
  gMode = "-";
  for (const int *m = gModes; *m >= 0; m++) {
    NSError *z = nil;
    if (m != gModes) printf("[census] RETRY constants=%s\n", kModes[*m]);
    id<MTLFunction> g = specialized(lib, f, *m, &z);
    if (g) { gMode = kModes[*m]; return g; }
    last = z;
    printf("[census] REFUSED constants=%s err=%s\n", kModes[*m], errtext(z).UTF8String);
  }
  if (e) *e = last;
  return nil;
}

// stage_in attribute type -> vertex format and size (MTLDataType -> MTLVertexFormat); 0 when there is none.
static NSUInteger vformat(MTLDataType t, NSUInteger *size) {
  static const struct { NSUInteger t, f, s; } m[] = {
    {3, 28, 4}, {4, 29, 8}, {5, 30, 12}, {6, 31, 16}, {16, 53, 2}, {17, 25, 4}, {18, 26, 6}, {19, 27, 8},
    {29, 32, 4}, {30, 33, 8}, {31, 34, 12}, {32, 35, 16}, {33, 36, 4}, {34, 37, 8}, {35, 38, 12}, {36, 39, 16},
    {37, 50, 2}, {38, 16, 4}, {39, 17, 6}, {40, 18, 8}, {41, 49, 2}, {42, 13, 4}, {43, 14, 6}, {44, 15, 8},
    {45, 46, 1}, {46, 4, 2}, {47, 5, 3}, {48, 6, 4}, {49, 45, 1}, {50, 1, 2}, {51, 2, 3}, {52, 3, 4}};
  for (size_t i = 0; i < sizeof m / sizeof *m; i++) if (m[i].t == (NSUInteger)t) { *size = m[i].s; return m[i].f; }
  return 0;
}

// Every stage_in attribute of VERTEX, interleaved: per-vertex (or, for a post-tessellation vertex function, per
// control point) data in buffer 30, per-patch data in buffer 29, each layout with the step function Metal's validation
// asks for. Reflection can call an attribute inactive that the compiled function reads (SceneKit's
// commonprofile_vert: Metal then refuses the pipeline for the missing descriptor), so inactive attributes are
// described too when their type has a format. NO for an active attribute whose type has no format.
static BOOL describe(id<MTLFunction> vertex, MTLRenderPipelineDescriptor *d, NSString **err) {
  MTLVertexDescriptor *vd = [MTLVertexDescriptor new]; NSUInteger offset[2] = {0, 0}, described = 0;
  for (MTLVertexAttribute *a in vertex.vertexAttributes) {
    NSUInteger size = 0, fmt = vformat(a.attributeType, &size), patch = a.isPatchData ? 1 : 0;
    if (!fmt) {
      if (!a.isActive) continue;
      *err = [NSString stringWithFormat:@"stage_in type %lu", (unsigned long)a.attributeType]; return NO;
    }
    vd.attributes[a.attributeIndex].format = fmt; vd.attributes[a.attributeIndex].offset = offset[patch];
    vd.attributes[a.attributeIndex].bufferIndex = patch ? 29 : 30; offset[patch] += (size + 3) & ~3ul; described++;
  }
  if (!described) return YES;
  BOOL post = vertex.patchType != MTLPatchTypeNone;
  if (offset[0]) {
    vd.layouts[30].stride = offset[0];
    vd.layouts[30].stepFunction = post ? MTLVertexStepFunctionPerPatchControlPoint : MTLVertexStepFunctionPerVertex;
  }
  if (offset[1]) { vd.layouts[29].stride = offset[1]; vd.layouts[29].stepFunction = MTLVertexStepFunctionPerPatch; }
  d.vertexDescriptor = vd;
  return YES;
}

// A kernel's [[stage_in]] attributes (MTLFunction.stageInputAttributes), interleaved in buffer 30 and stepped by
// the thread position in X: the stage-input descriptor a compute pipeline with stage_in needs (Metal's compiler
// refuses it without: "Function requires stage_in attributes but no descriptor was set"). nil when the kernel has
// none; *err for an attribute whose type has no format.
static MTLStageInputOutputDescriptor *stage_input(id<MTLFunction> kernel, NSString **err) {
  MTLStageInputOutputDescriptor *sd = [MTLStageInputOutputDescriptor new]; NSUInteger offset = 0;
  for (MTLAttribute *a in kernel.stageInputAttributes) {
    NSUInteger size = 0, fmt = vformat(a.attributeType, &size);  // MTLAttributeFormat has MTLVertexFormat's values
    if (!fmt) {
      if (!a.isActive) continue;
      *err = [NSString stringWithFormat:@"stage_in type %lu", (unsigned long)a.attributeType]; return nil;
    }
    sd.attributes[a.attributeIndex].format = (MTLAttributeFormat)fmt; sd.attributes[a.attributeIndex].offset = offset;
    sd.attributes[a.attributeIndex].bufferIndex = 30; offset += (size + 3) & ~3ul;
  }
  if (!offset) return nil;
  sd.layouts[30].stride = offset; sd.layouts[30].stepFunction = MTLStepFunctionThreadPositionInGridX;
  return sd;
}
// The functions the stage under test links (MTLLinkedFunctions.functions of its stage), and what supplies them
static NSArray *gLinked;
static NSString *gLibPath;
static NSDictionary<NSString *, NSArray<NSString *> *> *gVisible;   // visible function name -> defining libraries
static NSMutableDictionary<NSString *, id<MTLLibrary>> *gOtherLibs;
static MTLLinkedFunctions *linked_functions(void) {
  if (!gLinked.count) return nil;
  MTLLinkedFunctions *lf = [MTLLinkedFunctions new];
  lf.functions = gLinked;
  return lf;
}

// The library's vertex functions as partners for FRAGMENT, by shared name (after vs/fs, vertex/fragment) first.
static NSSet *gSkip;  // the current library's functions Metal cannot make (MTLB type 3, no stage: linked by others)
static NSDictionary *gHints;  // fragment name -> vertex names of the same library, most likely partner first
static NSArray *library_vertices(id<MTLLibrary> lib, NSString *fragment) {
  NSString *(^stem)(NSString *) = ^NSString *(NSString *n) {
    NSString *l = n.lowercaseString;
    for (NSString *w in @[@"fragment", @"vertex", @"frag", @"vert", @"fs", @"vs", @"ps", @"_f", @"_v"])
      l = [l stringByReplacingOccurrencesOfString:w withString:@""];
    return l;
  };
  NSString *fs = stem(fragment);
  NSMutableArray *v = [NSMutableArray array];
  for (NSString *n in lib.functionNames) {
    if ([gSkip containsObject:n]) continue;
    id<MTLFunction> f = [lib newFunctionWithName:n];
    if (f.functionType == MTLFunctionTypeVertex) [v addObject:f];
  }
  NSArray *hint = gHints[fragment] ?: @[];
  [v sortUsingComparator:^NSComparisonResult(id<MTLFunction> a, id<MTLFunction> b) {
    NSUInteger ha = [hint indexOfObject:a.name], hb = [hint indexOfObject:b.name];
    if (ha != hb) return ha < hb ? NSOrderedAscending : NSOrderedDescending;
    NSUInteger pa = [stem(a.name) commonPrefixWithString:fs options:0].length, pb = [stem(b.name) commonPrefixWithString:fs options:0].length;
    return pa > pb ? NSOrderedAscending : pa < pb ? NSOrderedDescending : [a.name compare:b.name];
  }];
  NSUInteger cap = getenv("CENSUS_PARTNERS") ? (NSUInteger)atoi(getenv("CENSUS_PARTNERS")) : 10;
  NSMutableArray *out = [NSMutableArray array];
  for (id<MTLFunction> f in v) {
    if (out.count >= cap) break;
    NSUInteger n = 0; NSError *e = nil;
    id<MTLFunction> g = zero_specialized(lib, f, &n, &e);
    if (g) [out addObject:g];
  }
  return out;
}

// The colour format that holds an output of TYPE (float2, int4, ushort, ...): its components, 32 bits each (16 for
// half, short and ushort); 0 for another type.
static MTLPixelFormat format_for(NSString *type) {
  static const struct { const char *t; MTLPixelFormat f[4]; } m[] = {
    {"float", {MTLPixelFormatR32Float, MTLPixelFormatRG32Float, MTLPixelFormatRGBA32Float, MTLPixelFormatRGBA32Float}},
    {"half", {MTLPixelFormatR16Float, MTLPixelFormatRG16Float, MTLPixelFormatRGBA16Float, MTLPixelFormatRGBA16Float}},
    {"int", {MTLPixelFormatR32Sint, MTLPixelFormatRG32Sint, MTLPixelFormatRGBA32Sint, MTLPixelFormatRGBA32Sint}},
    {"uint", {MTLPixelFormatR32Uint, MTLPixelFormatRG32Uint, MTLPixelFormatRGBA32Uint, MTLPixelFormatRGBA32Uint}},
    {"short", {MTLPixelFormatR16Sint, MTLPixelFormatRG16Sint, MTLPixelFormatRGBA16Sint, MTLPixelFormatRGBA16Sint}},
    {"ushort", {MTLPixelFormatR16Uint, MTLPixelFormatRG16Uint, MTLPixelFormatRGBA16Uint, MTLPixelFormatRGBA16Uint}}};
  NSUInteger n = 1, len = type.length;
  if (len && isdigit([type characterAtIndex:len - 1])) { n = [type characterAtIndex:len - 1] - '0'; type = [type substringToIndex:len - 1]; }
  for (size_t i = 0; n >= 1 && n <= 4 && i < sizeof m / sizeof *m; i++) if ([type isEqualToString:@(m[i].t)]) return m[i].f[n - 1];
  return 0;
}
// "output of type T is not compatible with a MTLPixelFormatX color attachement" does not name the attachment: each
// attachment in turn gets T's format; while Metal repeats the same message, the change is undone and the
// next one tried. NO when no attachment is left to try.
static BOOL attachment_probe(NSString *err, MTLPixelFormat *pfs, int attachments, int *probe, MTLPixelFormat *old,
                             NSString **probeErr) {
  static NSRegularExpression *re;
  if (!re) re = [NSRegularExpression regularExpressionWithPattern:@"output of type (\\w+) is not compatible with a MTLPixelFormat\\w+ color" options:0 error:nil];
  NSTextCheckingResult *m = [re firstMatchInString:err options:0 range:NSMakeRange(0, err.length)];
  MTLPixelFormat want = m ? format_for([err substringWithRange:[m rangeAtIndex:1]]) : 0;
  if (!want) return NO;
  int from = 0;
  if (*probe >= 0 && [err isEqualToString:*probeErr]) { pfs[*probe] = *old; from = *probe + 1; }
  for (int a = from; a < attachments; a++) {
    if (pfs[a] == want) continue;
    *old = pfs[a]; pfs[a] = want; *probe = a; *probeErr = err;
    return YES;
  }
  *probe = -1;
  return NO;
}

// The variant of the stage's last attempt (VARIANT line): what the comparison of two runs holds fixed
static NSString *gVariant;
static NSString *layout_text(MTLVertexDescriptor *vd) {
  NSMutableArray *parts = [NSMutableArray array];
  for (NSUInteger a = 0; vd && a < 31; a++)
    if (vd.attributes[a].format)
      [parts addObject:[NSString stringWithFormat:@"a%lu:%lu@%lu:b%lu", (unsigned long)a, (unsigned long)vd.attributes[a].format,
                        (unsigned long)vd.attributes[a].offset, (unsigned long)vd.attributes[a].bufferIndex]];
  for (NSUInteger l = 0; vd && l < 31; l++)
    if (vd.layouts[l].stride)
      [parts addObject:[NSString stringWithFormat:@"l%lu:%lu:%lu", (unsigned long)l, (unsigned long)vd.layouts[l].stride,
                        (unsigned long)vd.layouts[l].stepFunction]];
  return parts.count ? [parts componentsJoinedByString:@","] : @"-";
}
static void note_render(MTLRenderPipelineDescriptor *d, NSString *partner) {
  NSMutableArray *color = [NSMutableArray array];
  for (int a = 0; a < 8; a++) if (d.colorAttachments[a].pixelFormat) [color addObject:@(d.colorAttachments[a].pixelFormat).stringValue];
  gVariant = [NSString stringWithFormat:@"spec=%s partner=%@ raster=%d topology=%lu color=%@ depth=%lu layout=%@", gMode,
              partner ?: @"-", d.rasterizationEnabled ? 1 : 0, (unsigned long)d.inputPrimitiveTopology,
              color.count ? [color componentsJoinedByString:@","] : @"-", (unsigned long)d.depthAttachmentPixelFormat,
              layout_text(d.vertexDescriptor)];
}
static void note_compute(MTLStageInputOutputDescriptor *sd) {
  NSMutableArray *parts = [NSMutableArray array];
  for (NSUInteger a = 0; sd && a < 31; a++)
    if (sd.attributes[a].format)
      [parts addObject:[NSString stringWithFormat:@"a%lu:%lu@%lu:b%lu", (unsigned long)a, (unsigned long)sd.attributes[a].format,
                        (unsigned long)sd.attributes[a].offset, (unsigned long)sd.attributes[a].bufferIndex]];
  if (sd && sd.layouts[30].stride) [parts addObject:[NSString stringWithFormat:@"l30:%lu:%lu", (unsigned long)sd.layouts[30].stride, (unsigned long)sd.layouts[30].stepFunction]];
  gVariant = [NSString stringWithFormat:@"spec=%s partner=- raster=- topology=- color=- depth=- layout=%@", gMode,
              parts.count ? [parts componentsJoinedByString:@","] : @"-"];
}

static NSString *compile(id<MTLDevice> dev, id<MTLLibrary> lib, id<MTLFunction> f, id<MTLFunction> partnerV,
                         id<MTLFunction> partnerF, NSString **stage) {
  NSError *e = nil;
  NSUInteger constants = 0;
  id<MTLFunction> g = zero_specialized(lib, f, &constants, &e);
  const char *mode = gMode;
  gVariant = [NSString stringWithFormat:@"spec=%s partner=- raster=- topology=- color=- depth=- layout=-", mode];
  if (!g) { *stage = @"specialize"; return errtext(e); }
  switch (f.functionType) {
    case MTLFunctionTypeKernel: {
      *stage = @"compute";
      NSString *err = nil;
      MTLStageInputOutputDescriptor *sd = stage_input(g, &err);
      if (err) { *stage = @"stage-input-descriptor"; return err; }
      gMode = mode; note_compute(sd);
      id p = nil;
      if (sd || gLinked.count) {
        MTLComputePipelineDescriptor *cd = [MTLComputePipelineDescriptor new];
        cd.computeFunction = g; cd.stageInputDescriptor = sd; cd.linkedFunctions = linked_functions();
        p = keep([dev newComputePipelineStateWithDescriptor:cd options:MTLPipelineOptionNone reflection:nil error:&e]);
      } else p = keep([dev newComputePipelineStateWithFunction:g error:&e]);
      return p ? nil : errtext(e ?: [NSError errorWithDomain:@"census" code:0 userInfo:@{NSLocalizedDescriptionKey: @"nil"}]);
    }
    case MTLFunctionTypeVertex: {
      *stage = @"vertex";
      MTLRenderPipelineDescriptor *d = [MTLRenderPipelineDescriptor new];
      // census_fragment reads no input, so it links with any vertex stage; a vertex function without an output
      // (void) runs with rasterization off
      d.vertexFunction = g; d.fragmentFunction = partnerF; d.vertexLinkedFunctions = linked_functions();
      d.colorAttachments[0].pixelFormat = MTLPixelFormatBGRA8Unorm;
      NSString *err = nil;
      if (!describe(g, d, &err)) { *stage = @"vertex-descriptor"; return err; }
      gMode = mode; note_render(d, partnerF.name);
      id p = keep([dev newRenderPipelineStateWithDescriptor:d error:&e]);
      // what Metal's validation names: a void vertex stage (rasterization off), a layer written (a triangle
      // topology), a depth written (a depth attachment)
      for (int k = 0; !p && k < 3; k++) {
        NSString *t = errtext(e);
        if ([t rangeOfString:@"void"].location != NSNotFound && d.rasterizationEnabled) { d.fragmentFunction = nil; d.rasterizationEnabled = NO; }
        else if ([t rangeOfString:@"inputPrimitiveTopology"].location != NSNotFound) d.inputPrimitiveTopology = MTLPrimitiveTopologyClassTriangle;
        else if ([t rangeOfString:@"depthAttachmentPixelFormat"].location != NSNotFound) d.depthAttachmentPixelFormat = MTLPixelFormatDepth32Float;
        else break;
        e = nil;
        note_render(d, d.fragmentFunction ? partnerF.name : nil);
        p = keep([dev newRenderPipelineStateWithDescriptor:d error:&e]);
      }
      return p ? nil : errtext(e);
    }
    case MTLFunctionTypeFragment: {
      // census_vertex first; while Metal's link step names a fragment input the vertex stage lacks, the library's
      // own vertex functions (closest name first, at most CENSUS_PARTNERS) until one links.
      // colour attachment 0 BGRA8; Metal's validation names what else the fragment needs: every attachment (it reads
      // one beyond 0), a format with fewer components (R32Float), or an integer one
      NSMutableArray *partners = [NSMutableArray arrayWithObject:partnerV];
      NSString *err = nil, *linkErr = nil;
      MTLPixelFormat pf = MTLPixelFormatBGRA8Unorm, pfs[8];
      for (int a = 0; a < 8; a++) pfs[a] = pf;
      int attachments = 1, adjust = 0, probe = -1; BOOL depth = NO;
      MTLPixelFormat probeOld = 0; NSString *probeErr = nil;
      for (NSUInteger k = 0; k < partners.count; k++) {
        MTLRenderPipelineDescriptor *d = [MTLRenderPipelineDescriptor new];
        d.vertexFunction = partners[k]; d.fragmentFunction = g; d.fragmentLinkedFunctions = linked_functions();
        for (int a = 0; a < attachments; a++) d.colorAttachments[a].pixelFormat = pfs[a];
        if (depth) d.depthAttachmentPixelFormat = MTLPixelFormatDepth32Float;
        *stage = k ? [NSString stringWithFormat:@"fragment+%@", [partners[k] name]] : @"fragment";
        if (!describe(partners[k], d, &err)) continue;
        gMode = mode; note_render(d, [partners[k] name]);
        e = nil;
        id p = keep([dev newRenderPipelineStateWithDescriptor:d error:&e]);
        if (p) return nil;
        err = errtext(e);
        if (adjust < 16) {
          BOOL again = YES; MTLPixelFormat was = pf;
          if ([err rangeOfString:@"whose pixel format is MTLPixelFormatInvalid"].location != NSNotFound && attachments == 1) attachments = 8;
          else if (adjust < 4 && [err rangeOfString:@"of type uint"].location != NSNotFound && pf != MTLPixelFormatR32Uint) pf = MTLPixelFormatR32Uint;
          else if (adjust < 4 && [err rangeOfString:@"of type int"].location != NSNotFound && pf != MTLPixelFormatR32Sint) pf = MTLPixelFormatR32Sint;
          else if (adjust < 4 && [err rangeOfString:@"of type ushort"].location != NSNotFound && pf != MTLPixelFormatR16Uint) pf = MTLPixelFormatR16Uint;
          else if (adjust < 4 && [err rangeOfString:@"of type short"].location != NSNotFound && pf != MTLPixelFormatR16Sint) pf = MTLPixelFormatR16Sint;
          else if (adjust < 4 && [err rangeOfString:@"not have enough components"].location != NSNotFound && pf != MTLPixelFormatR32Float) pf = MTLPixelFormatR32Float;
          else if ([err rangeOfString:@"depthAttachmentPixelFormat"].location != NSNotFound && !depth) depth = YES;
          else again = attachment_probe(err, pfs, attachments, &probe, &probeOld, &probeErr);
          if (pf != was) for (int a = 0; a < 8; a++) pfs[a] = pf;
          if (again) { adjust++; k--; continue; }
        }
        if ([err rangeOfString:@"Link failed"].location == NSNotFound) {
          if (!k) return err;  // the fragment's own result
          err = linkErr;       // the fragment compiled with census_vertex: this vertex stage's own failure, the next one
          continue;
        }
        linkErr = err;
        if (!k) [partners addObjectsFromArray:library_vertices(lib, f.name)];
      }
      *stage = @"fragment-no-partner";
      return err;
    }
    default:
      *stage = @"skip";
      return @"SKIP";
  }
}

// NAME in "unresolved visible function reference: NAME" (Metal's answer for a stage that names a function its pipeline
// does not link), or nil
static NSString *unresolved_name(NSString *err) {
  NSRange r = [err rangeOfString:@"unresolved visible function reference: "];
  if (r.location == NSNotFound) return nil;
  NSString *rest = [err substringFromIndex:NSMaxRange(r)];
  NSRange end = [rest rangeOfCharacterFromSet:[NSCharacterSet characterSetWithCharactersInString:@" |\n"]];
  rest = end.location == NSNotFound ? rest : [rest substringToIndex:end.location];
  return rest.length ? rest : nil;
}
// NAME's definition for the stage of library LIB: LIB's own, else the visible function of the defining library nearest
// to LIB's path; specialized as the stage is (every constant 0, then 1)
static id<MTLFunction> definition(id<MTLDevice> dev, id<MTLLibrary> lib, NSString *name, NSString **from) {
  id<MTLLibrary> in = nil;
  if ([lib.functionNames containsObject:name]) { in = lib; *from = @"same"; }
  else {
    NSString *best = nil; NSUInteger bl = 0;
    for (NSString *p in gVisible[name]) {
      if ([p isEqualToString:gLibPath]) continue;
      NSUInteger l = [p commonPrefixWithString:gLibPath options:NSLiteralSearch].length;
      if (!best || l > bl || (l == bl && [p compare:best] == NSOrderedAscending)) { best = p; bl = l; }
    }
    if (!best) return nil;
    in = gOtherLibs[best];
    if (!in) {
      NSError *e = nil;
      in = [dev newLibraryWithURL:[NSURL fileURLWithPath:best] error:&e];
      if (!in) return nil;
      gOtherLibs[best] = in;
    }
    *from = best;
  }
  id<MTLFunction> f = [in newFunctionWithName:name];
  if (!f) return nil;
  NSUInteger n = 0; NSError *e = nil;
  return zero_specialized(in, f, &n, &e);
}
// compile(), linking each function Metal names as unresolved and compiling again
static NSString *compile_linking(id<MTLDevice> dev, id<MTLLibrary> lib, id<MTLFunction> f, id<MTLFunction> partnerV,
                                 id<MTLFunction> partnerF, NSString **stage) {
  gLinked = @[];
  NSMutableArray *names = [NSMutableArray array];
  for (;;) {
    NSString *err = compile(dev, lib, f, partnerV, partnerF, stage);
    NSString *name = err ? unresolved_name(err) : nil;
    if (!name || names.count >= 16 || [names containsObject:name]) { gLinked = nil; return err; }
    NSString *from = nil;
    id<MTLFunction> g = definition(dev, lib, name, &from);
    if (!g) { gLinked = nil; return err; }
    [names addObject:name];
    gLinked = [gLinked arrayByAddingObject:g];
    printf("[census] LINK %ld %ld %s from=%s\n", gLib, gFn, name.UTF8String, from.UTF8String);
  }
}

int main(int argc, char **argv) { @autoreleasepool {
  if (argc < 5) { fprintf(stderr, "usage: census27-driver LIBLIST FIRST_LIB FIRST_FN PARTNERS [load-only]\n"); return 2; }
  setvbuf(stdout, NULL, _IONBF, 0);
  int sigs[] = {SIGSEGV, SIGBUS, SIGILL, SIGABRT, SIGFPE, SIGTRAP, SIGSYS};
  for (size_t i = 0; i < sizeof sigs / sizeof *sigs; i++) signal(sigs[i], on_fatal);
  signal(SIGALRM, on_alarm);
  BOOL loadOnly = argc > 5 && !strcmp(argv[5], "load-only");
  unsigned timeout = getenv("CENSUS_TIMEOUT") ? (unsigned)atoi(getenv("CENSUS_TIMEOUT")) : 120;
  NSArray *libs = [[NSString stringWithContentsOfFile:@(argv[1]) encoding:NSUTF8StringEncoding error:nil]
                   componentsSeparatedByString:@"\n"];
  long firstLib = atol(argv[2]), firstFn = atol(argv[3]);
  id<MTLDevice> dev = make_device();
  if (!dev) { say("[census] NO-DEVICE\n"); return 3; }
  NSMutableDictionary *vis = [NSMutableDictionary dictionary];   // CENSUS_VISIBLE: NAME TAB PATH per line
  NSString *vtext = getenv("CENSUS_VISIBLE") ? [NSString stringWithContentsOfFile:@(getenv("CENSUS_VISIBLE")) encoding:NSUTF8StringEncoding error:nil] : nil;
  for (NSString *l in [vtext componentsSeparatedByString:@"\n"]) {
    NSArray *kv = [l componentsSeparatedByString:@"\t"];
    if (kv.count != 2) continue;
    NSMutableArray *a = vis[kv[0]] ?: (vis[kv[0]] = [NSMutableArray array]);
    [a addObject:kv[1]];
  }
  gVisible = vis; gOtherLibs = [NSMutableDictionary dictionary];
  printf("[census] device %s\n", dev.name.UTF8String);
  NSError *e = nil;
  id<MTLLibrary> partners = [dev newLibraryWithURL:[NSURL fileURLWithPath:@(argv[4])] error:&e];
  id<MTLFunction> partnerV = [partners newFunctionWithName:@"census_vertex"];
  id<MTLFunction> partnerF = [partners newFunctionWithName:@"census_fragment"];
  id<MTLFunction> partnerK = [partners newFunctionWithName:@"census_kernel"];
  if (!loadOnly && (!partnerV || !partnerF || !partnerK)) { printf("[census] NO-PARTNERS %s\n", errtext(e).UTF8String); return 3; }
  for (long i = firstLib; i < (long)libs.count; i++) { @autoreleasepool {
    // a line: PATH, then TAB and the names (separated by 0x1f) of functions with no stage, which
    // newFunctionWithName: refuses with an assertion on every device
    NSArray *fields = [libs[i] componentsSeparatedByString:@"\t"];
    NSString *path = fields[0];
    if (!path.length) continue;
    gSkip = fields.count > 1 ? [NSSet setWithArray:[fields[1] componentsSeparatedByString:@"\x1f"]] : [NSSet set];
    NSMutableDictionary *hints = [NSMutableDictionary dictionary];  // third field: FRAGMENT 0x1e V1 0x1f V2 ..., 0x1d between
    for (NSString *h in fields.count > 2 ? [fields[2] componentsSeparatedByString:@"\x1d"] : @[]) {
      NSArray *kv = [h componentsSeparatedByString:@"\x1e"];
      if (kv.count == 2) hints[kv[0]] = [kv[1] componentsSeparatedByString:@"\x1f"];
    }
    gHints = hints;
    // fourth field: FROM:TO, the part of the library's functions (sorted by name) this line covers
    long from = 0, to = LONG_MAX;
    if (fields.count > 3 && [fields[3] containsString:@":"]) {
      NSArray *r = [fields[3] componentsSeparatedByString:@":"];
      from = [r[0] longLongValue]; to = [r[1] longLongValue];
    }
    gLib = i; gFn = -1; e = nil; gLibPath = path;
    alarm(timeout);
    id<MTLLibrary> lib = [dev newLibraryWithURL:[NSURL fileURLWithPath:path] error:&e];
    NSArray *names = [lib.functionNames sortedArrayUsingSelector:@selector(compare:)];
    alarm(0);
    if (!lib) printf("[census] LIB %ld status=FAIL err=%s\n", i, errtext(e).UTF8String);
    else printf("[census] LIB %ld status=OK functions=%lu\n", i, (unsigned long)names.count);
    if (!names.count && !loadOnly && !from) {  // a binary archive (or nothing Metal can read as a library)
      alarm(timeout);
      MTLBinaryArchiveDescriptor *ad = [MTLBinaryArchiveDescriptor new]; ad.url = [NSURL fileURLWithPath:path];
      NSError *ae = nil;
      id<MTLBinaryArchive> archive = [dev newBinaryArchiveWithDescriptor:ad error:&ae];
      NSString *pipe = @"-";
      if (archive) {
        MTLComputePipelineDescriptor *cd = [MTLComputePipelineDescriptor new];
        cd.computeFunction = partnerK; cd.binaryArchives = @[archive];
        NSError *pe = nil;
        id p = keep([dev newComputePipelineStateWithDescriptor:cd options:MTLPipelineOptionNone reflection:nil error:&pe]);
        pipe = p ? @"OK" : errtext(pe);
      }
      alarm(0);
      printf("[census] ARCHIVE %ld status=%s pipeline=%s err=%s\n", i, archive ? "OK" : "FAIL", pipe.UTF8String,
             errtext(ae).UTF8String);
    }
    if (loadOnly) continue;
    for (long j = MAX(i == firstLib ? firstFn : 0, from); j < (long)names.count && j < to; j++) { @autoreleasepool {
      gFn = j;
      printf("[census] BEGIN %ld %ld %s\n", i, j, [names[j] UTF8String]);
      if ([gSkip containsObject:names[j]]) { printf("[census] END %ld %ld status=SKIP stage=no-stage err=-\n", i, j); continue; }
      id<MTLFunction> f = [lib newFunctionWithName:names[j]];
      printf("[census] FN %ld %ld type=%lu constants=%lu\n", i, j, (unsigned long)f.functionType,
             (unsigned long)f.functionConstantsDictionary.count);
      if (!f) { printf("[census] END %ld %ld status=FAIL stage=function err=nil\n", i, j); continue; }
      NSString *stage = @"-";
      alarm(timeout);
      gModes = kFirst; gVariant = nil;
      NSString *err = compile_linking(dev, lib, f, partnerV, partnerF, &stage);
      // the stand-in refuses a loop that never exits; with every constant 0 a loop can step by a constant 0
      // (MTLBVHBuilder's binning loops): once more with counts and strides 1, and a [census] LOOP-RETRY line names it
      if (err && f.functionConstantsDictionary.count && [err rangeOfString:@"a loop that never exits"].location != NSNotFound) {
        printf("[census] LOOP-RETRY constants=%s err=%s\n", kModes[kLoop[0]], err.UTF8String);
        gModes = kLoop; stage = @"-";
        alarm(timeout);
        err = compile_linking(dev, lib, f, partnerV, partnerF, &stage);
        gModes = kFirst;
      }
      alarm(0);
      const char *status = !err ? "OK" : [err isEqualToString:@"SKIP"] ? "SKIP" : "FAIL";
      if (gVariant) printf("[census] VARIANT %ld %ld %s\n", i, j, gVariant.UTF8String);
      printf("[census] END %ld %ld status=%s stage=%s err=%s\n", i, j, status, stage.UTF8String,
             err && strcmp(status, "SKIP") ? err.UTF8String : "-");
    }}
  }}
  gLib = gFn = -1;
  say("[census] DONE\n");
  _exit(0);  // no teardown: the census only needs the compile results
}}

#ifdef CENSUS_CONTROL_EXPORTS
// Host-only build for the MetalOld control (census27.py run --control): the replay runtime's patched MetalOld (its
// in-process compiler, metal/shaders/lib/prepare.py) looks these entry points up in the main executable; they go to
// $RP_MTLCOMPILER (OCLP's 3802 MTLCompiler), as metal/shaders/src/replay.m and the adapter's r38 test build do. On the
// target MetalOld sends the same requests to that compiler through its MTLCompilerService.
#include <dlfcn.h>
static void *gMC;
static void *mc(const char *s) { if (!gMC) gMC = dlopen(getenv("RP_MTLCOMPILER"), RTLD_NOW | RTLD_GLOBAL); return gMC ? dlsym(gMC, s) : NULL; }
__attribute__((visibility("default"), used)) void *MTLCodeGenServiceCreate(void) { return ((void *(*)(void))mc("MTLCodeGenServiceCreate"))(); }
__attribute__((visibility("default"), used)) void MTLCodeGenServiceDestroy(void *s) { ((void (*)(void *))mc("MTLCodeGenServiceDestroy"))(s); }
__attribute__((visibility("default"), used)) int MTLCodeGenServiceSetPluginPath(void *s, const char *p, const void *t, size_t n) {
  return ((int (*)(void *, const char *, const void *, size_t))mc("MTLCodeGenServiceSetPluginPath"))(s, p, t, n); }
__attribute__((visibility("default"), used)) void MTLCodeGenServiceBuildRequest(void *s, unsigned a, unsigned b, const void *d, size_t n,
                                                                              void (^cb)(unsigned, const void *, size_t, const char *)) {
  ((void (*)(void *, unsigned, unsigned, const void *, size_t, void (^)(unsigned, const void *, size_t, const char *)))
   mc("MTLCodeGenServiceBuildRequest"))(s, a, b, d, n, cb); }
#endif
