#pragma once
#include "Prefix.h"
#include <stdint.h>
/* Generated per-build facts about native (x86_64) Swift types, keyed by the
 * defining image's LC_UUID and the type descriptor's offset from its mach
 * header (Tables.c, src/mpenum_gen.inc, src/archdiff_gen.inc). A row applies
 * only to the image build it was generated from: another build's image has
 * another UUID and finds no row. */

/* A compiler-laid-out multi-payload enum whose payloads have common spare
 * bits, with its arm64 layout record compared to the x86_64 one. */
enum { MPENUM_CASES = 1, MPENUM_EMPTY = 2, MPENUM_XI = 4 };
typedef struct {
    uint32_t payload, empty;   /* payload and empty case counts */
    uint32_t xi;               /* x86_64 XI count of the spare-bit layout: the row applies only
                                  when the live value witness table has this count */
    uint32_t flags;            /* MPENUM_CASES: payload-case encodings identical on arm64 and
                                  x86_64; MPENUM_EMPTY: empty-case ones too (or no empty case);
                                  MPENUM_XI: extra inhabitants identical */
    uint32_t arm_xi;           /* arm64 XI count */
    uint32_t x86_extra_bits, arm_extra_bits;   /* extra tag bits after the payload area */
    uint32_t mask_offset, mask_bytes;          /* the masks' place in the payload area */
    const unsigned char *x86_mask, *arm_mask;  /* common spare bits, without flag 4 only */
} mpenum_row;
int mpenum_lookup(const uint8_t uuid[16], uint64_t offset, mpenum_row *out);

/* A native struct or enum whose value representation differs from the arm64
 * build's type of the same image and name: 's' fields or case indices
 * differ, 't' arm64 adds trailing cases, 'p' the multi-payload layouts
 * differ. 0: not listed. */
int archdiff_lookup(const uint8_t uuid[16], uint64_t offset);

/* By metadata: a struct, enum or Optional (kinds 0x200-0x202) through its
 * nominal descriptor, when that lies in a native image. 0 for anything else
 * (a guest type, another kind, an image without a row). */
int mpenum_type(const void *type, mpenum_row *out);
int archdiff_type(const void *type);
/* Whether a native struct's module froze it (frozenstruct_gen.inc), so that
 * guest code compiled against it lays it out inline (swiftvalue.c). */
int native_frozen_type(const void *type);
/* Whether a native struct is positively resilient: the frozen-struct table
 * covers this build of its defining image and lists it neither by
 * descriptor nor by name (swiftvalue.c). An uncovered image or an enum: 0. */
int native_resilient_type(const void *type);
/* One of the runtime's POD value witnesses (swiftvalue.c pod_witnesses),
 * which move bytes and read no nil: the runtime puts them in the table of a
 * guest type it lays out, in place of the compiler's. */
int runtime_common_witness(uint64_t pc);
/* A guest struct whose layout the native runtime made from its fields'
 * metadata (swiftvalue.c hao_swift_struct_layout_done): one the guest
 * compiler could not lay out, so its own extra-inhabitant witnesses hand
 * each request to a field's witnesses. */
int guest_runtime_laid(const void *type);
/* A native struct or enum's defining image (LC_UUID as 32 hex digits) and
 * descriptor offset; 0 for a guest type or another kind. */
int native_type_place(const void *type, char uuid[33], uint64_t *offset);
/* A memo for Recipe.c's holds_archdiff, by metadata: -1 not memoized, else its result (0, 1, 2). */
int holds_archdiff_memo(const void *type);
void holds_archdiff_remember(const void *type, int listed);
/* A memo for Recipe.c's plain_aggregate, by metadata and walk mode: -1 not memoized, else 0 or 1. */
int plain_aggregate_memo(const void *type, uint64_t mode);
void plain_aggregate_remember(const void *type, uint64_t mode, int plain);
void tables_fork_child(void);
