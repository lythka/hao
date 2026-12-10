#include "hao/swmd_graph.h"
#include <string.h>

static bool section(uint64_t offset, uint64_t count, size_t width, size_t total, uint64_t *cursor)
{
    if (offset != *cursor || offset % 8 || offset > total || count > (total - offset) / width) return false;
    *cursor = offset + count * width;
    return true;
}
static bool reference(const hao_swmd_graph_view *v, const hao_swmd_graph_ref *r,
                      const hao_swmd_graph_object *owner, bool key)
{
    bool packs = v->header->base.version == HAO_SWMD_GRAPH_VERSION_PACKS;
    if (r->kind < HAO_SWMD_REF_NATIVE || r->kind > (packs ? HAO_SWMD_REF_COUNT : HAO_SWMD_REF_SCALAR)) return false;
    if (r->kind == HAO_SWMD_REF_COUNT)
        return key && owner->family == HAO_SWMD_GENERIC && !r->index && !r->target && r->offset <= HAO_SWMD_PACK_MAX;
    if (r->kind == HAO_SWMD_REF_NATIVE) return r->index < v->header->images && !r->target;
    if (r->kind == HAO_SWMD_REF_OBJECT)
        return r->index < v->header->base.records && !r->offset && !r->target;
    if (r->index) return false;
    if (r->kind == HAO_SWMD_REF_LOCAL) return !key && !r->target && r->offset < owner->data_size;
    if (r->kind == HAO_SWMD_REF_BRIDGE32 || r->kind == HAO_SWMD_REF_BRIDGE64)
        return !key && r->target && !(r->offset % (r->kind == HAO_SWMD_REF_BRIDGE32 ? 4 : 8));
    if (r->kind == HAO_SWMD_REF_SCALAR) return key && !r->target && r->offset <= UINT32_MAX;
    if (r->kind == HAO_SWMD_REF_CACHE) return r->target <= 1; /* executable reference bit */
    return !r->target; /* guest data */
}
/* A region entry (include/hao/swmd_region.h): the provider is found through
 * the cache family, so its offset is 0; the caller's identity has zero
 * generator, cache and Swift UUIDs, as the entry does. */
static bool validate(const void *bytes, size_t size, const hao_swmd_identity *identity, hao_swmd_graph_view *result,
                     bool hashed)
{
    static const uint8_t zero[16];
    if (!bytes || !identity || !result || ((uintptr_t)bytes & 7) || memcmp(identity->generator, zero, 16) ||
        memcmp(identity->cache, zero, 16) || memcmp(identity->swift, zero, 16) ||
        size < sizeof(hao_swmd_graph_header) || size > HAO_SWMD_GRAPH_MAX_BYTES) return false;
    const hao_swmd_graph_header *h = bytes;
    if (memcmp(h->base.magic, HAO_SWMD_MAGIC, 8) || (h->base.version != HAO_SWMD_GRAPH_VERSION && h->base.version != HAO_SWMD_GRAPH_VERSION_PACKS) ||
        h->base.header_size != sizeof *h || memcmp(&h->base.identity, identity, sizeof *identity) ||
        h->base.file_size != size || h->base.reserved || (h->features & ~HAO_SWMD_GRAPH_KNOWN_FEATURES) || !h->base.records ||
        ((h->features & HAO_SWMD_GRAPH_WITNESS_PACKS) && h->base.version != HAO_SWMD_GRAPH_VERSION_PACKS) ||
        h->base.records > HAO_SWMD_GRAPH_MAX_OBJECTS || h->images > 4096 ||
        h->keys > h->base.records * 64u || h->relocations > HAO_SWMD_GRAPH_MAX_BYTES / 8 ||
        h->provider_offset != 0 ||
        (!hashed && hao_swmd_hash(bytes, size) != h->base.payload_hash)) return false;
    uint64_t cursor = sizeof *h;
    if (!section(h->images_offset,h->images,sizeof(hao_swmd_graph_image),size,&cursor) ||
        !section(h->objects_offset,h->base.records,sizeof(hao_swmd_graph_object),size,&cursor) ||
        !section(h->keys_offset,h->keys,sizeof(hao_swmd_graph_ref),size,&cursor) ||
        !section(h->relocations_offset,h->relocations,sizeof(hao_swmd_graph_relocation),size,&cursor) ||
        h->data_offset != cursor || cursor % 8) return false;
    const uint8_t *p = bytes;
    hao_swmd_graph_view v = {h,(const void *)(p+h->images_offset),(const void *)(p+h->objects_offset),
        (const void *)(p+h->keys_offset),(const void *)(p+h->relocations_offset),p+cursor,size-cursor};
    uint64_t used = 0;
    uint32_t keys = 0, relocations = 0;
    for (unsigned i=0;i<h->base.records;i++) {
        const hao_swmd_graph_object *o=&v.objects[i];
        unsigned last = h->base.version == HAO_SWMD_GRAPH_VERSION_PACKS ? HAO_SWMD_PACK : HAO_SWMD_AUXILIARY;
        /* A pack: [allocator, elements] key, [count, elements] data, no
         * type split, address point 0 (its value is never this storage). */
        if (o->family == HAO_SWMD_PACK &&
            (o->types || o->address_point || o->key_count - 1u > HAO_SWMD_PACK_MAX ||
             o->data_size != 8ull * o->key_count)) return false;
        if (o->family < HAO_SWMD_GENERIC || o->family > last ||
            !o->key_count || o->key_count > 64 || o->key_start != keys ||
            o->key_count > h->keys-keys || o->types > o->key_count-1 ||
            (o->family == HAO_SWMD_WITNESS && o->key_count != 2) ||
            o->relocation_start != relocations || o->relocation_count > h->relocations-relocations ||
            !o->data_size || o->data_size % 8 || o->data_offset != used ||
            o->data_size > v.data_size-used || o->address_point % 8 || o->address_point >= o->data_size) return false;
        for (unsigned j=0;j<o->key_count;j++)
            if (!reference(&v,&v.keys[keys+j],o,true)) return false;
        uint64_t previous = 0;
        for (unsigned j=0;j<o->relocation_count;j++) {
            const hao_swmd_graph_relocation *r=&v.relocations[relocations+j];
            if (r->offset > o->data_size-8 || (j && r->offset < previous+8) ||
                !reference(&v,&r->reference,o,false)) return false;
            uint64_t raw;
            memcpy(&raw,v.data+used+r->offset,8);
            if (raw) return false; /* address bytes are never serialized */
            previous=r->offset;
        }
        keys+=o->key_count;relocations+=o->relocation_count;used+=o->data_size;
    }
    if (keys!=h->keys || relocations!=h->relocations || used!=v.data_size) return false;
    *result=v;
    return true;
}
bool hao_swmd_graph_validate_entry(const void *bytes, size_t size, const hao_swmd_identity *identity,
                                   hao_swmd_graph_view *result)
{
    return validate(bytes, size, identity, result, false);
}
bool hao_swmd_graph_validate_hashed_entry(const void *bytes, size_t size, const hao_swmd_identity *identity,
                                          hao_swmd_graph_view *result)
{
    return validate(bytes, size, identity, result, true);
}
