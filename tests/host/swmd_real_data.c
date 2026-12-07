/* A prespecializations library for tests/host/swmd_real.c: the data Swift's
 * runtime finds through SWIFT_DEBUG_LIB_PRESPECIALIZED_PATH. It carries a
 * pointer-keyed metadata map outside the shared cache, which the runtime
 * scans in its debug mode on every generic allocation: from the allocating
 * owner of a cache entry, the call site the cache runtime's provider lookup
 * takes on the target. The test writes its entries. */
#include <stddef.h>
#include <stdint.h>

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

/* A name-keyed map must exist too, or the runtime would treat the pointer
 * map as dyld's hash table; with both and the option flag below it scans the
 * pointer map (LibPrespecialized.cpp, computeMapConfiguration). */
static struct { uint64_t size; struct { const char *key; const void *value; } e[1]; } name_map = {1};
struct data {
    uint32_t major, minor;
    const void *metadata_map, *disabled_processes, *pointer_keyed_map;
    uint64_t option_flags;
};
__attribute__((visibility("default"))) struct data _swift_prespecializationsData = {1, 3, &name_map, NULL, &swmd_real_map, 1};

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
 * hold a class key's owner there. (Admission's own registration passes through.) */
typedef struct objc_class *Class;
struct objc_image_info;
extern Class objc_readClassPair(Class cls, const struct objc_image_info *info);
__attribute__((visibility("default"))) void (*swmd_real_class_after_miss)(void);
static Class read_class_pair_held(Class cls, const struct objc_image_info *info)
{
    void (*hook)(void) = __atomic_load_n(&swmd_real_class_after_miss, __ATOMIC_ACQUIRE);
    if (hook) hook();
    return objc_readClassPair(cls, info);
}
__attribute__((used, section("__DATA,__interpose"))) static const struct { const void *replacement, *original; }
    swmd_real_interpose_class = {(const void *)read_class_pair_held, (const void *)objc_readClassPair};
