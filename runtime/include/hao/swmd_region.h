/* The guest-record region of a shared-cache family: a read-only area holding
 * one graph v2 entry per app, indexed by the app's identity. The entries'
 * generator, cache and Swift UUIDs are zero:
 * being inside the family binds them. Every integer is little-endian; offsets
 * are from the region's first byte. */
#ifndef HAO_SWMD_REGION_H
#define HAO_SWMD_REGION_H
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#define HAO_SWMD_REGION_MAGIC "HAOSWRG"
#define HAO_SWMD_REGION_VERSION 1u
#define HAO_SWMD_REGION_RECORD_VERSION 2u   /* graph v2, include/hao/swmd_graph.h */
/* A region holding parameter-pack records (graph v3) says 3; one without says 2. */
#define HAO_SWMD_REGION_RECORD_VERSION_PACKS 3u
#define HAO_SWMD_REGION_LAYOUT 1u
#define HAO_SWMD_REGION_ENTRY_MAX (16u << 20)

typedef struct {
    char magic[8];
    uint32_t version, record_version, header_size, layout, images, entries;
    uint64_t images_offset, index_offset, size, hash;   /* hash: FNV-1a 64 of header (this field 0), images and index */
} hao_swmd_region_header;

typedef struct {
    uint8_t guest[16], cdhash[20];
    uint32_t hash_type, guests, reserved;               /* guests, reserved: 0 in region version 1 */
    uint64_t offset, size, hash;                        /* hash: FNV-1a 64 of the entry */
} hao_swmd_region_index;

_Static_assert(sizeof(hao_swmd_region_header) == 64, "region header layout");
_Static_assert(sizeof(hao_swmd_region_index) == 72, "region index layout");

/* The region as its own file (guest records outside the cryptex): this
 * 32-byte header binds it to one cache UUID, the region follows. */
#define HAO_SWMD_REGION_FILE_MAGIC "HAOREGF"
typedef struct {
    char magic[8];
    uint32_t version, header_size;                      /* 1, 32 */
    uint8_t cache[16];
} hao_swmd_region_file_header;
_Static_assert(sizeof(hao_swmd_region_file_header) == 32, "region file header layout");

/* The region inside a region file for the cache CACHE, or NULL; *SIZE is
 * the region's size. The region still needs hao_swmd_region_check. */
const void *hao_swmd_region_file(const void *file, size_t size, const uint8_t cache[16], size_t *region_size);

/* FNV-1a 64: a corruption check, not a cryptographic one. */
uint64_t hao_swmd_region_hash(const void *, size_t);

/* The header, image table and index are well formed and match the region
 * hash; every index row is sorted, unique, aligned, in bounds and does not
 * overlap. Entry bytes are checked by hao_swmd_region_find. */
bool hao_swmd_region_check(const void *region, size_t size);

/* Every native image the region names is loaded with that UUID. */
bool hao_swmd_region_images(const void *region, bool (*loaded)(const uint8_t uuid[16], void *), void *ctx);

/* The entry for this app identity, its hash checked, or NULL (no entry, or a
 * damaged one). The region must have passed hao_swmd_region_check. */
const void *hao_swmd_region_find(const void *region, const uint8_t guest[16], const uint8_t cdhash[20],
                                 uint32_t hash_type, size_t *entry_size);
#endif
