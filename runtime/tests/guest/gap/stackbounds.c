// pthread_get_stackaddr_np and pthread_get_stacksize_np must describe the stack
// the code runs on (conservative garbage collectors scan it), for the calling
// thread and for another one. hao runs guest code on a guest stack of its own;
// the native library answers with the native thread's stack (src/loader/machthread.c
// answers with the guest stack).
#include <stdio.h>
#include <stdint.h>
#include <pthread.h>
#include <unistd.h>
static int inside(pthread_t t, uintptr_t p) {
    uintptr_t top = (uintptr_t)pthread_get_stackaddr_np(t), size = pthread_get_stacksize_np(t);
    return p <= top && p >= top - size;
}
static volatile uintptr_t main_local, thread_local_addr;
static volatile int stage;
static pthread_t main_thread;
static void *thread(void *x) {
    volatile char here;
    printf("thread local inside the reported stack %d\n", inside(pthread_self(), (uintptr_t)&here));
    printf("main's local inside main's stack, asked from the thread %d\n", inside(main_thread, main_local));
    thread_local_addr = (uintptr_t)&here;
    stage = 1;
    while (stage != 2) usleep(1000);
    return 0;
}
int main(void) {
    volatile char here;
    main_local = (uintptr_t)&here;
    main_thread = pthread_self();
    printf("main local inside the reported stack %d\n", inside(pthread_self(), (uintptr_t)&here));
    pthread_t t; pthread_create(&t, 0, thread, 0);
    while (stage != 1) usleep(1000);
    printf("thread's local inside its stack, asked from main %d\n", inside(t, thread_local_addr));
    stage = 2;
    pthread_join(t, 0);
    return 0;
}
