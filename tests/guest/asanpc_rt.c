/* A stand-in for AddressSanitizer's runtime (tests/guest/asanpc.sh): its report entries, which take their
 * caller's return address and frame pointer, and __asan_report_error, which takes them as arguments. Each
 * records the trace the real runtime's fast unwinder would: the pc, then the frame-pointer chain within
 * this thread's native stack. asanpc_module finds the image of an address as its symbolizer does, by
 * dyld's image list (last first) and each image's segments, __PAGEZERO included. Universal: hao loads it natively (HAO_NATIVE_APP_LIBS=1), native arm64 runs
 * its arm64 slice. */
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <pthread.h>
#include <stdint.h>
#include <string.h>
static uintptr_t trace[32];
static int ntrace, last_write;
static uintptr_t last_size;
void __asan_init(void) {}
static void unwind(uintptr_t pc, uintptr_t bp)
{
    pthread_t self = pthread_self();
    uintptr_t hi = (uintptr_t)pthread_get_stackaddr_np(self), bottom = hi - pthread_get_stacksize_np(self);
    ntrace = 0;
    trace[ntrace++] = pc;
    uintptr_t *frame = (uintptr_t *)bp;
    while ((uintptr_t)frame > bottom && (uintptr_t)frame < hi - 2 * sizeof(uintptr_t) && !((uintptr_t)frame & 7) &&
           ntrace < 32) {
        uintptr_t pc1 = frame[1];
        if (pc1 < 4096) break;
        if (pc1 != pc) trace[ntrace++] = pc1;
        bottom = (uintptr_t)frame;
        frame = (uintptr_t *)frame[0];
    }
}
void __asan_report_error(uintptr_t pc, uintptr_t bp, uintptr_t sp, uintptr_t addr, int is_write, uintptr_t size,
                         uint32_t exp)
{
    (void)sp; (void)addr; (void)exp;
    last_write = is_write;
    last_size = size;
    unwind(pc, bp);
}
#define CALLER ((uintptr_t)__builtin_extract_return_addr(__builtin_return_address(0)))
#define HERE ((uintptr_t)__builtin_frame_address(0))
__attribute__((noinline)) void __asan_report_store4_noabort(uintptr_t a) { __asan_report_error(CALLER, HERE, 0, a, 1, 4, 0); }
__attribute__((noinline)) void __asan_report_load_n_noabort(uintptr_t a, uintptr_t n) { __asan_report_error(CALLER, HERE, 0, a, 0, n, 0); }
int asanpc_trace(uintptr_t *out, int max, int *is_write, uintptr_t *size)
{
    int k = 0;
    for (; k < ntrace && k < max; k++) out[k] = trace[k];
    *is_write = last_write;
    *size = last_size;
    return k;
}
/* the path of the listed image whose segments hold pc, or "" */
const char *asanpc_module(uintptr_t pc)
{
    for (uint32_t i = _dyld_image_count(); i-- > 0;) {
        const struct mach_header_64 *h = (const void *)_dyld_get_image_header(i);
        if (!h || h->magic != MH_MAGIC_64) continue;
        intptr_t slide = _dyld_get_image_vmaddr_slide(i);
        const struct load_command *lc = (const void *)(h + 1);
        for (uint32_t k = 0; k < h->ncmds; k++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
            if (lc->cmd != LC_SEGMENT_64) continue;
            const struct segment_command_64 *sc = (const void *)lc;
            if (sc->vmsize && pc >= sc->vmaddr + slide && pc - (sc->vmaddr + slide) < sc->vmsize)
                return _dyld_get_image_name(i);
        }
    }
    return "";
}
