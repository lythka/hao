/* Parameter-pack generics in guest metadata records (graph version 3,
 * docs/swift-metadata.md, "Parameter packs").
 *
 * Swift keys a generic type with type packs by [one length word per shape
 * class][a metadata or metadata-pack pointer per key parameter][a witness table
 * or witness-table-pack pointer per key protocol requirement]; its generic
 * cache compares metadata packs by their elements and witness tables by
 * conformance. The pack word instantiated metadata holds is what
 * swift_allocateMetadataPack (swift_allocateWitnessTablePack) returns for the
 * elements: a global, never-freed table keyed by exact element pointers, the
 * pointer tagged 1 ("on heap": a lifetime, not proof of membership), its count
 * in the word before the elements. Equal cache keys may thus hold different
 * pack words (other tables of one conformance); the first requester decides.
 *
 * A record's pack is a PACK object: its value is the interner's answer for
 * exactly its elements, obtained in this process once every element is final;
 * never its storage. It carries its elements' guest-key bit (swmd_admit.h). */
#ifndef HAO_SWMD_PACK_H
#define HAO_SWMD_PACK_H
#include "hao/swmd_graph.h"
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#define HAO_SWMD_PACK_LAYOUT_MAX 16u
enum { HAO_SWMD_PACK_METADATA = 0, HAO_SWMD_PACK_WITNESS = 1 };

/* The key layout of a generic struct descriptor with type packs. */
typedef struct {
    unsigned shapes, params, witnesses, packs;   /* key words: shapes + params + witnesses */
    struct { uint16_t kind, index, shape; } pack[HAO_SWMD_PACK_LAYOUT_MAX];
} hao_swmd_pack_layout;

/* Reads DESCRIPTOR's generic context: a generic struct whose flags say type
 * packs (and nothing beyond conditional inverted protocols), key type and
 * type-pack parameters only, key requirements protocol conformances (pack
 * conformances allowed), and pack-shape descriptors in the order and at the
 * argument positions those imply. READABLE(ctx, address, length) guards every
 * read. false: not such a descriptor (including one without packs). */
bool hao_swmd_pack_layout_read(uintptr_t descriptor, bool (*readable)(void *, uintptr_t, size_t), void *ctx,
                               hao_swmd_pack_layout *layout);

/* Object OBJECT of VIEW, a GENERIC record of LAYOUT's descriptor, names its
 * arguments exactly as Swift lays them out: a COUNT at each shape position, an
 * OBJECT reference to a pack of the right kind and length (KIND_OF[object]:
 * HAO_SWMD_PACK_METADATA or _WITNESS for pack objects, anything else
 * otherwise) at each pack position, neither anywhere else; `types` is shapes +
 * params; its relocations name a pack only at that pack's argument word. */
bool hao_swmd_pack_key_matches(const hao_swmd_pack_layout *layout, const hao_swmd_graph_view *view,
                               unsigned object, const int8_t *kind_of);

/* No pack anywhere in OBJECT's key or relocations (every non-pack record). */
bool hao_swmd_pack_free(const hao_swmd_graph_view *view, unsigned object, const int8_t *kind_of);

/* Witness object OBJECT of the conformance descriptor CONFORMANCE names packs
 * only as Swift stores them: the table of a conditional conformance holds the
 * witness of its I-th key requirement I + 1 words before the address point, a
 * witness-table pack when that requirement is over a parameter pack (and then
 * always). Its key names none. READABLE guards every read of the descriptor. */
bool hao_swmd_pack_witness_matches(uintptr_t conformance, bool (*readable)(void *, uintptr_t, size_t), void *ctx,
                                   const hao_swmd_graph_view *view, unsigned object, const int8_t *kind_of);

/* Swift's uniqued pack for N ELEMENTS (KIND), checked: tagged on-heap, that
 * count, those elements. 0 when the allocator is absent or the answer differs. */
uintptr_t hao_swmd_pack_intern(unsigned kind, const uintptr_t *elements, size_t n);

/* After a pack's canonical value is known: every key word, request word (the
 * same indices) and relocated storage word that named object PACK with value
 * FROM now holds TO. STORAGE is the graph's data as relocated. */
void hao_swmd_pack_substitute(const hao_swmd_graph_view *view, unsigned pack, uintptr_t from, uintptr_t to,
                              uintptr_t *keys, uintptr_t *requests, uint8_t *storage);
#endif
