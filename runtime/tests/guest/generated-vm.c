/* Authored ARM code and Mach VM lifetime controls. The native helper observes
 * ownership without letting the translated program call runtime internals. */
#ifdef OBSERVER
#include <dlfcn.h>
#include <stdbool.h>
#include <stdint.h>
int generated_owned(uint64_t p)
{
    bool (*query)(uint64_t) = dlsym(RTLD_DEFAULT, "hao_guest_exec_mapped");
    return query ? query(p) : -1;
}
#else
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <libkern/OSCacheControl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <unistd.h>
extern int generated_owned(uint64_t);
static int raw_calls;
/* Invoke the ARM trap itself, not a native libSystem wrapper. The anonymous
 * map trap has six arguments, unlike the full MIG map routine. */
static kern_return_t raw_vm(int number, uint64_t a, uint64_t b, uint64_t c, uint64_t d, uint64_t e, uint64_t f)
{
    register uint64_t x0 __asm__("x0") = a, x1 __asm__("x1") = b, x2 __asm__("x2") = c;
    register uint64_t x3 __asm__("x3") = d, x4 __asm__("x4") = e, x5 __asm__("x5") = f;
    register int64_t x16 __asm__("x16") = -number;
    __asm__ volatile("svc #0x80" : "+r"(x0) : "r"(x1), "r"(x2), "r"(x3), "r"(x4), "r"(x5), "r"(x16) : "memory", "cc");
    return (kern_return_t)x0;
}
static kern_return_t protect_vm(mach_port_t task, mach_vm_address_t a, mach_vm_size_t n, boolean_t max, vm_prot_t prot)
{
    return raw_calls ? raw_vm(14, task, a, n, max, prot, 0) : mach_vm_protect(task, a, n, max, prot);
}
static kern_return_t deallocate_vm(mach_port_t task, mach_vm_address_t a, mach_vm_size_t n)
{
    return raw_calls ? raw_vm(12, task, a, n, 0, 0, 0) : mach_vm_deallocate(task, a, n);
}
static kern_return_t allocate_vm(mach_port_t task, mach_vm_address_t *a, mach_vm_size_t n, int flags)
{
    return raw_calls ? raw_vm(10, task, (uintptr_t)a, n, flags, 0, 0) : mach_vm_allocate(task, a, n, flags);
}
static kern_return_t map_vm(mach_port_t task, mach_vm_address_t *a, mach_vm_size_t n, mach_vm_offset_t mask,
                           int flags, mem_entry_name_port_t object, memory_object_offset_t offset, boolean_t copy,
                           vm_prot_t cur, vm_prot_t max, vm_inherit_t inherit)
{
    if (raw_calls && !object && !offset && !copy && max == VM_PROT_ALL && inherit == VM_INHERIT_NONE)
        return raw_vm(15, task, (uintptr_t)a, n, mask, flags, cur);
    return mach_vm_map(task, a, n, mask, flags, object, offset, copy, cur, max, inherit);
}
#define mach_vm_protect protect_vm
#define mach_vm_deallocate deallocate_vm
#define mach_vm_allocate allocate_vm
#define mach_vm_map map_vm
static void check(int yes, const char *what) { if (!yes) { fprintf(stderr, "FAIL %s\n", what); exit(2); } }
static void owned(mach_vm_address_t p, int want, const char *what)
{
    int got = generated_owned(p);
    check(got == -1 || got == want, what);
}
int main(int argc, char **argv)
{
    setbuf(stdout, NULL);
    raw_calls = argc > 2 && !strcmp(argv[2], "raw");
    if (argc > 1 && !strcmp(argv[1], "lifetime-guest"))
        check(generated_owned(0) == 0, "native observer resolved runtime query");
    if (argc > 1 && !strcmp(argv[1], "lifetime-native"))
        check(generated_owned(0) == -1, "native reference has no runtime");
    mach_port_t task = mach_task_self();
    size_t n = (size_t)getpagesize();
    mach_vm_address_t a = 0, b = 0;
    vm_prot_t cur = 0, max = 0;
    a = (mach_vm_address_t)mmap(NULL, 3*n, PROT_READ|PROT_WRITE, MAP_ANON|MAP_PRIVATE, -1, 0);
    check(a != (mach_vm_address_t)MAP_FAILED, "allocate");
    owned(a, 0, "fresh allocation");
    unsigned code[] = {0x52800540, 0xd65f03c0}; /* mov w0,#42; ret */
    memcpy((void *)a, code, sizeof code);
    sys_icache_invalidate((void *)a, sizeof code);
    check(mach_vm_protect(task, a, 3*n, TRUE, VM_PROT_READ|VM_PROT_EXECUTE) == KERN_SUCCESS, "maximum");
    owned(a, 0, "maximum is not current");
    check(mach_vm_protect(task, a, 3*n, FALSE, VM_PROT_READ|VM_PROT_EXECUTE) == KERN_SUCCESS, "protect");
    if (argc > 1 && (!strcmp(argv[1], "protect") || !strcmp(argv[1], "remap"))) {
        if (!strcmp(argv[1], "remap")) {
            check(mach_vm_remap(task, &b, n, 0, VM_FLAGS_ANYWHERE, task, a, FALSE, &cur, &max, VM_INHERIT_NONE) == KERN_SUCCESS, "executable remap");
            a = b;
        }
        puts("calling authored ARM code");
        int result = ((int (*)(void))a)();
        printf("result=%d\n", result);
        return result != 42;
    }
    owned(a, 1, "executable protect");
    check(mach_vm_protect(MACH_PORT_NULL, a, n, FALSE, VM_PROT_READ) != KERN_SUCCESS, "invalid task");
    owned(a, 1, "failed protect preserves ownership");
    check(mach_vm_protect(task, a, 3*n, FALSE, VM_PROT_READ) == KERN_SUCCESS, "remove execute");
    owned(a, 1, "ownership survives nonexec");
    check(mach_vm_remap(task, &b, 3*n, 0, VM_FLAGS_ANYWHERE, task, a, FALSE, &cur, &max, VM_INHERIT_NONE) == KERN_SUCCESS, "nonexec remap");
    owned(b, 1, "remap preserves ownership");
    mach_vm_address_t newer = 0;
    cur = max = VM_PROT_READ;
    check(mach_vm_remap_new(task, &newer, 3*n, 0, VM_FLAGS_ANYWHERE, task, a, FALSE, &cur, &max, VM_INHERIT_NONE) == KERN_SUCCESS, "remap_new");
    owned(newer, 1, "remap_new preserves ownership");
    check(mach_vm_deallocate(task, newer, 3*n) == KERN_SUCCESS, "cleanup remap_new");
    owned(newer, 0, "remap_new removed");
    check(mach_vm_deallocate(task, a+n, n) == KERN_SUCCESS, "partial deallocate");
    owned(a, 1, "left range"); owned(a+n, 0, "hole"); owned(a+2*n, 1, "right range");
    check(mach_vm_deallocate(MACH_PORT_NULL, a, n) != KERN_SUCCESS, "failed deallocate");
    owned(a, 1, "failed deallocate keeps ownership");
    mach_vm_address_t same = a;
    check(mach_vm_allocate(task, &same, n, VM_FLAGS_FIXED|VM_FLAGS_OVERWRITE) == KERN_SUCCESS, "allocate overwrite");
    owned(a, 0, "allocation reuse clears ownership");
    same = a+2*n;
    check(mach_vm_map(task, &same, n, 0, VM_FLAGS_FIXED|VM_FLAGS_OVERWRITE, MACH_PORT_NULL, 0, FALSE,
                      VM_PROT_READ, VM_PROT_ALL, VM_INHERIT_NONE) == KERN_SUCCESS, "map overwrite");
    owned(same, 0, "nonexec map clears ownership");
    check(mach_vm_deallocate(task, a, n) == KERN_SUCCESS, "deallocate left");
    check(mach_vm_deallocate(task, a+2*n, n) == KERN_SUCCESS, "deallocate right");
    check(mach_vm_deallocate(task, b, 3*n) == KERN_SUCCESS, "deallocate alias");
    owned(b, 0, "alias removed");
    a = 0;
    check(mach_vm_map(task, &a, n, 0, VM_FLAGS_ANYWHERE, MACH_PORT_NULL, 0, FALSE,
                      VM_PROT_READ|VM_PROT_EXECUTE, VM_PROT_ALL, VM_INHERIT_NONE) == KERN_SUCCESS, "executable map");
    owned(a, 1, "map records execute");
    check(mach_vm_deallocate(task, a, n) == KERN_SUCCESS, "cleanup map");
    puts("Mach VM lifetime PASS");
    return 0;
}
#endif
