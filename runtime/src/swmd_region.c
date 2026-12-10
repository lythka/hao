/* The guest-record region of a shared-cache family (include/hao/swmd_region.h). */
#include "hao/swmd_region.h"
#include "hao/swmd_provider.h"   /* HAO_SWMD_REGION_MAX */
#include <string.h>

uint64_t hao_swmd_region_hash(const void *data, size_t size)
{
    const unsigned char *p = data;
    uint64_t hash = 14695981039346656037ull;
    for (size_t i = 0; i < size; i++) hash = (hash ^ p[i]) * 1099511628211ull;
    return hash;
}

static uint64_t align16(uint64_t value) { return (value + 15) & ~(uint64_t)15; }

static int compare_key(const hao_swmd_region_index *row, const uint8_t guest[16], const uint8_t cdhash[20],
                       uint32_t hash_type)
{
    int c = memcmp(row->guest, guest, 16);
    if (!c) c = memcmp(row->cdhash, cdhash, 20);
    if (!c) c = row->hash_type < hash_type ? -1 : row->hash_type > hash_type;
    return c;
}

bool hao_swmd_region_check(const void *region, size_t size)
{
    const hao_swmd_region_header *h = region;
    /* Every bound below is checked by subtraction from a size already known
     * to be at most 64 MiB, before any sum or pointer is formed, so no
     * header value can wrap a sum around (review of fe686802). */
    if (!region || size < sizeof *h || size > HAO_SWMD_REGION_MAX || (uintptr_t)region % 8) return false;
    if (memcmp(h->magic, HAO_SWMD_REGION_MAGIC, 8) || h->version != HAO_SWMD_REGION_VERSION ||
        (h->record_version != HAO_SWMD_REGION_RECORD_VERSION && h->record_version != HAO_SWMD_REGION_RECORD_VERSION_PACKS) || h->header_size != sizeof *h ||
        h->layout != HAO_SWMD_REGION_LAYOUT || h->size != size || h->images_offset != sizeof *h)
        return false;
    if (h->images > (size - sizeof *h) / 16) return false;
    uint64_t images_end = sizeof *h + 16ull * h->images;                   /* <= size */
    if (h->index_offset > size || h->index_offset < images_end || h->index_offset % 16) return false;
    if (h->entries > (size - h->index_offset) / sizeof(hao_swmd_region_index)) return false;
    uint64_t index_end = h->index_offset + (uint64_t)sizeof(hao_swmd_region_index) * h->entries;   /* <= size */
    uint64_t start = align16(index_end);                                     /* <= 64 MiB + 15 */
    if (start > size) return false;
    /* The region hash covers the header (hash field as zero), images and index. */
    hao_swmd_region_header copy = *h;
    copy.hash = 0;
    uint64_t hash = 14695981039346656037ull;
    const unsigned char *bytes = region;
    for (uint64_t i = 0; i < start; i++) {
        unsigned char b = i < sizeof copy ? ((const unsigned char *)&copy)[i] : bytes[i];
        hash = (hash ^ b) * 1099511628211ull;
    }
    if (hash != h->hash) return false;
    const uint8_t *images = bytes + h->images_offset;
    for (uint32_t i = 1; i < h->images; i++)
        if (memcmp(images + 16 * (i - 1), images + 16 * i, 16) >= 0) return false;
    const hao_swmd_region_index *rows = (const void *)(bytes + h->index_offset);
    uint64_t end = start;
    for (uint32_t i = 0; i < h->entries; i++) {
        const hao_swmd_region_index *r = &rows[i];
        if (i && compare_key(&rows[i - 1], r->guest, r->cdhash, r->hash_type) >= 0) return false;
        if (r->guests || r->reserved || r->offset % 16 || r->offset < end || r->size > HAO_SWMD_REGION_ENTRY_MAX ||
            r->offset > size || r->size > size - r->offset) return false;
        end = r->offset + r->size;
    }
    return true;
}

bool hao_swmd_region_images(const void *region, bool (*loaded)(const uint8_t uuid[16], void *), void *ctx)
{
    const hao_swmd_region_header *h = region;
    const uint8_t *images = (const uint8_t *)region + h->images_offset;
    for (uint32_t i = 0; i < h->images; i++)
        if (!loaded(images + 16 * i, ctx)) return false;
    return true;
}

const void *hao_swmd_region_find(const void *region, const uint8_t guest[16], const uint8_t cdhash[20],
                                 uint32_t hash_type, size_t *entry_size)
{
    const hao_swmd_region_header *h = region;
    const hao_swmd_region_index *rows = (const void *)((const uint8_t *)region + h->index_offset);
    size_t lo = 0, hi = h->entries;
    while (lo < hi) {
        size_t mid = lo + (hi - lo) / 2;
        int c = compare_key(&rows[mid], guest, cdhash, hash_type);
        if (!c) {
            const uint8_t *entry = (const uint8_t *)region + rows[mid].offset;
            if (hao_swmd_region_hash(entry, rows[mid].size) != rows[mid].hash) return NULL;
            *entry_size = rows[mid].size;
            return entry;
        }
        if (c < 0) lo = mid + 1;
        else hi = mid;
    }
    return NULL;
}

const void *hao_swmd_region_file(const void *file, size_t size, const uint8_t cache[16], size_t *region_size)
{
    const hao_swmd_region_file_header *h = file;
    static const uint8_t zero[16];
    if (!file || size < sizeof *h || (uintptr_t)file % 8 || memcmp(h->magic, HAO_SWMD_REGION_FILE_MAGIC, 8) ||
        h->version != 1 || h->header_size != sizeof *h || !memcmp(h->cache, zero, 16) || memcmp(h->cache, cache, 16))
        return NULL;
    *region_size = size - sizeof *h;
    return (const uint8_t *)file + sizeof *h;
}
