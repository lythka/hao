/* The runtime's own guest-record code, compiled unchanged into the host
 * fixture (tests/host/swmd_real.c): src/swmd_runtime.c and the graph code it
 * includes. The fixture calls the check admission applies to every guest
 * type argument (graph_fixed_guest_type: the guest mapping checks, the
 * fixed-type rule at launch and singleton readiness in a later pass), with
 * the fixture's compiled Swift library standing in for the guest image.
 * Only the runtime services that code calls outside these checks are stubbed. */
#include "../../src/swmd_runtime.c"
#include <pthread.h>
#include <stdarg.h>

int hao_verbose;
void hao_log_line(const char *fmt, ...)
{
    if (!getenv("SWMD_REAL_TRACE")) return;
    va_list ap;
    va_start(ap, fmt); vfprintf(stderr, fmt, ap); va_end(ap);
}
bool hao_aot_generation(uint8_t out[16]) { memset(out, 0, 16); return true; }
int hao_aot_current_dirs(hao_aot_dir *dirs) { (void)dirs; return 0; }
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

/* Launch admission of a region entry for the image at IMAGE, through the
 * runtime's own graph_admit_entry, with PROVIDER as the cache family's header
 * (version 2: every family at launch; version 3: generic records at first
 * request, through graph_miss stored in the header). The guest image is the
 * fixture library, described as hao describes a main image. */
static hao_image prod_guest;
static context prod_context;
__attribute__((visibility("default"))) bool swmd_real_prod_install(uintptr_t image, const uint8_t uuid[16],
                                                                   const uint8_t cdhash[20], const void *entry,
                                                                   size_t size, hao_swmd_provider *provider,
                                                                   unsigned *adopted)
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
    if (!init_context(&prod_context, g)) return false;
    hao_swmd_foreign_track(image, hi);
    memset(graph_regions, 0, sizeof graph_regions); graph_region_next = 0; graph_regions_on = true;
    bool ok = graph_admit_entry(&prod_context, entry, size, provider, false, adopted);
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
