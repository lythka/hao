/* tests/guest/cfbundlefn.sh: CFBundle function and data lookups in an ARM plug-in bundle from ARM code.
 * Built twice: -DPLUGIN for the bundle executable, else the host program (argv[1]: the bundle). */
#ifdef PLUGIN
int plugin_answer(int x) { return x * 2 + 1; }
int plugin_value = 41;
#else
#include <CoreFoundation/CoreFoundation.h>
#include <stdio.h>
#include <string.h>
int main(int argc, char **argv) {
    CFURLRef u = CFURLCreateFromFileSystemRepresentation(NULL, (const UInt8 *)argv[1], (CFIndex)strlen(argv[1]), true);
    CFBundleRef b = CFBundleCreate(NULL, u);
    printf("bundle %s\n", b ? "created" : "NULL");
    if (!b) return 1;
    int (*fn)(int) = (int (*)(int))CFBundleGetFunctionPointerForName(b, CFSTR("plugin_answer"));
    printf("function %s", fn ? "found" : "NULL"); if (fn) printf(" -> %d", fn(20)); printf("\n");
    void *fns[2] = {0, 0}; CFStringRef names[2] = {CFSTR("plugin_answer"), CFSTR("missing_fn")};
    CFArrayRef arr = CFArrayCreate(NULL, (const void **)names, 2, &kCFTypeArrayCallBacks);
    CFBundleGetFunctionPointersForNames(b, arr, fns);
    printf("pointers %s %s\n", fns[0] ? "found" : "NULL", fns[1] ? "found" : "NULL");
    int *v = (int *)CFBundleGetDataPointerForName(b, CFSTR("plugin_value"));
    printf("data %s", v ? "found" : "NULL"); if (v) printf(" -> %d", *v); printf("\n");
    return 0;
}
#endif
