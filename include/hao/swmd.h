/* Persistent Swift metadata, version 1: complete Optional value records only.
 * This is a data artifact, not a list of accessor calls. All pointers are
 * image-relative offsets or earlier-record dependencies. Trusted ownership
 * and a matching identity are required in addition to format validation. */
#ifndef HAO_SWMD_H
#define HAO_SWMD_H
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#define HAO_SWMD_MAGIC "HAOSWMD"
#define HAO_SWMD_VERSION 1
#define HAO_SWMD_MAX_RECORDS 512
/* Guest and generator identify exactly the code used by the offline builder.
 * Native cache and Swift UUIDs bind the private metadata layout and witnesses. */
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
enum { HAO_SWMD_GUEST = 1, HAO_SWMD_SWIFT = 2, HAO_SWMD_RECORD = 3 };
typedef struct {
    uint32_t argument_kind, argument_record;
    uint64_t argument_offset;
    /* Full metadata: VWT slot, kind, descriptor, argument, trailing flags.
     * VWT and argument slots are zero. Descriptor is a libswiftCore offset. */
    uint64_t metadata[5];
    /* Function slots 0..7 and 11..13 are libswiftCore offsets.
     * Slots 8..10 are size, stride, flags/extra-inhabitant count. */
    uint64_t witnesses[14];
} hao_swmd_record;
typedef struct {
    const hao_swmd_header *header;
    const hao_swmd_record *records;
} hao_swmd_view;
/* Pure structural validation; does not dereference relocated pointers. */
/* Supported Optional descriptor shape; notably no metadata[-2] layout string. */
/* Complete, copyable, bitwise-takable POD layout; unknown semantic flags refuse. */
bool hao_swmd_pod_layout(uint64_t size, uint64_t stride, uint64_t flags, bool is_enum);
bool hao_swmd_optional_abi(const uint32_t descriptor[11], uint32_t pattern_flags);
uint64_t hao_swmd_hash(const void *, size_t);
bool hao_swmd_validate(const void *, size_t, const hao_swmd_identity *, hao_swmd_view *);
#endif
