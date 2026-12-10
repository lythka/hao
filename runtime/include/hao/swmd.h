/* Prebuilt Swift metadata: the common header and identity of a graph entry
 * (hao/swmd_graph.h), carried in the cache family's guest region
 * (hao/swmd_region.h). Trusted ownership and a matching identity are required
 * in addition to format validation. */
#ifndef HAO_SWMD_H
#define HAO_SWMD_H
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#define HAO_SWMD_MAGIC "HAOSWMD"
/* Guest and generator identify exactly the code used by the offline builder.
 * Native cache and Swift UUIDs bind the private metadata layout and witnesses;
 * a region entry leaves them zero (the family that holds it binds the cache). */
typedef struct {
    uint8_t guest[16], generator[16], cache[16], swift[16], cdhash[20];
    uint32_t hash_type;
} hao_swmd_identity;
typedef struct {
    char magic[8];
    uint32_t version, header_size;
    hao_swmd_identity identity;
    uint32_t records, reserved;
    uint64_t file_size, payload_hash;
} hao_swmd_header;
/* Swift's Optional descriptor and pattern as this runtime was built against. */
bool hao_swmd_optional_abi(const uint32_t descriptor[11], uint32_t pattern_flags);
uint64_t hao_swmd_hash(const void *, size_t);
#endif
