#pragma once
#include "hao/gmap.h"
#include "Prefix.h"
#include <stddef.h>
/* Experiment only: trusted initialized compiler metadata, matching case/field
 * schemas, Copyable values and native-compatible live references/String are
 * caller contracts. This proves selected enum storage/ownership classes; it
 * does not establish those contracts from arbitrary bytes or metadata. */
int common_leaf_value(const void *type, const void *value);
/* swift_getTypeByMangledNameInContext2(name, n, desc, args), remembered per (name, args or desc). */
const void *resolve_type_name(const char *name, size_t n, const void *desc, const void *const *args);
void resolve_names_fork_child(void);
/* Enum.c: the layout facts lock, reset in a fork child */
void hao_sv_enum_facts_fork_child(void);
/* -1: no byte-XI Optional proof; 1: outer none; 0: payload must be walked.
 * Recognizing none never reads its inactive payload or certifies a live one. */
int common_byte_optional_case(const void *type, const void *value);
/* Keep VALUE (N words) for KEY in M under the walk's memo lock, reset in the fork child (Recipe.c) */
void sv_remember(hao_gmap *m, const uint64_t *key, const uint64_t *value, unsigned n);
/* the same, its plan derived afresh (not kept): the differential walk (Recipe.c HAO_SV_PRUNE_CHECK) */
int common_byte_optional_case_fresh(const void *type, const void *value);
/* whether TYPE (an Optional) has the plan common_byte_optional_case reads a value by (KEEP: the kept answer) */
int common_byte_optional_planned(const void *type, int keep);
/* A Clang-imported record with no reflected fields (a C union): C data,
 * the same bytes to both architectures (Common.c). */
int common_c_record(const void *type);
/* Exact ObjCRetainableBox metadata, not weak/foreign/existential storage. */
int common_objc_reference_type(const void *type);
int common_objc_reference_value(const void *type, const void *value);
/* swift_reflectionMirror_recursiveCount, recursiveChildOffset and
 * recursiveChildMetadata (Swift calling convention, the same arguments)
 * remembered per metadata (Recipe.c); NULL where the runtime lacks them.
 * The child's field_info carries no name. */
void *reflect_count_fn(void);
void *reflect_offset_fn(void);
void *reflect_field_fn(void);
/* The most stored fields of a struct or tuple the walk reads through reflection. */
enum { HAO_SV_FIELD_LIMIT = 256 };
/* The walk's hard caps, against malformed (cyclic) or pathological metadata
 * rather than ordinary types: the deepest level of a type graph or of a value
 * walk, the largest struct or tuple walked by its fields, and the most types
 * one type graph analyses afresh (swiftvalue.c graph). An inline value type
 * cannot hold itself, so only invalid metadata reaches them by a cycle. */
enum { HAO_SV_DEPTH_LIMIT = 1024, HAO_SV_AGGREGATE_LIMIT = 1 << 20, HAO_SV_NODE_LIMIT = 1 << 16 };
