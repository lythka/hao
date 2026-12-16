// fnptr.m (part of libHaoMetalShim.dylib): Metal function handles and visible function tables for pipelines whose
// function pointers the compiler stand-in lowered (src/fnptr.c). The stand-in gives each of a stage's visible
// functions (MTLLinkedFunctions.functions, in the order 27's Metal lists them in the request) the index 1 + its place,
// 0 being the null function, and turns the stage's tables into device buffers of u32: [0] the table's size, [1 + i]
// entry i's index. Its reply carries the names in index order after the kernel binary ("HAOFNIDX" trailer). Here:
//   - each compute pipeline (in -storeCompilerOutput:, selectors.m) and render pipeline (its init with the two
//     variants) keeps its stages' names, read from the variant's compiler output;
//   - a function handle (functionHandleWithFunction:, functionHandleWithName:, the render pipeline's per-stage hooks)
//     is an object holding the function's index; nil for a function the stage was not linked with;
//   - a visible function table (newVisibleFunctionTableWithDescriptor:, the render pipeline's per-stage forms) is a
//     shared buffer of the device, of a subclass of the driver's own buffer class that adds the table's methods, so
//     the driver binds, tracks and frees it as the buffer it is; setFunction:atIndex: writes the handle's index;
//   - the encoders' set*VisibleFunctionTable(s) bind such a table as the buffer at that index;
//   - the device answers supportsFunctionPointers YES when its compiler is OCLP's 3802 (llvmVersion 3802: the stand-in
//     serves it, and lowers every stage's function pointers), else the driver's own answer;
//     supportsFunctionPointersFromRender stays the driver's own (HD 4000: NO; below).
//   - a table that cannot be made is nil, never an ordinary buffer.
// A pipeline without the trailer (another compiler: OCLP's 12.5 drivers on 27's own compiler, src/native.c) and any
// object that is not such a table keep what answered before: the driver's own methods or selectors.m's answers.
// Attached as gated classes (selectors.m kGated). HAO_METAL27_FNPTR=0: none of this (the earlier answers).
#include <CoreFoundation/CoreFoundation.h>
#include <objc/NSObject.h>
#include <objc/message.h>
#include <objc/runtime.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct _NSRange { unsigned long location, length; } HaoFnRange;           // NSRange
typedef struct { uint64_t impl; } HaoFnResourceID;                                // MTLResourceID
enum { FN_COMPUTE, FN_VERTEX, FN_FRAGMENT, FN_STAGES };
enum { STAGE_VERTEX = 1, STAGE_FRAGMENT = 2 };                                    // MTLRenderStages
static char kNames[FN_STAGES];

IMP hao_gated_prev(id self, SEL sel);   // selectors.m: what answered before the gated method

static int fn_on(void) {
  static int v = -1;
  if (v < 0) { const char *e = getenv("HAO_METAL27_FNPTR"); v = !(e && !strcmp(e, "0")); }
  return v;
}
static BOOL fn_answers(id o, SEL s) { return o && class_respondsToSelector(object_getClass(o), s); }
static id fn_msg(id o, const char *s) { SEL q = sel_registerName(s); return fn_answers(o, q) ? ((id (*)(id, SEL))objc_msgSend)(o, q) : nil; }

// The names a variant's compiler output carries (CFArray of CFString), or NULL.
static CFArrayRef fn_variant_names(id variant) {
  SEL d = sel_registerName("getCompilerOutputData"), z = sel_registerName("getCompilerOutputSize");
  if (!fn_answers(variant, d) || !fn_answers(variant, z)) return NULL;
  const uint8_t *p = ((const uint8_t *(*)(id, SEL))objc_msgSend)(variant, d);
  unsigned long n = ((unsigned long (*)(id, SEL))objc_msgSend)(variant, z);
  if (!p) return NULL;
  if (n >= 16 && !memcmp(p + n - 16, "HAOMTPTG", 8)) n -= 16;                    // the threadgroup limit, last
  if (n < 16 || memcmp(p + n - 16, "HAOFNIDX", 8)) return NULL;
  uint32_t f[2]; memcpy(f, p + n - 8, 8);
  if (f[0] < 16 || f[0] > n || !f[1] || f[1] > 65536) return NULL;
  const char *s = (const char *)p + n - f[0], *e = (const char *)p + n - 16;
  CFMutableArrayRef a = CFArrayCreateMutable(NULL, f[1], &kCFTypeArrayCallBacks);
  for (uint32_t k = 0; k < f[1]; k++) {
    const char *z0 = memchr(s, 0, (size_t)(e - s));
    if (!z0) { CFRelease(a); return NULL; }
    CFStringRef str = CFStringCreateWithCString(NULL, s, kCFStringEncodingUTF8);
    if (!str) { CFRelease(a); return NULL; }
    CFArrayAppendValue(a, str); CFRelease(str);
    s = z0 + 1;
  }
  return a;
}
// Called by -storeCompilerOutput: (selectors.m) and the render pipeline's init: STAGE's names, kept with the pipeline.
__attribute__((visibility("hidden"))) void hao_fnptr_store(id pipeline, id variant, int stage) {
  if (!fn_on() || !pipeline || stage < 0 || stage >= FN_STAGES) return;
  CFArrayRef a = fn_variant_names(variant);
  if (!a) return;
  objc_setAssociatedObject(pipeline, &kNames[stage], (id)a, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
  CFRelease(a);
}
static CFArrayRef fn_names(id pipeline, int stage) { return fn_on() ? (CFArrayRef)objc_getAssociatedObject(pipeline, &kNames[stage]) : NULL; }
static uint32_t fn_index(CFArrayRef names, id name) {
  if (!names || !name || CFGetTypeID((CFTypeRef)name) != CFStringGetTypeID()) return 0;
  CFIndex n = CFArrayGetCount(names);
  for (CFIndex k = 0; k < n; k++) if (CFEqual(CFArrayGetValueAtIndex(names, k), (CFTypeRef)name)) return (uint32_t)k + 1;
  return 0;
}

// ---- function handles -----------------------------------------------------------------------------------------------
@interface HaoMetal27FunctionHandle : NSObject {
@public
  id _device;               // not retained: the pipeline, which holds the device, outlives its handles' use
  CFStringRef _name;
  unsigned long _type;
  uint32_t _index;
}
@end
@implementation HaoMetal27FunctionHandle
- (id)device { return _device; }
- (id)name { return (id)_name; }
- (unsigned long)functionType { return _type; }
- (HaoFnResourceID)gpuResourceID { return (HaoFnResourceID){_index}; }
- (uint32_t)hao_metal27_fn_index { return _index; }
- (void)dealloc { if (_name) CFRelease(_name); [super dealloc]; }
@end
static id fn_handle(id pipeline, int stage, id name, unsigned long type) {
  uint32_t k = fn_index(fn_names(pipeline, stage), name);
  if (!k) return nil;
  HaoMetal27FunctionHandle *h = [HaoMetal27FunctionHandle new];
  h->_device = fn_msg(pipeline, "device");
  h->_name = CFRetain((CFStringRef)name);
  h->_type = type; h->_index = k;
  static Protocol *p;
  if (!p && (p = objc_getProtocol("MTLFunctionHandle"))) class_addProtocol([HaoMetal27FunctionHandle class], p);
  return (id)CFAutorelease((CFTypeRef)h);
}
static id fn_handle_for(id pipeline, int stage, id function) {
  if (!function) return nil;
  SEL t = sel_registerName("functionType");
  unsigned long type = fn_answers(function, t) ? ((unsigned long (*)(id, SEL))objc_msgSend)(function, t) : 5;  // visible
  return fn_handle(pipeline, stage, fn_msg(function, "name"), type);
}
static uint32_t fn_handle_index(id h) {
  SEL s = sel_registerName("hao_metal27_fn_index");
  return fn_answers(h, s) ? ((uint32_t (*)(id, SEL))objc_msgSend)(h, s) : 0;
}

// ---- visible function tables ----------------------------------------------------------------------------------------
static BOOL fn_is_table(id t) { return t && class_respondsToSelector(object_getClass(t), sel_registerName("hao_metal27_fn_table")); }
static uint32_t *fn_table_words(id t) { return (uint32_t *)((void *(*)(id, SEL))objc_msgSend)(t, sel_registerName("contents")); }
static BOOL fn_table_marker(id self, SEL cmd) { (void)self; (void)cmd; return YES; }
static void fn_set_function(id self, SEL cmd, id h, unsigned long i) {
  (void)cmd; uint32_t *w = fn_table_words(self);
  if (w && i < w[0]) w[1 + i] = h ? fn_handle_index(h) : 0;
}
static void fn_set_functions(id self, SEL cmd, const id *hs, HaoFnRange r) {
  (void)cmd; uint32_t *w = fn_table_words(self);
  for (unsigned long k = 0; w && k < r.length; k++)
    if (r.location + k < w[0]) w[1 + r.location + k] = hs && hs[k] ? fn_handle_index(hs[k]) : 0;
}
static HaoFnResourceID fn_table_id(id self, SEL cmd) {
  (void)cmd; SEL g = sel_registerName("gpuAddress");
  return (HaoFnResourceID){fn_answers(self, g) ? ((uint64_t (*)(id, SEL))objc_msgSend)(self, g) : 0};
}
// The table class for a buffer of class BC: BC with the table's methods, made once per buffer class.
static Class fn_table_class(Class bc) {
  static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
  char name[256]; snprintf(name, sizeof name, "HaoMetal27VisibleFunctionTable_%s", class_getName(bc));
  pthread_mutex_lock(&lock);
  Class c = objc_getClass(name);
  if (!c && (c = objc_allocateClassPair(bc, name, 0))) {
    class_addMethod(c, sel_registerName("hao_metal27_fn_table"), (IMP)fn_table_marker, "c16@0:8");
    class_addMethod(c, sel_registerName("setFunction:atIndex:"), (IMP)fn_set_function, "v32@0:8@16Q24");
    class_addMethod(c, sel_registerName("setFunctions:withRange:"), (IMP)fn_set_functions, "v40@0:8r^@16{_NSRange=QQ}24");
    class_addMethod(c, sel_registerName("gpuResourceID"), (IMP)fn_table_id, "{MTLResourceID=Q}16@0:8");
    Protocol *p = objc_getProtocol("MTLVisibleFunctionTable");
    if (p) class_addProtocol(c, p);
    objc_registerClassPair(c);
  }
  pthread_mutex_unlock(&lock);
  return c;
}
// A table, or nil (the API's failure answer) when no table can be made: no device, a size past 2^24 entries, no buffer,
// a buffer whose contents cannot be written, no table class. Never a buffer that is not a table: the encoders bind
// only tables as tables, and setFunction: on a plain buffer would be an unknown selector.
static id fn_table(id pipeline, id descriptor) {
  SEL fc = sel_registerName("functionCount");
  unsigned long n = fn_answers(descriptor, fc) ? ((unsigned long (*)(id, SEL))objc_msgSend)(descriptor, fc) : 0;
  id dev = fn_msg(pipeline, "device");
  SEL nb = sel_registerName("newBufferWithLength:options:");
  if (!dev || !fn_answers(dev, nb) || n > (1u << 24)) return nil;
  unsigned long bytes = 4 * (1 + (n ? n : 1));
  id b = ((id (*)(id, SEL, unsigned long, unsigned long))objc_msgSend)(dev, nb, bytes, 0);  // shared
  SEL len = sel_registerName("length");
  uint32_t *w = b ? fn_table_words(b) : NULL;
  Class c = w ? fn_table_class(object_getClass(b)) : Nil;
  if (!c || (fn_answers(b, len) && ((unsigned long (*)(id, SEL))objc_msgSend)(b, len) < bytes)) {
    if (b) ((void (*)(id, SEL))objc_msgSend)(b, sel_registerName("release"));
    return nil;
  }
  memset(w, 0, bytes);
  w[0] = (uint32_t)n;
  object_setClass(b, c);
  return b;
}

#define FN_PREV(type, ...) (hao_gated_prev(self, _cmd) ? ((type)hao_gated_prev(self, _cmd))(self, _cmd, ##__VA_ARGS__) : 0)

// ---- compute pipeline states (_MTLComputePipelineState) ------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27FnComputePipeline @end
@implementation HaoMetal27FnComputePipeline
- (id)functionHandleWithFunction:(id)function {
  if (fn_names(self, FN_COMPUTE)) return fn_handle_for(self, FN_COMPUTE, function);
  return FN_PREV(id (*)(id, SEL, id), function);
}
- (id)functionHandleWithName:(id)name {
  if (fn_names(self, FN_COMPUTE)) return fn_handle(self, FN_COMPUTE, name, 5);
  return FN_PREV(id (*)(id, SEL, id), name);
}
- (id)newVisibleFunctionTableWithDescriptor:(id)descriptor {
  if (fn_names(self, FN_COMPUTE)) return fn_table(self, descriptor);
  return FN_PREV(id (*)(id, SEL, id), descriptor);
}
@end

// ---- render pipeline states (_MTLRenderPipelineState) ---------------------------------------------------------------
__attribute__((objc_root_class)) @interface HaoMetal27FnRenderPipeline @end
@implementation HaoMetal27FnRenderPipeline
- (id)initWithDevice:(id)device pipelineStateDescriptor:(id)descriptor vertexVariant:(id)vertex fragmentVariant:(id)fragment {
  id p = FN_PREV(id (*)(id, SEL, id, id, id, id), device, descriptor, vertex, fragment);
  if (p) { hao_fnptr_store(p, vertex, FN_VERTEX); hao_fnptr_store(p, fragment, FN_FRAGMENT); }
  return p;
}
- (id)vertexFunctionHandleWithFunction:(id)function {
  if (fn_names(self, FN_VERTEX)) return fn_handle_for(self, FN_VERTEX, function);
  return FN_PREV(id (*)(id, SEL, id), function);
}
- (id)fragmentFunctionHandleWithFunction:(id)function {
  if (fn_names(self, FN_FRAGMENT)) return fn_handle_for(self, FN_FRAGMENT, function);
  return FN_PREV(id (*)(id, SEL, id), function);
}
- (id)functionHandleWithName:(id)name stage:(unsigned long)stage {
  int s = stage == STAGE_VERTEX ? FN_VERTEX : stage == STAGE_FRAGMENT ? FN_FRAGMENT : -1;
  if (s >= 0 && fn_names(self, s)) return fn_handle(self, s, name, 5);
  return FN_PREV(id (*)(id, SEL, id, unsigned long), name, stage);
}
- (id)newVisibleFunctionTableFromVertexStageWithDescriptor:(id)descriptor {
  if (fn_names(self, FN_VERTEX)) return fn_table(self, descriptor);
  return FN_PREV(id (*)(id, SEL, id), descriptor);
}
- (id)newVisibleFunctionTableFromFragmentStageWithDescriptor:(id)descriptor {
  if (fn_names(self, FN_FRAGMENT)) return fn_table(self, descriptor);
  return FN_PREV(id (*)(id, SEL, id), descriptor);
}
- (id)newVisibleFunctionTableWithDescriptor:(id)descriptor stage:(unsigned long)stage {
  int s = stage == STAGE_VERTEX ? FN_VERTEX : stage == STAGE_FRAGMENT ? FN_FRAGMENT : -1;
  if (s >= 0 && fn_names(self, s)) return fn_table(self, descriptor);
  return FN_PREV(id (*)(id, SEL, id, unsigned long), descriptor, stage);
}
@end

// ---- encoders: a table is the buffer at its index ------------------------------------------------------------------
@protocol HaoFnForward
- (void)setBuffer:(id)buffer offset:(unsigned long)offset atIndex:(unsigned long)index;
- (void)setVertexBuffer:(id)buffer offset:(unsigned long)offset atIndex:(unsigned long)index;
- (void)setFragmentBuffer:(id)buffer offset:(unsigned long)offset atIndex:(unsigned long)index;
@end
#define FN_FWD(x) ((id<HaoFnForward>)(x))
// A range to bind as buffers: at least one of the shim's tables, and nothing else but nil
static BOOL fn_all_tables(const id *ts, HaoFnRange r) {
  if (!ts || !r.length) return NO;
  int some = 0;
  for (unsigned long k = 0; k < r.length; k++) {
    if (ts[k] && !fn_is_table(ts[k])) return NO;
    some |= ts[k] != nil;
  }
  return some;
}
__attribute__((objc_root_class)) @interface HaoMetal27FnComputeEncoder @end
@implementation HaoMetal27FnComputeEncoder
- (void)setVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index {
  if (fn_is_table(table)) { [FN_FWD(self) setBuffer:table offset:0 atIndex:index]; return; }
  if (hao_gated_prev(self, _cmd)) ((void (*)(id, SEL, id, unsigned long))hao_gated_prev(self, _cmd))(self, _cmd, table, index);
}
- (void)setVisibleFunctionTables:(const id *)tables withBufferRange:(HaoFnRange)range {
  if (fn_all_tables(tables, range)) {
    for (unsigned long k = 0; k < range.length; k++) [FN_FWD(self) setBuffer:tables[k] offset:0 atIndex:range.location + k];
    return;
  }
  if (hao_gated_prev(self, _cmd)) ((void (*)(id, SEL, const id *, HaoFnRange))hao_gated_prev(self, _cmd))(self, _cmd, tables, range);
}
@end
__attribute__((objc_root_class)) @interface HaoMetal27FnRenderEncoder @end
@implementation HaoMetal27FnRenderEncoder
- (void)setVertexVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index {
  if (fn_is_table(table)) { [FN_FWD(self) setVertexBuffer:table offset:0 atIndex:index]; return; }
  if (hao_gated_prev(self, _cmd)) ((void (*)(id, SEL, id, unsigned long))hao_gated_prev(self, _cmd))(self, _cmd, table, index);
}
- (void)setVertexVisibleFunctionTables:(const id *)tables withBufferRange:(HaoFnRange)range {
  if (fn_all_tables(tables, range)) {
    for (unsigned long k = 0; k < range.length; k++) [FN_FWD(self) setVertexBuffer:tables[k] offset:0 atIndex:range.location + k];
    return;
  }
  if (hao_gated_prev(self, _cmd)) ((void (*)(id, SEL, const id *, HaoFnRange))hao_gated_prev(self, _cmd))(self, _cmd, tables, range);
}
- (void)setFragmentVisibleFunctionTable:(id)table atBufferIndex:(unsigned long)index {
  if (fn_is_table(table)) { [FN_FWD(self) setFragmentBuffer:table offset:0 atIndex:index]; return; }
  if (hao_gated_prev(self, _cmd)) ((void (*)(id, SEL, id, unsigned long))hao_gated_prev(self, _cmd))(self, _cmd, table, index);
}
- (void)setFragmentVisibleFunctionTables:(const id *)tables withBufferRange:(HaoFnRange)range {
  if (fn_all_tables(tables, range)) {
    for (unsigned long k = 0; k < range.length; k++) [FN_FWD(self) setFragmentBuffer:tables[k] offset:0 atIndex:range.location + k];
    return;
  }
  if (hao_gated_prev(self, _cmd)) ((void (*)(id, SEL, const id *, HaoFnRange))hao_gated_prev(self, _cmd))(self, _cmd, tables, range);
}
@end

// ---- a driver's own function handles (_MTLFunctionHandle): OCLP's 12.5 drivers make theirs (MTLIGFunctionHandle) on
// 27's base class, whose gpuResourceID is an abstract stub (doesNotRecognizeSelector:, the process ends); their handles
// predate resource IDs, so nothing on such a device reads one: 0, as the depth-stencil state's (selectors.m). A donor
// (selectors.m kTable): a driver's own answer is kept.
__attribute__((objc_root_class)) @interface HaoMetal27SelFunctionHandle @end
@implementation HaoMetal27SelFunctionHandle
- (HaoFnResourceID)gpuResourceID { return (HaoFnResourceID){0}; }
@end

// ---- device: function pointers where the stand-in lowers them ------------------------------------------------------
static BOOL fn_lowered_device(id dev) {
  SEL v = sel_registerName("llvmVersion");
  return fn_on() && fn_answers(dev, v) && ((long (*)(id, SEL))objc_msgSend)(dev, v) == 3802;
}
__attribute__((objc_root_class)) @interface HaoMetal27FnDevice @end
@implementation HaoMetal27FnDevice
// Compute: YES where the stand-in lowers (kernel-argument tables, handles, linked functions: tests/test_fnptr.py runs
// the lowered kernels on a GPU, the host replay compiles them through 31001 and 3802). Render keeps the driver's own
// answer (HD 4000: NO): the stand-in lowers a fragment stage too, but no lowered render stage has been run anywhere and
// no vertex stage has been lowered in a test, so render function pointers are not claimed. Tables inside argument
// buffers are not lowered (the stand-in reads table arguments only) nor encoded (argbuf), for either.
- (BOOL)supportsFunctionPointers { return fn_lowered_device(self) || FN_PREV(BOOL (*)(id, SEL)); }
@end
