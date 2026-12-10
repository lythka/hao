/* Guest side of tests/guest/tsanpc.sh: the calls -fsanitize=thread code makes, written out (the runtime is a
 * stand-in found by dlsym), from main, a guest thread, a dispatch callback and a longjmp out of qsort. Prints
 * the symbol of every return address the runtime recorded. */
#include <dispatch/dispatch.h>
#include <dlfcn.h>
#include <pthread.h>
#include <setjmp.h>
#include <stdio.h>
#include <stdlib.h>
static void (*fentry)(void *), (*fexit)(void), (*w4)(void *), (*rr)(void *, unsigned long);
static void *(*last)(void);
static int (*where)(void **, int), (*depth)(void);
int shared;
static const char *name(void *pc)
{
    Dl_info d;
    return pc && dladdr(pc, &d) && d.dli_sname ? d.dli_sname : "?";
}
static void stack(const char *tag)
{
    void *pc[16];
    int n = where(pc, 16);
    printf("%s:", tag);
    for (int k = 0; k < n; k++) printf(" %s", name(pc[k]));
    printf("\n");
}
__attribute__((noinline)) void access_site(void)
{
    fentry(__builtin_return_address(0));
    w4(&shared);
    printf("write4 in %s\n", name(last()));
    rr(&shared, sizeof shared);
    printf("read_range in %s\n", name(last()));
    stack("access_site");
    fexit();
}
void *thread_fn(void *x)
{
    fentry(__builtin_return_address(0));
    access_site();
    stack("thread_fn");
    fexit();
    return x;
}
void callout(void *x)
{
    fentry(__builtin_return_address(0));
    stack("callout");
    fexit();
    (void)x;
}
static jmp_buf jb;
int cmp_jump(const void *a, const void *b) { (void)a; (void)b; longjmp(jb, 1); }
int main(void)
{
    fentry = (void (*)(void *))dlsym(RTLD_DEFAULT, "__tsan_func_entry");
    fexit = (void (*)(void))dlsym(RTLD_DEFAULT, "__tsan_func_exit");
    w4 = (void (*)(void *))dlsym(RTLD_DEFAULT, "__tsan_write4");
    rr = (void (*)(void *, unsigned long))dlsym(RTLD_DEFAULT, "__tsan_read_range");
    last = (void *(*)(void))dlsym(RTLD_DEFAULT, "tsanpc_last");
    where = (int (*)(void **, int))dlsym(RTLD_DEFAULT, "tsanpc_where");
    depth = (int (*)(void))dlsym(RTLD_DEFAULT, "tsanpc_depth");
    if (!fentry || !fexit || !w4 || !rr || !last || !where || !depth) { printf("tsanpc: no runtime\n"); return 1; }
    fentry(__builtin_return_address(0));
    access_site();
    pthread_t t;
    pthread_create(&t, NULL, thread_fn, NULL);
    pthread_join(t, NULL);
    dispatch_queue_t q = dispatch_queue_create("tsanpc", NULL);
    dispatch_sync_f(q, NULL, callout);
    int v[] = {2, 1};
    if (!setjmp(jb)) qsort(v, 2, sizeof *v, cmp_jump);
    printf("depth after longjmp %d\n", depth());
    stack("main");
    fexit();
    printf("depth at end %d\n", depth());
    return 0;
}
