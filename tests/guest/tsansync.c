/* Guest side of tests/guest/tsansync.sh: native calls from the main thread, a guest thread, a native
 * callback (qsort comparator) and a dispatch block each reach a native probe. */
#include <dispatch/dispatch.h>
#include <dlfcn.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
static void (*probe)(void);
static int cmp(const void *a, const void *b) { probe(); return *(const int *)a - *(const int *)b; }
static void *thread_main(void *x) { for (int i = 0; i < 100; i++) probe(); return x; }
int main(void)
{
    probe = (void (*)(void))dlsym(RTLD_DEFAULT, "tsansync_probe");
    void (*report)(void) = (void (*)(void))dlsym(RTLD_DEFAULT, "tsansync_report");
    if (!probe || !report) { printf("tsansync: no runtime\n"); return 0; }
    probe();
    int v[] = {5, 3, 1, 4, 2};
    qsort(v, 5, sizeof *v, cmp);
    pthread_t t[2];
    for (int k = 0; k < 2; k++) pthread_create(&t[k], NULL, thread_main, NULL);
    for (int k = 0; k < 2; k++) pthread_join(t[k], NULL);
    dispatch_group_t g = dispatch_group_create();
    for (int k = 0; k < 4; k++) dispatch_group_async(g, dispatch_get_global_queue(0, 0), ^{ probe(); });
    dispatch_group_wait(g, DISPATCH_TIME_FOREVER);
    report();
    return 0;
}
