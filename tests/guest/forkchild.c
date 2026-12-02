/* A guest thread forks from inside a native callback (qsort's comparator), as a guest XPC handler that
 * NSXPCConnection calls out to can, while another guest thread runs. The child then runs guest code
 * (loops, a switch, calls), native calls of callbacks made before the fork (a function pointer and a
 * block) and of one first handed out in the child, and its pthread_atfork child handler has run; it
 * exits with a value derived from all of it. The parent prints that value and its own: the output
 * must equal native arm64's. tests/guest/forkchild.sh */
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/wait.h>
#include <unistd.h>

#define N 64

static volatile int atfork_child;
static void on_child(void) { atfork_child++; }

__attribute__((noinline)) static uint64_t mix(uint64_t h, uint64_t v)
{
    h ^= v + 0x9e3779b97f4a7c15ull + (h << 6) + (h >> 2);
    switch (h & 3) {
    case 0: h = h * 31 + 7; break;
    case 1: h ^= h >> 17; break;
    case 2: h += v << 3; break;
    default: h = (h << 13) | (h >> 51); break;
    }
    return h;
}

__attribute__((noinline)) static uint64_t work(int n)
{
    uint64_t h = 1;
    for (int i = 0; i < n; i++) {
        if (i % 3 == 0) h = mix(h, (uint64_t)i);
        else if (i % 5 == 1) h += (uint64_t)i * 3;
        else h ^= h << 1;
    }
    return h;
}

static int cmp_up(const void *a, const void *b)
{
    int x = *(const int *)a, y = *(const int *)b;
    return (x > y) - (x < y);
}

static int cmp_down(const void *a, const void *b) { return cmp_up(b, a); }

static int (^const cmp_block)(const void *, const void *) = ^int(const void *a, const void *b) {
    int x = *(const int *)a % 10, y = *(const int *)b % 10;
    return x != y ? (x > y) - (x < y) : cmp_up(a, b);
};

static void fill(int *a, unsigned seed)
{
    for (int i = 0; i < N; i++) {
        seed = seed * 1103515245u + 12345u;
        a[i] = (int)((seed >> 8) % 1000);
    }
}

static uint64_t hash(const int *a, uint64_t h)
{
    for (int i = 0; i < N; i++) h = mix(h, (uint64_t)a[i]);
    return h;
}

/* the child: never returns */
static void child(void)
{
    int a[N];
    uint64_t h = work(3000);
    fill(a, 7);
    qsort(a, N, sizeof *a, cmp_up);                   /* a callback the parent made a thunk for */
    int ok = 1;
    for (int i = 1; i < N; i++) ok &= a[i - 1] <= a[i];
    h = hash(a, h);
    int key = a[N / 2];
    ok &= bsearch(&key, a, N, sizeof *a, cmp_up) != NULL;
    qsort(a, N, sizeof *a, cmp_down);                 /* first handed to native code here */
    for (int i = 1; i < N; i++) ok &= a[i - 1] >= a[i];
    h = hash(a, h);
    qsort_b(a, N, sizeof *a, cmp_block);              /* a block the parent called natively */
    for (int i = 1; i < N; i++) ok &= a[i - 1] % 10 <= a[i] % 10;
    h = hash(a, h);
    h = mix(h, work(500));
    _exit((int)(ok ? 1 + h % 100 : 101) + 10 * atfork_child);
}

static int forked;
static int child_rc = -1;

static int cmp_fork(const void *a, const void *b)
{
    if (!forked) {
        forked = 1;
        pid_t p = fork();
        if (p == 0) child();
        int st = 0;
        if (p > 0 && waitpid(p, &st, 0) == p) child_rc = WIFEXITED(st) ? WEXITSTATUS(st) : 1000 + WTERMSIG(st);
    }
    return cmp_up(a, b);
}

static volatile int done;

static void *spinner(void *arg)
{
    (void)arg;
    uint64_t h = 0;
    while (!__atomic_load_n(&done, __ATOMIC_ACQUIRE)) h += work(200);
    return (void *)(uintptr_t)(h != 1);
}

static void *forker(void *arg)
{
    (void)arg;
    int a[N];
    fill(a, 3);
    qsort(a, N, sizeof *a, cmp_fork);
    return NULL;
}

int main(void)
{
    pthread_atfork(NULL, NULL, on_child);
    int a[N];
    uint64_t h = work(3000);   /* the same guest code, run (and translated) before the fork */
    for (int r = 0; r < 50; r++) {
        fill(a, (unsigned)r);
        qsort(a, N, sizeof *a, cmp_up);
        h = hash(a, h);
        qsort_b(a, N, sizeof *a, cmp_block);
        h = hash(a, h);
    }
    pthread_t s, f;
    pthread_create(&s, NULL, spinner, NULL);
    pthread_create(&f, NULL, forker, NULL);
    pthread_join(f, NULL);
    __atomic_store_n(&done, 1, __ATOMIC_RELEASE);
    pthread_join(s, NULL);
    printf("parent %llu\n", (unsigned long long)(h % 1000003));
    printf("child exit %d\n", child_rc);
    return 0;
}
