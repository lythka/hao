// thread_get_state with the arm64 flavors: ARM_THREAD_STATE64 (6) and
// ARM_NEON_STATE64 (17) of a suspended thread must give its guest registers;
// the unified form, the flavor list and a short capacity answer as the arm64
// kernel does. The x86_64 kernel reads flavor 6 as another state, and the
// registers it holds are hao's own (src/loader/machthread.c).
#include <stdio.h>
#include <stdint.h>
#include <string.h>
#include <pthread.h>
#include <unistd.h>
#include <mach/mach.h>
static volatile int spinning;
static volatile uintptr_t local_addr;
__attribute__((noinline)) static void spin(void) {
    volatile char c; local_addr = (uintptr_t)&c;
    __asm__ volatile("mov x21, #0x5a5a\n fmov d8, #1.5" ::: "x21", "d8");
    spinning = 1; for (;;) __asm__ volatile("");
}
static void *thread(void *x) { spin(); return 0; }
int main(void) {
    pthread_t t; pthread_create(&t, 0, thread, 0);
    while (!spinning) usleep(1000);
    mach_port_t mt = pthread_mach_thread_np(t);
    thread_suspend(mt);
    arm_thread_state64_t st; mach_msg_type_number_t n = ARM_THREAD_STATE64_COUNT;
    kern_return_t kr = thread_get_state(mt, ARM_THREAD_STATE64, (thread_state_t)&st, &n);
    uintptr_t pc = (uintptr_t)arm_thread_state64_get_pc(st), sp = (uintptr_t)arm_thread_state64_get_sp(st);
    printf("thread state kr %d count %u\n", kr, n);
    printf("pc in spin %d\n", kr == 0 && pc >= (uintptr_t)&spin && pc < (uintptr_t)&spin + 64);
    printf("sp below the spinning frame %d\n", kr == 0 && sp <= local_addr && local_addr - sp < 4096);
    printf("x21 %llx\n", (unsigned long long)st.__x[21]);
    arm_neon_state64_t ns; n = ARM_NEON_STATE64_COUNT;
    kr = thread_get_state(mt, ARM_NEON_STATE64, (thread_state_t)&ns, &n);
    double d8; memcpy(&d8, &ns.__v[8], 8);
    printf("neon state kr %d count %u d8 %g\n", kr, n, d8);
    arm_unified_thread_state_t u; n = ARM_UNIFIED_THREAD_STATE_COUNT;
    kr = thread_get_state(mt, ARM_THREAD_STATE, (thread_state_t)&u, &n);
    printf("unified kr %d count %u flavor %u/%u x21 %llx\n", kr, n, u.ash.flavor, u.ash.count, (unsigned long long)u.ts_64.__x[21]);
    unsigned list[8] = {0}; n = 8;
    kr = thread_get_state(mt, THREAD_STATE_FLAVOR_LIST_NEW, list, &n);
    printf("flavor list kr %d count %u: %u %u %u %u\n", kr, n, list[0], list[1], list[2], list[3]);
    n = ARM_THREAD_STATE64_COUNT - 1;
    printf("short capacity kr %d\n", thread_get_state(mt, ARM_THREAD_STATE64, (thread_state_t)&st, &n));
    n = ARM_THREAD_STATE64_COUNT;
    printf("own state kr %d count %u\n", thread_get_state(mach_thread_self(), ARM_THREAD_STATE64, (thread_state_t)&st, &n), n);
    thread_resume(mt);
    return 0;
}
