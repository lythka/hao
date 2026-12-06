#include "hao/swmd.h"
#include <string.h>

_Static_assert(sizeof(hao_swmd_identity) == 88, "swmd identity layout");
_Static_assert(sizeof(hao_swmd_header) == 128, "swmd header layout");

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
