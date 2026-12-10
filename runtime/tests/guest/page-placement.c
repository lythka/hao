// The arm64 kernel places mappings on its 16 KiB page: mmap without
// MAP_FIXED and Mach VM_FLAGS_ANYWHERE allocations start on a 16 KiB
// boundary. PartitionAlloc's reservation (map length + alignment - 16 KiB,
// then trim) relies on it. Prints only what native arm64 prints.
#include <errno.h>
#include <fcntl.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/mman.h>
#include <unistd.h>

#define PAGE 0x4000u
static int bad;
static void check(const char *what, uintptr_t p)
{
    if (p & (PAGE - 1)) { printf("%s: %#lx is not on a 16 KiB boundary\n", what, (unsigned long)p); bad++; }
}

/* partition_alloc AllocPagesWithAlignOffset + TrimMapping with a 16 KiB granularity */
static int reserve(size_t length, size_t align, int flags)
{
    size_t try_len = length + align - PAGE;
    char *p = mmap(NULL, try_len, PROT_NONE, flags, -1, 0);
    if (p == MAP_FAILED) return -1;
    uintptr_t base = ((uintptr_t)p + align - 1) & ~(uintptr_t)(align - 1);
    size_t pre = base - (uintptr_t)p;
    long post = (long)try_len - (long)pre - (long)length;
    if (post < 0) return -2;
    if (pre && munmap(p, pre)) return -3;
    if (post && munmap((void *)(base + length), (size_t)post)) return -4;
    return munmap((void *)base, length) ? -5 : 0;
}

int main(void)
{
    for (size_t n = 1; n <= (1u << 22); n *= 7) {
        char *p = mmap(NULL, n, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON, -1, 0);
        if (p == MAP_FAILED) { printf("anon %zu: errno %d\n", n, errno); bad++; continue; }
        check("anon", (uintptr_t)p);
        p[n - 1] = 1;
        munmap(p, n);
    }
    void *j = mmap(NULL, 3 * 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON | MAP_JIT, -1, 0);
    if (j != MAP_FAILED) { check("jit", (uintptr_t)j); munmap(j, 3 * 4096); }
    int fd = open("/usr/lib/dyld", O_RDONLY);
    if (fd >= 0) {
        unsigned char *f = mmap(NULL, 3 * 4096, PROT_READ, MAP_PRIVATE, fd, 0);
        if (f == MAP_FAILED) { printf("file: errno %d\n", errno); bad++; }
        else { check("file", (uintptr_t)f); if (f[0] != 0xca && f[0] != 0xcf) { printf("file: wrong bytes\n"); bad++; } munmap(f, 3 * 4096); }
        close(fd);
    }
    for (int k = 0; k < 16; k++) {
        mach_vm_address_t a = 0;
        if (mach_vm_allocate(mach_task_self(), &a, 3 * 4096, VM_FLAGS_ANYWHERE) == KERN_SUCCESS) {
            check("mach_vm_allocate", (uintptr_t)a);
            mach_vm_deallocate(mach_task_self(), a, 3 * 4096);
        }
        a = 0;
        if (mach_vm_map(mach_task_self(), &a, 5 * 4096, 0, VM_FLAGS_ANYWHERE, MEMORY_OBJECT_NULL, 0, FALSE, VM_PROT_DEFAULT,
                        VM_PROT_ALL, VM_INHERIT_DEFAULT) == KERN_SUCCESS) {
            check("mach_vm_map", (uintptr_t)a);
            mach_vm_deallocate(mach_task_self(), a, 5 * 4096);
        }
    }
    size_t aligns[] = {1u << 18, 1u << 21, 1u << 26};
    for (int i = 0; i < 3; i++)
        for (int k = 0; k < 32; k++) {
            int r = reserve(aligns[i] * 2, aligns[i], MAP_PRIVATE | MAP_ANON);
            if (!r) r = reserve(aligns[i], aligns[i], MAP_PRIVATE | MAP_ANON | MAP_JIT);
            if (r) { printf("reserve %#zx: %d\n", aligns[i], r); bad++; break; }
        }
    printf("page placement: %s\n", bad ? "FAIL" : "ok");
    return bad != 0;
}
