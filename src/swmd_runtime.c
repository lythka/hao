/* .swmd v1 consumer. Swift owns canonical identity: the candidate is inserted
 * with swift_getCanonicalSpecializedMetadata, never returned by a guest-only
 * side table. Unsupported records leave ordinary construction in place. */
#include "hao/runtime.h"
#include "hao/macho.h"
#include "hao/aot.h"
#include "hao/swmd.h"
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <mach-o/loader.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#ifdef HAO_TEST_SWITCHES
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <sys/mman.h>
#endif

extern bool _dyld_get_shared_cache_uuid(unsigned char uuid[16]);
typedef struct { const void *value; uintptr_t state; } md_response;
typedef md_response __attribute__((swiftcall)) canonical_fn(uintptr_t, const void *, const void **);
typedef md_response __attribute__((swiftcall)) generic_fn(uintptr_t, const void *const *, const void *);
typedef struct {
    const hao_image *guest;
    uintptr_t swift;
    const void *descriptor;
    canonical_fn *canonical;
    generic_fn *generic;
    hao_swmd_identity identity;
} context;
typedef struct { uint64_t metadata[5], witnesses[14]; const void *canonical; } placed_record;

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
static bool range(const context *c, unsigned kind, uintptr_t a, size_t n)
{
    return kind == HAO_SWMD_GUEST ? guest_range(c->guest, a, n) : native_range(c->swift, a, n, false);
}
static uint32_t word32(const void *p) { uint32_t v; memcpy(&v, p, sizeof v); return v; }

/* Only non-generic, non-initialized, fixed-layout POD struct arguments. Merely
 * residing in an image is insufficient: singleton and resilient metadata may
 * be writable templates that an accessor must initialize before use. */
static bool static_argument(const context *c, unsigned kind, uintptr_t a)
{
    if (a % 8 || a < 8 || !range(c, kind, a - 8, 24)) return false;
    uint64_t m[3];
    for (unsigned i = 0; i < 3; i++) if (!hao_probe_read8(a - 8 + 8 * i, &m[i])) return false;
    if (m[1] != 0x200 || !range(c, kind, m[2], 32)) return false;
    uint32_t d[8];
    for (unsigned i = 0; i < 4; i++) {
        uint64_t word;
        if (!hao_probe_read8(m[2] + 8 * i, &word)) return false;
        memcpy(d + 2 * i, &word, 8);
    }
    if ((d[0] & 0x1f) != 17 || (d[0] & 0x80) || ((d[0] >> 16) & 3) || d[5] > 64 ||
        (d[5] && (d[6] < 2 || d[6] > 256 || a > UINTPTR_MAX - 8 * d[6] ||
                    !range(c, kind, a + 8 * d[6], 4 * d[5])))) return false;
    uint64_t size, stride, flags;
    if (!m[0] || m[0] > UINTPTR_MAX - 88 || !hao_probe_read8(m[0] + 64, &size) ||
        !hao_probe_read8(m[0] + 72, &stride) || !hao_probe_read8(m[0] + 80, &flags)) return false;
    return hao_swmd_pod_layout(size, stride, flags, false);
}

static bool init_context(context *c, const hao_image *guest)
{
    memset(c, 0, sizeof *c);
    if (!guest || !guest->has_uuid || !guest->cdhash_type) return false;
    void *lib = dlopen("/usr/lib/swift/libswiftCore.dylib", RTLD_NOW | RTLD_LOCAL);
    if (!lib) return false;
    c->descriptor = dlsym(lib, "$sSqMn");
    c->canonical = (canonical_fn *)dlsym(lib, "swift_getCanonicalSpecializedMetadata");
    c->generic = (generic_fn *)dlsym(lib, "swift_getGenericMetadata");
    Dl_info info;
    if (!c->descriptor || !c->canonical || !c->generic || !dladdr(c->descriptor, &info) || !info.dli_fbase) return false;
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
     * The file's Swift/cache UUIDs additionally pin the actual implementation. */
    const uint32_t *d = c->descriptor;
    if (!native_range(c->swift, (uintptr_t)d, 44, false)) return false;
    uintptr_t pattern = (uintptr_t)&d[8] + (int32_t)d[8];
    if (!native_range(c->swift, pattern, 12, false) || !hao_swmd_optional_abi(d, word32((const void *)(pattern + 8)))) return false;
    return true;
}

/* Validate ALL relocations before exposing any candidate to Swift. Once even
 * one record is registered, the complete allocation is retained permanently:
 * Swift can retain a candidate even when later work fails or another thread
 * wins the canonical race. There is no unsafe rollback of canonical identity. */
static const void *install(context *c, const void *data, size_t size, unsigned *adopted)
{
    hao_swmd_view view;
    if (!hao_swmd_validate(data, size, &c->identity, &view)) return NULL;
    unsigned count = view.header->records;
    placed_record *p = calloc(count, sizeof *p);
    if (!p) return NULL;
    for (unsigned i = 0; i < count; i++) {
        const hao_swmd_record *r = &view.records[i];
        memcpy(p[i].metadata, r->metadata, sizeof r->metadata);
        memcpy(p[i].witnesses, r->witnesses, sizeof r->witnesses);
        if (r->metadata[2] > UINTPTR_MAX - c->swift || c->swift + r->metadata[2] != (uintptr_t)c->descriptor) goto invalid;
        p[i].metadata[0] = (uintptr_t)p[i].witnesses;
        p[i].metadata[2] = (uintptr_t)c->descriptor;
        if (r->argument_kind == HAO_SWMD_RECORD) p[i].metadata[3] = (uintptr_t)&p[r->argument_record].metadata[1];
        else {
            uintptr_t base = r->argument_kind == HAO_SWMD_GUEST ? c->guest->base : c->swift;
            if (r->argument_offset > UINTPTR_MAX - base || !static_argument(c, r->argument_kind, base + r->argument_offset)) goto invalid;
            p[i].metadata[3] = base + r->argument_offset;
        }
        for (unsigned j = 0; j < 14; j++) if (j < 8 || j > 10) {
            if (r->witnesses[j] > UINTPTR_MAX - c->swift || !native_range(c->swift, c->swift + r->witnesses[j], 1, true)) goto invalid;
            p[i].witnesses[j] += c->swift;
        }
    }
    for (unsigned i = 0; i < count; i++) {
        const hao_swmd_record *r = &view.records[i];
        if (r->argument_kind == HAO_SWMD_RECORD) p[i].metadata[3] = (uintptr_t)p[r->argument_record].canonical;
        md_response response = c->canonical(0, &p[i].metadata[1], &p[i].canonical);
        if (!response.value || response.state || p[i].canonical != response.value) return NULL; /* retained */
        if (response.value == &p[i].metadata[1]) {
            ++*adopted;
            hao_metacount_prebuilt((uintptr_t)response.value);
        }
    }
    return p[count - 1].canonical; /* p retained for process lifetime */
invalid:
    free(p);
    return NULL;
}

static const void *load(context *c, const hao_aot_dir *dir, const char *name, unsigned *adopted)
{
    struct stat st;
    char why[200];
    int fd = hao_aot_open_trusted(dir, name, &st, why, sizeof why);
    if (fd < 0) return NULL;
    size_t limit = sizeof(hao_swmd_header) + HAO_SWMD_MAX_RECORDS * sizeof(hao_swmd_record);
    if (st.st_size < (off_t)sizeof(hao_swmd_header) || (uint64_t)st.st_size > limit ||
        ((dir->kind == HAO_AOT_SYS || dir->kind == HAO_AOT_SYS_RO) && st.st_gid != 0)) { close(fd); return NULL; }
    size_t n = (size_t)st.st_size, got = 0;
    void *data = malloc(n);
    while (data && got < n) {
        ssize_t k = pread(fd, (char *)data + got, n - got, (off_t)got);
        if (k < 0 && errno == EINTR) continue;
        if (k <= 0) break;
        got += (size_t)k;
    }
    close(fd);
    const void *result = data && got == n ? install(c, data, n, adopted) : NULL;
    free(data);
    return result;
}

void hao_swmd_start(const hao_image *guest)
{
    if (!guest || !guest->has_uuid || !guest->cdhash_type) return;
    char name[48];
    for (unsigned i = 0; i < 16; i++) snprintf(name + i * 2, 3, "%02x", guest->uuid[i]);
    strlcat(name, ".swmd", sizeof name);
    hao_aot_dir dirs[HAO_AOT_MAX_DIRS];
    int count = hao_aot_current_dirs(dirs);
    for (int i = 0; i < count; i++) {
        /* Avoid loading Swift or touching metadata in processes with no file.
         * This existence check is not admission; load reopens with AOT trust. */
        struct stat st;
        char why[200];
        int fd = hao_aot_open_trusted(&dirs[i], name, &st, why, sizeof why);
        if (fd < 0) continue;
        close(fd);
        context c;
        if (!init_context(&c, guest)) return;
        unsigned adopted = 0;
        if (load(&c, &dirs[i], name, &adopted)) {
            HAO_LOG(1, "swmd: %s: %u Optional records adopted\n", name, adopted);
            return;
        }
    }
}

#include "swmd_graph_runtime.inc"

#ifdef HAO_TEST_SWITCHES
/* Source-fixture producer only. General discovery/build/equivalence tooling
 * belongs outside the distribution. Mode0 writes one/two already-built
 * supported records; mode1 reads through the production trust/loader path.
 * Fresh-process build-twice and value gates are enforced by the test driver. */
const void *hao_swmd_fixture(const void *argument, const char *path, int mode, unsigned depth)
{
    if (!hao_test_switches || !argument || !path || path[0] != '/' || !depth || depth > 2) return NULL;
    context c;
    if (!init_context(&c, hao_image_for_addr((uintptr_t)argument))) { HAO_LOG(0, "swmd-fixture: context refused arg=%p image=%p\n", argument, (void *)hao_image_for_addr((uintptr_t)argument)); return NULL; }
    if (mode == 6) {
        /* A loaded image's declared readable segment can have its protection
         * revoked later. Prove guarded metadata reads refuse that case. */
        mach_vm_address_t address = (uintptr_t)argument;
        mach_vm_size_t extent;
        vm_region_basic_info_data_64_t info;
        mach_msg_type_number_t count = VM_REGION_BASIC_INFO_COUNT_64;
        mach_port_t object = MACH_PORT_NULL;
        if (mach_vm_region(mach_task_self(), &address, &extent, VM_REGION_BASIC_INFO_64,
                           (vm_region_info_t)&info, &count, &object) != KERN_SUCCESS) return NULL;
        if (object != MACH_PORT_NULL) mach_port_deallocate(mach_task_self(), object);
        size_t page_size = (size_t)sysconf(_SC_PAGESIZE);
        uintptr_t page = (uintptr_t)argument & ~(page_size - 1);
        if (mprotect((void *)page, page_size, PROT_NONE)) return NULL;
        bool refused = !static_argument(&c, HAO_SWMD_GUEST, (uintptr_t)argument);
        if (mprotect((void *)page, page_size, info.protection)) _exit(125);
        return refused ? argument : NULL;
    }
    if (mode == 1) {
        char copy[1024];
        if (strlcpy(copy, path, sizeof copy) >= sizeof copy) return NULL;
        char *slash = strrchr(copy, '/');
        if (!slash || slash == copy) return NULL;
        *slash++ = 0;
        hao_aot_dir dir = {.kind = HAO_AOT_EXPLICIT};
        strlcpy(dir.path, copy, sizeof dir.path);
        unsigned adopted = 0;
        const void *result = load(&c, &dir, slash, &adopted);
        if (result) HAO_LOG(0, "swmd-fixture: adopted %u\n", adopted);
        else HAO_LOG(0, "swmd-fixture: refused adopted %u\n", adopted);
        return result;
    }
    if (mode != 0 || !static_argument(&c, HAO_SWMD_GUEST, (uintptr_t)argument)) { HAO_LOG(0, "swmd-fixture: argument refused\n"); return NULL; }
    size_t size = sizeof(hao_swmd_header) + depth * sizeof(hao_swmd_record);
    hao_swmd_header *h = calloc(1, size);
    if (!h) return NULL;
    memcpy(h->magic, HAO_SWMD_MAGIC, 8);
    h->version = HAO_SWMD_VERSION; h->header_size = sizeof *h; h->identity = c.identity; h->records = depth; h->file_size = size;
    hao_swmd_record *r = (void *)(h + 1);
    const void *arg = argument, *result = NULL;
    for (unsigned i = 0; i < depth; i++) {
        md_response response = c.generic(0, &arg, c.descriptor);
        if (!response.value || response.state) goto out;
        const uint64_t *md = response.value;
        if (md[0] != 0x202 || md[1] != (uintptr_t)c.descriptor || md[2] != (uintptr_t)arg || md[3]) goto out;
        r[i].argument_kind = i ? HAO_SWMD_RECORD : HAO_SWMD_GUEST;
        r[i].argument_record = i ? i - 1 : 0;
        r[i].argument_offset = i ? 0 : (uintptr_t)argument - c.guest->base;
        memcpy(r[i].metadata, md - 1, sizeof r[i].metadata);
        memcpy(r[i].witnesses, (const void *)(uintptr_t)md[-1], sizeof r[i].witnesses);
        r[i].metadata[0] = 0; r[i].metadata[2] -= c.swift; r[i].metadata[3] = 0; r[i].metadata[4] = 1;
        for (unsigned j = 0; j < 14; j++) if (j < 8 || j > 10) {
            if (!native_range(c.swift, r[i].witnesses[j], 1, true)) goto out;
            r[i].witnesses[j] -= c.swift;
        }
        arg = response.value;
    }
    h->payload_hash = hao_swmd_hash(h, size);
    hao_swmd_view view;
    if (!hao_swmd_validate(h, size, &c.identity, &view)) goto out;
    int fd = open(path, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, 0600);
    if (fd < 0) goto out;
    size_t done = 0;
    while (done < size) {
        ssize_t n = write(fd, (const char *)h + done, size - done);
        if (n < 0 && errno == EINTR) continue;
        if (n <= 0) break;
        done += (size_t)n;
    }
    if (close(fd) == 0 && done == size) result = arg;
out:
    free(h);
    return result;
}
#endif
