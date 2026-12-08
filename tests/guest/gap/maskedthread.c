// A thread whose start routine hao cannot identify as a function (no
// LC_FUNCTION_STARTS, as in Go binaries) is created while the creator blocks
// every signal (as Go's runtime does around pthread_create). The native
// pthread start jumps to the guest address and enters hao through the NX
// fault on guest code, but the new thread inherited the mask: SIGBUS is
// blocked, xnu re-executes the fault forever and the thread never runs.
// Every Go program hangs this way at startup (its runtime waits for a
// thread it created). The program waits at most 5 s for the thread.
// build: -Wl,-no_function_starts
#include <pthread.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <time.h>
static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t cv = PTHREAD_COND_INITIALIZER;
static int ran;
static void *start(void *arg) {
    sigset_t cur;
    pthread_sigmask(SIG_SETMASK, NULL, &cur);
    pthread_mutex_lock(&mu);
    ran = 1 + (sigismember(&cur, SIGBUS) == 1);
    pthread_cond_signal(&cv);
    pthread_mutex_unlock(&mu);
    return arg;
}
int main(void) {
    sigset_t all, old;
    sigfillset(&all);
    pthread_attr_t attr;
    pthread_attr_init(&attr);
    pthread_attr_setdetachstate(&attr, PTHREAD_CREATE_DETACHED);
    pthread_sigmask(SIG_SETMASK, &all, &old);
    pthread_t th;
    int e = pthread_create(&th, &attr, start, NULL);
    pthread_sigmask(SIG_SETMASK, &old, NULL);
    printf("create %d\n", e);
    struct timespec until;
    clock_gettime(CLOCK_REALTIME, &until);
    until.tv_sec += 5;
    pthread_mutex_lock(&mu);
    while (!ran && pthread_cond_timedwait(&cv, &mu, &until) == 0) {}
    int r = ran;
    pthread_mutex_unlock(&mu);
    printf(r ? "thread ran, SIGBUS blocked in it: %d\n" : "thread did not run within 5 s\n", r == 2);
    fflush(stdout);
    _Exit(r ? 0 : 1);
}
