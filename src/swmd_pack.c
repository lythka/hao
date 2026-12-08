/* Parameter-pack generics in guest metadata records (swmd_pack.h). */
#include "swmd_pack.h"
#include <dlfcn.h>
#include <string.h>

/* Swift ABI (include/swift/ABI/GenericContext.h, MetadataValues.h). */
#define PARAM_KEY_TYPE 0x80u
#define PARAM_KEY_PACK 0x81u
#define REQ_KEY 0x80u
#define REQ_PACK 0x20u
#define FLAGS_PACKS 1u
#define FLAGS_INVERTED 2u

bool hao_swmd_pack_layout_read(uintptr_t descriptor, bool (*readable)(void *, uintptr_t, size_t), void *ctx,
                               hao_swmd_pack_layout *l)
{
    memset(l, 0, sizeof *l);
    if (!readable(ctx, descriptor, 44)) return false;
    const uint32_t *d = (const void *)descriptor;
    /* Generic struct: the compiler refuses packs in enums. */
    if ((d[0] & 31) != 17 || !(d[0] & 0x80)) return false;
    const uint16_t *g = (const void *)(d + 9);
    unsigned params = g[0], requirements = g[1], keys = g[2], flags = g[3];
    if ((flags & ~FLAGS_INVERTED) != FLAGS_PACKS || !params || params > 63 || keys > 63) return false;
    size_t req_at = 44 + ((params + 3u) & ~3u), header_at = req_at + 12u * requirements;
    if (requirements > 1024 || !readable(ctx, descriptor, header_at + 4)) return false;
    const uint8_t *param = (const void *)(descriptor + 44);
    unsigned metadata_packs = 0;
    uint16_t want_index[HAO_SWMD_PACK_LAYOUT_MAX], want_kind[HAO_SWMD_PACK_LAYOUT_MAX];
    unsigned wanted = 0;
    for (unsigned i = 0; i < params; i++) {
        if (param[i] != PARAM_KEY_TYPE && param[i] != PARAM_KEY_PACK) return false;   /* no value or non-key */
        if (param[i] == PARAM_KEY_PACK) {
            if (wanted == HAO_SWMD_PACK_LAYOUT_MAX) return false;
            want_kind[wanted] = HAO_SWMD_PACK_METADATA; want_index[wanted++] = (uint16_t)i;   /* shapes added below */
            metadata_packs++;
        }
    }
    unsigned witnesses = 0;
    for (unsigned i = 0; i < requirements; i++) {
        uint32_t r = 0;
        memcpy(&r, (const void *)(descriptor + req_at + 12u * i), 4);
        if (!(r & REQ_KEY)) continue;
        if ((r & 31) != 0 || (r & ~(REQ_KEY | REQ_PACK | 31u))) return false;           /* protocol only */
        if (r & REQ_PACK) {
            if (wanted == HAO_SWMD_PACK_LAYOUT_MAX) return false;
            want_kind[wanted] = HAO_SWMD_PACK_WITNESS; want_index[wanted++] = (uint16_t)(params + witnesses);
        }
        witnesses++;
    }
    const uint16_t *h = (const void *)(descriptor + header_at);
    unsigned packs = h[0], shapes = h[1];
    if (packs != wanted || !shapes || shapes > packs || shapes + params + witnesses != keys ||
        !readable(ctx, descriptor, header_at + 4 + 8u * packs)) return false;
    (void)metadata_packs;
    const uint16_t *p = h + 2;
    for (unsigned i = 0; i < packs; i++, p += 4) {
        /* Metadata packs first, then witness packs, each by argument index:
         * exactly the parameter and requirement order above. */
        if (p[0] != want_kind[i] || p[1] != shapes + want_index[i] || p[2] >= shapes || p[3]) return false;
        l->pack[i].kind = p[0]; l->pack[i].index = p[1]; l->pack[i].shape = p[2];
    }
    l->shapes = shapes; l->params = params; l->witnesses = witnesses; l->packs = packs;
    return true;
}

static int pack_at(const hao_swmd_pack_layout *l, unsigned word)
{
    for (unsigned i = 0; i < l->packs; i++) if (l->pack[i].index == word) return (int)i;
    return -1;
}

bool hao_swmd_pack_key_matches(const hao_swmd_pack_layout *l, const hao_swmd_graph_view *v, unsigned object,
                               const int8_t *kind_of)
{
    const hao_swmd_graph_object *o = &v->objects[object];
    unsigned count = o->key_count - 1;
    if (o->family != HAO_SWMD_GENERIC || count != l->shapes + l->params + l->witnesses ||
        o->types != l->shapes + l->params) return false;
    const hao_swmd_graph_ref *key = &v->keys[o->key_start + 1];
    for (unsigned w = 0; w < count; w++) {
        int pack = pack_at(l, w);
        bool is_count = key[w].kind == HAO_SWMD_REF_COUNT;
        bool names_pack = key[w].kind == HAO_SWMD_REF_OBJECT && kind_of[key[w].index] >= 0;
        if (w < l->shapes) { if (!is_count) return false; continue; }
        if (is_count) return false;
        if (pack < 0) { if (names_pack) return false; continue; }
        if (!names_pack || kind_of[key[w].index] != l->pack[pack].kind) return false;
        /* Its length is the shape class's length word. */
        const hao_swmd_graph_object *po = &v->objects[key[w].index];
        if (po->key_count - 1u != key[l->pack[pack].shape].offset) return false;
    }
    /* A pack is named in storage only as its own argument word, relocated
     * from the same reference as the key (generic arguments follow the kind
     * and descriptor words at the address point). */
    for (unsigned j = 0; j < o->relocation_count; j++) {
        const hao_swmd_graph_relocation *r = &v->relocations[o->relocation_start + j];
        if (r->reference.kind != HAO_SWMD_REF_OBJECT || kind_of[r->reference.index] < 0) continue;
        if (r->offset < o->address_point + 16 || (r->offset - o->address_point - 16) % 8) return false;
        uint64_t w = (r->offset - o->address_point - 16) / 8;
        if (w >= count || pack_at(l, (unsigned)w) < 0 || key[w].index != r->reference.index) return false;
    }
    return true;
}

bool hao_swmd_pack_free(const hao_swmd_graph_view *v, unsigned object, const int8_t *kind_of)
{
    const hao_swmd_graph_object *o = &v->objects[object];
    for (unsigned j = 0; j < o->key_count; j++) {
        const hao_swmd_graph_ref *r = &v->keys[o->key_start + j];
        if (r->kind == HAO_SWMD_REF_COUNT || (r->kind == HAO_SWMD_REF_OBJECT && kind_of[r->index] >= 0)) return false;
    }
    for (unsigned j = 0; j < o->relocation_count; j++) {
        const hao_swmd_graph_ref *r = &v->relocations[o->relocation_start + j].reference;
        if (r->kind == HAO_SWMD_REF_OBJECT && kind_of[r->index] >= 0) return false;
    }
    return true;
}

bool hao_swmd_pack_witness_matches(uintptr_t conformance, bool (*readable)(void *, uintptr_t, size_t), void *ctx,
                                   const hao_swmd_graph_view *v, unsigned object, const int8_t *kind_of)
{
    const hao_swmd_graph_object *o = &v->objects[object];
    if (o->family != HAO_SWMD_WITNESS || !conformance || conformance % 4 || !readable(ctx, conformance, 16)) return false;
    for (unsigned j = 0; j < o->key_count; j++) {
        const hao_swmd_graph_ref *r = &v->keys[o->key_start + j];
        if (r->kind == HAO_SWMD_REF_COUNT || (r->kind == HAO_SWMD_REF_OBJECT && kind_of[r->index] >= 0)) return false;
    }
    /* Protocol, type, pattern, flags; then the context of a retroactive
     * conformance and the conditional requirements (flags, parameter, protocol). */
    uint32_t flags = ((const uint32_t *)conformance)[3];
    unsigned requirements = flags >> 8 & 0xff;
    uintptr_t at = conformance + 16 + (flags & 0x40 ? 4 : 0);
    if (requirements && !readable(ctx, at, 12u * requirements)) return false;
    uint8_t pack[255];
    unsigned keys = 0;
    for (unsigned i = 0; i < requirements; i++) {
        uint32_t requirement = *(const uint32_t *)(at + 12u * i);
        if (!(requirement & 0x80)) continue;
        if (requirement & 0x11f) return false;             /* a protocol requirement, not a value's */
        pack[keys++] = (requirement & 0x20) != 0;
    }
    if (8ull * keys > o->address_point) return false;
    unsigned named = 0, expected = 0;
    for (unsigned k = 0; k < keys; k++) expected += pack[k];
    for (unsigned j = 0; j < o->relocation_count; j++) {
        const hao_swmd_graph_relocation *r = &v->relocations[o->relocation_start + j];
        if (r->reference.kind != HAO_SWMD_REF_OBJECT || kind_of[r->reference.index] < 0) continue;
        if (kind_of[r->reference.index] != HAO_SWMD_PACK_WITNESS || r->offset >= o->address_point || r->offset % 8) return false;
        uint64_t k = (o->address_point - r->offset) / 8 - 1;
        if (k >= keys || !pack[k]) return false;
        named++;                                           /* offsets ascend: no slot twice */
    }
    return named == expected;
}

typedef uintptr_t __attribute__((swiftcall)) pack_allocator(const uintptr_t *, size_t);

uintptr_t hao_swmd_pack_intern(unsigned kind, const uintptr_t *elements, size_t n)
{
    static pack_allocator *allocate[2];
    static const char *const name[2] = {"swift_allocateMetadataPack", "swift_allocateWitnessTablePack"};
    if (kind > 1 || n > HAO_SWMD_PACK_MAX) return 0;
    pack_allocator *f = __atomic_load_n(&allocate[kind], __ATOMIC_ACQUIRE);
    if (!f) {
        f = (pack_allocator *)dlsym(RTLD_DEFAULT, name[kind]);
        if (!f) return 0;
        __atomic_store_n(&allocate[kind], f, __ATOMIC_RELEASE);
    }
    /* Never an on-heap tagged input: the allocator would return it as is. */
    uintptr_t copy[HAO_SWMD_PACK_MAX + 1];
    if (n) memcpy(copy, elements, n * sizeof *copy);
    uintptr_t pack = f(copy, n);
    if (!(pack & 1)) return 0;
    const uintptr_t *at = (const void *)(pack & ~(uintptr_t)1);
    if (at[-1] != n || (n && memcmp(at, elements, n * sizeof *at))) return 0;
    return pack;
}

void hao_swmd_pack_substitute(const hao_swmd_graph_view *v, unsigned pack, uintptr_t from, uintptr_t to,
                              uintptr_t *keys, uintptr_t *requests, uint8_t *storage)
{
    for (unsigned i = 0; i < v->header->base.records; i++) {
        const hao_swmd_graph_object *o = &v->objects[i];
        for (unsigned j = 0; j < o->key_count; j++) {
            const hao_swmd_graph_ref *r = &v->keys[o->key_start + j];
            if (r->kind != HAO_SWMD_REF_OBJECT || r->index != pack) continue;
            if (keys[o->key_start + j] == from) keys[o->key_start + j] = to;
            if (requests && requests[o->key_start + j] == from) requests[o->key_start + j] = to;
        }
        for (unsigned j = 0; j < o->relocation_count; j++) {
            const hao_swmd_graph_relocation *r = &v->relocations[o->relocation_start + j];
            if (r->reference.kind != HAO_SWMD_REF_OBJECT || r->reference.index != pack) continue;
            uint8_t *at = storage + o->data_offset + r->offset;
            uintptr_t word;
            memcpy(&word, at, 8);
            if (word == from) memcpy(at, &to, 8);
        }
    }
}
