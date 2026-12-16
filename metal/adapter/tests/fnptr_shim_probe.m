// fnptr_shim_probe SHIM FAKE_DRIVER (tests/test_fnptr_shim.py; x86_64 under Rosetta): the shim's half of function
// pointers (src/fnptr.m) on the fake HD 4000 driver's classes (tests/selectors_fake_driver.m), admitted and attached
// by the installed shim as on the target. A compute pipeline stores a compiler output carrying the stand-in's names
// trailer (twice, add_one, neg: indices 1, 2, 3); then handles, a table of 4 entries and its updates (null, rebinding,
// ranges, out of range), the table bound through the compute encoder, and the device's answers. FAKE_BUFFERS and
// FAKE_LLVM (environment) steer the fake device. Prints one JSON object.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <dlfcn.h>
#include <objc/message.h>
#include <objc/runtime.h>

#define SEND(T, o, s, ...) ((T (*)(id, SEL, ...))objc_msgSend)(o, sel_registerName(s), ##__VA_ARGS__)

static NSData *output(NSArray<NSString *> *names) {
  NSMutableData *d = [NSMutableData dataWithLength:64];               // the kernel binary
  NSMutableData *t = [NSMutableData data];
  for (NSString *n in names) [t appendBytes:n.UTF8String length:strlen(n.UTF8String) + 1];
  while (t.length % 4) [t appendBytes:"" length:1];
  [d appendData:t];
  uint32_t f[2] = {(uint32_t)t.length + 16, (uint32_t)names.count};
  [d appendBytes:"HAOFNIDX" length:8];
  [d appendBytes:f length:8];
  return d;
}
static NSArray *words(id table) {
  if (!table) return (id)[NSNull null];
  const uint32_t *w = SEND(const uint32_t *, table, "contents");
  NSMutableArray *a = [NSMutableArray new];
  for (uint32_t i = 0; i <= w[0]; i++) [a addObject:@(w[i])];
  return a;
}
static uint64_t rid(id o) { return o ? ((MTLResourceID (*)(id, SEL))objc_msgSend)(o, sel_registerName("gpuResourceID"))._impl : 0; }

int main(int argc, char **argv) {
  @autoreleasepool {
    void *shim = dlopen(argv[1], RTLD_NOW), *drv = dlopen(argv[2], RTLD_NOW);
    if (!shim || !drv) { fprintf(stderr, "dlopen: %s\n", dlerror()); return 2; }
    char *flog = dlsym(drv, "fake_log");
    // the first device of the image: admission and attach (27's init then fails on port 0)
    (void)SEND(id, SEND(id, (id)objc_getClass("FakeIGAccelDevice"), "alloc"), "initWithAcceleratorPort:", 0u);
    NSMutableDictionary *R = [NSMutableDictionary new];
    id dev = class_createInstance(objc_getClass("FakeIGAccelDevice"), 0);
    R[@"supportsFunctionPointers"] = @(SEND(BOOL, dev, "supportsFunctionPointers"));
    R[@"supportsFunctionPointersFromRender"] = @(SEND(BOOL, dev, "supportsFunctionPointersFromRender"));

    id pipe = class_createInstance(objc_getClass("FakeIGComputePipelineState"), 0);
    SEND(void, pipe, "setDevice:", dev);
    id var = class_createInstance(objc_getClass("FakeIGFunctionVariant"), 0);
    SEND(void, var, "setOutput:", output(@[@"twice", @"add_one", @"neg"]));
    SEND(void, pipe, "storeCompilerOutput:", var);
    id h1 = SEND(id, pipe, "functionHandleWithName:", @"twice"), h2 = SEND(id, pipe, "functionHandleWithName:", @"add_one");
    id h3 = SEND(id, pipe, "functionHandleWithName:", @"neg");
    R[@"handles"] = @[@(rid(h1)), @(rid(h2)), @(rid(h3))];
    R[@"unlinked"] = SEND(id, pipe, "functionHandleWithName:", @"nope") ? @"object" : @"nil";

    MTLVisibleFunctionTableDescriptor *td = [MTLVisibleFunctionTableDescriptor new];
    td.functionCount = 4;
    flog[0] = 0;
    id t = SEND(id, pipe, "newVisibleFunctionTableWithDescriptor:", td);
    R[@"table"] = t ? @"table" : @"nil";
    if (t) {
      R[@"is_table"] = @([t respondsToSelector:sel_registerName("setFunction:atIndex:")]);
      R[@"fresh"] = words(t);
      SEND(void, t, "setFunction:atIndex:", h3, (NSUInteger)0);
      SEND(void, t, "setFunction:atIndex:", h2, (NSUInteger)1);
      R[@"set"] = words(t);
      SEND(void, t, "setFunction:atIndex:", nil, (NSUInteger)1);           // null
      SEND(void, t, "setFunction:atIndex:", h1, (NSUInteger)0);            // rebinding
      SEND(void, t, "setFunction:atIndex:", h2, (NSUInteger)4);            // past the end: ignored
      R[@"null_rebind"] = words(t);
      __unsafe_unretained id hs[3] = {h2, nil, h3};
      SEND(void, t, "setFunctions:withRange:", hs, NSMakeRange(1, 3));       // a range, a null in it
      R[@"range"] = words(t);
      __unsafe_unretained id hs2[2] = {h1, h1};
      SEND(void, t, "setFunctions:withRange:", hs2, NSMakeRange(3, 2));      // runs past the end: the first only
      R[@"range_past_end"] = words(t);
      R[@"resource_id"] = @(rid(t));
      id enc = class_createInstance(objc_getClass("FakeIGAccelComputeCommandEncoder"), 0);
      flog[0] = 0;
      SEND(void, enc, "setVisibleFunctionTable:atBufferIndex:", t, (NSUInteger)5);
      __unsafe_unretained id ts[2] = {t, nil};
      SEND(void, enc, "setVisibleFunctionTables:withBufferRange:", ts, NSMakeRange(6, 2));
      R[@"bound"] = @(flog);
    }
    R[@"log"] = @(flog);
    printf("%s\n", [[[NSString alloc] initWithData:[NSJSONSerialization dataWithJSONObject:R options:NSJSONWritingSortedKeys error:nil]
                                          encoding:NSUTF8StringEncoding] UTF8String]);
  }
  return 0;
}
