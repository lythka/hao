/* Guest side of tests/guest/asanpc.sh: the report calls -fsanitize=address code makes on a bad access,
 * written out (the runtime is a stand-in), from nested calls on the main thread and on a guest thread.
 * Prints the symbol of every frame of the trace the runtime recorded, and the image the runtime finds it
 * in ("self": this program), then the image it finds itself in (a native library below the program). */
#include <dlfcn.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
void __asan_report_store4_noabort(uintptr_t a);
void __asan_report_load_n_noabort(uintptr_t a, uintptr_t n);
int asanpc_trace(uintptr_t *out, int max, int *is_write, uintptr_t *size);
const char *asanpc_module(uintptr_t pc);
int cell[4];
static void show(const char *tag)
{
    uintptr_t pc[32], size;
    int w, n = asanpc_trace(pc, 32, &w, &size);
    printf("%s: %s %lu:", tag, w ? "write" : "read", (unsigned long)size);
    Dl_info self;
    dladdr((void *)show, &self);
    for (int k = 0; k < n; k++) {
        Dl_info d;
        const char *m = asanpc_module(pc[k]), *b = strrchr(m, '/');
        printf(" %s(%s)", dladdr((void *)pc[k], &d) && d.dli_sname ? d.dli_sname : "?",
               !strcmp(m, self.dli_fname) ? "self" : b ? b + 1 : m);
    }
    const char *rt = asanpc_module((uintptr_t)asanpc_trace), *rb = strrchr(rt, '/');
    printf(" [runtime in %s]\n", rb ? rb + 1 : rt);
}
__attribute__((noinline)) void inner(int k)
{
    if (k) __asan_report_load_n_noabort((uintptr_t)&cell[1], 12);
    else __asan_report_store4_noabort((uintptr_t)&cell[4]);
    __asm__ volatile("" ::: "memory");   /* not a tail call */
}
__attribute__((noinline)) void outer(int k) { inner(k); __asm__ volatile("" ::: "memory"); }
void *thread_fn(void *x)
{
    outer(1);
    show("thread");
    return x;
}
int main(void)
{
    outer(0);
    show("main");
    pthread_t t;
    pthread_create(&t, NULL, thread_fn, NULL);
    pthread_join(t, NULL);
    return 0;
}
