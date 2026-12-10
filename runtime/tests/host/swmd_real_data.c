/* A prespecializations library for tests/host/swmd_real.c: the data Swift's
 * runtime finds through SWIFT_DEBUG_LIB_PRESPECIALIZED_PATH (it only uses a
 * library already loaded: the test links both builds). Built twice: as is
 * (the debug scan of the map below), and with SWMD_REAL_POINTER_ONLY (first
 * requests: the owner's lookup reaches the provider and its hook). It carries
 * a pointer-keyed metadata map outside the shared cache, which the runtime
 * scans in its debug mode on every generic allocation: from the allocating
 * owner of a cache entry, the call site the cache runtime's provider lookup
 * takes on the target. The test writes its entries. */
#ifdef SWMD_REAL_SYMBOLS
/* Built a third time as libswmd_real_sym.dylib, inserted into the cold
 * first-request cases only (DYLD_INSERT_LIBRARIES): every dlsym in the process
 * is reported to swmd_real_symbol_seen (found by the test with dlsym) before it
 * runs, so the test sees which thread resolves the runtime's symbols and can
 * hold it there. Only in those processes: a caller's RTLD_NEXT or RTLD_SELF
 * would resolve from this library. */
#include <dlfcn.h>
__attribute__((visibility("default"))) void (*swmd_real_symbol_seen)(const char *name);
static void *dlsym_seen(void *handle, const char *name)
{
    void (*seen)(const char *) = __atomic_load_n(&swmd_real_symbol_seen, __ATOMIC_ACQUIRE);
    if (seen && name) seen(name);
    return dlsym(handle, name);
}
__attribute__((used, section("__DATA,__interpose"))) static const struct { const void *replacement, *original; }
    swmd_real_interpose_dlsym = {(const void *)dlsym_seen, (const void *)dlsym};
#else
#include <stddef.h>
#include <stdint.h>
#ifndef SWMD_REAL_POINTER_ONLY

struct swmd_real_key { size_t count; const void *pointers[4]; };
struct swmd_real_entry { const struct swmd_real_key *key; const void *value; };
#define SWMD_REAL_ENTRIES 8
/* The map alone on its page(s), so the test can make reading it fault. */
#if defined(__arm64__)
#define SWMD_REAL_PAGE 16384
#else
#define SWMD_REAL_PAGE 4096
#endif
struct swmd_real_map { size_t count; struct swmd_real_entry entries[SWMD_REAL_ENTRIES]; };
__attribute__((aligned(SWMD_REAL_PAGE), visibility("default"))) struct swmd_real_map swmd_real_map = {0};   /* entries with a key; the test raises it */
__attribute__((aligned(SWMD_REAL_PAGE))) static char swmd_real_after_map[SWMD_REAL_PAGE] __attribute__((used));
__attribute__((visibility("default"))) struct swmd_real_key swmd_real_keys[SWMD_REAL_ENTRIES];
#endif

struct data {
    uint32_t major, minor;
    const void *metadata_map, *disabled_processes, *pointer_keyed_map;
    uint64_t option_flags;
};
/* The table SWMD_REAL_POINTER_ONLY's data names: the runtime takes it for
 * dyld's hash table and passes it to _dyld_find_pointer_hash_table_entry
 * from the allocating owner, where the interposer below answers the way the
 * cache runtime's metadata lookup does (provider maps, then the version 3
 * miss hook). */
#define SWMD_REAL_HOOK_MAGIC 0x4b4f4f48444d5753ull     /* "SWMDHOOK" */
#ifdef SWMD_REAL_POINTER_ONLY
static const uint64_t hook_table = SWMD_REAL_HOOK_MAGIC;
__attribute__((visibility("default"))) struct data _swift_prespecializationsData = {1, 3, NULL, NULL, &hook_table, 0};
#else
/* A name-keyed map must exist too, or the runtime would treat the pointer
 * map as dyld's hash table; with both and the option flag below it scans the
 * pointer map (LibPrespecialized.cpp, computeMapConfiguration). */
static struct { uint64_t size; struct { const char *key; const void *value; } e[1]; } name_map = {1};
__attribute__((visibility("default"))) struct data _swift_prespecializationsData = {1, 3, &name_map, NULL, &swmd_real_map, 1};

extern const void *_dyld_find_pointer_hash_table_entry(const void *table, const void *key, size_t count,
                                                       const void *const *rest);
__attribute__((visibility("default"))) const void *(*swmd_real_lookup)(const void *descriptor, const void *const *arguments);
static const void *find_in_table(const void *table, const void *key, size_t count, const void *const *rest)
{
    if (table && *(const uint64_t *)table == SWMD_REAL_HOOK_MAGIC) {
        const void *(*lookup)(const void *, const void *const *) = __atomic_load_n(&swmd_real_lookup, __ATOMIC_ACQUIRE);
        return lookup ? lookup(key, rest) : NULL;
    }
    return _dyld_find_pointer_hash_table_entry(table, key, count, rest);
}
__attribute__((used, section("__DATA,__interpose"))) static const struct { const void *replacement, *original; }
    swmd_real_interpose_table = {(const void *)find_in_table, (const void *)_dyld_find_pointer_hash_table_entry};

/* The guest's swift_getForeignTypeMetadata as hao traps it (src/bridge/abi/objc.c): the
 * answer is reported after the call. */
typedef struct { const void *value; uintptr_t state; } swmd_real_response;
extern swmd_real_response swift_getForeignTypeMetadata(uintptr_t request, const void *candidate) __attribute__((swiftcall));
__attribute__((visibility("default"))) void (*swmd_real_foreign_answer)(uintptr_t candidate, uintptr_t answer, uintptr_t state);
__attribute__((swiftcall)) static swmd_real_response foreign_noted(uintptr_t request, const void *candidate)
{
    swmd_real_response r = swift_getForeignTypeMetadata(request, candidate);
    void (*note)(uintptr_t, uintptr_t, uintptr_t) = __atomic_load_n(&swmd_real_foreign_answer, __ATOMIC_ACQUIRE);
    if (note) note((uintptr_t)candidate, (uintptr_t)r.value, r.state);
    return r;
}
__attribute__((used, section("__DATA,__interpose"))) static const struct { const void *replacement, *original; }
    swmd_real_interpose_foreign = {(const void *)foreign_noted, (const void *)swift_getForeignTypeMetadata};
#endif

#ifndef SWMD_REAL_POINTER_ONLY
/* The allocating owner calls swift_allocateGenericValueMetadata from the
 * type's instantiation function, after it consulted the map above and found
 * nothing (GenericCacheEntry::allocate). The test can hold it there. */
extern void *swift_allocateGenericValueMetadata(const void *description, const void *arguments, const void *pattern,
                                                size_t extra);
__attribute__((visibility("default"))) void (*swmd_real_after_miss)(void);
static void *allocate_after_miss(const void *description, const void *arguments, const void *pattern, size_t extra)
{
    void (*hook)(void) = __atomic_load_n(&swmd_real_after_miss, __ATOMIC_ACQUIRE);
    if (hook) hook();
    return swift_allocateGenericValueMetadata(description, arguments, pattern, extra);
}
__attribute__((used, section("__DATA,__interpose"))) static const struct { const void *replacement, *original; }
    swmd_real_interpose = {(const void *)allocate_after_miss, (const void *)swift_allocateGenericValueMetadata};

/* And from the completion function, once the entry holds the allocated (not
 * yet complete) metadata: the test can hold the owner there too. */
extern void swift_initStructMetadata(void *self, uintptr_t flags, size_t fields, const void *const *types, uint32_t *offsets);
__attribute__((visibility("default"))) void (*swmd_real_in_completion)(void);
static void complete_held(void *self, uintptr_t flags, size_t fields, const void *const *types, uint32_t *offsets)
{
    void (*hook)(void) = __atomic_load_n(&swmd_real_in_completion, __ATOMIC_ACQUIRE);
    if (hook) hook();
    swift_initStructMetadata(self, flags, fields, types, offsets);
}
__attribute__((used, section("__DATA,__interpose"))) static const struct { const void *replacement, *original; }
    swmd_real_interpose_completion = {(const void *)complete_held, (const void *)swift_initStructMetadata};

/* Swift's completion of a class instantiation registers it with the
 * Objective-C runtime (swift_instantiateObjCClass: objc_readClassPair), after
 * the owner's lookup missed and it allocated its own instance: the test can
 * hold a class key's owner there. Admission's own registration of a class
 * record is the same call: the test can also observe it (hold it before the
 * runtime registers the class, or answer for the runtime) through
 * swmd_real_class_register, which gets the real registration to call. */
typedef struct objc_class *Class;
struct objc_image_info;
extern Class objc_readClassPair(Class cls, const struct objc_image_info *info);
__attribute__((visibility("default"))) void (*swmd_real_class_after_miss)(void);
__attribute__((visibility("default"))) Class (*swmd_real_class_register)(Class cls, const struct objc_image_info *info,
                                                                         Class (*registrar)(Class, const struct objc_image_info *));
static Class read_class_pair_held(Class cls, const struct objc_image_info *info)
{
    void (*hook)(void) = __atomic_load_n(&swmd_real_class_after_miss, __ATOMIC_ACQUIRE);
    if (hook) hook();
    Class (*observe)(Class, const struct objc_image_info *, Class (*)(Class, const struct objc_image_info *)) =
        __atomic_load_n(&swmd_real_class_register, __ATOMIC_ACQUIRE);
    return observe ? observe(cls, info, objc_readClassPair) : objc_readClassPair(cls, info);
}
__attribute__((used, section("__DATA,__interpose"))) static const struct { const void *replacement, *original; }
    swmd_real_interpose_class = {(const void *)read_class_pair_held, (const void *)objc_readClassPair};
#endif
#endif
