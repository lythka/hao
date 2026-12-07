#ifndef SSD_SWIFT_WITNESS_RUNTIME_H
#define SSD_SWIFT_WITNESS_RUNTIME_H
#include <stdint.h>
#include <stddef.h>
#include <stdbool.h>
typedef const void *WitnessOriginal(const void *, const void *, const void *const *);
typedef const void *WitnessLookup(const void *, const void *, size_t, const void **);
struct WitnessRuntime {
  const intptr_t *once;
  void (*initialize)(void);
  const uint32_t *mode;
  const void *table;
  WitnessLookup *lookup;
  WitnessOriginal *original;
};
extern struct WitnessRuntime hao_witness_runtime;
const void *hao_witness_lookup(const void *, const void *, const void *const *);
typedef const void *MetatypeOriginal(const void *);
struct MetatypeRuntime {
  const intptr_t *once;
  void (*initialize)(void);
  const uint32_t *mode;
  const void *table;
  WitnessLookup *lookup;
  const void *key;
  MetatypeOriginal *original;
};
extern struct MetatypeRuntime hao_metatype_runtime;
const void *hao_metatype_lookup(const void *);
// Objective-C class wrappers (KINDS.md): the constructor-keyed table is a
// top-level cache for this kind, so it has no policy fields. The class is the
// whole key; original is the relocated swift_getObjCClassMetadata entry.
struct ObjCWrapperRuntime {
  const void *table;
  WitnessLookup *lookup;
  const void *key;
  MetatypeOriginal *original;
};
extern struct ObjCWrapperRuntime hao_objc_wrapper_runtime;
const void *hao_objc_wrapper_lookup(const void *);
// Existentials (KINDS.md): the key is the constructor entry plus
// (Any ? 1 : 0) | (superclass ? 2 : 0), then the superclass and the protocol
// references. No policy fields, as for wrappers.
typedef const void *ExistentialOriginal(bool, const void *, size_t, const void *const *);
struct ExistentialRuntime {
  const void *table;
  WitnessLookup *lookup;
  const char *key;
  ExistentialOriginal *original;
};
extern struct ExistentialRuntime hao_existential_runtime;
const void *hao_existential_lookup(bool, const void *, size_t, const void *const *);
// Function types (KINDS.md): eight entries reach one insertion, so each has a
// redirect and all build the same key: the swift_getFunctionTypeMetadata entry,
// then base + flags, result, parameters, base + each parameter flag word,
// base + differentiability kind, global actor, base + extended flags (each
// only when the flags say it is present). Scalars are encoded as cache offsets
// (base + value), which dyld's table accepts. never and error are $ss5NeverOMn
// and $ss5ErrorMp, for the thrown-error normalization the extended entry does.
// The cache base reaches the function and tuple runtimes as base + HAO_RUNTIME_BASE_BIAS: a slide-info v2 pointer
// holds its target's offset from the cache base and offset 0 means null (never slid), so no field can point at the
// base itself.
#define HAO_RUNTIME_BASE_BIAS 4096
struct FunctionRuntime {
  const void *table;
  WitnessLookup *lookup;
  const char *key;
  const char *base;                 // the cache base + HAO_RUNTIME_BASE_BIAS
  const void *original;
  const void *never;
  const void *error;
};
#define HAO_FUNCTION_ENTRIES(X) X(function) X(function0) X(function1) X(function2) X(function3) \
  X(function_differentiable) X(function_global_actor) X(function_extended)
#define HAO_FUNCTION_DECLARE(name) extern struct FunctionRuntime hao_##name##_runtime;
HAO_FUNCTION_ENTRIES(HAO_FUNCTION_DECLARE)
const void *hao_function_lookup(uintptr_t, const void *const *, const uint32_t *, const void *);
const void *hao_function0_lookup(uintptr_t, const void *);
const void *hao_function1_lookup(uintptr_t, const void *, const void *);
const void *hao_function2_lookup(uintptr_t, const void *, const void *, const void *);
const void *hao_function3_lookup(uintptr_t, const void *, const void *, const void *, const void *);
const void *hao_function_differentiable_lookup(uintptr_t, uintptr_t, const void *const *, const uint32_t *, const void *);
const void *hao_function_global_actor_lookup(uintptr_t, uintptr_t, const void *const *, const uint32_t *, const void *,
                                             const void *);
const void *hao_function_extended_lookup(uintptr_t, uintptr_t, const void *const *, const uint32_t *, const void *,
                                         const void *, uint32_t, const void *);
// Tuples (KINDS.md): the second argument is TupleTypeFlags (count in the low 16
// bits). Key is the swift_getTupleTypeMetadata entry, the element
// types, then base + label length and base + the labels' 32-bit FNV-1a hash.
// A hit is served only when its label text equals the request's.
struct TupleResponse { const void *value; uintptr_t state; };
struct TupleRuntime {
  const void *table;
  WitnessLookup *lookup;
  const char *key;
  const char *base;                 // the cache base + HAO_RUNTIME_BASE_BIAS
  const void *original;
};
extern struct TupleRuntime hao_tuple_runtime;
__attribute__((swiftcall)) struct TupleResponse hao_tuple_lookup(uintptr_t, size_t, const void *const *, const char *,
                                                                  const void *);
struct MetadataShape {
  const void *descriptor;
  uint32_t types, count;
};
typedef const void *MetadataOriginal(const void *, const void *const *);
#include "swift-class-registration.h"
struct MetadataRuntime {
  const uint32_t *mode;
  const void *table;
  WitnessLookup *lookup;
  MetadataOriginal *original;
  const struct MetadataShape *shapes;
  size_t count;
  // hao-added generic class records, registered with Objective-C before a hit returns them (METADATA-CONTRACT 4.3)
  struct HaoClassRegistration classes;
  // hao-added static metadata packs (hao-runtime docs/swift-metadata.md, "Parameter packs"): each its first element's
  // address tagged 1, its count in the word before; sorted by (count, elements). A pack-generic record's key names
  // one of these; a lookup's own pack (Swift's interned or a caller's stack pack) is replaced by the equal one here.
  const uintptr_t *packs;
  size_t pack_count;
};
extern struct MetadataRuntime hao_metadata_runtime;
const void *hao_metadata_lookup(const void *, const void *const *);
#endif
