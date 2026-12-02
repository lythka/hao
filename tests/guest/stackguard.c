/* Values that point into the main thread's stack guard, handed to native functions in argument slots
 * (tests/guest/stackguard.sh). Natively nothing reads them. hao's argument scan reads a slot's target to
 * see whether it is a guest block, and xnu takes a protection fault in [user_stack - MAXSSIZ, user_stack)
 * for a stack overflow, delivering SIGSEGV with SIG_DFL forced unless the handler is SA_ONSTACK: the
 * process died ("Thread stack size exceeded", e.g. ControlCenter with HAO_BRIDGE_CHECK=1). */
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <pthread.h>
#include <sys/mman.h>
#include <stdint.h>
#include <stdio.h>

long sg_sink8(long, long, long, long, long, long, long, long);
long sg_sink10(long, long, long, long, long, long, long, long, long, long);
void sg_stack(unsigned long *top, unsigned long *size);

int main(void)
{
    unsigned long top, size;   /* the main thread's native stack (main runs on the main thread) */
    sg_stack(&top, &size);
    uintptr_t bottom = top - size;
    /* the guard below the stack: just below it, in the middle, near the reservation's bottom */
    uintptr_t g[] = {bottom - 0x1000 + 0x300, bottom - (24u << 20) + 0x40, top - (64u << 20) + 0x2000};
    long r = 0;
    for (unsigned k = 0; k < sizeof g / sizeof *g; k++) {
        long v = (long)g[k];
        r += sg_sink8(v, v, v, v, v, v, v, v);
        r += sg_sink10(1, 2, 3, 4, 5, 6, 7, 8, v, v);
    }
    /* a protected page inside the main thread's own stack: xnu takes a protection fault anywhere in the
     * stack's reservation for an overflow, the readable stack included (kernelmanager_helper died so) */
    mach_vm_address_t a = 0, best = 0;
    mach_vm_size_t sz = 0, best_sz = 0;
    for (;;) {
        natural_t depth = 0;
        vm_region_submap_info_data_64_t info;
        mach_msg_type_number_t cnt = VM_REGION_SUBMAP_INFO_COUNT_64;
        if (mach_vm_region_recurse(mach_task_self(), &a, &sz, &depth, (vm_region_recurse_info_t)&info, &cnt) != KERN_SUCCESS) break;
        if (info.user_tag == VM_MEMORY_STACK && a + sz > best + best_sz && a + sz < 0x7fffffe00000ull) best = a, best_sz = sz;
        a += sz;
    }
    if (best_sz > (2u << 20)) {
        uintptr_t page = (uintptr_t)(best + best_sz - (1u << 20)) & ~(uintptr_t)0x3fff;
        if (!mprotect((void *)page, 0x4000, PROT_NONE)) {
            long v = (long)(page + 0xec0);
            r += sg_sink8(v, v, v, v, v, v, v, v);
            r += sg_sink10(1, 2, 3, 4, 5, 6, 7, 8, v, v);
            mprotect((void *)page, 0x4000, PROT_READ | PROT_WRITE);
        }
    }
    printf("stackguard: %ld\n", r);
    return 0;
}
