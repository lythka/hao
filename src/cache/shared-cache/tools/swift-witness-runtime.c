// Backport the precomputed-witness lookup to pointer-map Swift runtimes.
// The generator resolves the target's existing initialization/mode state; the
// original runtime keeps ownership of environment and image-override policy.
#include "swift-witness-runtime.h"
struct WitnessRuntime hao_witness_runtime;
const void *hao_witness_lookup(const void *conformance,const void *type,
                                const void *const *arguments) {
  const struct WitnessRuntime *runtime=&hao_witness_runtime;
  if (__atomic_load_n(runtime->once,__ATOMIC_ACQUIRE)!=-1)
    runtime->initialize();
  // 2 is the native shared-cache pointer-map mode in the profiled ABI. Debug,
  // disabled (including image overrides), and name-map modes keep native work.
  if (__atomic_load_n(runtime->mode,__ATOMIC_RELAXED)==2) {
    const void *rest[1]={type};
    const void *found=runtime->lookup(runtime->table,conformance,1,rest);
    if (found) return found;
  }
  return runtime->original(conformance,type,arguments);
}

// Ordinary metatypes are immutable after construction and have no generic
// completion-state entry. The constructor symbol is a disjoint pointer-map key
// prefix; the instance metadata is its sole dependency. The table is a
// top-level cache for metatypes, so it is consulted in every policy mode:
// 26B131 can turn the mode off after launch (an overriding image), and a
// metatype must not change identity then. once, initialize and mode stay in
// the configuration (the recipe fills them) but are not read.
struct MetatypeRuntime hao_metatype_runtime;
const void *hao_metatype_lookup(const void *instance) {
  const struct MetatypeRuntime *runtime=&hao_metatype_runtime;
  const void *rest[1]={instance};
  const void *found=runtime->lookup(runtime->table,runtime->key,1,rest);
  return found ? found : runtime->original(instance);
}

// Objective-C class wrappers are uniqued only by swift_getObjCClassMetadata
// (26B131: the only code that touches its ObjCClassWrappers map), keyed by the
// class alone. Serving the prebuilt wrapper at that entry, before the map, makes
// it the only wrapper for its class in the process. Upstream Swift's v1.9
// prespecialization data does the same at the same place, gated only on state
// fixed at launch; here the lookup is not gated at all, because 26B131 can turn
// its policy mode off after launch (an overriding image) and a wrapper must not
// change identity then. A key is an image-backed pure Objective-C class, so a
// Swift class or a class the process made always misses.
struct ObjCWrapperRuntime hao_objc_wrapper_runtime;
const void *hao_objc_wrapper_lookup(const void *theClass) {
  const struct ObjCWrapperRuntime *runtime=&hao_objc_wrapper_runtime;
  if (theClass) {
    const void *rest[1]={theClass};
    const void *found=runtime->lookup(runtime->table,runtime->key,1,rest);
    if (found) return found;
  }
  return runtime->original(theClass);
}

// Existentials are uniqued only by swift_getExistentialTypeMetadata (26B131:
// the only code that touches ExistentialTypes), keyed by exactly its arguments:
// the class constraint, the superclass constraint and the protocol references
// in the compiler's order. Any and AnyObject (no protocols, no superclass) are
// static and never in the table. Consulted in every policy mode, as wrappers.
// dyld's pointer table takes at most 63 words after the first.
struct ExistentialRuntime hao_existential_runtime;
__attribute__((no_builtin("memcpy")))
const void *hao_existential_lookup(bool classConstraint,const void *superclass,size_t count,
                                   const void *const *protocols) {
  const struct ExistentialRuntime *runtime=&hao_existential_runtime;
  size_t words=count+(superclass?1:0);
  if (words && words<=63) {
    const void *rest[63];
    size_t n=0;
    if (superclass) rest[n++]=superclass;
    for (size_t i=0;i<count;i++) rest[n++]=protocols[i];
    const void *key=runtime->key+(classConstraint?1:0)+(superclass?2:0);
    const void *found=runtime->lookup(runtime->table,key,n,rest);
    if (found) return found;
  }
  return runtime->original(classConstraint,superclass,count,protocols);
}

// MetadataCacheKey compares witness arguments by conformance descriptor, not
// allocation address (Swift MetadataCache.h, areWitnessTablesEqual). Preserve
// the original exact-pointer fast path and policy; only its misses consult this
// secondary map. Unsupported descriptors and distinct conformances still miss.
struct MetadataRuntime hao_metadata_runtime;
const void *hao_metadata_lookup(const void *descriptor,const void *const *arguments) {
  const struct MetadataRuntime *runtime=&hao_metadata_runtime;
  const void *found=runtime->original(descriptor,arguments);
  if (found || __atomic_load_n(runtime->mode,__ATOMIC_RELAXED)!=2) return found;
  size_t low=0,high=runtime->count;
  while (low<high) {
    size_t mid=low+(high-low)/2;
    const struct MetadataShape *shape=&runtime->shapes[mid];
    if ((uintptr_t)shape->descriptor<(uintptr_t)descriptor) low=mid+1;
    else high=mid;
  }
  if (low==runtime->count || runtime->shapes[low].descriptor!=descriptor) return 0;
  const struct MetadataShape *shape=&runtime->shapes[low];
  const void *key[63]; // The catalog ABI supports at most 63 scalar key arguments.
  for (uint32_t i=0;i<shape->count;i++)
    key[i]=i<shape->types ? arguments[i] : *(const void *const *)arguments[i];
  return runtime->lookup(runtime->table,descriptor,shape->count,key);
}
