// protocol_dump.dylib (tests/test_selectors.py, host replay): at exit, for every class of the loaded MTL driver image whose
// superclass is outside it, every instance method of every protocol its class chain adopts: who answers it (the image
// and offset of the IMP), or nobody. One line each, tab-separated: class, superclass, protocol, required, selector,
// image, offset, types. abi.py protocol_gaps reads them.
#import <Foundation/Foundation.h>
#include <objc/runtime.h>
#include <dlfcn.h>
#include <mach-o/dyld.h>
static void protos(Protocol *p, NSMutableSet *seen) {
  NSString *n = @(protocol_getName(p));
  if ([seen containsObject:n]) return;
  [seen addObject:n];
  unsigned c = 0; Protocol * __unsafe_unretained *l = protocol_copyProtocolList(p, &c);
  for (unsigned i = 0; i < c; i++) protos(l[i], seen);
  free(l);
}
__attribute__((destructor)) static void dump(void) {
  const char *out = getenv("HAO_PROTOCOL_DUMP");
  if (!out) return;
  FILE *f = fopen(out, "w");
  if (!f) return;
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const char *img = _dyld_get_image_name(i);
    if (!img || !strstr(img, "MTLDriver.bundle/Contents/MacOS/")) continue;
    unsigned n = 0; const char **names = objc_copyClassNamesForImage(img, &n);
    for (unsigned k = 0; k < n; k++) {
      Class D = objc_getClass(names[k]);
      Class sup = class_getSuperclass(D);
      const char *simg = sup ? class_getImageName(sup) : NULL;
      if (simg && !strcmp(simg, img)) continue;            // only classes whose superclass is outside the driver
      NSMutableSet *seen = [NSMutableSet set];
      for (Class c = D; c; c = class_getSuperclass(c)) {
        unsigned pc = 0; Protocol * __unsafe_unretained *pl = class_copyProtocolList(c, &pc);
        for (unsigned j = 0; j < pc; j++) protos(pl[j], seen);
        free(pl);
      }
      for (NSString *pn in seen) {
        Protocol *p = objc_getProtocol(pn.UTF8String);
        for (int req = 1; req >= 0; req--) {
          unsigned mc = 0; struct objc_method_description *md = protocol_copyMethodDescriptionList(p, req, YES, &mc);
          for (unsigned m = 0; m < mc; m++) {
            Method me = class_getInstanceMethod(D, md[m].name);
            IMP imp = me ? method_getImplementation(me) : NULL;
            Dl_info di = {0};
            const char *who = "-"; long off = 0;
            if (imp && dladdr((void *)imp, &di) && di.dli_fname) { who = di.dli_fname; off = (long)((char *)imp - (char *)di.dli_fbase); }
            fprintf(f, "%s\t%s\t%s\t%d\t%s\t%s\t%#lx\t%s\n", names[k], sup ? class_getName(sup) : "-", pn.UTF8String, req,
                    sel_getName(md[m].name), who, off, md[m].types);
          }
          free(md);
        }
      }
    }
    free(names);
  }
  fclose(f);
}
