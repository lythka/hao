/* Vendored from hao-runtime include/hao/swmd_provider.h (d35ebdd1): the runtime's guest-key provider ABI. */
/* Immutable app-relative metadata maps shared with the cache lookup provider.
 * Entries must have a key depending on the guest image. Maps of every family
 * are published before that image is registered with Swift (launch
 * admission). After it, while the app runs, only generic entries are
 * published, each registered through Swift's generic metadata cache, whose
 * allocating owner is the only requester that consults this provider; witness
 * and auxiliary entries, answered by the provider directly, are never
 * published then (src/swmd_admit.h). An entry never replaces an object
 * already canonical: a value is cleared only before anyone could get it.
 * Version 3 adds `miss`: the cache's generic metadata lookup calls it on the
 * allocating owner of a key Swift is about to build, after every map missed;
 * libhao answers there from the app's records, deciding each key once
 * (src/swmd_admit.h, "At first request"). A Swift cache hit never reaches it.
 * The producer and loader independently validate extents and ABI identities. */
#ifndef HAO_SWMD_PROVIDER_H
#define HAO_SWMD_PROVIDER_H
#include <stddef.h>
#include <stdint.h>
#define HAO_SWMD_PROVIDER_MAGIC UINT64_C(0x315056444d535748)
#define HAO_SWMD_PROVIDER_VERSION 3u      /* the version a cache build writes */
#define HAO_SWMD_PROVIDER_V1_SIZE 24u      /* version 1: no region fields; still read */
#define HAO_SWMD_PROVIDER_V2_SIZE 40u      /* version 2: no miss hook; still read */
#define HAO_SWMD_REGION_MAX (64u << 20)
#define HAO_SWMD_PROVIDER_KEY_MAX 63u
#define HAO_SWMD_PROVIDER_MAP_MAX 4096u
#define HAO_SWMD_PROVIDER_ENTRY_MAX 65536u
enum { HAO_SWMD_GENERIC = 1, HAO_SWMD_WITNESS = 2, HAO_SWMD_AUXILIARY = 3 };
typedef struct {
    uintptr_t constructor;
    const uintptr_t *arguments;
    const void *value;
    uint32_t family, count, types, reserved;
} hao_swmd_provider_entry;
typedef struct hao_swmd_provider_map {
    const struct hao_swmd_provider_map *next;
    const hao_swmd_provider_entry *entries;
    size_t count;
} hao_swmd_provider_map;
/* The generic family's answer at first request: DESCRIPTOR and ARGUMENTS as
 * Swift's generic cache passes them (witness arguments as tables). Returns the
 * record's object, which the caller (the key's allocating owner) makes
 * canonical, or 0: Swift constructs the type as usual. */
typedef const void *hao_swmd_miss_fn(const void *descriptor, const void *const *arguments);
typedef struct {
    uint64_t magic;
    uint32_t version, size;
    const hao_swmd_provider_map *head; /* accessed only with atomic operations */
    /* Version 2 and 3 (size 40, 48): the cache family's guest-record region,
     * from the start of the cache's main mapping, 16-byte aligned; 0 and 0
     * when the family has none. Never read from a version 1 header: the bytes
     * after its 24 belong to something else. */
    uint64_t region_offset, region_size;
    /* Version 3 only (size 48): 0 in the cache file; libhao stores it once
     * (release) before the main image runs and never clears it. */
    hao_swmd_miss_fn *miss;
} hao_swmd_provider;
/* The header is version 1 (24 bytes), 2 (40) or 3 (48) and nothing else; the
 * region fields of a version 2 or 3 header are consistent. */
int hao_swmd_provider_valid(const hao_swmd_provider *);
/* All memory reachable from a published map lives for the process lifetime.
 * Query does no allocation, locking, symbol lookup or guest execution. */
const void *hao_swmd_provider_find(const hao_swmd_provider *, unsigned family,
                                 uintptr_t constructor, size_t count,
                                 const uintptr_t *arguments);
/* The cache's generic lookup after every map missed: the version 3 hook's
 * answer, or 0 (older header, or no hook stored). One acquire load when no
 * hook is stored. */
const void *hao_swmd_provider_miss(const hao_swmd_provider *, const void *descriptor,
                                   const void *const *arguments);
#endif
