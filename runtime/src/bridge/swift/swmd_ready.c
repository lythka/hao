/* Completion of a singleton-initialized guest type (swmd_ready.h). */
#include "swmd_ready.h"

static int32_t word32(uintptr_t address) { return __atomic_load_n((const int32_t *)address, __ATOMIC_RELAXED); }
static uintptr_t word(uintptr_t address) { return __atomic_load_n((const uintptr_t *)address, __ATOMIC_RELAXED); }

/* The SingletonMetadataCache of a type initialized in place, or 0. */
static uintptr_t singleton_cache(uintptr_t metadata, bool (*readable)(void *, uintptr_t, size_t), void *ctx)
{
    if (!metadata || metadata % 8 || !readable(ctx, metadata, 0x48)) return 0;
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
    } else return 0;
    if (!descriptor || descriptor % 4 || !readable(ctx, descriptor, trailing + 8)) return 0;
    uint32_t flags = (uint32_t)word32(descriptor);
    unsigned descriptor_kind = flags & 31;
    if (is_class ? descriptor_kind != 16 : descriptor_kind != 17 && descriptor_kind != 18) return 0;
    if (flags & 0x80) return 0;                            /* generic */
    if (((flags >> 16) & 3) != 1) return 0;                 /* not singleton initialization */
    if (is_class && (flags >> 29) & 1) return 0;            /* resilient superclass: relocated metadata */
    uintptr_t at = descriptor + trailing;
    uintptr_t cache = at + (intptr_t)word32(at), incomplete = at + 4 + (intptr_t)word32(at + 4);
    if (incomplete != metadata || cache % 8 || !readable(ctx, cache, 16)) return 0;
    return cache;
}
bool hao_swmd_singleton_in_place(uintptr_t metadata, bool (*readable)(void *, uintptr_t, size_t), void *ctx)
{
    return singleton_cache(metadata, readable, ctx) != 0;
}
bool hao_swmd_singleton_complete(uintptr_t metadata, bool (*readable)(void *, uintptr_t, size_t), void *ctx)
{
    uintptr_t cache = singleton_cache(metadata, readable, ctx);
    return cache && __atomic_load_n((const uintptr_t *)cache, __ATOMIC_ACQUIRE) == metadata;
}

bool hao_swmd_class_realized(uintptr_t metadata, uintptr_t lo, uintptr_t hi,
                             bool (*readable)(void *, uintptr_t, size_t), void *ctx)
{
    if (!metadata || metadata % 8 || !readable(ctx, metadata, 0x48) || word(metadata) <= 0x7ff) return false;
    uintptr_t data = __atomic_load_n((const uintptr_t *)(metadata + 0x20), __ATOMIC_ACQUIRE);
    uintptr_t pointer = data & 0x00007ffffffffff8ull, descriptor = word(metadata + 0x40);
    if (!(data & 3) || !pointer || (pointer >= lo && pointer < hi)) return false;
    if (!descriptor || descriptor % 4 || !readable(ctx, descriptor, 4)) return false;
    uint32_t flags = (uint32_t)word32(descriptor);
    return (flags & 31) == 16 && !(flags & 0x80) && !((flags >> 16) & 3);
}

bool hao_swmd_foreign_type(uintptr_t metadata, bool (*readable)(void *, uintptr_t, size_t), void *ctx)
{
    if (!metadata || metadata % 8 || !readable(ctx, metadata, 16)) return false;
    uintptr_t kind = word(metadata), descriptor = word(metadata + 8);
    if (kind != 0x200 && kind != 0x201 && kind != 0x203) return false;
    if (!descriptor || descriptor % 4 || !readable(ctx, descriptor, 4)) return false;
    uint32_t flags = (uint32_t)word32(descriptor);
    unsigned descriptor_kind = flags & 31;
    if (kind == 0x203 ? descriptor_kind != 16 : descriptor_kind != (kind == 0x200 ? 17u : 18u)) return false;
    return !(flags & 0x80) && ((flags >> 16) & 3) == 2;
}

/* Insert-only open addressing: a slot's key is claimed by compare-and-swap
 * and its verdict (1 canonical and complete, 2 another copy) stored after. */
#define FOREIGN_SLOTS 4096u
static struct { uintptr_t key; uint8_t verdict; } foreign[FOREIGN_SLOTS];
static uintptr_t foreign_lo, foreign_hi;

void hao_swmd_foreign_track(uintptr_t lo, uintptr_t hi)
{
    __atomic_store_n(&foreign_lo, lo, __ATOMIC_RELAXED);
    __atomic_store_n(&foreign_hi, hi, __ATOMIC_RELEASE);
}
static unsigned foreign_slot(uintptr_t key) { return (unsigned)((key >> 3) * 0x9e3779b97f4a7c15ull >> 52) & (FOREIGN_SLOTS - 1); }

void hao_swmd_foreign_note(uintptr_t candidate, uintptr_t answer, uintptr_t state)
{
    uintptr_t hi = __atomic_load_n(&foreign_hi, __ATOMIC_ACQUIRE);
    if (!candidate || candidate < __atomic_load_n(&foreign_lo, __ATOMIC_RELAXED) || candidate >= hi || !answer) return;
    uint8_t verdict = answer != candidate ? 2 : state == 0 ? 1 : 0;
    if (!verdict) return;                                  /* the copy itself, not yet complete: not final */
    for (unsigned i = 0, at = foreign_slot(candidate); i < FOREIGN_SLOTS; i++, at = (at + 1) & (FOREIGN_SLOTS - 1)) {
        uintptr_t key = __atomic_load_n(&foreign[at].key, __ATOMIC_ACQUIRE), empty = 0;
        if (key == candidate) break;
        if (key) continue;
        if (__atomic_compare_exchange_n(&foreign[at].key, &empty, candidate, false, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE)) {
            __atomic_store_n(&foreign[at].verdict, verdict, __ATOMIC_RELEASE);
            return;
        }
        if (empty == candidate) break;
    }
}

bool hao_swmd_foreign_canonical(uintptr_t metadata)
{
    for (unsigned i = 0, at = foreign_slot(metadata); metadata && i < FOREIGN_SLOTS; i++, at = (at + 1) & (FOREIGN_SLOTS - 1)) {
        uintptr_t key = __atomic_load_n(&foreign[at].key, __ATOMIC_ACQUIRE);
        if (!key) return false;
        if (key == metadata) return __atomic_load_n(&foreign[at].verdict, __ATOMIC_ACQUIRE) == 1;
    }
    return false;
}
