// admission_probe SHIM DRIVER [CORRUPT_SYMBOL] (tests/test_admission.py; x86_64 under Rosetta): the installed shim's
// device admission (src/shim.c hao_device_admission, src/selectors.m device_init), no display needed. Loads the shim
// (unless this process's Metal already re-exports it) and the fake driver image DRIVER (tests/selectors_fake_driver.m,
// in a bundle folder named like an importer of the shim's table, or like no importer), optionally writes a wrong
// value into the shim's ivar offset CORRUPT_SYMBOL, then makes two devices of the driver's device class and one of 27's
// own MTLIOAccelDevice, each with -initWithAcceleratorPort:0 (27's own initializer then fails to open port 0 and
// returns nil, as for a device it cannot open). Prints one JSON object: what each init returned, what the driver's
// initializer saw from super, how often the driver's object was released (its dealloc), whether the shim's selectors
// were added to the driver's classes.
#import <Foundation/Foundation.h>
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <objc/message.h>
#include <objc/runtime.h>
#include <string.h>

static int count(const char *log, const char *what) {
  int n = 0;
  for (const char *p = log; (p = strstr(p, what)); p += strlen(what)) n++;
  return n;
}

int main(int argc, char **argv) {
  @autoreleasepool {
    if (argc < 3) return 2;
    void *shim = dlopen(argv[1], RTLD_NOW);
    if (!shim) { fprintf(stderr, "dlopen shim: %s\n", dlerror()); return 2; }
    if (argc > 3) {                                    // the offset the driver binds, made wrong
      ptrdiff_t *slot = dlsym(shim, argv[3]);
      if (!slot) { fprintf(stderr, "no symbol %s\n", argv[3]); return 2; }
      *slot += 8;
    }
    void *drv = dlopen(argv[2], RTLD_NOW);
    if (!drv) { fprintf(stderr, "dlopen driver: %s\n", dlerror()); return 2; }
    char *flog = dlsym(drv, "fake_log");
    NSMutableDictionary *R = [NSMutableDictionary new];
    Class cls = objc_getClass("FakeIGAccelDevice");
    SEL init = sel_registerName("initWithAcceleratorPort:");
    NSMutableArray *got = [NSMutableArray new];
    for (int k = 0; k < 2; k++) {
      flog[0] = 0;
      id d = ((id (*)(id, SEL))objc_msgSend)((id)cls, sel_registerName("alloc"));
      id r = ((id (*)(id, SEL, unsigned))objc_msgSend)(d, init, 0u);
      [got addObject:@{@"device": r ? @"object" : @"nil", @"driver_init": @(count(flog, "driver init port=")),
                       @"super": count(flog, "driver init super=nil") ? @"nil" : count(flog, "driver init super=object") ? @"object" : @"none",
                       @"dealloc": @(count(flog, "driver dealloc"))}];
      if (r) ((void (*)(id, SEL))objc_msgSend)(r, sel_registerName("release"));
    }
    R[@"devices"] = got;
    // 27's own class: never managed
    Class base = objc_getClass("MTLIOAccelDevice");
    id a = ((id (*)(id, SEL))objc_msgSend)((id)base, sel_registerName("alloc"));
    id ra = ((id (*)(id, SEL, unsigned))objc_msgSend)(a, init, 0u);
    R[@"apple"] = ra ? @"object" : @"nil";
    // the shim's selectors on the driver's queue class: added only to an admitted image
    Method m = class_getInstanceMethod(objc_getClass("FakeIGAccelCommandQueue"), sel_registerName("addResidencySet:"));
    Dl_info mi, si;
    R[@"attached"] = @(m && dladdr((const void *)method_getImplementation(m), &mi) && dladdr(dlsym(shim, "hao_device_admission"), &si) &&
                       mi.dli_fbase == si.dli_fbase);
    printf("%s\n", [[[NSString alloc] initWithData:[NSJSONSerialization dataWithJSONObject:R options:NSJSONWritingSortedKeys error:nil]
                                          encoding:NSUTF8StringEncoding] UTF8String]);
  }
  return 0;
}
