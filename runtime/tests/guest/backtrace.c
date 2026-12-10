/* backtrace(3) and dladdr from translated code: the guest's own frames (not hao's run loop), the native
 * frames that called into a guest callback, guest threads, backtrace_from_fp and backtrace_async, and
 * dladdr's symbol name and address for guest code (as dyld answers from LC_SYMTAB). Frames outside this
 * executable print as one "*" per run: their names depend on the native architecture. */
#include <dlfcn.h>
#include <execinfo.h>
#include <mach-o/dyld.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static const void *self_base;

static void show(const char *tag, void **pcs, int n)
{
    printf("%s:", tag);
    int other = 0;
    for (int i = 0; i < n; i++) {
        Dl_info d = {0};
        if (dladdr(pcs[i], &d) && d.dli_fbase == self_base) {
            printf(" %s", d.dli_sname ? d.dli_sname : "?");
            other = 0;
        } else if (!other) {
            printf(" *");
            other = 1;
        }
    }
    printf("\n");
}

__attribute__((noinline)) static void here(const char *tag)
{
    void *p[64];
    show(tag, p, backtrace(p, 64));
}

__attribute__((noinline)) static void inner(int k) { if (k) inner(k - 1); else here("recursion"); __asm__ volatile(""); }

static int done;
__attribute__((noinline)) static int cmp(const void *a, const void *b)
{
    if (!done) { done = 1; here("callback"); }
    return *(const int *)a - *(const int *)b;
}

__attribute__((noinline)) static void *thread_main(void *a) { here("thread"); return a; }

__attribute__((noinline)) static void from_fp(void)
{
    void *p[64];
    show("from_fp", p, backtrace_from_fp(__builtin_frame_address(0), p, 64));
}

__attribute__((noinline)) static void async_trace(void)
{
    void *p[64];
    uint32_t id = 99;
    size_t n = backtrace_async(p, 64, &id);
    printf("task %u ", id);
    show("async", p, (int)n);
}

__attribute__((noinline)) static void short_buffer(void)
{
    void *p[2];
    show("size2", p, backtrace(p, 2));
    printf("size0: %d\n", backtrace(p, 0));
}

__attribute__((noinline)) static void symbols(void)
{
    void *p[4];
    int n = backtrace(p, 4);
    char **s = backtrace_symbols(p, n);
    printf("backtrace_symbols: %s\n", s && strstr(s[0], " symbols + ") ? "named" : s ? s[0] : "NULL");
    free(s);
}

int main(void);
static void dladdr_checks(void)
{
    Dl_info d = {0};
    const char *mid = (const char *)(uintptr_t)cmp + 8;
    int ok = dladdr(mid, &d);
    printf("dladdr(cmp+8): %d %s saddr=%s\n", ok, d.dli_sname ? d.dli_sname : "NULL",
           d.dli_saddr == (void *)(uintptr_t)cmp ? "cmp" : "other");
    ok = dladdr((const void *)(uintptr_t)main, &d);
    printf("dladdr(main): %d %s base=%s\n", ok, d.dli_sname ? d.dli_sname : "NULL", d.dli_fbase == self_base ? "self" : "other");
}

int main(void)
{
    self_base = _dyld_get_image_header(0);
    here("main");
    inner(3);
    int v[] = {3, 1, 2};
    qsort(v, 3, sizeof *v, cmp);
    pthread_t t;
    pthread_create(&t, NULL, thread_main, NULL);
    pthread_join(t, NULL);
    from_fp();
    async_trace();
    short_buffer();
    symbols();
    dladdr_checks();
    return 0;
}
