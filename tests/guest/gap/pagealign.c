// Mapping granularity. arm64 macOS uses 16 KB pages; hao runs on the native
// 4 KB kernel and reports 4 KB pages everywhere a program can ask (getpagesize,
// sysconf, vm_page_size and PAGE_SIZE, hw.pagesize, the commpage page shift).
// hao keeps that model rather than refusing 4 KB-aligned protection changes,
// which programs size from the reported page (docs/ISSUES.md, "Page size").
// What a program can rely on is the same either way, and is checked here in
// units of the reported page:
//   - every source of the page size agrees;
//   - fresh mmap and vm_allocate results are page aligned, sizes rounded up;
//   - mprotect at a page boundary inside a mapping succeeds and takes effect for
//     exactly that page; at half a page it fails with EINVAL;
//   - vm_region reports page-multiple sizes.
#include <stdio.h>
#include <stdint.h>
#include <errno.h>
#include <setjmp.h>
#include <signal.h>
#include <unistd.h>
#include <sys/mman.h>
#include <sys/sysctl.h>
#include <mach/mach.h>

static sigjmp_buf jb;
static void on_fault(int s) { siglongjmp(jb, 1); }
static int writable(volatile char *p)
{
    if (sigsetjmp(jb, 1)) return 0;
    *p = 1;
    return 1;
}

int main(void)
{
    signal(SIGBUS, on_fault);
    signal(SIGSEGV, on_fault);
    uintptr_t pg = (uintptr_t)getpagesize();
    int hw = 0;
    size_t hwlen = sizeof hw;
    sysctlbyname("hw.pagesize", &hw, &hwlen, NULL, 0);
    printf("sources agree %d\n", pg == (uintptr_t)sysconf(_SC_PAGESIZE) && pg == vm_page_size && pg == PAGE_SIZE &&
                                     pg == (uintptr_t)1 << vm_page_shift && pg == (uintptr_t)hw);
    int mm = 1, va = 1;
    for (int i = 0; i < 64; i++) {
        void *p = mmap(0, 100, PROT_READ | PROT_WRITE, MAP_ANON | MAP_PRIVATE, -1, 0);
        if ((uintptr_t)p & (pg - 1)) mm = 0;
        vm_address_t x = 0;
        vm_allocate(mach_task_self(), &x, 100, VM_FLAGS_ANYWHERE);
        if (x & (pg - 1)) va = 0;
        vm_address_t r = x;
        vm_size_t sz = 0;
        vm_region_basic_info_data_64_t info;
        mach_msg_type_number_t n = VM_REGION_BASIC_INFO_COUNT_64;
        mach_port_t obj;
        if (vm_region_64(mach_task_self(), &r, &sz, VM_REGION_BASIC_INFO_64, (vm_region_info_t)&info, &n, &obj) ||
            sz % pg)
            va = 0;
    }
    printf("mmap results page aligned %d\n", mm);
    printf("vm_allocate results page aligned %d\n", va);
    char *m = mmap(0, 4 * pg, PROT_READ | PROT_WRITE, MAP_ANON | MAP_PRIVATE, -1, 0);
    int rc = mprotect(m + pg, pg, PROT_READ);
    printf("mprotect at one page: %d errno %d\n", rc, rc ? errno : 0);
    printf("writable: %d %d %d\n", writable(m + pg - 1), writable(m + pg), writable(m + 2 * pg));
    rc = mprotect(m + pg / 2, pg, PROT_READ);
    printf("mprotect at half a page: %d errno %d\n", rc, rc ? errno : 0);
    return 0;
}
