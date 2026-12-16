// requests-driver (x86_64, host replay): asks whatever Metal the process links (the bundle's Metal27 + shim when
// DYLD_FRAMEWORK_PATH points at it) for the functions and pipelines a plan names, so that the compiler stand-in
// (HAO_STANDIN_CAPTURE_DIR) records the compile requests that Metal makes for them. requests.py writes the plan
// from recorded requests and compares what Metal sends with the recording.
//   requests-driver PLAN.json
// PLAN: {"libraries": {ID: PATH}, "units": [{"id": U, "steps": [STEP...]}]}; each step:
//   {"op": "function", "id": F, "lib": ID, "name": N, "specializedName": S|null,
//    "constants": [{"name": C|null, "index": I, "type": MTLDataType, "value": HEX}]|null, "options": MTLFunctionOptions}
//       constants null: newFunctionWithName: (newFunctionWithDescriptor: with a specialized name or options); else
//       newFunctionWithDescriptor:, each value by name (the library's function must have that constant, of that
//       type) or, without a name, by index
//   {"op": "render", "vertex": FREF, "fragment": FREF|null, "options": MTLPipelineOption, "set": [[PATH, NUMBER]...]}
//   {"op": "compute", "function": FREF, "options": MTLPipelineOption, "set": [[PATH, NUMBER]...]}
//       FREF: a function step's id, or {"lib": ID, "name": N}; PATH: a key path of the descriptor, with [i] for an
//       array element ("colorAttachments[0].pixelFormat", "vertexDescriptor.layouts[30].stride")
//   {"op": "describe", "lib": ID}: one line per function: its name, type and constants (name, index, type, required)
// Lines on stdout: [requests] UNIT U begin|end, [requests] STEP U k ok|FAIL err=..., [requests] DESCRIBE {json},
// [requests] DONE. A unit's exception is reported (FAIL) and the next unit runs.
// Env (host replay): HAO_ACCEL_PORT, HAO_DEVICE_CLASS, HAO_DRIVER_BUNDLE. Makes no buffer or texture, draws nothing,
// calls no display API.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <objc/message.h>
#include <unistd.h>

static id keep(id p) { if (p) CFBridgingRetain(p); return p; }  // nothing is released: the fake device's teardown aborts
static void out(NSString *s) { printf("%s\n", s.UTF8String); fflush(stdout); }
static NSString *flat(NSString *s) {
  if (!s) return @"-";
  return [[s componentsSeparatedByCharactersInSet:NSCharacterSet.newlineCharacterSet] componentsJoinedByString:@" | "];
}

static id<MTLDevice> make_device(void) {
  const char *port = getenv("HAO_ACCEL_PORT");
  if (!port) return MTLCreateSystemDefaultDevice();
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

static NSData *hex(NSString *s) {
  NSMutableData *d = [NSMutableData dataWithCapacity:s.length / 2];
  for (NSUInteger i = 0; i + 1 < s.length; i += 2) {
    uint8_t b = (uint8_t)strtoul([[s substringWithRange:NSMakeRange(i, 2)] UTF8String], NULL, 16); [d appendBytes:&b length:1];
  }
  return d;
}

// a key path with array elements: "colorAttachments[0].pixelFormat"
static void set_path(id root, NSString *path, id value) {
  NSArray *parts = [path componentsSeparatedByString:@"."];
  id o = root;
  for (NSUInteger k = 0; k < parts.count; k++) {
    NSString *p = parts[k]; NSInteger idx = -1;
    NSRange br = [p rangeOfString:@"["];
    if (br.location != NSNotFound) { idx = [[p substringFromIndex:br.location + 1] integerValue]; p = [p substringToIndex:br.location]; }
    BOOL last = k + 1 == parts.count;
    if (last && idx < 0) { [o setValue:value forKey:p]; return; }
    o = [o valueForKey:p];
    if (idx >= 0) o = [o objectAtIndexedSubscript:(NSUInteger)idx];
    if (last) @throw [NSException exceptionWithName:@"path" reason:[NSString stringWithFormat:@"%@ ends in an element", path] userInfo:nil];
  }
}

static NSMutableDictionary<NSString *, id<MTLLibrary>> *gLibs;
static NSMutableDictionary<NSString *, id<MTLFunction>> *gFns;

static id<MTLFunction> fref(id ref, NSString **err) {
  if (!ref || ref == NSNull.null) return nil;
  if ([ref isKindOfClass:NSString.class]) {
    id<MTLFunction> f = gFns[ref];
    if (!f) *err = [NSString stringWithFormat:@"no function step %@", ref];
    return f;
  }
  id<MTLLibrary> lib = gLibs[ref[@"lib"]];
  id<MTLFunction> f = keep([lib newFunctionWithName:ref[@"name"]]);
  if (!f) *err = [NSString stringWithFormat:@"no function %@ in %@", ref[@"name"], ref[@"lib"]];
  return f;
}

static BOOL function_step(NSDictionary *s, NSString **err) {
  id<MTLLibrary> lib = gLibs[s[@"lib"]];
  if (!lib) { *err = [NSString stringWithFormat:@"no library %@", s[@"lib"]]; return NO; }
  NSArray *cs = s[@"constants"];
  NSString *spec = s[@"specializedName"] == NSNull.null ? nil : s[@"specializedName"];
  id<MTLFunction> f = nil; NSError *e = nil;
  if (!cs || cs == (id)NSNull.null) {
    if (spec || [s[@"options"] unsignedIntegerValue]) {
      MTLFunctionDescriptor *d = [MTLFunctionDescriptor functionDescriptor];
      d.name = s[@"name"]; d.specializedName = spec; d.options = [s[@"options"] unsignedIntegerValue];
      f = [lib newFunctionWithDescriptor:d error:&e];
    } else f = [lib newFunctionWithName:s[@"name"]];
  } else {
    id<MTLFunction> plain = [lib newFunctionWithName:s[@"name"]];
    NSDictionary *have = plain.functionConstantsDictionary;
    MTLFunctionConstantValues *cv = [MTLFunctionConstantValues new];
    for (NSDictionary *c in cs) {
      NSData *v = hex(c[@"value"]); MTLDataType t = (MTLDataType)[c[@"type"] unsignedIntegerValue];
      NSString *n = c[@"name"] == NSNull.null ? nil : c[@"name"];
      if (n) {  // by name: this library's function must have it, with the same type
        MTLFunctionConstant *k = have[n];
        if (!k) { *err = [NSString stringWithFormat:@"no constant %@", n]; return NO; }
        if (k.type != t) { *err = [NSString stringWithFormat:@"constant %@ is type %lu, asked %lu", n, (unsigned long)k.type, (unsigned long)t]; return NO; }
        [cv setConstantValue:v.bytes type:t withName:n];
      } else [cv setConstantValue:v.bytes type:t atIndex:[c[@"index"] unsignedIntegerValue]];
    }
    // "fill": {"known": [names], "value": "zero"|"one"}: every constant of this library's function that the
    // recording's library did not have (not in known) gets that value (zero: 0, false; one: 1, 1.0, true)
    NSDictionary *fill = s[@"fill"] == NSNull.null ? nil : s[@"fill"];
    if (fill && ![fill[@"value"] isEqualToString:@"unset"]) {
      NSSet *known = [NSSet setWithArray:fill[@"known"]]; BOOL one = [fill[@"value"] isEqualToString:@"one"];
      for (MTLFunctionConstant *k in have.allValues) {
        if ([known containsObject:k.name]) continue;
        uint8_t v[64] = {0}; MTLDataType t = k.type; unsigned n = 1, size = 4, fl = 0;
        if (t >= MTLDataTypeFloat && t <= MTLDataTypeFloat4) { n = (unsigned)(t - MTLDataTypeFloat) + 1; fl = 1; }
        else if (t >= MTLDataTypeHalf && t <= MTLDataTypeHalf4) { n = (unsigned)(t - MTLDataTypeHalf) + 1; size = 2; fl = 2; }
        else if (t >= MTLDataTypeInt && t <= MTLDataTypeUInt4) n = (unsigned)(t - MTLDataTypeInt) % 4 + 1;
        else if (t >= MTLDataTypeShort && t <= MTLDataTypeUShort4) { n = (unsigned)(t - MTLDataTypeShort) % 4 + 1; size = 2; }
        else if (t >= MTLDataTypeChar && t <= MTLDataTypeBool4) { n = (unsigned)(t - MTLDataTypeChar) % 4 + 1; size = 1; }
        else if (t >= MTLDataTypeLong && t <= MTLDataTypeULong4) { n = (unsigned)(t - MTLDataTypeLong) % 4 + 1; size = 8; }
        for (unsigned j = 0; one && j < n; j++) {
          if (fl == 1) { float x = 1; memcpy(v + 4 * j, &x, 4); } else if (fl == 2) v[2 * j + 1] = 0x3c; else v[size * j] = 1;
        }
        [cv setConstantValue:v type:t withName:k.name];
        printf("[requests] FILL %s %s=%s\n", [s[@"name"] UTF8String], k.name.UTF8String, one ? "one" : "zero");
      }
    }
    MTLFunctionDescriptor *d = [MTLFunctionDescriptor functionDescriptor];
    d.name = s[@"name"]; d.constantValues = cv; d.specializedName = spec;
    d.options = [s[@"options"] unsignedIntegerValue];
    f = [lib newFunctionWithDescriptor:d error:&e];
  }
  if (!f) { *err = e ? flat(e.localizedDescription) : @"no function"; return NO; }
  gFns[s[@"id"]] = keep(f);
  return YES;
}

static BOOL pipeline_step(id<MTLDevice> dev, NSDictionary *s, NSString **err) {
  BOOL render = [s[@"op"] isEqualToString:@"render"];
  id d = render ? [MTLRenderPipelineDescriptor new] : [MTLComputePipelineDescriptor new];
  if (render) {
    MTLRenderPipelineDescriptor *rd = d;
    rd.vertexFunction = fref(s[@"vertex"], err); if (*err) return NO;
    rd.fragmentFunction = fref(s[@"fragment"], err); if (*err) return NO;
  } else {
    ((MTLComputePipelineDescriptor *)d).computeFunction = fref(s[@"function"], err); if (*err) return NO;
  }
  for (NSArray *kv in s[@"set"]) set_path(d, kv[0], kv[1]);
  MTLPipelineOption opt = [s[@"options"] unsignedIntegerValue];
  NSError *e = nil; id pso;
  if (render) {
    MTLRenderPipelineReflection *r = nil;
    pso = opt ? [dev newRenderPipelineStateWithDescriptor:d options:opt reflection:&r error:&e]
              : [dev newRenderPipelineStateWithDescriptor:d error:&e];
  } else {
    MTLComputePipelineReflection *r = nil;
    pso = [dev newComputePipelineStateWithDescriptor:d options:opt reflection:opt ? &r : NULL error:&e];
  }
  keep(pso);
  if (!pso) { *err = e ? flat(e.localizedDescription) : @"no pipeline"; return NO; }
  return YES;
}

static void describe(id<MTLLibrary> lib) {
  for (NSString *n in [lib.functionNames sortedArrayUsingSelector:@selector(compare:)]) {
    id<MTLFunction> f = [lib newFunctionWithName:n];
    NSMutableArray *cs = [NSMutableArray array];
    for (MTLFunctionConstant *c in f.functionConstantsDictionary.allValues)
      [cs addObject:@{@"name": c.name, @"index": @(c.index), @"type": @(c.type), @"required": @(c.required)}];
    [cs sortUsingDescriptors:@[[NSSortDescriptor sortDescriptorWithKey:@"index" ascending:YES]]];
    NSData *j = [NSJSONSerialization dataWithJSONObject:@{@"name": n, @"type": @(f ? f.functionType : 0), @"constants": cs}
                                                options:0 error:nil];
    out([@"[requests] DESCRIBE " stringByAppendingString:[[NSString alloc] initWithData:j encoding:NSUTF8StringEncoding]]);
  }
}

int main(int argc, char **argv) {
  @autoreleasepool {
    if (argc != 2) { fprintf(stderr, "usage: requests-driver PLAN.json\n"); return 2; }
    NSDictionary *plan = [NSJSONSerialization JSONObjectWithData:[NSData dataWithContentsOfFile:@(argv[1])] options:0 error:nil];
    if (!plan) { fprintf(stderr, "requests-driver: no plan\n"); return 2; }
    id<MTLDevice> dev = keep(make_device());
    if (!dev) { out(@"[requests] NO-DEVICE"); return 3; }
    gLibs = [NSMutableDictionary dictionary]; gFns = [NSMutableDictionary dictionary];
    for (NSString *k in plan[@"libraries"]) {
      NSError *e = nil;
      id<MTLLibrary> l = keep([dev newLibraryWithURL:[NSURL fileURLWithPath:plan[@"libraries"][k]] error:&e]);
      out([NSString stringWithFormat:@"[requests] LIB %@ %@", k, l ? @"ok" : [@"FAIL err=" stringByAppendingString:flat(e.localizedDescription)]]);
      if (l) gLibs[k] = l;
    }
    for (NSDictionary *u in plan[@"units"]) {
      out([NSString stringWithFormat:@"[requests] UNIT %@ begin", u[@"id"]]);
      NSUInteger k = 0;
      for (NSDictionary *s in u[@"steps"]) {
        NSString *err = nil; BOOL ok = NO;
        @try {
          NSString *op = s[@"op"];
          if ([op isEqualToString:@"function"]) ok = function_step(s, &err);
          else if ([op isEqualToString:@"render"] || [op isEqualToString:@"compute"]) ok = pipeline_step(dev, s, &err);
          else if ([op isEqualToString:@"describe"]) {
            if (gLibs[s[@"lib"]]) { describe(gLibs[s[@"lib"]]); ok = YES; } else err = [@"no library " stringByAppendingString:s[@"lib"]];
          }
          else err = [@"unknown op " stringByAppendingString:op];
        } @catch (NSException *x) { err = [NSString stringWithFormat:@"exception %@: %@", x.name, flat(x.reason)]; }
        out([NSString stringWithFormat:@"[requests] STEP %@ %lu %@", u[@"id"], (unsigned long)k++,
             ok ? @"ok" : [@"FAIL err=" stringByAppendingString:err ?: @"-"]]);
      }
      out([NSString stringWithFormat:@"[requests] UNIT %@ end", u[@"id"]]);
    }
    out(@"[requests] DONE");
  }
  return 0;
}
