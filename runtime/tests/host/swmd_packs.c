/* Parameter-pack records (docs/swift-metadata.md) through the runtime's own
 * guest-record code against the real Swift runtime of this Mac (arm64, and
 * x86_64 under Rosetta).
 *
 * The test compiles src/bridge/swift/swmd_runtime.c (and the graph code it includes)
 * unchanged, writes a graph version 3 entry for the types of
 * tests/host/swmd_packs.swift and admits it with graph_admit_entry: the
 * fixture's Swift library stands in for the guest image, a pack's allocator
 * and the standard library's types are cache references. Swift's generic cache
 * consults a prespecializations library (tests/host/swmd_real_data.c) from the
 * allocating owner of an entry; the test mirrors the guest provider's answer
 * for exactly the words registration passes into it, which is how the cache's
 * provider is consulted on the target (raw words: a pack record's entry
 * compares every word by identity).
 *
 * Records: Pair<Plain>; the metadata pack {Pair<Plain>, Int} (provisional at
 * check time: Pair<Plain> is not registered yet); Tup<Pair<Plain>, Int>;
 * the packs {Int, String} and {Int: Hashable, String: Hashable} and
 * HPack<Int, String>; the pack {Plain} and Outer<Plain>.Inner<Plain>.
 *
 * Cases, each in a fresh process: admission first (every requester, compiled
 * accessors with on-stack packs and a mangled-name lookup with heap packs,
 * gets the record; its pack word is swift_allocateMetadataPack of the
 * elements and the word an ordinary sibling over the same pack stores); the
 * app's own object first (the record is withdrawn, the pack stays Swift's);
 * a later pass reuses the launch records; concurrent first requests from
 * several threads while a pass admits (one object for everyone); forced
 * refusals; with a version 3 provider, the records with packs deferred at
 * launch and decided at their first requests through the hook (the
 * pointer-only data of tests/host/swmd_real_data.c); behaviour equal to a run
 * without admission.
 *
 * Guest-key provenance (contract 3b): records of Foundation's
 * Predicate<each Input>, whose descriptor is in the shared cache, over the
 * pack {Int} (cache only) and the empty pack have no guest key and are
 * refused at launch and at their first requests; over the pack {Plain} (a
 * guest type) the record is the guest's and is admitted. HPack<Int, String>
 * above is the other positive shape: a guest descriptor over cache elements. */
#include "../../src/bridge/swift/swmd_runtime.c"
#include <assert.h>
#include <pthread.h>
#include <signal.h>
#include <spawn.h>
#include <stdarg.h>
#include <sys/wait.h>
#include <mach-o/dyld.h>

extern char **environ;

/* ---- stubs for runtime services this code does not reach here ---- */
int hao_verbose = 2;
static char logbuf[16384];
static size_t logused;
void hao_log_line(const char *fmt, ...)
{
    va_list ap;
    va_start(ap, fmt);
    if (logused < sizeof logbuf) {
        int n = vsnprintf(logbuf + logused, sizeof logbuf - logused, fmt, ap);
        if (n > 0) logused += (size_t)n < sizeof logbuf - logused ? (size_t)n : sizeof logbuf - logused - 1;
    }
    va_end(ap);
    if (getenv("SWMD_PACKS_TRACE")) { va_start(ap, fmt); vfprintf(stderr, fmt, ap); va_end(ap); }
}
bool hao_aot_generation(uint8_t out[16]) { memset(out, 0, 16); return true; }
int hao_aot_current_dirs(hao_aot_dir *dirs) { (void)dirs; return 0; }
int hao_swmd_region_dirs(hao_aot_dir *dirs) { (void)dirs; return 0; }   /* no region file: the cache's own region */
int hao_aot_open_trusted(const hao_aot_dir *d, const char *name, struct stat *st, char *why, size_t n)
{ (void)d; (void)name; (void)st; (void)why; (void)n; return -1; }
void hao_metacount_prebuilt(uint64_t metadata) { (void)metadata; }
uint64_t hao_thunk_target(uint64_t thunk) { (void)thunk; return 0; }
uint64_t hao_sig_thunk_target(uint64_t thunk) { (void)thunk; return 0; }
uint64_t hao_swiftmeta_island_target(uint64_t entry) { (void)entry; return 0; }

/* ---- the Swift side ---- */
extern md_response swift_getGenericMetadata(uintptr_t, const void *const *, const void *) __attribute__((swiftcall));
extern const void *pk_plain(void), *pk_pair_plain(void), *pk_pair_plain2(void), *pk_tup(void), *pk_hpack(void),
    *pk_inner(void), *pk_tup_template(void), *pk_hpack_template(void), *pk_inner_template(void), *pk_tup2(void),
    *pk_cpack(void), *pk_late(void), *pk_tup_late(void), *pk_tup_plain_template(void), *pk_tup_by_name(void),
    *pk_pred_string(void), *pk_pred_empty(void), *pk_pred_int(void), *pk_pred_plain(void);
extern void pk_behaviour(void), pk_pred_behaviour(void);
struct swmd_real_key { size_t count; const void *pointers[4]; };
struct swmd_real_entry { const struct swmd_real_key *key; const void *value; };
struct swmd_real_map { size_t count; struct swmd_real_entry entries[8]; };
extern struct swmd_real_map swmd_real_map;
extern struct swmd_real_key swmd_real_keys[8];

extern const void *pk_marked(int);
static bool slots_readable(void *ctx, uintptr_t a, size_t n) { (void)ctx; (void)a; (void)n; return true; }
/* Tables of conditional conformances over packs, as Swift made them: the pack
 * of the I-th key requirement lies I + 1 words before the table, Swift's own
 * uniqued one; the checker accepts a record naming a witness pack there and
 * nowhere else (src/bridge/swift/swmd_pack.h). */
static void witness_slots(void)
{
    static const struct { int keys; uint8_t pack[2]; unsigned length; } expect[3] = {{1, {1}, 2}, {2, {0, 1}, 3}, {1, {0}, 0}};
    for (int c = 0; c < 3; c++) {
        const uintptr_t *table = pk_marked(c);
        uintptr_t conformance = table[0];
        enum { POINT = 4 };                                  /* words before the address point in the record below */
        hao_swmd_graph_object o[3] = {
            {.family = HAO_SWMD_WITNESS, .key_start = 0, .key_count = 2, .data_size = 64, .address_point = 8 * POINT},
            {.family = HAO_SWMD_PACK, .key_start = 2, .key_count = 1}, {.family = HAO_SWMD_PACK, .key_start = 3, .key_count = 1}};
        hao_swmd_graph_ref keys[4] = {{.kind = HAO_SWMD_REF_GUEST}, {.kind = HAO_SWMD_REF_GUEST},
                                      {.kind = HAO_SWMD_REF_CACHE}, {.kind = HAO_SWMD_REF_CACHE}};
        hao_swmd_graph_relocation relocation = {0, {.kind = HAO_SWMD_REF_OBJECT, .index = 1}};
        hao_swmd_graph_view v = {.objects = o, .keys = keys, .relocations = &relocation};
        int8_t kinds[3] = {-1, HAO_SWMD_PACK_WITNESS, HAO_SWMD_PACK_METADATA};
        #define SLOTS() hao_swmd_pack_witness_matches(conformance, slots_readable, NULL, &v, 0, kinds)
        int packs = 0;
        for (int k = 0; k < expect[c].keys; k++) {
            uintptr_t word = table[-1 - k];
            assert((word & 1) == expect[c].pack[k]);         /* an interned pack, or a witness table */
            packs += expect[c].pack[k];
            if (!(word & 1)) continue;
            const uintptr_t *elements = (const void *)(word & ~(uintptr_t)1);
            assert(elements[-1] == expect[c].length);
            assert(hao_swmd_pack_intern(HAO_SWMD_PACK_WITNESS, elements, elements[-1]) == word);
        }
        o[0].relocation_count = 0;
        assert(SLOTS() == !packs);                           /* a pack slot must name its pack */
        o[0].relocation_count = 1;
        for (unsigned w = 0; w < 8; w++) {
            int k = POINT - 1 - (int)w;
            relocation.offset = 8 * w;
            bool right = k >= 0 && k < expect[c].keys && expect[c].pack[k];
            relocation.reference.index = 1; assert(SLOTS() == right);
            relocation.reference.index = 2; assert(!SLOTS());                     /* a metadata pack: never */
        }
        relocation.reference.index = 1;
        for (int k = 0; k < expect[c].keys; k++) if (expect[c].pack[k]) relocation.offset = 8 * (POINT - 1 - k);
        if (packs) {
            assert(SLOTS());
            keys[1] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_OBJECT, .index = 1}; assert(!SLOTS());   /* in the key */
            keys[1] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST};
            o[0].family = HAO_SWMD_AUXILIARY; assert(!SLOTS());
        }
        #undef SLOTS
    }
    printf("witness-slots: conditional pack slots as Swift lays them out; a pack elsewhere refused\n");
}

static const void *symbol(const char *name)
{
    const void *p = dlsym(RTLD_DEFAULT, name);
    if (!p) { fprintf(stderr, "swmd_packs: no %s\n", name); exit(2); }
    return p;
}

/* ---- the guest provider, mirrored into the prespecializations map ---- */
/* Version 2 (launch admission and later passes); the first-requests case
 * switches it to version 3 (deferral and the miss hook). */
static hao_swmd_provider provider = {HAO_SWMD_PROVIDER_MAGIC, 2, HAO_SWMD_PROVIDER_V2_SIZE, 0, 0, 0, 0};
static unsigned key_words(const void *descriptor) { return ((const uint16_t *)((const uint8_t *)descriptor + 36))[2]; }
static void mirror(const void *descriptor, const uintptr_t *words)
{
    unsigned n = key_words(descriptor), slot;
    assert(n <= 3);
    const void *v = hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, (uintptr_t)descriptor, 0, words);
    for (slot = 0; slot < swmd_real_map.count; slot++)
        if (swmd_real_keys[slot].pointers[0] == descriptor &&
            !memcmp(&swmd_real_keys[slot].pointers[1], words, n * sizeof *words)) break;
    if (slot == swmd_real_map.count) {
        assert(slot < 8);
        swmd_real_keys[slot].count = n + 1;
        swmd_real_keys[slot].pointers[0] = descriptor;
        memcpy(&swmd_real_keys[slot].pointers[1], words, n * sizeof *words);
        swmd_real_map.entries[slot] = (struct swmd_real_entry){&swmd_real_keys[slot], NULL};
        __atomic_store_n(&swmd_real_map.count, slot + 1, __ATOMIC_RELEASE);
    }
    __atomic_store_n(&swmd_real_map.entries[slot].value, v, __ATOMIC_RELEASE);
}
/* The runtime's registration call (context.generic): the provider's answer
 * for exactly these words is what Swift's owner will find. */
static md_response registered_through_swift(uintptr_t request, const void *const *arguments, const void *descriptor)
    __attribute__((swiftcall));
static md_response registered_through_swift(uintptr_t request, const void *const *arguments, const void *descriptor)
{
    mirror(descriptor, (const uintptr_t *)arguments);
    return swift_getGenericMetadata(request, arguments, descriptor);
}
static void remirror(void)
{
    for (unsigned i = 0; i < swmd_real_map.count; i++)
        mirror(swmd_real_keys[i].pointers[0], (const uintptr_t *)&swmd_real_keys[i].pointers[1]);
}

/* ---- the guest image: the fixture's Swift library ---- */
static hao_image guest;
static context ctx;
static uintptr_t cache_base;
static void setup_guest(void)
{
    Dl_info info;
    assert(dladdr((const void *)pk_plain, &info) && info.dli_fbase);
    const struct mach_header_64 *h = info.dli_fbase;
    guest.base = (uintptr_t)h;
    intptr_t slide = 0;
    for (uint32_t i = 0; i < _dyld_image_count(); i++) if (_dyld_get_image_header(i) == (const void *)h) slide = _dyld_get_image_vmaddr_slide(i);
    const struct load_command *lc = (const void *)(h + 1);
    for (uint32_t i = 0; i < h->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
        if (lc->cmd == LC_UUID) { memcpy(guest.uuid, ((const struct uuid_command *)lc)->uuid, 16); guest.has_uuid = true; }
        if (lc->cmd != LC_SEGMENT_64) continue;
        const struct segment_command_64 *seg = (const void *)lc;
        /* The image's span, as hao records a main image's (first requests
         * name guest types by their offset in it). */
        if (strcmp(seg->segname, "__LINKEDIT") && seg->vmaddr + (uint64_t)slide + seg->vmsize > guest.base + guest.vmsize)
            guest.vmsize = seg->vmaddr + (uint64_t)slide + seg->vmsize - guest.base;
        const struct section_64 *sect = (const void *)(seg + 1);
        for (uint32_t j = 0; j < seg->nsects && guest.nsects < 128; j++) {
            __typeof__(guest.sects[0]) *s = &guest.sects[guest.nsects++];
            memcpy(s->seg, sect[j].segname, 16); memcpy(s->sect, sect[j].sectname, 16);
            s->addr = sect[j].addr + (uint64_t)slide; s->size = sect[j].size; s->flags = sect[j].flags;
        }
    }
    memset(guest.cdhash, 0x11, 20);
    guest.cdhash_type = 2;
    ctx.guest = &guest;
    ctx.generic = registered_through_swift;
    memcpy(ctx.identity.guest, guest.uuid, 16);
    memcpy(ctx.identity.cdhash, guest.cdhash, 20);
    ctx.identity.hash_type = 2;
    size_t size;
    const void *(*range)(size_t *) = dlsym(RTLD_DEFAULT, "_dyld_get_shared_cache_range");
    cache_base = (uintptr_t)range(&size);
    assert(cache_base);
}

/* ---- a graph version 3 entry ---- */
static hao_swmd_graph_object objs[16];
static hao_swmd_graph_ref keys[128];
static hao_swmd_graph_relocation rels[128];
static uint8_t blob_data[16384];
static unsigned nobj, nkey, nrel;
static size_t ndata;
static hao_swmd_graph_object *cur;
static unsigned begin(unsigned family, unsigned types, uint64_t address_point)
{
    cur = &objs[nobj];
    *cur = (hao_swmd_graph_object){family, nkey, 0, types, nrel, 0, ndata, 0, address_point};
    return nobj++;
}
static void key(unsigned kind, unsigned index, uint64_t offset, uint64_t target)
{
    keys[nkey++] = (hao_swmd_graph_ref){kind, index, offset, target};
    cur->key_count++;
}
static hao_swmd_graph_ref guest_ref(const void *p) { return (hao_swmd_graph_ref){HAO_SWMD_REF_GUEST, 0, (uintptr_t)p - guest.base, 0}; }
static hao_swmd_graph_ref cache_ref(const void *p, bool code)
{
    return (hao_swmd_graph_ref){HAO_SWMD_REF_CACHE, 0, (uintptr_t)p - cache_base, code};
}
static hao_swmd_graph_ref object_ref(unsigned i) { return (hao_swmd_graph_ref){HAO_SWMD_REF_OBJECT, i, 0, 0}; }
static void key_ref(hao_swmd_graph_ref r) { keys[nkey++] = r; cur->key_count++; }
static void data(const void *bytes, size_t n) { memcpy(blob_data + ndata, bytes, n); ndata += n; cur->data_size += n; }
static void reloc(uint64_t offset, hao_swmd_graph_ref r)
{
    rels[nrel++] = (hao_swmd_graph_relocation){offset, r};
    cur->relocation_count++;
    memset(blob_data + cur->data_offset + offset, 0, 8);
}
/* A metadata object from TEMPLATE (same layout, other arguments): its words
 * from the value witness pointer to the end the descriptor gives. */
static void metadata_from(const uintptr_t *m, unsigned count)
{
    const uint32_t *d = (const void *)m[1];
    unsigned end = 2 + count;
    if (d[6]) end = d[6] + (d[5] + 1) / 2;
    uintptr_t pattern = (uintptr_t)&d[8] + (int32_t)d[8];
    if (word32((const void *)(pattern + 8)) & 2) end++;
    assert(!(d[0] & 0x100000));                  /* no layout string word before the witnesses */
    data(m - 1, 8 * (end + 1));
}
static unsigned pack(unsigned kind, const hao_swmd_graph_ref *elements, const uintptr_t *values, unsigned n)
{
    unsigned i = begin(HAO_SWMD_PACK, 0, 0);
    key_ref(cache_ref(symbol(kind ? "swift_allocateWitnessTablePack" : "swift_allocateMetadataPack"), true));
    for (unsigned j = 0; j < n; j++) key_ref(elements[j]);
    uint64_t count = n;
    data(&count, 8);
    data(values, 8 * n);
    for (unsigned j = 0; j < n; j++) reloc(8 + 8 * j, elements[j]);
    return i;
}
static void *finish(unsigned version, size_t *size)
{
    hao_swmd_graph_header h = {0};
    memcpy(h.base.magic, HAO_SWMD_MAGIC, 8);
    h.base.version = version; h.base.header_size = sizeof h; h.base.records = nobj;
    memcpy(h.base.identity.guest, ctx.identity.guest, 16);
    memcpy(h.base.identity.cdhash, ctx.identity.cdhash, 20);
    h.base.identity.hash_type = ctx.identity.hash_type;
    h.keys = nkey; h.relocations = nrel;
    h.images_offset = sizeof h;
    h.objects_offset = h.images_offset;
    h.keys_offset = h.objects_offset + nobj * sizeof *objs;
    h.relocations_offset = h.keys_offset + nkey * sizeof *keys;
    h.data_offset = h.relocations_offset + nrel * sizeof *rels;
    *size = h.data_offset + ndata;
    h.base.file_size = *size;
    uint8_t *b = aligned_alloc(16, (*size + 15) & ~(size_t)15);
    memcpy(b, &h, sizeof h);
    memcpy(b + h.objects_offset, objs, nobj * sizeof *objs);
    memcpy(b + h.keys_offset, keys, nkey * sizeof *keys);
    memcpy(b + h.relocations_offset, rels, nrel * sizeof *rels);
    memcpy(b + h.data_offset, blob_data, ndata);
    ((hao_swmd_graph_header *)b)->base.payload_hash = hao_swmd_hash(b, *size);
    return b;
}

/* A metadata object from TEMPLATE whose descriptor has a layout string: that
 * word comes first (address point 16). */
static void metadata_with_layout_string(const uintptr_t *m, unsigned count)
{
    const uint32_t *d = (const void *)m[1];
    unsigned end = 2 + count;
    if (d[6]) end = d[6] + (d[5] + 1) / 2;
    uintptr_t pattern = (uintptr_t)&d[8] + (int32_t)d[8];
    if (word32((const void *)(pattern + 8)) & 2) end++;
    assert(d[0] & 0x100000);
    data(m - 2, 8 * (end + 2));
}

/* Provenance (header comment): Predicate<Int>, Predicate<> and
 * Predicate<Plain>, each with its pack. */
static unsigned o_pint, o_pred_int, o_pempty, o_pred_empty, o_pplain, o_pred_plain;
static const void *pred_descriptor(void) { return (const void *)((const uintptr_t *)pk_pred_string())[1]; }
static unsigned predicate(const uintptr_t *template, unsigned count, unsigned pack_object)
{
    const void *d = pred_descriptor();
    unsigned i = begin(HAO_SWMD_GENERIC, 2, 16);
    key_ref(cache_ref(d, false));
    key(HAO_SWMD_REF_COUNT, 0, count, 0);
    key_ref(object_ref(pack_object));
    metadata_with_layout_string(template, 2);
    reloc(24, cache_ref(d, false)); reloc(40, object_ref(pack_object));
    return i;
}
static void *provenance_entry(size_t *size)
{
    nobj = nkey = nrel = 0; ndata = 0;
    const void *int_m = symbol("$sSiN"), *plain = pk_plain();
    hao_swmd_graph_ref ei[1] = {cache_ref(int_m, false)}, ep[1] = {guest_ref(plain)};
    uintptr_t vi[1] = {(uintptr_t)int_m}, vp[1] = {(uintptr_t)plain};
    o_pint = pack(HAO_SWMD_PACK_METADATA, ei, vi, 1);
    o_pred_int = predicate(pk_pred_string(), 1, o_pint);
    o_pempty = pack(HAO_SWMD_PACK_METADATA, NULL, NULL, 0);
    o_pred_empty = predicate(pk_pred_empty(), 0, o_pempty);
    o_pplain = pack(HAO_SWMD_PACK_METADATA, ep, vp, 1);
    o_pred_plain = predicate(pk_pred_string(), 1, o_pplain);
    return finish(3, size);
}

/* The records named in the header comment. MUTATE changes one thing. */
static unsigned o_pair, o_pack, o_tup, o_hmeta, o_hwit, o_hpack, o_ipack, o_inner;
static void *entry(const char *mutate, size_t *size)
{
    nobj = nkey = nrel = 0; ndata = 0;
    bool m = mutate != NULL;
    const void *plain = pk_plain(), *pair_template = pk_pair_plain2();
    const void *tup_d = symbol("$s8SwmdPack3TupVMn"), *pair_d = symbol("$s8SwmdPack4PairVMn");
    const void *hpack_d = symbol("$s8SwmdPack5HPackVMn"), *inner_d = symbol("$s8SwmdPack5OuterV5InnerVMn");
    const void *int_m = symbol("$sSiN"), *string_m = symbol("$sSSN");
    const void *int_h = symbol("$sSiSHsWP"), *string_h = symbol("$sSSSHsWP");

    o_pair = begin(HAO_SWMD_GENERIC, 1, 8);
    key_ref(guest_ref(pair_d)); key_ref(guest_ref(plain));
    metadata_from(pair_template, 1);
    reloc(16, guest_ref(pair_d)); reloc(24, guest_ref(plain));

    hao_swmd_graph_ref e1[2] = {object_ref(o_pair), cache_ref(int_m, false)};
    uintptr_t v1[2] = {0, (uintptr_t)int_m};
    o_pack = pack(HAO_SWMD_PACK_METADATA, e1, v1, 2);
    if (m && !strcmp(mutate, "element-differs"))            /* data says String where the key says Int */
        rels[objs[o_pack].relocation_start + 1].reference = cache_ref(string_m, false);
    if (m && !strcmp(mutate, "count-word")) ((uint64_t *)(blob_data + objs[o_pack].data_offset))[0] = 3;

    o_tup = begin(HAO_SWMD_GENERIC, 2, 8);
    key_ref(guest_ref(tup_d));
    key(HAO_SWMD_REF_COUNT, 0, m && !strcmp(mutate, "shape-length") ? 3 : 2, 0);
    key_ref(object_ref(o_pack));
    metadata_from(pk_tup_template(), 2);
    reloc(16, guest_ref(tup_d)); reloc(32, object_ref(o_pack));
    if (m && !strcmp(mutate, "relocated-elsewhere")) reloc(48, object_ref(o_pack));

    hao_swmd_graph_ref e2[2] = {cache_ref(int_m, false), cache_ref(string_m, false)};
    uintptr_t v2[2] = {(uintptr_t)int_m, (uintptr_t)string_m};
    o_hmeta = pack(HAO_SWMD_PACK_METADATA, e2, v2, 2);
    hao_swmd_graph_ref e3[2] = {cache_ref(int_h, false), cache_ref(string_h, false)};
    uintptr_t v3[2] = {(uintptr_t)int_h, (uintptr_t)string_h};
    o_hwit = pack(HAO_SWMD_PACK_WITNESS, e3, v3, 2);
    if (m && !strcmp(mutate, "allocator"))
        keys[objs[o_hwit].key_start] = cache_ref(symbol("swift_getTupleTypeMetadata"), true);
    o_hpack = begin(HAO_SWMD_GENERIC, 2, 8);
    key_ref(guest_ref(hpack_d));
    key(HAO_SWMD_REF_COUNT, 0, 2, 0);
    bool swap = m && !strcmp(mutate, "pack-kinds");
    key_ref(object_ref(swap ? o_hwit : o_hmeta)); key_ref(object_ref(swap ? o_hmeta : o_hwit));
    metadata_from(pk_hpack_template(), 3);
    reloc(16, guest_ref(hpack_d)); reloc(32, object_ref(swap ? o_hwit : o_hmeta)); reloc(40, object_ref(swap ? o_hmeta : o_hwit));

    const void *element = m && !strcmp(mutate, "guest-not-fixed") ? symbol("$s8SwmdPack10LateStructVN") : plain;
    hao_swmd_graph_ref e4[1] = {guest_ref(element)};
    uintptr_t v4[1] = {(uintptr_t)element};
    o_ipack = pack(HAO_SWMD_PACK_METADATA, e4, v4, 1);
    o_inner = begin(HAO_SWMD_GENERIC, 3, 8);
    key_ref(guest_ref(m && !strcmp(mutate, "class") ? symbol("$s8SwmdPack5CPackCMn") : inner_d));
    key(HAO_SWMD_REF_COUNT, 0, 1, 0);
    key_ref(object_ref(o_ipack)); key_ref(guest_ref(plain));
    metadata_from(pk_inner_template(), 3);
    reloc(16, guest_ref(inner_d)); reloc(32, object_ref(o_ipack)); reloc(40, guest_ref(plain));
    return finish(m && !strcmp(mutate, "version-2") ? 2 : 3, size);
}

/* ---- running one pass ---- */
static unsigned registered_of_log(const char *line_start)
{
    const char *at = strstr(logbuf, line_start);
    if (!at) return ~0u;
    return (unsigned)strtoul(at + strlen(line_start), NULL, 10);
}
static bool pass(const char *mutate, bool late, unsigned *registered)
{
    size_t size;
    void *b = entry(mutate, &size);
    logused = 0; logbuf[0] = 0;
    unsigned adopted = 0;
    bool ok = graph_admit_entry(&ctx, b, size, &provider, late, &adopted);
    remirror();
    *registered = registered_of_log(late ? "swmd late: " : "swmd graph: ");
    if (getenv("SWMD_PACKS_TRACE")) fprintf(stderr, "%s", logbuf);
    return ok;
}
static const void *answer(const void *descriptor, const uintptr_t *words)
{
    return hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, (uintptr_t)descriptor, 0, words);
}
static uintptr_t pack_word(const void *metadata, unsigned word) { return ((const uintptr_t *)metadata)[2 + word]; }
static uintptr_t intern(const void *a, const void *b)
{
    uintptr_t e[2] = {(uintptr_t)a, (uintptr_t)b};
    return hao_swmd_pack_intern(HAO_SWMD_PACK_METADATA, e, 2);
}

/* After an admission that registered everything: every way of asking gets
 * the records, and their packs are Swift's own. */
static void check_admitted(void)
{
    const void *tup = pk_tup(), *hp = pk_hpack(), *in = pk_inner();
    uintptr_t tw[2] = {2, pack_word(tup, 1)};
    assert(answer(symbol("$s8SwmdPack3TupVMn"), tw) == tup);                 /* the record itself */
    assert(pk_tup_by_name() == tup && pk_tup() == tup);
    assert(pack_word(tup, 1) == intern(pk_pair_plain(), symbol("$sSiN")));  /* Swift's uniqued pack */
    assert(pack_word(pk_tup2(), 1) == pack_word(tup, 1));                    /* an ordinary sibling's pack */
    uintptr_t hw[3] = {2, pack_word(hp, 1), pack_word(hp, 2)};
    assert(answer(symbol("$s8SwmdPack5HPackVMn"), hw) == hp);
    uintptr_t we[2] = {(uintptr_t)symbol("$sSiSHsWP"), (uintptr_t)symbol("$sSSSHsWP")};
    assert(pack_word(hp, 2) == hao_swmd_pack_intern(HAO_SWMD_PACK_WITNESS, we, 2));
    uintptr_t iw[3] = {1, pack_word(in, 1), (uintptr_t)pk_plain()};
    assert(answer(symbol("$s8SwmdPack5OuterV5InnerVMn"), iw) == in);
}

/* Provider version 3: the cache runtime's metadata lookup as the owner
 * reaches it (tests/host/swmd_real_data.c, pointer-only data): maps, then the
 * miss hook. */
extern const void *(*swmd_real_lookup)(const void *descriptor, const void *const *arguments);
static const void *cache_lookup(const void *descriptor, const void *const *arguments)
{
    const void *found = hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, (uintptr_t)descriptor, 0, (const uintptr_t *)arguments);
    return found ? found : hao_swmd_provider_miss(&provider, descriptor, arguments);
}
static bool from_records(const void *metadata)
{
    __typeof__(graph_ondemand) d = __atomic_load_n(&graph_ondemand, __ATOMIC_ACQUIRE);
    uintptr_t at = (uintptr_t)metadata - (uintptr_t)d->p.storage;
    return at < d->p.view.data_size;
}

static volatile int go;
static unsigned stagger;                                   /* microseconds the requesters start after the pass */
static void *requester(void *unused)
{
    (void)unused;
    while (!__atomic_load_n(&go, __ATOMIC_ACQUIRE)) {}
    if (stagger) usleep(stagger);
    return (void *)pk_tup();
}

static int run_case(const char *name)
{
    setup_guest();
    unsigned registered;
    if (!strcmp(name, "admission-first")) {
        /* The templates exist before admission, as any other types might. */
        pk_tup_template(); pk_hpack_template(); pk_inner_template(); pk_pair_plain2();
        assert(pass(NULL, false, &registered) && registered == 8);
        check_admitted();
        printf("admission-first: 8/8 registered; accessor, mangled name and provider agree; packs uniqued\n");
    } else if (!strcmp(name, "ordinary-first")) {
        pk_tup_template(); pk_hpack_template(); pk_inner_template(); pk_pair_plain2();
        const void *app = pk_tup();                                 /* Swift builds Tup (and Pair<Plain>) first */
        /* Pair<Plain> withdrawn (Swift answers the app's), so the pack naming
         * it and Tup are never set; HPack, Inner and their packs stay. */
        assert(pass(NULL, false, &registered) && registered == 5);
        assert(strstr(logbuf, "dependency=1/0/1") && strstr(logbuf, "swift-refused=1/0/0"));
        uintptr_t tw[2] = {2, pack_word(app, 1)};
        assert(!answer(symbol("$s8SwmdPack3TupVMn"), tw) && pk_tup() == app && pk_tup_by_name() == app);
        assert(pack_word(app, 1) == intern(pk_pair_plain(), symbol("$sSiN")));
        printf("ordinary-first: the app's objects kept, records withdrawn, packs Swift's own\n");
    } else if (!strcmp(name, "witness-slots")) {
        witness_slots();
    } else if (!strcmp(name, "late-reuse")) {
        pk_tup_template(); pk_hpack_template(); pk_inner_template(); pk_pair_plain2();
        assert(pass(NULL, false, &registered) && registered == 8);
        const void *tup = pk_tup();
        const hao_swmd_provider_map *head = __atomic_load_n(&provider.head, __ATOMIC_ACQUIRE);
        assert(pass(NULL, true, &registered) && registered == 8);   /* every record found in the earlier map */
        assert(strstr(logbuf, "0 newly adopted") && pk_tup() == tup);
        /* Its only new objects are packs (Swift's pointers again): no map is
         * published, so the pass retains no storage. */
        assert(__atomic_load_n(&provider.head, __ATOMIC_ACQUIRE) == head);
        check_admitted();
        printf("late-reuse: a later pass interns packs of registered elements at once, reuses every record and "
               "publishes nothing\n");
    } else if (!strncmp(name, "concurrent-", 11)) {
        stagger = (unsigned)strtoul(name + 11, NULL, 10);
        /* Threads ask for Tup<Pair<Plain>, Int> (on-stack packs) the moment a
         * later pass starts admitting: one object for every requester. */
        pk_tup_template(); pk_hpack_template(); pk_inner_template(); pk_pair_plain2();
        pthread_t t[6];
        for (unsigned i = 0; i < 6; i++) pthread_create(&t[i], NULL, requester, NULL);
        __atomic_store_n(&go, 1, __ATOMIC_RELEASE);
        bool ok = pass(NULL, true, &registered);
        void *got[6];
        for (unsigned i = 0; i < 6; i++) pthread_join(t[i], &got[i]);
        assert(ok);
        for (unsigned i = 1; i < 6; i++) assert(got[i] == got[0]);
        assert(pk_tup() == got[0] && pk_tup_by_name() == got[0]);
        uintptr_t tw[2] = {2, pack_word(got[0], 1)};
        const void *a = answer(symbol("$s8SwmdPack3TupVMn"), tw);
        assert(!a || a == got[0]);                                  /* the record, or withdrawn */
        assert(pack_word(got[0], 1) == intern(pk_pair_plain(), symbol("$sSiN")));
        printf("concurrent: %s\n", a ? "admission won" : "an app thread won");
    } else if (!strncmp(name, "refuse-", 7)) {
        const char *m = name + 7;
        pk_tup_template(); pk_hpack_template(); pk_inner_template(); pk_pair_plain2(); pk_tup_plain_template();
        bool ok = pass(m, false, &registered);
        static const struct { const char *mutation; int ok; unsigned registered; const char *reason; } want[] = {
            {"count-word", 1, 6, "pack=0/0/1"},            /* the pack, and Tup naming it; the rest stays */
            {"element-differs", 1, 6, "pack=0/0/1"},
            {"guest-not-fixed", 1, 6, "guest-type-not-fixed=0/0/1"},   /* the pack {LateStruct}, and Inner */
            {"shape-length", 0, 0, NULL},                  /* layout checks refuse the whole entry */
            {"relocated-elsewhere", 0, 0, NULL},
            {"allocator", 0, 0, NULL},
            {"pack-kinds", 0, 0, NULL},
            {"class", 0, 0, NULL},
            {"version-2", 0, 0, NULL},
        };
        unsigned k = 0;
        while (k < sizeof want / sizeof *want && strcmp(want[k].mutation, m)) k++;
        assert(k < sizeof want / sizeof *want);
        if (getenv("SWMD_PACKS_TRACE")) fprintf(stderr, "%s: ok %d registered %u\n%s", m, ok, registered, logbuf);
        assert(ok == want[k].ok);
        if (ok) assert(registered == want[k].registered && strstr(logbuf, want[k].reason));
        /* The refused record is never answered; Swift answers every request
         * as it would. (Invalid entries publish nothing at all.) */
        const void *tup = pk_tup();
        uintptr_t tw[2] = {2, pack_word(tup, 1)};
        if (strcmp(m, "guest-not-fixed")) assert(!answer(symbol("$s8SwmdPack3TupVMn"), tw));
        else {
            assert(answer(symbol("$s8SwmdPack3TupVMn"), tw) == tup);
            uintptr_t late[1] = {(uintptr_t)symbol("$s8SwmdPack10LateStructVN")};
            uintptr_t iw[3] = {1, hao_swmd_pack_intern(HAO_SWMD_PACK_METADATA, late, 1), (uintptr_t)pk_plain()};
            assert(!answer(symbol("$s8SwmdPack5OuterV5InnerVMn"), iw));
        }
        assert(pk_tup_by_name() == tup);
        printf("refuse-%s: refused as expected\n", m);
    } else if (!strcmp(name, "first-requests") || !strcmp(name, "first-behaviour")) {
        /* Provider version 3: launch admits the packs and what they name
         * (Pair<Plain> and four packs), defers the three records with packs;
         * their first requests (accessors with on-stack packs, a mangled
         * name) are decided by the hook, matched word for word. */
        provider.version = 3; provider.size = sizeof provider;
        pk_tup_template(); pk_hpack_template(); pk_inner_template(); pk_pair_plain2();
        __atomic_store_n(&swmd_real_lookup, cache_lookup, __ATOMIC_RELEASE);   /* launch registration finds the maps */
        assert(pass(NULL, false, &registered) && registered == 5);
        assert(strstr(logbuf, "the other generic records at first request"));
        const void *tup = pk_tup(), *hp = pk_hpack(), *in = pk_inner();
        __typeof__(graph_ondemand) d = __atomic_load_n(&graph_ondemand, __ATOMIC_ACQUIRE);
        if (getenv("SWMD_PACKS_TRACE")) {
            char line[640];
            if (hao_swmd_first_requests(line, sizeof line)) fprintf(stderr, "%s\n", line);
        }
        assert(d && d->admitted == 3 && d->refused == 0);
        assert(from_records(tup) && from_records(hp) && from_records(in));
        assert(pk_tup_by_name() == tup && pk_tup() == tup && pk_hpack() == hp && pk_inner() == in);
        assert(pack_word(tup, 1) == intern(pk_pair_plain(), symbol("$sSiN")));   /* Swift's uniqued pack */
        assert(pack_word(pk_tup2(), 1) == pack_word(tup, 1));
        uintptr_t we[2] = {(uintptr_t)symbol("$sSiSHsWP"), (uintptr_t)symbol("$sSSSHsWP")};
        assert(pack_word(hp, 2) == hao_swmd_pack_intern(HAO_SWMD_PACK_WITNESS, we, 2));
        if (!strcmp(name, "first-behaviour")) pk_behaviour();
        else printf("first-requests: 5 at launch (packs and what they name), Tup, HPack and Inner admitted at their "
                    "first requests; accessor and mangled name agree; packs uniqued\n");
    } else if (!strcmp(name, "provenance") || !strcmp(name, "provenance-first")) {
        /* Native Predicate records over a cache-only and an empty pack have
         * no guest key (packs lend none); over a guest element they have. */
        bool first = !strcmp(name, "provenance-first");
        if (first) {
            provider.version = 3; provider.size = sizeof provider;
            __atomic_store_n(&swmd_real_lookup, cache_lookup, __ATOMIC_RELEASE);
        }
        const void *empty = pk_pred_empty(), *pred_d = pred_descriptor();   /* the templates */
        size_t size;
        void *b = provenance_entry(&size);
        logused = 0; logbuf[0] = 0;
        unsigned adopted = 0;
        assert(graph_admit_entry(&ctx, b, size, &provider, false, &adopted));
        remirror();
        registered = registered_of_log("swmd graph: ");
        if (getenv("SWMD_PACKS_TRACE")) fprintf(stderr, "%s", logbuf);
        uintptr_t plain_e[1] = {(uintptr_t)pk_plain()}, int_e[1] = {(uintptr_t)symbol("$sSiN")};
        if (!first) {
            /* The three packs and Predicate<Plain>; the other two refused
             * for no guest key before anything else is checked. */
            assert(registered == 4 && adopted == 1 && strstr(logbuf, "no-guest-key=2/0/0"));
        } else {
            /* Launch: the three packs; the records wait for their first requests. */
            assert(registered == 3 && adopted == 0);
        }
        const void *pp = pk_pred_plain(), *pi = pk_pred_int();
        uintptr_t wp[2] = {1, pack_word(pp, 1)}, wi[2] = {1, pack_word(pi, 1)}, we[2] = {0, pack_word(empty, 1)};
        assert(pack_word(pp, 1) == hao_swmd_pack_intern(HAO_SWMD_PACK_METADATA, plain_e, 1));
        assert(pack_word(pi, 1) == hao_swmd_pack_intern(HAO_SWMD_PACK_METADATA, int_e, 1));
        if (!first) {
            assert(answer(pred_d, wp) == pp);                       /* the record answers every requester */
            assert(!answer(pred_d, wi) && !answer(pred_d, we));      /* refused: Swift's own objects */
        } else {
            __typeof__(graph_ondemand) d = __atomic_load_n(&graph_ondemand, __ATOMIC_ACQUIRE);
            /* Predicate<>: Swift built it (the template), so its owner never
             * asks; the hook decides that key when asked directly. */
            const void *const ek[2] = {(const void *)0, (const void *)pack_word(empty, 1)};
            assert(!hao_swmd_provider_miss(&provider, pred_d, ek));
            if (getenv("SWMD_PACKS_TRACE")) {
                char line[640];
                if (hao_swmd_first_requests(line, sizeof line)) fprintf(stderr, "%s\n", line);
            }
            assert(d && d->admitted == 1 && d->refused == 2);
            assert(from_records(pp) && !from_records(pi));
            assert(d->a.ready[o_pred_int] == HAO_SWMD_REFUSED && d->a.why[o_pred_int] == GR_NO_GUEST_KEY);
            assert(d->a.ready[o_pred_empty] == HAO_SWMD_REFUSED && d->a.why[o_pred_empty] == GR_NO_GUEST_KEY);
        }
        assert(pk_pred_plain() == pp && pk_pred_int() == pi && pk_pred_empty() == empty);
        pk_pred_behaviour();
        printf("%s: Predicate over {Int} and over the empty pack refused for no guest key; over {Plain} admitted\n", name);
    } else if (!strcmp(name, "predicate-behaviour")) {
        pk_pred_behaviour();
    } else if (!strcmp(name, "admitted-behaviour") || !strcmp(name, "native-behaviour")) {
        pk_tup_template(); pk_hpack_template(); pk_inner_template(); pk_pair_plain2();
        if (!strcmp(name, "admitted-behaviour")) { assert(pass(NULL, false, &registered) && registered == 8); check_admitted(); }
        pk_behaviour();
    } else {
        fprintf(stderr, "swmd_packs: unknown case %s\n", name);
        return 2;
    }
    fflush(stdout);
    return 0;
}

static int spawn(const char *self, const char *name, const char *data_path, char *out, size_t outsize)
{
    char e1[1100], e2[200], e3[64];
    snprintf(e1, sizeof e1, "SWIFT_DEBUG_LIB_PRESPECIALIZED_PATH=%s", data_path ? data_path : "");
    snprintf(e2, sizeof e2, "SWMD_PACKS_CASE=%s", name);
    snprintf(e3, sizeof e3, "SWMD_PACKS_TRACE=%s", getenv("SWMD_PACKS_TRACE") ? "1" : "");
    char *env[] = {e1, e2, getenv("SWMD_PACKS_TRACE") ? e3 : NULL, NULL};
    int fds[2];
    assert(!pipe(fds));
    posix_spawn_file_actions_t fa;
    posix_spawn_file_actions_init(&fa);
    posix_spawn_file_actions_adddup2(&fa, fds[1], 1);
    posix_spawn_file_actions_addclose(&fa, fds[0]);
    pid_t pid;
    char *argv[] = {(char *)self, NULL};
    if (posix_spawn(&pid, self, &fa, NULL, argv, env)) return -1;
    close(fds[1]);
    size_t used = 0;
    ssize_t n;
    while ((n = read(fds[0], out + used, outsize - 1 - used)) > 0) used += (size_t)n;
    out[used] = 0;
    close(fds[0]);
    int status;
    waitpid(pid, &status, 0);
    return WIFEXITED(status) ? WEXITSTATUS(status) : 128 + WTERMSIG(status);
}

int main(void)
{
    const char *which = getenv("SWMD_PACKS_CASE");
    if (which) return run_case(which);
    Dl_info info;
    assert(dladdr(&swmd_real_map, &info) && info.dli_fname);
    char self[1024];
    uint32_t size = sizeof self;
    assert(!_NSGetExecutablePath(self, &size));
    static const char *cases[] = {"admission-first", "ordinary-first", "late-reuse",
        "refuse-count-word", "refuse-element-differs", "refuse-guest-not-fixed", "refuse-shape-length",
        "refuse-relocated-elsewhere", "refuse-allocator", "refuse-pack-kinds", "refuse-class", "refuse-version-2", "witness-slots",
        "provenance"};
    static char out[65536], native[65536];
    for (unsigned i = 0; i < sizeof cases / sizeof *cases; i++) {
        int rc = spawn(self, cases[i], info.dli_fname, out, sizeof out);
        if (rc) { fprintf(stderr, "swmd_packs: case %s failed (%d)\n%s", cases[i], rc, out); return 1; }
        fputs(out, stdout);
    }
    /* The admitted Predicate<Plain> behaves as Swift's own. */
    static char predicate[4096];
    int prc = spawn(self, "predicate-behaviour", NULL, predicate, sizeof predicate);
    if (prc || !strstr(out, predicate)) {   /* out: the provenance case, last in the list */
        fprintf(stderr, "swmd_packs: predicate behaviour differs (%d)\nadmitted:\n%snative:\n%s", prc, out, predicate);
        return 1;
    }
    unsigned won = 0;
    for (unsigned i = 0; i < 20; i++) {
        /* Requesters start with the pass, then progressively later. */
        char name[32];
        snprintf(name, sizeof name, "concurrent-%u", i * 100);
        int rc = spawn(self, name, info.dli_fname, out, sizeof out);
        if (rc) { fprintf(stderr, "swmd_packs: concurrent iteration %u failed (%d)\n%s", i, rc, out); return 1; }
        won += strstr(out, "admission won") != NULL;
    }
    int rc = spawn(self, "native-behaviour", NULL, native, sizeof native);
    if (rc) { fprintf(stderr, "swmd_packs: native-behaviour failed (%d)\n%s", rc, native); return 1; }
    rc = spawn(self, "admitted-behaviour", info.dli_fname, out, sizeof out);
    if (rc) { fprintf(stderr, "swmd_packs: admitted-behaviour failed (%d)\n%s", rc, out); return 1; }
    if (strcmp(out, native)) { fprintf(stderr, "swmd_packs: behaviour differs\nadmitted:\n%snative:\n%s", out, native); return 1; }
    /* First requests (provider version 3): the pointer-only prespecializations
     * data, beside the other, sends Swift's owner to the provider's hook. */
    char hook_path[1100];
    snprintf(hook_path, sizeof hook_path, "%s", info.dli_fname);
    char *slash = strrchr(hook_path, '/');
    assert(slash);
    snprintf(slash + 1, sizeof hook_path - (size_t)(slash + 1 - hook_path), "libswmd_real_hook.dylib");
    rc = spawn(self, "first-requests", hook_path, out, sizeof out);
    if (rc) { fprintf(stderr, "swmd_packs: first-requests failed (%d)\n%s", rc, out); return 1; }
    fputs(out, stdout);
    rc = spawn(self, "provenance-first", hook_path, out, sizeof out);
    if (rc || !strstr(out, predicate)) { fprintf(stderr, "swmd_packs: provenance-first failed (%d)\n%s", rc, out); return 1; }
    fputs(out, stdout);
    rc = spawn(self, "first-behaviour", hook_path, out, sizeof out);
    if (rc) { fprintf(stderr, "swmd_packs: first-behaviour failed (%d)\n%s", rc, out); return 1; }
    if (strcmp(out, native)) { fprintf(stderr, "swmd_packs: first-request behaviour differs\nadmitted:\n%snative:\n%s", out, native); return 1; }
    printf("swmd_packs (%s): pack records (struct over a pack, witness-table pack, nested in a pack context) "
           "admitted through the runtime's graph code: one object per key for accessors, mangled names and the "
           "provider; packs equal to Swift's uniqued ones; the app's object first wins; a later pass reuses; 20 "
           "concurrent first-request runs agree on one object (%u admission, %u app); 9 forced refusals; "
           "native pack records without a guest key refused (cache-only and empty packs), with one admitted; "
           "with a version 3 provider the records with packs decided at their first requests; "
           "behaviour equal to a run without admission\n",
#if defined(__arm64__)
           "arm64",
#else
           "x86_64",
#endif
           won, 20 - won);
    return 0;
}
