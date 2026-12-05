/*
 * HAO_METADATA_COUNT (boot argument hao_metadata_count=1): every Swift
 * metadata request guest code makes of the native runtime, counted by entry
 * point and by where its answer lives.
 *
 *   static  in an image or the shared cache: static metadata, or the
 *           cache's catalog of prespecialized metadata answered it;
 *   replayed  built before it was asked for, by the program's replay file (mdreplay.c);
 *   prebuilt  an exact canonical metadata object adopted from a .swmd artifact,
 *           even when its relocated storage is on the heap;
 *   built   in memory the runtime allocates metadata from: libswiftCore's
 *           initial pool (its zero-fill data, which lies inside the shared
 *           cache's range) or the heap. The first time this process saw that
 *           metadata: a miss;
 *   repeat  a run-time-built metadata seen before (the runtime's own cache);
 *   null    no metadata.
 *
 * A report goes to hao's diagnostics (HAO_DIAG) when
 * `notifyutil -p org.hao.metadata.snapshot` is posted and at exit: the
 * counts since the previous report, then one line per metadata built since
 * then (kind, whether its nominal descriptor is guest code, the entry point,
 * the type's name). The zero-miss goal for a process is "built 0" across a
 * report that spans the activity. Off, the cost is one predicted branch per
 * native call (runtime.c native_step).
 */
#include "hao/runtime.h"
#include "hao/gmap.h"
#include "hao/macho.h"
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <mach-o/getsect.h>
extern const void *_dyld_get_shared_cache_range(size_t *length);   /* mach-o/dyld_priv.h */
#include <notify.h>
#include <dispatch/dispatch.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>

enum { MC_CACHE, MC_REPLAY, MC_BUILT, MC_REPEAT, MC_NULL, MC_PREBUILT, MC_N };
static const char *const mc_names[MC_N] = {"static", "replayed", "built", "repeat", "null", "prebuilt"};

static const char *const entry_names[] = {
    "swift_getGenericMetadata",
    "swift_getCanonicalSpecializedMetadata",
    "swift_getCanonicalPrespecializedGenericMetadata",
    "swift_getTypeByMangledNameInContext2",
    "swift_getTypeByMangledNameInContextInMetadataState2",
    "swift_getTypeByMangledNameInEnvironment",
    "swift_getTypeByMangledNameInEnvironmentInMetadataState",
    "swift_getTupleTypeMetadata",
    "swift_getTupleTypeMetadata2",
    "swift_getTupleTypeMetadata3",
    "swift_getFunctionTypeMetadata",
    "swift_getFunctionTypeMetadata0",
    "swift_getFunctionTypeMetadata1",
    "swift_getFunctionTypeMetadata2",
    "swift_getFunctionTypeMetadata3",
    "swift_getFunctionTypeMetadataGlobalActor",
    "swift_getExistentialTypeMetadata",
    "swift_getExtendedExistentialTypeMetadata",
    "swift_getExtendedExistentialTypeMetadata_unique",
    "swift_getMetatypeMetadata",
    "swift_getExistentialMetatypeMetadata",
    "swift_getForeignTypeMetadata",
    "swift_getSingletonMetadata",
    "swift_getOpaqueTypeMetadata2",
};
#define NENTRIES (sizeof entry_names / sizeof *entry_names)

static uint64_t entries[NENTRIES];                 /* their native addresses, 0 if absent */
static uint64_t counts[NENTRIES][MC_N], reported[NENTRIES][MC_N];
static uint64_t cache_lo, cache_hi;
static uint64_t pool[4][2];   /* libswiftCore's zero-fill sections: the metadata allocator's initial pool */
static pthread_once_t once = PTHREAD_ONCE_INIT;
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;   /* writers of seen and the built list */
void hao_metacount_fork_child(void) { lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER; }
static hao_gmap seen = HAO_GMAP_INIT(2, 1, 10, 22);       /* run-time-built metadata -> entry + 1 */
static hao_gmap prebuilt = HAO_GMAP_INIT(2, 1, 10, 22);  /* exact adopted .swmd metadata identities */
static struct built { uint64_t metadata; unsigned entry; } *built;   /* since the last report */
static size_t nbuilt, capbuilt;
static uint32_t reports;


static void report(const char *why);

/* Heap placement does not imply runtime construction. Record only candidates
 * that the ordinary Swift canonical registration actually adopted. Disabled
 * diagnostics allocate nothing, and canonicalization is never changed. */
void hao_metacount_prebuilt(uint64_t metadata)
{
    if (!hao_opt.metadata_count || !metadata) return;
    hao_crit_enter(); pthread_mutex_lock(&lock);
    bool fresh = false;
    uint64_t *slot = hao_gmap_claim1(&prebuilt, metadata, &fresh);
    if (slot && fresh) {
        slot[1] = 1;
        hao_gmap_publish1(&prebuilt, slot, metadata);
    }
    pthread_mutex_unlock(&lock); hao_crit_leave();
}

static void init(void)
{
    for (size_t k = 0; k < NENTRIES; k++) entries[k] = (uint64_t)(uintptr_t)dlsym(RTLD_DEFAULT, entry_names[k]);
    size_t len = 0;
    const void *base = _dyld_get_shared_cache_range(&len);
    cache_lo = (uint64_t)(uintptr_t)base;
    cache_hi = cache_lo + len;
    Dl_info d;
    void *core = dlsym(RTLD_DEFAULT, "swift_getTypeName");
    if (core && dladdr(core, &d) && d.dli_fbase) {
        static const char *const segsect[4][2] = {{"__DATA", "__bss"}, {"__DATA", "__common"}, {"__DATA_DIRTY", "__bss"}, {"__DATA_DIRTY", "__common"}};
        for (int k = 0; k < 4; k++) {
            unsigned long size = 0;
            uint8_t *at = getsectiondata((const struct mach_header_64 *)d.dli_fbase, segsect[k][0], segsect[k][1], &size);
            if (at && size) { pool[k][0] = (uint64_t)(uintptr_t)at; pool[k][1] = (uint64_t)(uintptr_t)at + size; }
        }
    }
    int token;
    notify_register_dispatch("org.hao.metadata.snapshot", &token,
                             dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^(int t) { (void)t; report("notify"); });
    atexit_b(^{ report("exit"); });
}

static bool in_pool(uint64_t a)
{
    for (int k = 0; k < 4; k++) if (a >= pool[k][0] && a < pool[k][1]) return true;
    return false;
}

/* The entry point PC is, or -1: asked only with the switch on. */
int hao_metacount_entry(uint64_t pc)
{
    pthread_once(&once, init);
    for (size_t k = 0; k < NENTRIES; k++)
        if (entries[k] && entries[k] == pc) return (int)k;
    return -1;
}

void hao_metacount_note(int entry, uint64_t result)
{
    unsigned where;
    if (!result) where = MC_NULL;
    else if (!in_pool(result) && ((result >= cache_lo && result < cache_hi) || hao_image_for_addr(result))) where = MC_CACHE;
    else if (hao_gmap_get1(&prebuilt, result)) where = MC_PREBUILT;
    else if (hao_mdreplay_contains(result)) where = MC_REPLAY;   /* built before it was asked for (mdreplay.c) */
    else if (hao_gmap_get1(&seen, result)) where = MC_REPEAT;
    else {
        where = MC_BUILT;
        hao_crit_enter(); pthread_mutex_lock(&lock);
        bool fresh = false;
        uint64_t *slot = hao_gmap_claim1(&seen, result, &fresh);
        if (slot && fresh) {
            slot[1] = (uint64_t)entry + 1;
            hao_gmap_publish1(&seen, slot, result);
            if (nbuilt == capbuilt) {
                size_t cap = capbuilt ? 2 * capbuilt : 1024;
                struct built *b = realloc(built, cap * sizeof *b);
                if (b) { built = b; capbuilt = cap; }
            }
            if (nbuilt < capbuilt) built[nbuilt++] = (struct built){result, (unsigned)entry};
        } else if (slot) where = MC_REPEAT;   /* another thread noted it first */
        pthread_mutex_unlock(&lock); hao_crit_leave();
    }
    __atomic_fetch_add(&counts[entry][where], 1, __ATOMIC_RELAXED);
}

typedef struct { const char *text; uintptr_t length; } type_name;
static void report(const char *why)
{
    typedef type_name __attribute__((swiftcall)) name_fn(const void *, bool);
    name_fn *name = (name_fn *)dlsym(RTLD_DEFAULT, "swift_getTypeName");
    hao_crit_enter(); pthread_mutex_lock(&lock);
    struct built *list = built;
    size_t n = nbuilt;
    built = NULL; nbuilt = capbuilt = 0;
    uint32_t seq = ++reports;
    pthread_mutex_unlock(&lock); hao_crit_leave();
    uint64_t total[MC_N] = {0};
    hao_diag_blk blk;
    FILE *f = hao_diag_block(&blk);
#ifdef HAO_VALUE_PROFILE
    extern void hao_sv_profile_report(FILE *);
    hao_sv_profile_report(f);
    extern void hao_swift_value_profile_report(FILE *);
    hao_swift_value_profile_report(f);
#endif
    for (size_t k = 0; k < NENTRIES; k++)
        for (unsigned w = 0; w < MC_N; w++) {
            uint64_t c = __atomic_load_n(&counts[k][w], __ATOMIC_RELAXED);
            uint64_t d = c - reported[k][w];
            reported[k][w] = c;
            total[w] += d;
            if (d) { hao_diag_prefix(f); fprintf(f, "hao-metadata: entry %s %s %llu\n", entry_names[k], mc_names[w], (unsigned long long)d); }
        }
    hao_diag_prefix(f);
    fprintf(f, "hao-metadata: report %u (%s): requests %llu: static %llu, replayed %llu, built %llu, repeat %llu, null %llu, prebuilt %llu\n", seq, why,
            (unsigned long long)(total[0] + total[1] + total[2] + total[3] + total[4] + total[MC_PREBUILT]), (unsigned long long)total[MC_CACHE],
            (unsigned long long)total[MC_REPLAY], (unsigned long long)total[MC_BUILT], (unsigned long long)total[MC_REPEAT],
            (unsigned long long)total[MC_NULL], (unsigned long long)total[MC_PREBUILT]);
    for (size_t i = 0; i < n; i++) {
        const uint64_t *m = (const uint64_t *)(uintptr_t)list[i].metadata;
        uint64_t kind = m[0] > 0x7ff ? 0 : m[0];
        const char *k = kind == 0 ? "class" : kind == 0x200 ? "struct" : kind == 0x201 ? "enum" : kind == 0x202 ? "optional" :
                        kind == 0x301 ? "tuple" : kind == 0x302 ? "function" : kind == 0x303 ? "existential" :
                        kind == 0x304 ? "metatype" : kind == 0x306 ? "existential-metatype" : kind == 0x307 ? "extended-existential" : "other";
        int guest = (kind == 0x200 || kind == 0x201 || kind == 0x202) && m[1] && hao_image_for_addr(m[1]) != NULL;
        type_name t = name ? name(m, true) : (type_name){"?", 1};
        hao_diag_prefix(f);
        fprintf(f, "hao-metadata-built kind=%s descriptor=%s entry=%s type=%.*s\n", k,
                kind == 0x200 || kind == 0x201 || kind == 0x202 ? (guest ? "guest" : "native") : "-",
                entry_names[list[i].entry], (int)(t.length > 2000 ? 2000 : t.length), t.text);
    }
#ifdef HAO_METADATA_CAPTURE
    /* The observer is linked only in a dedicated capture build. Invoke it on
     * the explicit snapshot queue, outside the counter lock and never from a
     * native-call/signal path or during process teardown. */
    if (!strcmp(why, "notify")) {
        extern void hao_metadata_capture(FILE *, const uint64_t *, size_t);
        uint64_t *roots = n ? malloc(n * sizeof *roots) : NULL;
        if (!n || roots) {
            for (size_t i = 0; i < n; ++i) roots[i] = list[i].metadata;
            hao_metadata_capture(f, roots, n);
        } else fprintf(f, "hao-metadata-capture: root allocation failed\n");
        free(roots);
    }
#endif
    hao_diag_block_end(&blk);
    free(list);
}
