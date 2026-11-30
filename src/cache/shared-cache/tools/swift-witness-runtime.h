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
struct MetadataShape {
  const void *descriptor;
  uint32_t types, count;
};
typedef const void *MetadataOriginal(const void *, const void *const *);
struct MetadataRuntime {
  const uint32_t *mode;
  const void *table;
  WitnessLookup *lookup;
  MetadataOriginal *original;
  const struct MetadataShape *shapes;
  size_t count;
};
extern struct MetadataRuntime hao_metadata_runtime;
const void *hao_metadata_lookup(const void *, const void *const *);
#endif
