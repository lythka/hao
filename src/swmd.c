#include "hao/swmd.h"
#include <string.h>

_Static_assert(sizeof(hao_swmd_identity) == 88, "swmd identity layout");
_Static_assert(sizeof(hao_swmd_header) == 128, "swmd header layout");
_Static_assert(sizeof(hao_swmd_record) == 168, "swmd record layout");

bool hao_swmd_pod_layout(uint64_t size, uint64_t stride, uint64_t flags, bool is_enum)
{
    uint32_t low = (uint32_t)flags;
    uint32_t allowed = 0x000a00ffu | (is_enum ? 0x00200000u : 0);
    uint64_t alignment = (low & 255) + 1;
    return !(low & ~allowed) && (!is_enum || (low & 0x200000)) &&
           !(alignment & (alignment - 1)) && size && size <= (1u << 20) &&
           stride >= size && stride <= (1u << 20) && !(stride % alignment);
}

bool hao_swmd_optional_abi(const uint32_t d[11], uint32_t pattern_flags)
{
    return d && (d[0] & 0x1f) == 18 && (d[0] & 0x80) && !(d[0] & 0x100000) &&
           d[5] == 1 && d[6] == 1 && d[9] == 0x10001 && d[10] == 0x20001 &&
           pattern_flags == 0x40400003;
}

/* Corruption check only; trusted ownership and code identity remain mandatory. */
uint64_t hao_swmd_hash(const void *data, size_t size)
{
    const unsigned char *p = data;
    uint64_t hash = 14695981039346656037ull;
    for (size_t i = 0; i < size; i++) {
        unsigned char byte = i >= offsetof(hao_swmd_header, payload_hash) &&
                             i < offsetof(hao_swmd_header, payload_hash) + 8 ? 0 : p[i];
        hash = (hash ^ byte) * 1099511628211ull;
    }
    return hash;
}

bool hao_swmd_validate(const void *data, size_t size, const hao_swmd_identity *identity, hao_swmd_view *view)
{
    if (!data || !identity || !view || (uintptr_t)data % 8 || size < sizeof(hao_swmd_header)) return false;
    const hao_swmd_header *h = data;
    if (memcmp(h->magic, HAO_SWMD_MAGIC, 8) || h->version != HAO_SWMD_VERSION ||
        h->header_size != sizeof *h || h->reserved || !h->records || h->records > HAO_SWMD_MAX_RECORDS ||
        h->file_size != size || size != sizeof *h + h->records * sizeof(hao_swmd_record) ||
        memcmp(&h->identity, identity, sizeof *identity) || h->payload_hash != hao_swmd_hash(data, size)) return false;
    const hao_swmd_record *r = (const void *)(h + 1);
    for (unsigned i = 0; i < h->records; i++) {
        if (r[i].argument_kind == HAO_SWMD_RECORD) {
            if (r[i].argument_record >= i || r[i].argument_offset) return false;
        } else if ((r[i].argument_kind != HAO_SWMD_GUEST && r[i].argument_kind != HAO_SWMD_SWIFT) ||
                   r[i].argument_record || !r[i].argument_offset || r[i].argument_offset % 8) return false;
        if (r[i].metadata[0] || r[i].metadata[1] != 0x202 || !r[i].metadata[2] ||
            r[i].metadata[3] || r[i].metadata[4] != 1) return false;
        const uint64_t *v = r[i].witnesses;
        if (!hao_swmd_pod_layout(v[8], v[9], v[10], true)) return false;
        for (unsigned j = 0; j < 14; j++) if ((j < 8 || j > 10) && !v[j]) return false;
    }
    *view = (hao_swmd_view){h, r};
    return true;
}
