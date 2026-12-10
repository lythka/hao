// A sampling profiler's pattern: suspend another thread, run code of one's
// own while it is stopped, resume it. Both threads run code they have not
// run before (under hao: code being translated), and it must not deadlock.
#include <mach/mach.h>
#include <pthread.h>
#include <stdatomic.h>
#include <stdio.h>

#define F(n) __attribute__((noinline)) static long f##n(long x) \
    { for (int i = 0; i < 3; i++) x = (x & 1) ? x * 3 + n : (x >> 1) ^ n; return x; }
#define A(n) F(n##0) F(n##1) F(n##2) F(n##3) F(n##4) F(n##5) F(n##6) F(n##7) F(n##8) F(n##9)
#define B(n) A(n##0) A(n##1) A(n##2) A(n##3) A(n##4) A(n##5) A(n##6) A(n##7) A(n##8) A(n##9)
#define C(n) B(n##0) B(n##1) B(n##2) B(n##3) B(n##4) B(n##5) B(n##6) B(n##7) B(n##8) B(n##9)
C(1) C(2)
#define PA(n) f##n##0, f##n##1, f##n##2, f##n##3, f##n##4, f##n##5, f##n##6, f##n##7, f##n##8, f##n##9,
#define PB(n) PA(n##0) PA(n##1) PA(n##2) PA(n##3) PA(n##4) PA(n##5) PA(n##6) PA(n##7) PA(n##8) PA(n##9)
#define PC(n) PB(n##0) PB(n##1) PB(n##2) PB(n##3) PB(n##4) PB(n##5) PB(n##6) PB(n##7) PB(n##8) PB(n##9)
static long (*const worker_fns[])(long) = {PC(1)};
static long (*const sampler_fns[])(long) = {PC(2)};
enum { N = sizeof worker_fns / sizeof *worker_fns };

static atomic_int started, done, stop;
static long worker_sum, sampler_sum;

static void *worker(void *arg)
{
    *(mach_port_t *)arg = mach_thread_self();
    atomic_store(&started, 1);
    for (int i = 0; i < N; i++) worker_sum += worker_fns[i](i);
    atomic_store(&done, 1);
    while (!atomic_load(&stop)) { }   /* alive until the sampler is done: suspending an exited thread fails */
    return NULL;
}

int main(void)
{
    mach_port_t port = MACH_PORT_NULL;
    pthread_t th;
    pthread_create(&th, NULL, worker, &port);
    while (!atomic_load(&started)) { }
    for (int i = 0; i < N; i++) {
        int stopped = !atomic_load(&done);
        if (stopped && thread_suspend(port) != KERN_SUCCESS) { printf("thread_suspend failed\n"); return 1; }
        sampler_sum += sampler_fns[i](i);
        if (stopped && thread_resume(port) != KERN_SUCCESS) { printf("thread_resume failed\n"); return 1; }
    }
    atomic_store(&stop, 1);
    pthread_join(th, NULL);
    printf("worker %ld sampler %ld\n", worker_sum, sampler_sum);
    return 0;
}
