/* Completion of a singleton-initialized guest type (swmd_ready.h). */
#include "swmd_ready.h"

static int32_t word32(uintptr_t address) { return __atomic_load_n((const int32_t *)address, __ATOMIC_RELAXED); }
static uintptr_t word(uintptr_t address) { return __atomic_load_n((const uintptr_t *)address, __ATOMIC_RELAXED); }

bool hao_swmd_singleton_complete(uintptr_t metadata, bool (*readable)(void *, uintptr_t, size_t), void *ctx)
{
    if (!metadata || metadata % 8 || !readable(ctx, metadata, 0x48)) return false;
    /* The kind word and a class's data word can be rewritten while the type
     * initializes (the Objective-C runtime replaces a class's data pointer,
     * keeping its low bits): only their stable parts decide which descriptor
     * layout to read. The decision itself is the cache word below. */
    uintptr_t kind = word(metadata), descriptor;
    size_t trailing;
    bool is_class;
    if (kind == 0x200 || kind == 0x201 || kind == 0x202) {
        descriptor = word(metadata + 8); trailing = 28; is_class = false;
    } else if (kind > 0x7ff && (word(metadata + 0x20) & 3)) {
        descriptor = word(metadata + 0x40); trailing = 44; is_class = true;
    } else return false;
    if (!descriptor || descriptor % 4 || !readable(ctx, descriptor, trailing + 8)) return false;
    uint32_t flags = (uint32_t)word32(descriptor);
    unsigned descriptor_kind = flags & 31;
    if (is_class ? descriptor_kind != 16 : descriptor_kind != 17 && descriptor_kind != 18) return false;
    if (flags & 0x80) return false;                        /* generic */
    if (((flags >> 16) & 3) != 1) return false;             /* not singleton initialization */
    if (is_class && (flags >> 29) & 1) return false;        /* resilient superclass: relocated metadata */
    uintptr_t at = descriptor + trailing;
    uintptr_t cache = at + (intptr_t)word32(at), incomplete = at + 4 + (intptr_t)word32(at + 4);
    if (incomplete != metadata || cache % 8 || !readable(ctx, cache, 16)) return false;
    return __atomic_load_n((const uintptr_t *)cache, __ATOMIC_ACQUIRE) == metadata;
}
