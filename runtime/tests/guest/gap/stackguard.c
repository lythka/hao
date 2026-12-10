// A guest makes the lowest page of its own stack inaccessible (a guard page,
// as language runtimes install; Rust's standard library does it before
// sigaltstack) and then calls a native function while registers it does not
// pass still hold that page's address. The argument scan at the native call
// must read only live guest stack memory (at or above sp less the red zone):
// before, it read the guard page and the process died with SIGBUS.
#include <pthread.h>
#include <signal.h>
#include <stdint.h>
#include <stdio.h>
#include <sys/mman.h>
#include <unistd.h>
int main(void) {
    pthread_t self = pthread_self();
    uintptr_t top = (uintptr_t)pthread_get_stackaddr_np(self);
    size_t size = pthread_get_stacksize_np(self);
    size_t page = (size_t)getpagesize();
    uintptr_t guard = (top - size + page - 1) & ~(uintptr_t)(page - 1);
    printf("mprotect %d\n", mprotect((void *)guard, page, PROT_NONE));
    stack_t old;
    /* sigaltstack(NULL, &old) with the guard page's address left in x2-x4 */
    register uint64_t x0 __asm__("x0") = 0, x1 __asm__("x1") = (uint64_t)&old;
    register uint64_t x2 __asm__("x2") = guard, x3 __asm__("x3") = guard, x4 __asm__("x4") = guard;
    __asm__ volatile("bl _sigaltstack" : "+r"(x0), "+r"(x1), "+r"(x2), "+r"(x3), "+r"(x4)
                     : : "x5", "x6", "x7", "x8", "x9", "x10", "x11", "x12", "x13", "x14", "x15", "x16", "x17",
                         "x30", "memory", "cc");
    printf("sigaltstack %ld disabled %d\n", (long)x0, (old.ss_flags & SS_DISABLE) != 0);
    printf("mprotect back %d\n", mprotect((void *)guard, page, PROT_READ | PROT_WRITE));
    return 0;
}
