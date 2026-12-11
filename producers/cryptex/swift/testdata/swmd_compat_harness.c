/* Wire-compatibility verifier for the shared cryptex/swift/hao/swmd_*.h ABI
 * against pinned prior-release 26B131 binary region fixtures and provider
 * headers (v1/v2/v3), verifying both valid reads and reject-and-regenerate
 * paths on incompatible or corrupted inputs. */
#include "hao/swmd.h"
#include "hao/swmd_graph.h"
#include "hao/swmd_provider.h"
#include "hao/swmd_region.h"

#include <assert.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static uint8_t *read_all(const char *path, size_t *out_len)
{
    FILE *f = fopen(path, "rb");
    if (!f) return NULL;
    if (fseek(f, 0, SEEK_END) != 0) { fclose(f); return NULL; }
    long n = ftell(f);
    if (n <= 0 || fseek(f, 0, SEEK_SET) != 0) { fclose(f); return NULL; }
    uint8_t *buf = NULL;
    if (posix_memalign((void **)&buf, 16, (size_t)n) != 0) { fclose(f); return NULL; }
    if (fread(buf, 1, (size_t)n, f) != (size_t)n) { free(buf); fclose(f); return NULL; }
    fclose(f);
    *out_len = (size_t)n;
    return buf;
}

static bool always_loaded(const uint8_t uuid[16], void *ctx)
{
    (void)uuid;
    (*(unsigned *)ctx)++;
    return true;
}

int main(int argc, char **argv)
{
    if (argc != 2) {
        fprintf(stderr, "usage: %s FIXTURE.region\n", argv[0]);
        return 2;
    }

    size_t file_size = 0;
    uint8_t *buf = read_all(argv[1], &file_size);
    assert(buf != NULL && file_size > sizeof(hao_swmd_region_file_header));

    const uint8_t cache_uuid[16] = {
        0xe3, 0xe1, 0xe2, 0xc9, 0xba, 0xab, 0x33, 0xfc,
        0xb3, 0x8e, 0xdf, 0x50, 0xd1, 0x1a, 0x34, 0xa2,
    };
    const uint8_t wrong_cache[16] = { 0xff };
    const uint8_t guest_uuid[16] = {
        0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18,
        0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f, 0x20,
    };
    const uint8_t cdhash[20] = {
        0xa1, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7, 0xa8, 0xa9, 0xaa,
        0xab, 0xac, 0xad, 0xae, 0xaf, 0xb0, 0xb1, 0xb2, 0xb3, 0xb4,
    };

    /* 1. Valid prior-release 26B131 fixture reads cleanly through region + graph validators. */
    size_t region_size = 0;
    const void *region = hao_swmd_region_file(buf, file_size, cache_uuid, &region_size);
    assert(region != NULL && region_size == file_size - sizeof(hao_swmd_region_file_header));
    assert(hao_swmd_region_check(region, region_size));

    unsigned loaded_images = 0;
    assert(hao_swmd_region_images(region, always_loaded, &loaded_images));
    assert(loaded_images == 1);

    size_t entry_size = 0;
    const void *entry = hao_swmd_region_find(region, guest_uuid, cdhash, 2, &entry_size);
    assert(entry != NULL && entry_size >= sizeof(hao_swmd_graph_header));

    hao_swmd_identity ident;
    memset(&ident, 0, sizeof ident);
    memcpy(ident.guest, guest_uuid, 16);
    memcpy(ident.cdhash, cdhash, 20);
    ident.hash_type = 2;

    hao_swmd_graph_view view;
    assert(hao_swmd_graph_validate_entry(entry, entry_size, &ident, &view));
    assert(hao_swmd_graph_validate_hashed_entry(entry, entry_size, &ident, &view));
    assert(view.header->base.version == HAO_SWMD_GRAPH_VERSION_PACKS);
    assert(view.header->base.records == 1);
    assert(view.header->images == 1);

    /* 2. Reject-and-regenerate checks: wrong cache UUID, bad file version, corrupted region/entry. */
    assert(hao_swmd_region_file(buf, file_size, wrong_cache, &region_size) == NULL);

    uint8_t *mut = NULL;
    assert(posix_memalign((void **)&mut, 16, file_size) == 0);

    /* Wrong file version */
    memcpy(mut, buf, file_size);
    ((hao_swmd_region_file_header *)mut)->version = 2;
    assert(hao_swmd_region_file(mut, file_size, cache_uuid, &region_size) == NULL);

    /* Corrupted region hash */
    memcpy(mut, buf, file_size);
    ((hao_swmd_region_header *)(mut + sizeof(hao_swmd_region_file_header)))->hash ^= 1;
    assert(!hao_swmd_region_check(mut + sizeof(hao_swmd_region_file_header), region_size));

    /* Unknown future record_version */
    memcpy(mut, buf, file_size);
    hao_swmd_region_header *rh = (hao_swmd_region_header *)(mut + sizeof(hao_swmd_region_file_header));
    rh->record_version = 99;
    rh->hash = 0;
    uint64_t hdr_end = (rh->index_offset + 72ull * rh->entries + 15) & ~15ull;
    rh->hash = hao_swmd_region_hash(rh, (size_t)hdr_end);
    assert(!hao_swmd_region_check(rh, region_size));

    /* Corrupted entry byte rejected by region_find (entry FNV-1a mismatch) */
    memcpy(mut, buf, file_size);
    size_t entry_rel = (size_t)((const uint8_t *)entry - (const uint8_t *)region);
    mut[sizeof(hao_swmd_region_file_header) + entry_rel + entry_size - 1] ^= 0xff;
    assert(hao_swmd_region_find(mut + sizeof(hao_swmd_region_file_header), guest_uuid, cdhash, 2, &entry_size) == NULL);

    /* 3. Provider header wire compatibility: v1 (24B), v2 (40B), v3 (48B) accepted; unknown rejected. */
    hao_swmd_provider p = {0};
    p.magic = HAO_SWMD_PROVIDER_MAGIC;
    p.version = 1; p.size = HAO_SWMD_PROVIDER_V1_SIZE;
    assert(hao_swmd_provider_valid(&p));
    p.version = 2; p.size = HAO_SWMD_PROVIDER_V2_SIZE; p.region_offset = 0x1000; p.region_size = region_size;
    assert(hao_swmd_provider_valid(&p));
    p.version = 3; p.size = sizeof(hao_swmd_provider);
    assert(hao_swmd_provider_valid(&p));

    /* Bad provider version, size, or misaligned region offset rejected */
    p.version = 4;
    assert(!hao_swmd_provider_valid(&p));
    p.version = 3; p.size = 40;
    assert(!hao_swmd_provider_valid(&p));
    p.size = sizeof(hao_swmd_provider); p.region_offset = 0x1008;
    assert(!hao_swmd_provider_valid(&p));

    free(mut);
    free(buf);
    puts("swmd-compat: ok");
    return 0;
}
