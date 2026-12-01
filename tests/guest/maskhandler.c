/* Guest code called by a native signal handler whose sa_mask blocks SIGSEGV
 * and SIGBUS (tests/guest/maskhandler_lib.c): its native calls pass heap
 * pointers, scalars and an address in an unreadable page, which hao's
 * argument scan reads; with SIGSEGV blocked a faulting read would be
 * re-executed forever, so they must be read without a fault there. Before
 * and after, the same calls outside the handler. */
#include <dlfcn.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/mman.h>
#include <unistd.h>

typedef long (*fn8)(long, long, long, long, long, long, long, long);
static fn8 native8;
static long vals[8];
static volatile long result = -1;

static long calls(void)
{
    long r = 0;
    for (int i = 0; i < 200; i++)
        r += native8(vals[0], vals[1], vals[2], vals[3], vals[4], vals[5], vals[6], vals[7]) != labs(vals[0]);
    return r;
}

static void from_handler(void) { result = calls(); }

int main(void)
{
    setvbuf(stdout, NULL, _IOLBF, 0);
    void (*install)(void (*)(void)) = (void (*)(void (*)(void)))dlsym(RTLD_DEFAULT, "mh_install");
    if (!install) { printf("mh_install not found\n"); return 2; }
    native8 = (fn8)(void *)labs;
    long pg = getpagesize();
    char *none = mmap(NULL, pg, PROT_NONE, MAP_ANON | MAP_PRIVATE, -1, 0);
    vals[0] = (long)malloc(48);
    vals[1] = (long)(none + 64);   /* unreadable */
    vals[2] = (long)malloc(4096) + 16;
    vals[3] = 12345;
    vals[4] = (long)none;
    vals[5] = (long)&result;
    vals[6] = -1;
    vals[7] = (long)(none + pg - 8);
    printf("before: %ld mismatches\n", calls());
    install(from_handler);
    raise(SIGUSR2);
    printf("handler: %ld mismatches\n", result);
    printf("after: %ld mismatches\n", calls());
    return 0;
}
