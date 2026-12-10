/* Prebuilt guest Swift metadata from the cache family's guest region. Swift
 * owns canonical identity: records are offered through the cache's metadata
 * provider and Swift's own lookup, never returned by a guest-only side table.
 * Unsupported records leave ordinary construction in place.
 * This file holds the process identity and range checks; admission is
 * swmd_graph_runtime.inc. */
#include "hao/runtime.h"
#include "hao/macho.h"
#include "hao/aot.h"
#include "hao/swmd.h"
#include <dispatch/dispatch.h>
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <mach-o/loader.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

extern bool _dyld_get_shared_cache_uuid(unsigned char uuid[16]);
typedef struct { const void *value; uintptr_t state; } md_response;
typedef md_response __attribute__((swiftcall)) generic_fn(uintptr_t, const void *const *, const void *);
typedef struct {
    const hao_image *guest;
    uintptr_t swift;
    const void *descriptor;
    generic_fn *generic;
    hao_swmd_identity identity;
} context;

static bool native_uuid(uintptr_t base, uint8_t uuid[16])
{
    const struct mach_header_64 *h = (const void *)base;
    if (h->magic != MH_MAGIC_64 || h->sizeofcmds > (1u << 20)) return false;
    const char *p = (const char *)(h + 1), *end = p + h->sizeofcmds;
    for (unsigned i = 0; i < h->ncmds; i++) {
        if (end - p < (ptrdiff_t)sizeof(struct load_command)) return false;
        const struct load_command *c = (const void *)p;
        if (c->cmdsize < sizeof *c || c->cmdsize > (size_t)(end - p)) return false;
        if (c->cmd == LC_UUID && c->cmdsize == sizeof(struct uuid_command)) {
            memcpy(uuid, ((const struct uuid_command *)c)->uuid, 16); return true;
        }
        p += c->cmdsize;
    }
    return false;
}

/* Check exact segments, not a span covering shared-cache holes. The native
 * header belongs to a loaded image, never to bytes provided by the artifact. */
static bool native_range(uintptr_t base, uintptr_t address, size_t size, bool code)
{
    if (address < base || size > UINTPTR_MAX - address) return false;
    const struct mach_header_64 *h = (const void *)base;
    const char *p = (const char *)(h + 1), *end = p + h->sizeofcmds;
    uintptr_t preferred = UINTPTR_MAX;
    for (unsigned i = 0; i < h->ncmds && p + sizeof(struct load_command) <= end; i++) {
        const struct load_command *c = (const void *)p;
        if (c->cmdsize < sizeof *c || c->cmdsize > (size_t)(end - p)) return false;
        if (c->cmd == LC_SEGMENT_64 && c->cmdsize >= sizeof(struct segment_command_64)) {
            const struct segment_command_64 *s = (const void *)c;
            if (!strcmp(s->segname, "__TEXT")) preferred = s->vmaddr;
        }
        p += c->cmdsize;
    }
    if (preferred == UINTPTR_MAX || base < preferred) return false;
    uintptr_t slide = base - preferred;
    p = (const char *)(h + 1);
    for (unsigned i = 0; i < h->ncmds && p + sizeof(struct load_command) <= end; i++) {
        const struct load_command *c = (const void *)p;
        if (c->cmdsize < sizeof *c || c->cmdsize > (size_t)(end - p)) return false;
        if (c->cmd == LC_SEGMENT_64 && c->cmdsize >= sizeof(struct segment_command_64)) {
            const struct segment_command_64 *s = (const void *)c;
            uintptr_t lo = s->vmaddr + slide;
            if (s->vmaddr <= UINTPTR_MAX - slide && s->vmsize <= UINTPTR_MAX - lo &&
                (s->initprot & (code ? 4 : 1)) && address >= lo && address + size <= lo + s->vmsize) return true;
        }
        p += c->cmdsize;
    }
    return false;
}
static bool guest_range(const hao_image *g, uintptr_t a, size_t n)
{
    if (!g || n > UINTPTR_MAX - a) return false;
    /* identity_ranges includes unreadable segments. Require a readable
     * segment from the loaded image's commands as well. */
    return native_range(g->base, a, n, false);
}
static uint32_t word32(const void *p) { uint32_t v; memcpy(&v, p, sizeof v); return v; }

static bool init_context(context *c, const hao_image *guest)
{
    memset(c, 0, sizeof *c);
    if (!guest || !guest->has_uuid || !guest->cdhash_type) return false;
    void *lib = dlopen("/usr/lib/swift/libswiftCore.dylib", RTLD_NOW | RTLD_LOCAL);
    if (!lib) return false;
    c->descriptor = dlsym(lib, "$sSqMn");
    c->generic = (generic_fn *)dlsym(lib, "swift_getGenericMetadata");
    Dl_info info;
    if (!c->descriptor || !c->generic || !dladdr(c->descriptor, &info) || !info.dli_fbase) return false;
    c->swift = (uintptr_t)info.dli_fbase;
    c->guest = guest;
    if (!hao_aot_generation(c->identity.generator) || !_dyld_get_shared_cache_uuid(c->identity.cache) ||
        !native_uuid(c->swift, c->identity.swift)) return false;
    memcpy(c->identity.guest, guest->uuid, 16);
    memcpy(c->identity.cdhash, guest->cdhash, 20);
    c->identity.hash_type = guest->cdhash_type;
    /* Pinned structural ABI: Optional is a one-type-argument generic enum,
     * the profiled inverse requirement (no witness key), no packs, one payload,
     * one empty case, and trailing flags.
     * The loaded Swift and cache UUIDs additionally pin the actual implementation. */
    const uint32_t *d = c->descriptor;
    if (!native_range(c->swift, (uintptr_t)d, 44, false)) return false;
    uintptr_t pattern = (uintptr_t)&d[8] + (int32_t)d[8];
    if (!native_range(c->swift, pattern, 12, false) || !hao_swmd_optional_abi(d, word32((const void *)(pattern + 8)))) return false;
    return true;
}

#include "swmd_graph_runtime.inc"
