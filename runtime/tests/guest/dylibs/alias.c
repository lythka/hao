#include <dlfcn.h>
#include <stdio.h>
#if defined(ALIAS_VALUE)
int alias_value(void) { return ALIAS_VALUE; }
#elif defined(ALIAS_USER)
extern int alias_value(void);
int alias_result(void) { return alias_value(); }
#else
int main(int argc, char **argv) {
    if (argc != 4) return 1;
    void *a = dlopen(argv[1], RTLD_NOW | RTLD_GLOBAL);
    if (!a) { puts(dlerror()); return 2; }
    void *b = dlopen(argv[2], RTLD_NOW);
    if (!b) { puts(dlerror()); return 3; }
    int (*f)(void) = dlsym(b, "alias_result");
    if (!f || f() != 42) return 4;
    void *other = dlopen(argv[3], RTLD_NOW | RTLD_LOCAL);
    if (!other) { puts(dlerror()); return 5; }
    int (*g)(void) = dlsym(other, "alias_value");
    if (!g || g() != 73) return 6;
    puts("absolute alias dependency=42 explicit path=73");
    dlclose(other); dlclose(b); dlclose(a);
    return 0;
}
#endif
