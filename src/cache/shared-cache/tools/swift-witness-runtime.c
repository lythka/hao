// Backport the precomputed-witness lookup to pointer-map Swift runtimes.
// The generator resolves the target's existing initialization/mode state; the
// original runtime keeps ownership of environment and image-override policy.
#include "swift-witness-runtime.h"
#include "hao/swmd_provider.h"
hao_swmd_provider hao_swmd_extension;
static const void *hao_swmd_auxiliary(WitnessLookup *original,const void *table,
                                      const void *key,size_t count,const void **arguments) {
  const void *found=original(table,key,count,arguments);
  return found ? found : hao_swmd_provider_find(&hao_swmd_extension,HAO_SWMD_AUXILIARY,
                                               (uintptr_t)key,count,(const uintptr_t *)arguments);
}
struct WitnessRuntime hao_witness_runtime;
const void *hao_witness_lookup(const void *conformance,const void *type,
                                const void *const *arguments) {
  const struct WitnessRuntime *runtime=&hao_witness_runtime;
  const uintptr_t guest_arguments[1]={(uintptr_t)type};
  const void *guest=hao_swmd_provider_find(&hao_swmd_extension,HAO_SWMD_WITNESS,
                                         (uintptr_t)conformance,1,guest_arguments);
  if(guest)return guest;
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
  const void *found=hao_swmd_auxiliary(runtime->lookup,runtime->table,runtime->key,1,rest);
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
    const void *found=hao_swmd_auxiliary(runtime->lookup,runtime->table,runtime->key,1,rest);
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
    const void *found=hao_swmd_auxiliary(runtime->lookup,runtime->table,key,n,rest);
    if (found) return found;
  }
  return runtime->original(classConstraint,superclass,count,protocols);
}

// Function types. 26B131 inlines the FunctionTypes insertion into all eight
// entries, so each entry has a redirect. The key holds every field the
// runtime's FunctionCacheEntry::Key compares (scalars as base + value), so a
// hit is exact. Typed throws other than Never and any Error are never in the
// table; the extended entry first applies the runtime's own normalization so
// a request that the runtime would turn into a table type is served from it.
enum { FUNCTION_PARAMS=0xffff, FUNCTION_THROWS=0x01000000, FUNCTION_PARAM_FLAGS=0x02000000,
       FUNCTION_DIFFERENTIABLE=0x08000000, FUNCTION_GLOBAL_ACTOR=0x10000000, FUNCTION_EXTENDED=0x80000000u };
#define HAO_FUNCTION_DEFINE(name) struct FunctionRuntime hao_##name##_runtime;
HAO_FUNCTION_ENTRIES(HAO_FUNCTION_DEFINE)

__attribute__((no_builtin("memcpy")))
static const void *function_find(const struct FunctionRuntime *runtime,uintptr_t flags,uintptr_t diff,
                                 const void *const *params,const uint32_t *pflags,const void *result,
                                 const void *actor,uint32_t ext) {
  size_t count=flags&FUNCTION_PARAMS;
  int hasFlags=(flags&FUNCTION_PARAM_FLAGS)!=0;
  if (flags>>32 || (count && !params) || (hasFlags && count && !pflags) ||
      3+count*(hasFlags?2:1)+3>64) return 0;
  const void *rest[63];
  const char *base=runtime->base-HAO_RUNTIME_BASE_BIAS;
  size_t n=0;
  rest[n++]=base+flags;
  rest[n++]=result;
  for (size_t i=0;i<count;i++) rest[n++]=params[i];
  if (hasFlags) for (size_t i=0;i<count;i++) rest[n++]=base+pflags[i];
  if (flags&FUNCTION_DIFFERENTIABLE) rest[n++]=base+diff;
  if (flags&FUNCTION_GLOBAL_ACTOR) rest[n++]=actor;
  if (flags&FUNCTION_EXTENDED) rest[n++]=base+ext;
  return hao_swmd_auxiliary(runtime->lookup,runtime->table,runtime->key,n,rest);
}

typedef const void *FunctionOriginal(uintptr_t,const void *const *,const uint32_t *,const void *);
const void *hao_function_lookup(uintptr_t flags,const void *const *params,const uint32_t *pflags,const void *result) {
  const struct FunctionRuntime *r=&hao_function_runtime;
  const void *found=function_find(r,flags,0,params,pflags,result,0,0);
  return found ? found : ((FunctionOriginal *)r->original)(flags,params,pflags,result);
}
const void *hao_function0_lookup(uintptr_t flags,const void *result) {
  const struct FunctionRuntime *r=&hao_function0_runtime;
  const void *found=(flags&FUNCTION_PARAM_FLAGS) ? 0 : function_find(r,flags,0,0,0,result,0,0);
  return found ? found : ((const void *(*)(uintptr_t,const void *))r->original)(flags,result);
}
const void *hao_function1_lookup(uintptr_t flags,const void *a0,const void *result) {
  const struct FunctionRuntime *r=&hao_function1_runtime;
  const void *params[1]={a0};
  const void *found=(flags&FUNCTION_PARAM_FLAGS) ? 0 : function_find(r,flags,0,params,0,result,0,0);
  return found ? found : ((const void *(*)(uintptr_t,const void *,const void *))r->original)(flags,a0,result);
}
const void *hao_function2_lookup(uintptr_t flags,const void *a0,const void *a1,const void *result) {
  const struct FunctionRuntime *r=&hao_function2_runtime;
  const void *params[2]={a0,a1};
  const void *found=(flags&FUNCTION_PARAM_FLAGS) ? 0 : function_find(r,flags,0,params,0,result,0,0);
  return found ? found :
    ((const void *(*)(uintptr_t,const void *,const void *,const void *))r->original)(flags,a0,a1,result);
}
const void *hao_function3_lookup(uintptr_t flags,const void *a0,const void *a1,const void *a2,const void *result) {
  const struct FunctionRuntime *r=&hao_function3_runtime;
  const void *params[3]={a0,a1,a2};
  const void *found=(flags&FUNCTION_PARAM_FLAGS) ? 0 : function_find(r,flags,0,params,0,result,0,0);
  return found ? found : ((const void *(*)(uintptr_t,const void *,const void *,const void *,const void *))
                          r->original)(flags,a0,a1,a2,result);
}
const void *hao_function_differentiable_lookup(uintptr_t flags,uintptr_t diff,const void *const *params,
                                               const uint32_t *pflags,const void *result) {
  const struct FunctionRuntime *r=&hao_function_differentiable_runtime;
  const void *found=function_find(r,flags,diff,params,pflags,result,0,0);
  return found ? found : ((const void *(*)(uintptr_t,uintptr_t,const void *const *,const uint32_t *,const void *))
                          r->original)(flags,diff,params,pflags,result);
}
const void *hao_function_global_actor_lookup(uintptr_t flags,uintptr_t diff,const void *const *params,
                                             const uint32_t *pflags,const void *result,const void *actor) {
  const struct FunctionRuntime *r=&hao_function_global_actor_runtime;
  const void *found=function_find(r,flags,diff,params,pflags,result,actor,0);
  return found ? found : ((const void *(*)(uintptr_t,uintptr_t,const void *const *,const uint32_t *,const void *,
                                           const void *))r->original)(flags,diff,params,pflags,result,actor);
}
const void *hao_function_extended_lookup(uintptr_t flags,uintptr_t diff,const void *const *params,
                                         const uint32_t *pflags,const void *result,const void *actor,
                                         uint32_t ext,const void *thrown) {
  const struct FunctionRuntime *r=&hao_function_extended_runtime;
  uintptr_t f=flags; uint32_t e=ext; const void *t=thrown;
  if (t) {
    // Upstream classifyThrownError: Never makes the type non-throwing; a lone
    // Swift Error protocol (not class-bound, not Objective-C) is untyped throws.
    const uintptr_t *m=(const uintptr_t *)t;
    if (m[0]==0x201 && (const void *)m[1]==r->never) { f&=~(uintptr_t)FUNCTION_THROWS; t=0; }
    else if (m[0]==0x303 && (uint32_t)(m[1]>>32)==1 && ((uint32_t)m[1]&0xc0000000u)==0x80000000u &&
             (const void *)m[2]==r->error) t=0;
    if (!t) { e&=~1u; if (!e) f&=~(uintptr_t)FUNCTION_EXTENDED; }
  }
  const void *found=t ? 0 : function_find(r,f,diff,params,pflags,result,actor,e);
  return found ? found : ((const void *(*)(uintptr_t,uintptr_t,const void *const *,const uint32_t *,const void *,
                                           const void *,uint32_t,const void *))r->original)(
                                               flags,diff,params,pflags,result,actor,ext,thrown);
}

// Tuples are inserted only by swift_getTupleTypeMetadata (2 and 3 call it).
// A prebuilt tuple is a complete 26B131 TupleCacheEntry, so the state checks
// that find the entry from the metadata see Complete. Served in every mode.
struct TupleRuntime hao_tuple_runtime;
typedef __attribute__((swiftcall)) struct TupleResponse TupleOriginal(uintptr_t, size_t, const void *const *,
                                                                      const char *, const void *);
__attribute__((no_builtin("memcpy"))) __attribute__((swiftcall))
struct TupleResponse hao_tuple_lookup(uintptr_t request,size_t flags,const void *const *elements,const char *labels,
                                      const void *proposed) {
  const struct TupleRuntime *runtime=&hao_tuple_runtime;
  // TupleTypeFlags: the element count in the low 16 bits; NonConstantLabels (0x10000) only says the runtime
  // must copy the label text, so it is not part of the type.
  size_t count=flags&0xffff;
  if (count && count<=60) {
    const void *rest[63];
    size_t n=0;
    for (size_t i=0;i<count;i++) rest[n++]=elements[i];
    uint32_t hash=0x811c9dc5u; size_t length=0;
    if (labels) for (;labels[length];length++) hash=(hash^(unsigned char)labels[length])*0x01000193u;
    const char *base=runtime->base-HAO_RUNTIME_BASE_BIAS;
    rest[n++]=base+length;
    rest[n++]=base+hash;
    const uintptr_t *found=hao_swmd_auxiliary(runtime->lookup,runtime->table,runtime->key,n,rest);
    if (found) {
      // Labels: the record's text against the request's (none and empty are the same).
      const char *mine=(const char *)found[2], *theirs=labels ? labels : "";
      size_t i=0;
      if (!mine) mine="";
      while (mine[i] && mine[i]==theirs[i]) i++;
      if (mine[i]==theirs[i]) return (struct TupleResponse){found,0};
    }
  }
  return ((TupleOriginal *)runtime->original)(request,flags,elements,labels,proposed);
}

// MetadataCacheKey compares witness arguments by conformance descriptor, not
// allocation address (Swift MetadataCache.h, areWitnessTablesEqual). Preserve
// the original exact-pointer fast path and policy; only its misses consult this
// secondary map. Unsupported descriptors and distinct conformances still miss.
// Entered from getLibPrespecializedMetadata, whose one caller is the allocating
// owner of a generic cache entry: a Swift cache hit never gets here. When every
// table missed, the guest provider's version 3 hook may answer a guest record
// at this first request (hao-runtime src/swmd_admit.h); without a hook stored
// (other processes, older runtimes) it is one load.
struct MetadataRuntime hao_metadata_runtime;
static const void *hao_metadata_catalog(const struct MetadataRuntime *runtime,const void *descriptor,
                                        const void *const *arguments) {
  if (__atomic_load_n(runtime->mode,__ATOMIC_RELAXED)!=2) return 0;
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
// A hit that is one of hao's generic class records is returned only after its Objective-C registration in this
// process completed (swift-class-registration.h: once per record, its superclass record first); Swift runs no
// completion for a prespecialization hit, so this is where Swift's objc_readClassPair would have been. A record
// whose registration failed is never returned: 0, and Swift constructs the key itself.
__attribute__((used)) const int hao_class_registration=1;   // the producer installs class records only with this
__attribute__((used)) const int hao_metadata_packs=1;      // the producer installs pack-keyed records only with this
// (count, elements) order of a static pack against N ELEMENTS: <0, 0, >0.
static int hao_pack_order(uintptr_t pack,const uintptr_t *elements,uintptr_t n) {
  const uintptr_t *own=(const uintptr_t *)(pack&~(uintptr_t)1);
  if (own[-1]!=n) return own[-1]<n ? -1 : 1;
  for (uintptr_t i=0;i<n;i++) if (own[i]!=elements[i]) return own[i]<elements[i] ? -1 : 1;
  return 0;
}
// Swift keys a generic type with type packs by [a length per shape class][metadata or a metadata pack per key
// parameter][witness tables] (GenericPackShapeHeader after the requirements) and compares packs by their elements;
// the tables here hold each pack-keyed record under the static pack of its elements. ARGUMENTS unchanged for a
// descriptor without packs; else LOCAL with each metadata pack replaced by the static one with its elements; 0 when
// one has none (or the pack is of witness tables): no hao record can match.
static const void *const *hao_metadata_pack_arguments(const struct MetadataRuntime *runtime,const void *descriptor,
                                                      const void *const *arguments,const void **local) {
  const uint32_t *d=descriptor;
  unsigned kind=d[0]&31;
  if (!(d[0]&0x80) || (kind!=17 && kind!=18)) return arguments;
  const uint16_t *g=(const void *)(d+9);
  if (!(g[3]&1)) return arguments;
  unsigned params=g[0],requirements=g[1],count=g[2];
  if (count>63) return 0;
  const unsigned char *param=(const void *)(d+11);
  const uint32_t *req=(const void *)(param+((params+3)&~3u));
  const uint16_t *h=(const void *)(req+3*requirements);
  unsigned npacks=h[0],shapes=h[1];
  for (unsigned i=0;i<count;i++) local[i]=arguments[i];
  for (unsigned i=0;i<npacks;i++) {
    const uint16_t *p=h+2+4*i;
    if (p[0]!=0 || p[1]>=count || p[2]>=shapes) return 0;
    uintptr_t n=(uintptr_t)arguments[p[2]];
    const uintptr_t *elements=(const uintptr_t *)((uintptr_t)arguments[p[1]]&~(uintptr_t)1);
    if (n>63) return 0;
    size_t low=0,high=runtime->pack_count;
    while (low<high) {
      size_t mid=low+(high-low)/2;
      if (hao_pack_order(runtime->packs[mid],elements,n)<0) low=mid+1;
      else high=mid;
    }
    if (low==runtime->pack_count || hao_pack_order(runtime->packs[low],elements,n)) return 0;
    local[p[1]]=(const void *)runtime->packs[low];
  }
  return local;
}
const void *hao_metadata_lookup(const void *descriptor,const void *const *arguments) {
  const struct MetadataRuntime *runtime=&hao_metadata_runtime;
  const void *local[63];
  const void *const *keyed=hao_metadata_pack_arguments(runtime,descriptor,arguments,local);
  // Apple's table first with the caller's own words, as before; then, for a pack-generic key, with hao's packs.
  const void *found=runtime->original(descriptor,arguments);
  if (!found && keyed && keyed!=arguments) found=runtime->original(descriptor,keyed);
  if(found)return hao_class_ready(&runtime->classes,found);
  found=hao_swmd_provider_find(&hao_swmd_extension,HAO_SWMD_GENERIC,
                              (uintptr_t)descriptor,0,(const uintptr_t *)arguments);
  if(found)return found;
  found=keyed ? hao_metadata_catalog(runtime,descriptor,keyed) : 0;
  if(found)return hao_class_ready(&runtime->classes,found);
  return hao_swmd_provider_miss(&hao_swmd_extension,descriptor,arguments);
}

#include "hao/swmd_provider.c"
