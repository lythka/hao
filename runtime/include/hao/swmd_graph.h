/* Version 2: the deployed producer's complete dependency objects, carried as
 * one entry per app in the cache family's guest region (hao/swmd_region.h).
 * Data only; all offsets refer to the payload, an identified image or a
 * described object. */
#ifndef HAO_SWMD_GRAPH_H
#define HAO_SWMD_GRAPH_H
#include "hao/swmd.h"
#include "hao/swmd_provider.h"
#define HAO_SWMD_GRAPH_VERSION 2u
/* Version 3 = version 2 plus parameter packs (docs/swift-metadata.md): object
 * family HAO_SWMD_PACK and key reference kind HAO_SWMD_REF_COUNT. A producer
 * writes 3 only for an entry holding a pack; readers accept both. */
#define HAO_SWMD_GRAPH_VERSION_PACKS 3u
#define HAO_SWMD_PACK_MAX 63u
/* A metadata or witness-table pack: key = [the allocator (a cache reference to
 * swift_allocateMetadataPack or swift_allocateWitnessTablePack, executable),
 * the elements]; data = [element count][elements], each element word relocated
 * like its key word; address point 0. Never answered by the provider: its
 * value is the pointer the allocator returns (Swift's uniqued pack). */
enum { HAO_SWMD_PACK = 4 };
#define HAO_SWMD_GRAPH_MAX_OBJECTS 32768u
#define HAO_SWMD_GRAPH_MAX_BYTES (16u * 1024u * 1024u)
enum {
    HAO_SWMD_REF_NATIVE = 1, HAO_SWMD_REF_GUEST, HAO_SWMD_REF_OBJECT,
    HAO_SWMD_REF_LOCAL, HAO_SWMD_REF_CACHE, HAO_SWMD_REF_BRIDGE32,
    HAO_SWMD_REF_BRIDGE64, HAO_SWMD_REF_SCALAR,
    HAO_SWMD_REF_COUNT      /* version 3, keys only: a shape-class length, the literal word in offset */
};
typedef struct { uint32_t kind, index; uint64_t offset, target; } hao_swmd_graph_ref;
typedef struct { uint8_t uuid[16]; } hao_swmd_graph_image;
/* Entry features (the header word after `relocations`, required 0 by runtimes
 * that predate it: an entry using one is refused there as a whole, and the app
 * keeps ordinary construction). A runtime refuses an entry with a bit it does
 * not know. CLASSES: generic class instantiations may appear as GENERIC objects
 * (src/swmd_class.h); without it a class constructor refuses the entry. */
#define HAO_SWMD_GRAPH_CLASSES 1u
/* WITNESS_PACKS (version 3 entries): a witness object may name witness-table
 * packs, in the conditional slots its conformance gives them (src/swmd_pack.h). */
#define HAO_SWMD_GRAPH_WITNESS_PACKS 2u
#define HAO_SWMD_GRAPH_KNOWN_FEATURES (HAO_SWMD_GRAPH_CLASSES | HAO_SWMD_GRAPH_WITNESS_PACKS)
typedef struct {
    uint32_t family, key_start, key_count, types;
    uint32_t relocation_start, relocation_count;
    uint64_t data_offset, data_size, address_point;
} hao_swmd_graph_object;
typedef struct { uint64_t offset; hao_swmd_graph_ref reference; } hao_swmd_graph_relocation;
typedef struct {
    hao_swmd_header base;
    uint32_t images, keys, relocations, features;   /* HAO_SWMD_GRAPH_* below; 0 in every entry before them */
    uint64_t provider_offset;
    uint64_t images_offset, objects_offset, keys_offset, relocations_offset, data_offset;
} hao_swmd_graph_header;
typedef struct {
    const hao_swmd_graph_header *header;
    const hao_swmd_graph_image *images;
    const hao_swmd_graph_object *objects;
    const hao_swmd_graph_ref *keys;
    const hao_swmd_graph_relocation *relocations;
    const uint8_t *data;
    size_t data_size;
} hao_swmd_graph_view;
/* A region entry: provider offset 0; IDENTITY's generator, cache and Swift UUIDs
 * must be zero (the entry is bound by the cache family that holds it). */
bool hao_swmd_graph_validate_entry(const void *, size_t, const hao_swmd_identity *, hao_swmd_graph_view *);
/* The same checks for an entry whose bytes the caller already checked
 * against a hash covering all of them (the region index row's entry hash,
 * hao_swmd_region_find): the payload hash is not computed a second time. */
bool hao_swmd_graph_validate_hashed_entry(const void *, size_t, const hao_swmd_identity *, hao_swmd_graph_view *);
#endif
