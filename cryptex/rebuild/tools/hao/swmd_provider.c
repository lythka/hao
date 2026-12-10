/* Vendored from hao-runtime src/swmd_provider.c (d35ebdd1); keep byte-identical apart from this line. */
#include "hao/swmd_provider.h"

int hao_swmd_provider_valid(const hao_swmd_provider *provider)
{
    if (!provider || provider->magic != HAO_SWMD_PROVIDER_MAGIC) return 0;
    if (provider->version == 1) return provider->size == HAO_SWMD_PROVIDER_V1_SIZE;
    if (provider->version == 2 ? provider->size != HAO_SWMD_PROVIDER_V2_SIZE :
        provider->version != HAO_SWMD_PROVIDER_VERSION || provider->size != sizeof *provider) return 0;
    return (provider->region_offset == 0) == (provider->region_size == 0) && provider->region_offset % 16 == 0 &&
           provider->region_size <= HAO_SWMD_REGION_MAX;
}

const void *hao_swmd_provider_find(const hao_swmd_provider *provider, unsigned family,
                                 uintptr_t constructor, size_t count, const uintptr_t *arguments)
{
    if (!hao_swmd_provider_valid(provider) || family < HAO_SWMD_GENERIC || family > HAO_SWMD_AUXILIARY || !constructor ||
        (family != HAO_SWMD_GENERIC && count > HAO_SWMD_PROVIDER_KEY_MAX)) return 0;
    const hao_swmd_provider_map *map = __atomic_load_n(&provider->head, __ATOMIC_ACQUIRE);
    unsigned maps = 0;
    for (; map && maps++ < HAO_SWMD_PROVIDER_MAP_MAX; map = map->next) {
        if (!map->entries || map->count > HAO_SWMD_PROVIDER_ENTRY_MAX) return 0;
        size_t lo = 0, hi = map->count;
        while (lo < hi) {
            size_t mid = lo + (hi - lo) / 2;
            if (map->entries[mid].constructor < constructor) lo = mid + 1;
            else hi = mid;
        }
        for (; lo < map->count && map->entries[lo].constructor == constructor; lo++) {
            const hao_swmd_provider_entry *entry = &map->entries[lo];
            if (entry->family != family || entry->reserved || entry->count > HAO_SWMD_PROVIDER_KEY_MAX ||
                entry->types > entry->count ||
                (family != HAO_SWMD_GENERIC && entry->count != count)) continue;
            const void *value = __atomic_load_n(&entry->value, __ATOMIC_ACQUIRE);
            if (!value || (entry->count && (!arguments || !entry->arguments))) continue;
            size_t i = 0;
            for (; i < entry->count; i++) {
                uintptr_t value = arguments[i];
                /* Swift compares a generic witness argument by its conformance
                 * descriptor, not by the witness table allocation address. */
                if (family == HAO_SWMD_GENERIC && i >= entry->types) {
                    if (!value) break;
                    value = *(const uintptr_t *)value;
                }
                if (value != entry->arguments[i]) break;
            }
            if (i == entry->count) return value;
        }
    }
    return 0;
}

const void *hao_swmd_provider_miss(const hao_swmd_provider *provider, const void *descriptor,
                                   const void *const *arguments)
{
    if (!provider || provider->magic != HAO_SWMD_PROVIDER_MAGIC || provider->version < 3 ||
        provider->size < sizeof *provider || !descriptor) return 0;
    hao_swmd_miss_fn *miss = __atomic_load_n(&provider->miss, __ATOMIC_ACQUIRE);
    return miss ? miss(descriptor, arguments) : 0;
}
