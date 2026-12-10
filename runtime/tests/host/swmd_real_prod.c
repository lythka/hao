/* The runtime's own guest-record code, compiled unchanged into the host
 * fixture (tests/host/swmd_real.c): src/bridge/swift/swmd_runtime.c and the graph code it
 * includes. The fixture calls the check admission applies to every guest
 * type argument (graph_fixed_guest_type: the guest mapping checks, the
 * fixed-type rule at launch and singleton readiness in a later pass), with
 * the fixture's compiled Swift library standing in for the guest image.
 * Only the runtime services that code calls outside these checks are stubbed. */
#include "../../src/bridge/swift/swmd_runtime.c"
#include <pthread.h>
#include <stdarg.h>
#include <mach-o/dyld.h>

/* The runtime's log lines (hao_verbose levels) are kept for the fixture, which
 * reads the admission summaries; SWMD_REAL_TRACE also prints them. */
int hao_verbose;
__attribute__((visibility("default"))) char swmd_real_prod_log[16384];
void hao_log_line(const char *fmt, ...)
{
    static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
    va_list ap;
    pthread_mutex_lock(&lock);
    size_t used = strlen(swmd_real_prod_log);
    va_start(ap, fmt); vsnprintf(swmd_real_prod_log + used, sizeof swmd_real_prod_log - used, fmt, ap); va_end(ap);
    pthread_mutex_unlock(&lock);
    if (!getenv("SWMD_REAL_TRACE")) return;
    va_start(ap, fmt); vfprintf(stderr, fmt, ap); va_end(ap);
}
bool hao_aot_generation(uint8_t out[16]) { memset(out, 0, 16); return true; }
int hao_aot_current_dirs(hao_aot_dir *dirs) { (void)dirs; return 0; }
int hao_swmd_region_dirs(hao_aot_dir *dirs) { (void)dirs; return 0; }   /* no region file: the cache's own region */
int hao_aot_open_trusted(const hao_aot_dir *d, const char *name, struct stat *st, char *why, size_t n)
{
    (void)d; (void)name; (void)st; (void)why; (void)n;
    return -1;
}
void hao_metacount_prebuilt(uint64_t metadata) { (void)metadata; }
uint64_t hao_thunk_target(uint64_t thunk) { (void)thunk; return 0; }
uint64_t hao_sig_thunk_target(uint64_t thunk) { (void)thunk; return 0; }
uint64_t hao_swiftmeta_island_target(uint64_t entry) { (void)entry; return 0; }

/* graph_fixed_guest_type for an argument of the image whose Mach-O header is
 * at IMAGE, at launch (late false) or in a later pass. Passes run one at a
 * time, as on the target's serial queue. */
__attribute__((visibility("default"))) bool swmd_real_guest_ready(uintptr_t image, uintptr_t address, bool late)
{
    static pthread_mutex_t one = PTHREAD_MUTEX_INITIALIZER;
    pthread_mutex_lock(&one);
    static hao_image guest;
    guest.base = image;
    context c = {.guest = &guest};
    bool ready = graph_fixed_guest_type(&c, address, late);
    pthread_mutex_unlock(&one);
    return ready;
}

/* ---- a generic class record through the runtime's own admission code ----
 *
 * The record for _ContiguousArrayStorage<ARGUMENT> is made from TEMPLATE (an
 * instantiation over another argument, made by libswiftCore) the way the
 * producer writes one: every pointer word becomes a relocation (LOCAL inside
 * the allocation, CACHE into the shared cache, GUEST into the fixture image,
 * which stands in for the guest), the key argument a GUEST reference. Then the
 * runtime's graph_prepare (relocations into writable storage), graph_shape
 * (graph_class_shape: guest key readiness, the class check, a static
 * superclass in a loaded image), graph_publish (Objective-C registration) and
 * graph_enroll (ENROLL, Swift's registration) run under hao_swmd_admit.
 * FLIP, when nonzero, is xored into the record's word at byte FLIP_AT from
 * its address point (the class flags word, the RO data's flags and
 * instanceStart word): the check must refuse it. Returns the outcome (GR_*);
 * *CANDIDATE is the storage copy. */
/* The fixture image as the guest: its sections, as the loader records them. */
static hao_image guest;
static void fixture_guest(uintptr_t image)
{
    memset(&guest, 0, sizeof guest);
    guest.base = image;
    const struct mach_header_64 *h = (const void *)image;
    intptr_t slide = 0;
    for (uint32_t i = 0; i < _dyld_image_count(); i++)
        if ((uintptr_t)_dyld_get_image_header(i) == image) slide = _dyld_get_image_vmaddr_slide(i);
    const struct load_command *lc = (const void *)(h + 1);
    for (uint32_t i = 0; i < h->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
        if (lc->cmd != LC_SEGMENT_64) continue;
        const struct segment_command_64 *seg = (const void *)lc;
        const struct section_64 *sect = (const void *)(seg + 1);
        for (uint32_t j = 0; j < seg->nsects && guest.nsects < 128; j++, guest.nsects++) {
            strlcpy(guest.sects[guest.nsects].seg, sect[j].segname, 17);
            strlcpy(guest.sects[guest.nsects].sect, sect[j].sectname, 17);
            guest.sects[guest.nsects].addr = sect[j].addr + slide;
            guest.sects[guest.nsects].size = sect[j].size;
            guest.sects[guest.nsects].flags = sect[j].flags;
        }
    }
}
__attribute__((visibility("default"))) unsigned swmd_real_class_admit(uintptr_t image, hao_swmd_provider *provider,
    generic_fn *enroll, bool late, uintptr_t template, uintptr_t argument, size_t flip_at, uint64_t flip,
    uintptr_t *candidate)
{
    fixture_guest(image);
    static context c;
    c = (context){.guest = &guest, .generic = enroll};
    graph_placement p = {.context = &c, .provider = provider};
    const void *(*cache_range)(size_t *) = dlsym(RTLD_DEFAULT, "_dyld_get_shared_cache_range");
    p.cache = (uintptr_t)cache_range(&p.cache_size);
    /* The template's allocation, from its descriptor and pattern. */
    const uintptr_t *tm = (const void *)template;
    uintptr_t descriptor = tm[8];
    const uint32_t *d = (const void *)descriptor;
    const uint16_t *pattern = (const void *)(descriptor + 48 + (intptr_t)(int32_t)d[12]);
    unsigned negative = d[6], positive = d[7], argument_slot = positive - d[8];
    size_t before = 8u * negative, size = 8u * ((size_t)negative + positive + pattern[18] + pattern[19]);
    uintptr_t from = template - before;
    uint8_t *data = calloc(1, size);
    hao_swmd_graph_relocation *rel = calloc(size / 8, sizeof *rel);
    unsigned n = 0;
    for (size_t o = 0; o < size; o += 8) {
        uintptr_t w; memcpy(&w, (const void *)(from + o), 8);
        hao_swmd_graph_ref r = {0};
        if (o == before + 8u * argument_slot) r = (hao_swmd_graph_ref){HAO_SWMD_REF_GUEST, 0, argument - image, 0};
        else if (w >= from && w - from < size) r = (hao_swmd_graph_ref){HAO_SWMD_REF_LOCAL, 0, w - from, 0};
        else if (w >= p.cache && w - p.cache < p.cache_size) r = (hao_swmd_graph_ref){HAO_SWMD_REF_CACHE, 0, w - p.cache, 0};
        else if (w >= image && guest_range(&guest, w, 1)) r = (hao_swmd_graph_ref){HAO_SWMD_REF_GUEST, 0, w - image, 0};
        else memcpy(data + o, &w, 8);
        if (r.kind) rel[n++] = (hao_swmd_graph_relocation){o, r};
    }
    if (flip) {
        uintptr_t w; memcpy(&w, data + before + flip_at, 8);
        if (w == 0 || flip_at % 8 || before + flip_at + 8 > size) return GR_COUNT;   /* a literal word of the record */
        bool relocated = false;
        for (unsigned k = 0; k < n; k++) relocated |= rel[k].offset == before + flip_at;
        if (relocated) return GR_COUNT;
        w ^= flip; memcpy(data + before + flip_at, &w, 8);
    }
    static hao_swmd_graph_object object;
    static hao_swmd_graph_ref keys[2];
    object = (hao_swmd_graph_object){HAO_SWMD_GENERIC, 0, 2, 1, 0, n, 0, size, before};
    keys[0] = (hao_swmd_graph_ref){HAO_SWMD_REF_CACHE, 0, descriptor - p.cache, 0};
    keys[1] = (hao_swmd_graph_ref){HAO_SWMD_REF_GUEST, 0, argument - image, 0};
    static hao_swmd_graph_header header;                /* an entry declaring class records */
    header.features = HAO_SWMD_GRAPH_CLASSES; header.base.records = 1;
    p.view = (hao_swmd_graph_view){.header = &header, .objects = &object, .keys = keys, .relocations = rel, .data = data,
                                   .data_size = size};
    p.storage = data;                                  /* the runtime's writable copy */
    p.values = calloc(1, sizeof *p.values); p.keys = calloc(2, sizeof *p.keys); p.arguments = calloc(2, sizeof *p.arguments);
    p.ready = calloc(1, 1); p.guest_keys = calloc(1, 1);
    uint8_t *why = calloc(1, 1);
    p.entries = calloc(1, sizeof *p.entries); p.map = calloc(1, sizeof *p.map);
    static int8_t kind_of[1] = {-1};                   /* not a pack */
    p.kind_of = kind_of; p.packed = calloc(1, 1); p.provisional = calloc(1, 1); p.settled = calloc(1, 1);
    uintptr_t constructor; bool is_guest, packed; hao_swmd_pack_layout layout;
    if (!graph_reference(&p, 0, &keys[0], &constructor, &is_guest) ||
        !graph_generic_shape(&object, constructor, true, &packed, &layout) || packed)
        return GR_KEY;
    p.entries[0] = (hao_swmd_provider_entry){constructor, p.keys + 1, NULL, HAO_SWMD_GENERIC, 1, 1, 0};
    static hao_swmd_provider_entry *by_object[1];
    static unsigned object_of[1];
    by_object[0] = &p.entries[0]; object_of[0] = 0;
    hao_swmd_admission a = {.view = &p.view, .n = 1, .provider = provider, .map = p.map, .entries = p.entries,
                            .by_object = by_object, .object_of = object_of, .values = p.values, .requests = p.arguments,
                            .ready = p.ready, .why = why, .guest_keys = p.guest_keys, .late = late, .ctx = &p,
                            .prepare = graph_prepare, .shape = graph_shape, .enroll = graph_enroll,
                            .adopted = graph_adopted, .publish = graph_publish};
    unsigned registered = 0, adopted = 0; bool published;
    p.late = late;
    bool ok = hao_swmd_admit(&a, &registered, &adopted, &published);
    *candidate = (uintptr_t)data + before;
    if (!ok) return GR_COUNT;
    return p.ready[0] == 1 && registered == 1 ? GR_OK : why[0] ? why[0] : GR_DEPENDENCY;
}

/* ---- the runtime's shape check of the other kinds ----
 *
 * METADATA is an object Swift's runtime made (tuple, function, existential,
 * metatype, Objective-C class wrapper); it is copied into storage as a record
 * of family AUXILIARY with key CONSTRUCTOR + ARGS (KINDS: each argument's
 * reference kind, GUEST for the fixture image's types) and checked by
 * graph_object_shape, as launch admission checks a region record. FLIP_WORD
 * >= 0 xors FLIP into that word of the copy (from the address point). */
__attribute__((visibility("default"))) unsigned swmd_real_shape(uintptr_t image, uintptr_t metadata, uintptr_t constructor,
    const uintptr_t *args, const uint32_t *kinds, unsigned count, int flip_word, uintptr_t flip)
{
    fixture_guest(image);
    static context c;
    c = (context){.guest = &guest};
    graph_placement p = {.context = &c};
    const void *(*cache_range)(size_t *) = dlsym(RTLD_DEFAULT, "_dyld_get_shared_cache_range");
    p.cache = (uintptr_t)cache_range(&p.cache_size);
    enum { BEFORE = 8, AFTER = 256 };
    uint8_t *data = malloc(BEFORE + AFTER);
    memcpy(data, (const void *)(metadata - BEFORE), BEFORE + AFTER);
    if (flip_word >= 0) { uintptr_t w; memcpy(&w, data + BEFORE + 8 * flip_word, 8); w ^= flip; memcpy(data + BEFORE + 8 * flip_word, &w, 8); }
    static hao_swmd_graph_object object;
    static hao_swmd_graph_ref keys[64];
    static uintptr_t resolved[64];
    object = (hao_swmd_graph_object){HAO_SWMD_AUXILIARY, 0, count + 1, 0, 0, 0, 0, BEFORE + AFTER, BEFORE};
    keys[0] = (hao_swmd_graph_ref){HAO_SWMD_REF_CACHE, 0, constructor - p.cache, 0};
    resolved[0] = constructor;
    for (unsigned i = 0; i < count; i++) { keys[i + 1] = (hao_swmd_graph_ref){kinds[i], 0, 0, 0}; resolved[i + 1] = args[i]; }
    static hao_swmd_graph_header header;
    header.base.records = 1;
    p.view = (hao_swmd_graph_view){.header = &header, .objects = &object, .keys = keys, .data = data,
                                   .data_size = BEFORE + AFTER};
    p.storage = data; p.keys = resolved;
    static int8_t kind_of[1] = {-1};
    static uint8_t not_packed[1];
    p.kind_of = kind_of; p.packed = not_packed;
    unsigned why = graph_object_shape(&p, 0, args);
    free(data);
    return why;
}

/* Launch admission of a region entry for the image at IMAGE, through the
 * runtime's own graph_admit_entry, with PROVIDER as the cache family's header
 * (version 2: every family at launch; version 3: generic records at first
 * request, through graph_miss stored in the header). LATE: a version 2 later
 * pass instead (graph_late_pass: generic records only). The guest image is the
 * fixture library, described as hao describes a main image. */
static hao_image prod_guest;
__attribute__((visibility("default"))) bool swmd_real_prod_install(uintptr_t image, const uint8_t uuid[16],
                                                                   const uint8_t cdhash[20], const void *entry,
                                                                   size_t size, hao_swmd_provider *provider,
                                                                   bool late, unsigned *adopted)
{
    const struct mach_header_64 *h = (const void *)image;
    hao_image *g = &prod_guest;
    memset(g, 0, sizeof *g);
    g->base = image;
    uintptr_t slide = 0, lo = UINTPTR_MAX, hi = 0;
    const struct load_command *lc = (const void *)(h + 1);
    for (uint32_t i = 0; i < h->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize))
        if (lc->cmd == LC_SEGMENT_64 && !strcmp(((const struct segment_command_64 *)lc)->segname, "__TEXT"))
            slide = image - ((const struct segment_command_64 *)lc)->vmaddr;
    lc = (const void *)(h + 1);
    for (uint32_t i = 0; i < h->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
        if (lc->cmd != LC_SEGMENT_64) continue;
        const struct segment_command_64 *seg = (const void *)lc;
        if (!strcmp(seg->segname, "__LINKEDIT") || !seg->vmsize) continue;
        if (seg->vmaddr + slide < lo) lo = seg->vmaddr + slide;
        if (seg->vmaddr + slide + seg->vmsize > hi) hi = seg->vmaddr + slide + seg->vmsize;
        const struct section_64 *s = (const void *)(seg + 1);
        for (uint32_t j = 0; j < seg->nsects && g->nsects < 128; j++, g->nsects++) {
            memcpy(g->sects[g->nsects].seg, s[j].segname, 16); memcpy(g->sects[g->nsects].sect, s[j].sectname, 16);
            g->sects[g->nsects].addr = s[j].addr + slide; g->sects[g->nsects].size = s[j].size;
            g->sects[g->nsects].flags = s[j].flags;
        }
    }
    g->vmsize = hi - image;
    memcpy(g->uuid, uuid, 16); g->has_uuid = true;
    memcpy(g->cdhash, cdhash, 20); g->cdhash_type = 2;
    /* On the stack, as the runtime's launch path has it (swmd_graph_runtime.inc): first requests come after this
     * frame is gone, so admission must not keep a pointer to it (laptop1 2026-12-07: graph_normalize read it). */
    context c;
    if (!init_context(&c, g)) return false;
    hao_swmd_foreign_track(image, hi);
    memset(graph_regions, 0, sizeof graph_regions); graph_region_next = 0; graph_regions_on = true;
    bool ok = graph_admit_entry(&c, entry, size, provider, late, adopted);
    memset(&c, 0xa5, sizeof c);   /* what a later frame leaves there */
    graph_regions_on = false;
    return ok;
}
/* An object's state and value after first requests (swmd_admit.h). */
__attribute__((visibility("default"))) unsigned swmd_real_prod_state(unsigned object, uintptr_t *value, unsigned *why)
{
    __typeof__(graph_ondemand) d = __atomic_load_n(&graph_ondemand, __ATOMIC_ACQUIRE);
    if (!d || object >= d->a.n) return 255;
    unsigned state = __atomic_load_n(&d->a.ready[object], __ATOMIC_ACQUIRE);
    if (value) *value = d->a.values[object];
    if (why) *why = d->a.why[object];
    return state;
}
/* The hook's counters: calls, calls without a record, admitted, refused,
 * nanoseconds spent without a record and deciding. */
__attribute__((visibility("default"))) void swmd_real_prod_counters(uint64_t out[6])
{
    __typeof__(graph_ondemand) d = __atomic_load_n(&graph_ondemand, __ATOMIC_ACQUIRE);
    memset(out, 0, 6 * sizeof *out);
    if (!d) return;
    out[0] = d->calls; out[1] = d->unknown; out[2] = d->admitted; out[3] = d->refused;
    out[4] = d->lookup_ns; out[5] = d->decide_ns;
}
/* Foreign copies of the image at IMAGE are observed from now on, as the
 * region path starts observing before launch admission (swmd_ready.h). */
__attribute__((visibility("default"))) void swmd_real_prod_track(uintptr_t image)
{
    const struct mach_header_64 *h = (const void *)image;
    uintptr_t slide = 0, hi = 0;
    const struct load_command *lc = (const void *)(h + 1);
    for (uint32_t i = 0; i < h->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize))
        if (lc->cmd == LC_SEGMENT_64 && !strcmp(((const struct segment_command_64 *)lc)->segname, "__TEXT"))
            slide = image - ((const struct segment_command_64 *)lc)->vmaddr;
    lc = (const void *)(h + 1);
    for (uint32_t i = 0; i < h->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
        const struct segment_command_64 *seg = (const void *)lc;
        if (lc->cmd == LC_SEGMENT_64 && strcmp(seg->segname, "__LINKEDIT") && seg->vmaddr + slide + seg->vmsize > hi)
            hi = seg->vmaddr + slide + seg->vmsize;
    }
    hao_swmd_foreign_track(image, hi);
}
