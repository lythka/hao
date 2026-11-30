/* dlsym(RTLD_DEFAULT) from guest code covers every image loaded with the
 * program, as under dyld: IndexStoreDB (SourceKit's index service) finds
 * libIndexStore, a load-time dependency of the library that asks, this way.
 *   -DPART_B: libb, exports a function and a data symbol
 *   -DPART_A: liba, links libb, does the lookups (the caller is not main)
 *   -DPART_N: native helper with colliding exports and native caller check
 *   -DPART_L: liblocal, opened RTLD_LOCAL at run time, stays out of scope
 *   otherwise: main, links liba, exports one symbol of its own */
#include <dlfcn.h>
#include <stdio.h>
#include <mach-o/loader.h>

#if defined(PART_B)
int dsd_b_value = 41;
int dsd_b_func(int x) { return x + dsd_b_value; }

#elif defined(PART_N)
// Same names in a native dependency must not shadow guest definitions for a
// guest lookup. Native callers must still receive code in their own domain.
int dsd_b_value = 41;
int dsd_b_func(int x) { return x + dsd_b_value; }
int dsd_native_domain(void)
{
    void *p = dlsym(RTLD_DEFAULT, "dsd_b_func");
    Dl_info info = {0};
    if (!p || !dladdr(p, &info)) return 0;
    const struct mach_header *header = info.dli_fbase;
#ifdef __x86_64__
    return header && header->cputype == CPU_TYPE_X86_64;
#else
    return header && header->cputype == CPU_TYPE_ARM64;
#endif
}

#elif defined(PART_L)
int dsd_local_func(int x) { return x * 3; }

#elif defined(PART_A)
int dsd_b_func(int);
extern int dsd_b_value;
int dsd_native_domain(void);
static void show(const char *name)
{
    void *p = dlsym(RTLD_DEFAULT, name);
    printf("%s %s\n", name, p ? "found" : "missing");
}
int dsd_run(const char *local_path)
{
    show("dsd_b_func");
    show("dsd_b_value");
    show("dsd_main_marker");
    show("dsd_not_defined_anywhere");
    int (*f)(int) = (int (*)(int))dlsym(RTLD_DEFAULT, "dsd_b_func");
    const int *v = (const int *)dlsym(RTLD_DEFAULT, "dsd_b_value");
    printf("call %d data %d\n", f ? f(1) : -1, v ? *v : -1);
    printf("same function %d same data %d native domain %d\n", f == dsd_b_func, v == &dsd_b_value, dsd_native_domain());
    (void)dlsym(RTLD_DEFAULT, "dsd_missing_error_control");
    printf("missing error %d\n", dlerror() != NULL);
    (void)dlsym(RTLD_DEFAULT, "dsd_b_func");
    printf("found error %d\n", dlerror() != NULL);
    void *h = dlopen(local_path, RTLD_NOW | RTLD_LOCAL);
    printf("local open %s\n", h ? "ok" : "failed");
    show("dsd_local_func");
    int (*g)(int) = h ? (int (*)(int))dlsym(h, "dsd_local_func") : NULL;
    printf("by handle %d\n", g ? g(5) : -1);
    return 0;
}

#else
int dsd_run(const char *local_path);
__attribute__((used, visibility("default"))) int dsd_main_marker = 7;
int main(int argc, char **argv)
{
    return argc > 1 ? dsd_run(argv[1]) : 2;
}
#endif
