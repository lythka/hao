/* Guest-record region reader (src/bridge/swift/swmd_region.c): a well-formed region is
 * accepted and each app finds its own entry; every malformed field refuses.
 * With a path argument, also checks a region file another writer made (the
 * cache producer's guest_region.py) and prints its entry count. */
#include "hao/swmd_region.h"
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static _Alignas(16) uint8_t region[4096];
static size_t region_size;

/* Two entries (apps A and B) and two native images. */
static void build(void)
{
    memset(region, 0, sizeof region);
    hao_swmd_region_header *h = (void *)region;
    memcpy(h->magic, HAO_SWMD_REGION_MAGIC, 8);
    h->version = 1; h->record_version = 2; h->header_size = 64; h->layout = 1;
    h->images = 2; h->entries = 2;
    h->images_offset = 64; h->index_offset = 96;
    memset(region + 64, 0x01, 16); memset(region + 80, 0x02, 16);
    hao_swmd_region_index *rows = (void *)(region + 96);
    uint64_t at = 96 + 2 * 72;                               /* 240: already 16-aligned */
    for (unsigned i = 0; i < 2; i++) {
        memset(rows[i].guest, i ? 0xbb : 0xaa, 16);
        memset(rows[i].cdhash, 0x11, 20);
        rows[i].hash_type = 2;
        rows[i].offset = at; rows[i].size = 40 + 32 * i;
        memset(region + at, 0xc0 + i, rows[i].size);
        rows[i].hash = hao_swmd_region_hash(region + at, rows[i].size);
        at += (rows[i].size + 15) & ~15ull;
    }
    region_size = at; h->size = at;
    h->hash = 0;
    h->hash = hao_swmd_region_hash(region, 240);
}
static void rehash(void)
{
    hao_swmd_region_header *h = (void *)region;
    h->hash = 0;
    uint64_t end = (h->index_offset + 72ull * h->entries + 15) & ~15ull;
    h->hash = hao_swmd_region_hash(region, end <= sizeof region ? end : sizeof region);
}
static bool all_loaded(const uint8_t uuid[16], void *ctx) { (void)uuid; (void)ctx; return true; }
static bool missing_second(const uint8_t uuid[16], void *ctx) { (void)ctx; return uuid[0] != 0x02; }

int main(int argc, char **argv)
{
    uint8_t a[16], b[16], c[16], cd[20];
    memset(a, 0xaa, 16); memset(b, 0xbb, 16); memset(c, 0xcc, 16); memset(cd, 0x11, 20);
    size_t n = 0;
    build();
    assert(hao_swmd_region_check(region, region_size));
    assert(hao_swmd_region_images(region, all_loaded, NULL) && !hao_swmd_region_images(region, missing_second, NULL));
    const uint8_t *e = hao_swmd_region_find(region, a, cd, 2, &n);
    assert(e && n == 40 && e[0] == 0xc0);
    e = hao_swmd_region_find(region, b, cd, 2, &n);
    assert(e && n == 72 && e[71] == 0xc1);
    assert(!hao_swmd_region_find(region, c, cd, 2, &n) && !hao_swmd_region_find(region, a, cd, 1, &n));

    hao_swmd_region_header *h = (void *)region;
    hao_swmd_region_index *rows = (void *)(region + 96);
    /* Each malformed field refuses the whole region. */
#define REFUSE(edit, again) do { build(); edit; if (again) rehash(); assert(!hao_swmd_region_check(region, region_size)); } while (0)
    REFUSE(h->magic[0] = 'X', 1);
    REFUSE(h->version = 2, 1);
    REFUSE(h->record_version = 4, 1);
    REFUSE(h->record_version = 1, 1);
    /* Version 3: a region holding parameter-pack records (graph v3). */
    build(); h->record_version = 3; rehash(); assert(hao_swmd_region_check(region, region_size));
    REFUSE(h->layout = 2, 1);
    REFUSE(h->size += 16, 1);                                  /* size differs from the area given */
    REFUSE(h->hash ^= 1, 0);
    REFUSE(region[64] = 0x03, 1);                              /* images out of order */
    REFUSE(memcpy(region + 80, region + 64, 16), 1);           /* duplicate image */
    REFUSE(h->index_offset = 88, 1);                           /* index overlaps images, unaligned */
    REFUSE(h->entries = 60, 1);                                /* index past the region */
    REFUSE((rows[1].guest[0] = 0x00), 1);                      /* index out of order */
    REFUSE(rows[0].guests = 1, 1);
    REFUSE(rows[0].reserved = 1, 1);
    REFUSE(rows[1].offset += 8, 1);                            /* unaligned entry */
    REFUSE(rows[1].offset = rows[0].offset, 1);                /* overlapping entries */
    REFUSE(rows[1].size = region_size, 1);                     /* entry past the region */
    REFUSE(rows[0].offset = 128, 1);                           /* entry inside the index */
    assert(!hao_swmd_region_check(region + 8, region_size - 8));   /* not where the header is */
    /* Header values that would wrap a bounds sum (review of fe686802): the
     * index offset UINT64_MAX-63 with one row names the 64 bytes before the
     * region, where a plausible row is placed (as a neighbouring allocation
     * could hold). The hash is set the way an unchecked sum computes its
     * extent, so only the bounds checks can refuse. */
    {
        static _Alignas(16) uint8_t area[64 + 160];
        uint8_t *r0 = area + 64;
        memset(area, 0, sizeof area);
        /* The stray row is 72 bytes, 64 before the region: its hash field is
         * the region's magic, written after it (the check reads no row hash). */
        hao_swmd_region_index *stray = (void *)area;          /* region - 64 */
        memset(stray->guest, 0xaa, 16); memset(stray->cdhash, 0x11, 20); stray->hash_type = 2;
        stray->offset = 128; stray->size = 16;
        hao_swmd_region_header *w = (void *)r0;
        memcpy(w->magic, HAO_SWMD_REGION_MAGIC, 8);
        w->version = 1; w->record_version = 2; w->header_size = 64; w->layout = 1;
        w->images = 0; w->entries = 1; w->images_offset = 64; w->index_offset = UINT64_MAX - 63; w->size = 144;
        uint64_t wrapped = ((w->index_offset + 72ull * w->entries) + 15) & ~15ull;   /* 16: wrapped */
        hao_swmd_region_header copy = *w;
        copy.hash = 0;
        uint64_t hash = 14695981039346656037ull;
        for (uint64_t k = 0; k < wrapped; k++) hash = (hash ^ ((const uint8_t *)&copy)[k]) * 1099511628211ull;
        w->hash = hash;
        assert(!hao_swmd_region_check(r0, 144));
    }
    REFUSE(h->images = UINT32_MAX, 1);
    REFUSE(h->entries = UINT32_MAX, 1);
    REFUSE(h->index_offset = UINT64_MAX & ~15ull, 1);
    REFUSE((rows[1].offset = UINT64_MAX & ~15ull), 1);
    REFUSE((rows[1].size = UINT64_MAX), 1);
    {   /* Over 64 MiB: refused before anything past the header is read. */
        size_t big = (64u << 20) + 16;
        uint8_t *large = aligned_alloc(16, big);
        assert(large);
        build(); memcpy(large, region, region_size);
        ((hao_swmd_region_header *)large)->size = big;
        assert(!hao_swmd_region_check(large, big));
        free(large);
    }
    /* A damaged entry is not returned; the region and other entries stay usable. */
    build(); region[rows[0].offset] ^= 1;
    assert(hao_swmd_region_check(region, region_size) && !hao_swmd_region_find(region, a, cd, 2, &n));
    assert(hao_swmd_region_find(region, b, cd, 2, &n));
    /* An empty region: nothing to find. */
    build(); h->entries = 0; h->images = 0; h->index_offset = 64; region_size = 64; h->size = 64; rehash();
    assert(hao_swmd_region_check(region, 64) && !hao_swmd_region_find(region, a, cd, 2, &n));

    if (argc > 1) {
        FILE *f = fopen(argv[1], "rb");
        assert(f);
        static _Alignas(16) uint8_t other[1 << 22];
        size_t size = fread(other, 1, sizeof other, f);
        fclose(f);
        assert(hao_swmd_region_check(other, size));
        const hao_swmd_region_header *o = (const void *)other;
        const hao_swmd_region_index *r = (const void *)(other + o->index_offset);
        for (uint32_t i = 0; i < o->entries; i++)
            assert(hao_swmd_region_find(other, r[i].guest, r[i].cdhash, r[i].hash_type, &n) && n == r[i].size);
        printf("swmd_region: %s: %u entries, %u images accepted\n", argv[1], o->entries, o->images);
    }
    {   /* The region file: bound to one cache. */
        static _Alignas(16) uint8_t file[32 + sizeof region];
        build();
        hao_swmd_region_file_header fh = {.version = 1, .header_size = 32};
        memcpy(fh.magic, HAO_SWMD_REGION_FILE_MAGIC, 8);
        memset(fh.cache, 0x5c, 16);
        memcpy(file, &fh, 32); memcpy(file + 32, region, region_size);
        uint8_t mine[16], other[16];
        memset(mine, 0x5c, 16); memset(other, 0x5d, 16);
        size_t rs = 0;
        const void *r = hao_swmd_region_file(file, 32 + region_size, mine, &rs);
        assert(r == file + 32 && rs == region_size && hao_swmd_region_check(r, rs));
        assert(!hao_swmd_region_file(file, 32 + region_size, other, &rs));          /* another cache's */
        file[0] = 'X';
        assert(!hao_swmd_region_file(file, 32 + region_size, mine, &rs));
        assert(!hao_swmd_region_file(file, 31, mine, &rs));
    }
    puts("swmd_region: header, image table, index order, entry bounds/overlap/hash and app lookup checked; region file bound to its cache");
    return 0;
}
