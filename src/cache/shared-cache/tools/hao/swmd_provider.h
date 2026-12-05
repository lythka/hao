/* Vendored from hao-runtime include/hao/swmd_provider.h (0987deee): the runtime's guest-key provider ABI. */
/* Immutable app-relative metadata maps shared with the cache lookup provider.
 * Publication happens before the guest image is registered with Swift. Entries
 * must have a key depending on that image; later replacement is forbidden.
 * The producer and loader independently validate extents and ABI identities. */
#ifndef HAO_SWMD_PROVIDER_H
#define HAO_SWMD_PROVIDER_H
#include <stddef.h>
#include <stdint.h>
#define HAO_SWMD_PROVIDER_MAGIC UINT64_C(0x315056444d535748)
#define HAO_SWMD_PROVIDER_VERSION 1u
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
typedef struct {
    uint64_t magic;
    uint32_t version, size;
    const hao_swmd_provider_map *head; /* accessed only with atomic operations */
} hao_swmd_provider;
/* All memory reachable from a published map lives for the process lifetime.
 * Query does no allocation, locking, symbol lookup or guest execution. */
const void *hao_swmd_provider_find(const hao_swmd_provider *, unsigned family,
                                 uintptr_t constructor, size_t count,
                                 const uintptr_t *arguments);
#endif
