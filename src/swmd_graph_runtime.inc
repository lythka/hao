/* Included by the v1 consumer to share identity and trusted-open policy. */
#include "hao/swmd_graph.h"
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <mach-o/loader.h>
#include <time.h>

/* Why a record stayed unregistered. Counted once per process at load and
 * printed with the summary, so coverage gaps are classified by observation
 * rather than inferred from the record count. */
enum {
    GR_OK, GR_DEPENDENCY, GR_KEY, GR_NO_GUEST_KEY, GR_RELOCATION, GR_ARGUMENTS,
    GR_GUEST_TYPE, GR_VALUE_WITNESSES, GR_KEY_MISMATCH, GR_GENERIC_LAYOUT,
    GR_CONSTRUCTOR, GR_CLASS_EXISTENTIAL, GR_LAYOUT, GR_SWIFT, GR_DUPLICATE, GR_COUNT
};
static const char *const graph_reason_name[GR_COUNT]={
    "registered","dependency","key","no-guest-key","relocation","arguments",
    "guest-type-not-fixed","value-witnesses","key-mismatch","generic-layout",
    "constructor","class-bound-existential","layout","swift-refused","duplicate-key"
};

typedef struct {
    context *context;
    hao_swmd_graph_view view;
    uintptr_t cache;
    size_t cache_size;
    uint8_t *storage;
    uintptr_t *values, *keys, *arguments;
    uint8_t *ready, *guest_keys;
    hao_swmd_provider_entry *entries;
    hao_swmd_provider_map *map;
    hao_swmd_provider *provider;
} graph_placement;

/* Admission runs once, on the main image's loading thread before any guest
 * code; nothing else uses these. Leaf regions do not change protection
 * while it runs, so recent answers are kept instead of asking the kernel
 * again for each key, relocation and witness slot. */
#define GRAPH_REGIONS 16
static struct { uintptr_t start, end; vm_prot_t protection; } graph_regions[GRAPH_REGIONS];
static unsigned graph_region_next;
static bool graph_regions_on;

static bool graph_memory(uintptr_t address, size_t size, vm_prot_t protection)
{
    if (!address || size > UINTPTR_MAX-address) return false;
    if (graph_regions_on)
        for (unsigned i=0;i<GRAPH_REGIONS;i++)
            if (graph_regions[i].end && address>=graph_regions[i].start && address<graph_regions[i].end)
                return size<=graph_regions[i].end-address && (graph_regions[i].protection&protection)==protection;
    mach_vm_address_t start;
    mach_vm_size_t length;
    vm_region_submap_short_info_data_64_t info;
    natural_t depth=0;
    kern_return_t result;
    /* System shared-cache mappings are nested. The outer submap permissions
     * do not describe its writable data or executable code leaves. The short
     * query omits per-page statistics: only range and permissions are needed. */
    for (;;) {
        start=address;length=0;
        mach_msg_type_number_t count=VM_REGION_SUBMAP_SHORT_INFO_COUNT_64;
        result=mach_vm_region_recurse(mach_task_self(),&start,&length,&depth,
                                      (vm_region_recurse_info_t)&info,&count);
        if (result!=KERN_SUCCESS || !info.is_submap) break;
        if (depth>=32) return false;
        depth++;
    }
    if (result!=KERN_SUCCESS || start>address || address-start>=length) return false;
    if (graph_regions_on && length<=UINTPTR_MAX-start) {
        unsigned slot=graph_region_next++%GRAPH_REGIONS;
        graph_regions[slot].start=(uintptr_t)start;
        graph_regions[slot].end=(uintptr_t)(start+length);
        graph_regions[slot].protection=info.protection;
    }
    return size<=length-(address-start) && (info.protection&protection)==protection;
}

/* A cache offset names the same bytes in every process only outside zero-fill
 * sections: those (the Swift runtime's metadata pool among them) hold memory
 * each process allocates for itself. Data the cache build added belongs to no
 * image and stays admissible. */
static bool graph_cache_static(uintptr_t address)
{
    static const struct mach_header_64 *(*containing)(const void *);
    if (!containing) containing=dlsym(RTLD_DEFAULT,"dyld_image_header_containing_address");
    if (!containing) return false;
    const struct mach_header_64 *h=containing((const void *)address);
    if (!h) return true;
    if (h->magic!=MH_MAGIC_64) return false;
    const struct load_command *lc=(const void *)(h+1);
    intptr_t slide=0;
    for (uint32_t i=0;i<h->ncmds;i++,lc=(const void *)((const char *)lc+lc->cmdsize))
        if (lc->cmd==LC_SEGMENT_64 && !strcmp(((const struct segment_command_64 *)lc)->segname,"__TEXT")) {
            slide=(intptr_t)h-(intptr_t)((const struct segment_command_64 *)lc)->vmaddr;break;
        }
    lc=(const void *)(h+1);
    for (uint32_t i=0;i<h->ncmds;i++,lc=(const void *)((const char *)lc+lc->cmdsize)) {
        if (lc->cmd!=LC_SEGMENT_64) continue;
        const struct segment_command_64 *seg=(const void *)lc;
        const struct section_64 *sect=(const void *)(seg+1);
        for (uint32_t j=0;j<seg->nsects;j++) {
            unsigned type=sect[j].flags&SECTION_TYPE;
            if (type!=S_ZEROFILL && type!=S_GB_ZEROFILL && type!=S_THREAD_LOCAL_ZEROFILL) continue;
            uintptr_t lo=(uintptr_t)(sect[j].addr+slide);
            if (address>=lo && address-lo<sect[j].size) return false;
        }
    }
    return true;
}
static bool graph_guest(const context *c, uint64_t offset, size_t size, uintptr_t *address)
{
    if (offset>UINTPTR_MAX-c->guest->base) return false;
    *address=c->guest->base+offset;
    /* Only real file-backed sections; never zero-fill allocation pools. */
    for (int i=0;i<c->guest->nsects;i++) {
        const __typeof__(c->guest->sects[0]) *s=&c->guest->sects[i];
        unsigned type=s->flags&SECTION_TYPE;
        if (type==S_ZEROFILL || type==S_GB_ZEROFILL || type==S_THREAD_LOCAL_ZEROFILL) continue;
        if (*address>=s->addr && *address-s->addr<=s->size && size<=s->size-(*address-s->addr))
            return graph_memory(*address,size,VM_PROT_READ);
    }
    return false;
}
static bool graph_reference(graph_placement *p, unsigned owner, const hao_swmd_graph_ref *ref,
                            uintptr_t *value, bool *guest)
{
    *guest=false;
    if (ref->kind==HAO_SWMD_REF_OBJECT) {
        if (p->ready[ref->index]!=1) return false;
        *value=p->values[ref->index];*guest=p->guest_keys[ref->index];return true;
    }
    if (ref->kind==HAO_SWMD_REF_LOCAL) {
        *value=(uintptr_t)p->storage+p->view.objects[owner].data_offset+ref->offset;return true;
    }
    if (ref->kind==HAO_SWMD_REF_SCALAR) {
        if (ref->offset>UINTPTR_MAX-p->cache) return false;
        *value=p->cache+ref->offset;return true;
    }
    if (ref->kind==HAO_SWMD_REF_CACHE) {
        if (ref->offset>=p->cache_size || ref->offset>UINTPTR_MAX-p->cache) return false;
        *value=p->cache+ref->offset;
        return graph_memory(*value,1,VM_PROT_READ|(ref->target?VM_PROT_EXECUTE:0)) && graph_cache_static(*value);
    }
    if (ref->kind==HAO_SWMD_REF_GUEST) {
        if (!graph_guest(p->context,ref->offset,1,value)) return false;
        *guest=true;return true;
    }
    if (ref->kind==HAO_SWMD_REF_BRIDGE32 || ref->kind==HAO_SWMD_REF_BRIDGE64) {
        uintptr_t field,target;
        unsigned width=ref->kind==HAO_SWMD_REF_BRIDGE32?4:8;
        if (!graph_guest(p->context,ref->offset,width,&field) ||
            !graph_guest(p->context,ref->target,1,&target)) return false;
        if (width==4) {int32_t relative;memcpy(&relative,(const void *)field,4);*value=field+(int64_t)relative;}
        else memcpy(value,(const void *)field,8);
        return hao_guest_of_entry(*value)==target && graph_memory(*value,1,VM_PROT_EXECUTE);
    }
    /* This producer binds native references to the exact cache UUID. Native
     * images outside that cache need their own load/identity contract. */
    return false;
}
static int graph_entry_order(const void *left, const void *right)
{
    const hao_swmd_provider_entry *a=left,*b=right;
    return a->constructor<b->constructor?-1:a->constructor>b->constructor;
}
static bool graph_generic_shape(const hao_swmd_graph_object *o, uintptr_t descriptor)
{
    if (o->key_count<2 || !graph_memory(descriptor,44,VM_PROT_READ)) return false;
    const uint32_t *d=(const void *)descriptor;
    unsigned kind=d[0]&31;
    if (!(d[0]&128) || (kind!=17 && kind!=18)) return false;
    const uint16_t *g=(const void *)(d+9);
    if (g[0]!=o->types || g[2]!=o->key_count-1 || g[3]&~2u) return false;
    unsigned params=g[0], requirements=g[1];
    size_t bytes=44+((params+3u)&~3u)+12u*requirements;
    if (bytes>65536 || !graph_memory(descriptor,bytes,VM_PROT_READ)) return false;
    const unsigned char *parameters=(const void *)(d+11);
    for (unsigned i=0;i<params;i++) if (parameters[i]!=0x80) return false;
    const uint32_t *r=(const void *)(parameters+((params+3u)&~3u));
    unsigned keys=params;
    for (unsigned i=0;i<requirements;i++) if (r[3*i]&128) {
        if ((r[3*i]&31)!=0) return false;
        keys++;
    }
    return keys==g[2];
}
static bool graph_fixed_guest_type(const context *c, uintptr_t address)
{
    if (address<8 || address%8 || !guest_range(c->guest,address-8,24) ||
        !graph_memory(address-8,24,VM_PROT_READ)) return false;
    const uintptr_t *metadata=(const void *)address;
    if (metadata[0]!=0x200 && metadata[0]!=0x201 && metadata[0]!=0x202) return false;
    uintptr_t descriptor=metadata[1];
    if (!guest_range(c->guest,descriptor,28) || !graph_memory(descriptor,28,VM_PROT_READ)) return false;
    const uint32_t *d=(const void *)descriptor;
    /* A fixed compiler object, with no lazy or resilient initializer. Generic
     * compiler-specialized objects require a separate canonical admission. */
    return !(d[0]&0x80) && !((d[0]>>16)&3) && ((d[0]&31)==17 || (d[0]&31)==18);
}

static unsigned graph_object_shape(graph_placement *p, unsigned index, const uintptr_t *raw)
{
    const hao_swmd_graph_object *o=&p->view.objects[index];
    const uint8_t *begin=p->storage+o->data_offset;
    const uintptr_t *m=(const void *)(begin+o->address_point);
    size_t available=o->data_size-o->address_point;
    uintptr_t constructor=p->keys[o->key_start];
    if (o->family==HAO_SWMD_WITNESS) {
        if (p->view.keys[o->key_start+1].kind==HAO_SWMD_REF_GUEST &&
            !graph_fixed_guest_type(p->context,raw[0])) return GR_GUEST_TYPE;
        return available>=8 && m[0]==constructor?GR_OK:GR_LAYOUT;
    }
    if (o->address_point<8 || available<16) return GR_LAYOUT;
    uintptr_t witness=m[-1];
    if (!graph_memory(witness,88,VM_PROT_READ)) return GR_VALUE_WITNESSES;
    const uintptr_t *w=(const void *)witness;
    if (!w[9] || w[8]>w[9] || (w[10]&0x400000)) return GR_VALUE_WITNESSES;
    unsigned slots=w[10]&0x200000?14:11;
    if (!graph_memory(witness,slots*8,VM_PROT_READ)) return GR_VALUE_WITNESSES;
    for (unsigned i=0;i<slots;i++) if ((i<8 || i>10) && !graph_memory(w[i],1,VM_PROT_EXECUTE)) return GR_VALUE_WITNESSES;
    if (o->family==HAO_SWMD_GENERIC) {
        if (available<16+8*(o->key_count-1) || m[1]!=constructor ||
            (m[0]!=0x200 && m[0]!=0x201 && m[0]!=0x202)) return GR_LAYOUT;
        for (unsigned i=0;i<o->key_count-1;i++) if (m[2+i]!=raw[i]) return GR_KEY_MISMATCH;
        for (unsigned i=0;i<o->types;i++)
            if (p->view.keys[o->key_start+i+1].kind==HAO_SWMD_REF_GUEST &&
                !graph_fixed_guest_type(p->context,raw[i])) return GR_GUEST_TYPE;
        const uint32_t *d=(const void *)constructor;
        uintptr_t pattern=(uintptr_t)&d[8]+(int32_t)d[8];
        if (!graph_memory(pattern,12,VM_PROT_READ)) return GR_GENERIC_LAYOUT;
        uint32_t flags=word32((const void *)(pattern+8));
        if ((flags>>21)!=m[0]) return GR_GENERIC_LAYOUT;
        size_t end=1+o->key_count;
        if ((d[0]&31)==17 && d[6]) {
            if (d[6]<end || d[6]>4096 || d[5]>4096) return GR_GENERIC_LAYOUT;
            end=d[6]+(d[5]+1u)/2;
        }
        if ((d[0]&31)==18 && d[5]>>24) {
            if (d[5]>>24!=end) return GR_GENERIC_LAYOUT;
            end++;
        }
        if (flags&2) end++;
        if (end>available/8 || ((flags&2) && m[end-1])) return GR_GENERIC_LAYOUT;
        return GR_OK;
    }
    static const char *const symbols[5]={"swift_getTupleTypeMetadata","swift_getFunctionTypeMetadata",
        "swift_getExistentialTypeMetadata","swift_getMetatypeMetadata","swift_getObjCClassMetadata"};
    static uintptr_t resolved[5];
    unsigned which=m[0]>=0x301 && m[0]<=0x305?(unsigned)(m[0]-0x301):5;
    if (which<5 && !resolved[which]) resolved[which]=(uintptr_t)dlsym(RTLD_DEFAULT,symbols[which]);
    uintptr_t expected=which<5?resolved[which]:0;
    if (!expected || (m[0]==0x303 ? constructor<expected || constructor-expected>3 : constructor!=expected)) return GR_CONSTRUCTOR;
    if (m[0]!=0x303) for (unsigned i=1;i<o->key_count;i++)
        if (p->view.keys[o->key_start+i].kind==HAO_SWMD_REF_GUEST &&
            !graph_fixed_guest_type(p->context,raw[i-1])) return GR_GUEST_TYPE;
    if (m[0]==0x304 || m[0]==0x305) return o->key_count==2 && m[1]==raw[0]?GR_OK:GR_KEY_MISMATCH;
    if (m[0]==0x303) {
        unsigned flags=(uint32_t)m[1],count=(unsigned)(m[1]>>32);
        unsigned superclass=(flags&0x40000000u)!=0;
        unsigned constraint=((flags&0x80000000u)!=0)|(superclass<<1);
        if (constructor-expected!=constraint || count>63 || count+superclass!=o->key_count-1 ||
            available<16+8*(count+superclass)) return GR_LAYOUT;
        /* Class initialization/canonicalization has a separate contract. */
        if (superclass) return GR_CLASS_EXISTENTIAL;
        for (unsigned i=0;i<count;i++) if (m[2+i]!=raw[i]) return GR_KEY_MISMATCH;
    }
    if (m[0]==0x302) {
        if (m[1]>UINT32_MAX || o->key_count<3 || raw[0]!=p->cache+m[1]) return GR_KEY_MISMATCH;
        unsigned flags=(uint32_t)m[1],count=flags&0xffff, key=1;
        if (count>60 || available<24+8*count || o->key_count<count+3) return GR_LAYOUT;
        for (unsigned i=0;i<=count;i++) if (m[2+i]!=raw[key++]) return GR_KEY_MISMATCH;
        size_t offset=24+8*count;
        if (flags&0x02000000u) {
            if (available<offset+4*count || o->key_count-1-key<count) return GR_LAYOUT;
            for (unsigned i=0;i<count;i++)
                if (raw[key++]!=p->cache+word32((const uint8_t *)m+offset+4*i)) return GR_KEY_MISMATCH;
            offset+=4*count;
        }
        offset=(offset+7)&~(size_t)7;
        for (unsigned bit=0x08000000u;bit<=0x10000000u;bit<<=1) if (flags&bit) {
            if (available<offset+8 || key>=o->key_count-1) return GR_LAYOUT;
            uintptr_t field;memcpy(&field,(const uint8_t *)m+offset,8);
            if (bit==0x08000000u) {
                if (field>UINT32_MAX || raw[key++]!=p->cache+field) return GR_KEY_MISMATCH;
            } else if (raw[key++]!=field) return GR_KEY_MISMATCH;
            offset+=8;
        }
        if (flags&0x80000000u) {
            if (available<offset+4 || key>=o->key_count-1) return GR_LAYOUT;
            unsigned extended=word32((const uint8_t *)m+offset);
            if ((extended&1) || raw[key++]!=p->cache+extended) return GR_KEY_MISMATCH;
        }
        if (key!=o->key_count-1) return GR_KEY_MISMATCH;
    }
    if (m[0]==0x301) {
        if (available<24 || m[1]>60 || available<24+16*m[1] || o->key_count!=m[1]+3) return GR_LAYOUT;
        for (unsigned i=0;i<m[1];i++) if (m[3+2*i]!=raw[i]) return GR_KEY_MISMATCH;
        /* The key's last words are the label text's length and FNV-1a hash,
         * as the cache provider computes them from a request's labels. */
        uint32_t hash=0x811c9dc5u;size_t length=0;
        const char *labels=(const char *)m[2];
        if (labels) for (;;length++) {
            if (length>4096) return GR_LAYOUT;
            uintptr_t at=(uintptr_t)labels+length;
            if ((length==0 || at%4096==0) && !graph_memory(at,1,VM_PROT_READ)) return GR_LAYOUT;
            if (!labels[length]) break;
            hash=(hash^(unsigned char)labels[length])*0x01000193u;
        }
        if (raw[m[1]]!=p->cache+length || raw[m[1]+1]!=p->cache+hash) return GR_KEY_MISMATCH;
    }
    return GR_OK;
}

static bool graph_object_ready(graph_placement *p, unsigned index)
{
    const hao_swmd_graph_object *o=&p->view.objects[index];
    for (unsigned j=0;j<o->key_count;j++) {
        const hao_swmd_graph_ref *r=&p->view.keys[o->key_start+j];
        if (r->kind==HAO_SWMD_REF_OBJECT && p->ready[r->index]!=1) return false;
    }
    for (unsigned j=0;j<o->relocation_count;j++) {
        const hao_swmd_graph_ref *r=&p->view.relocations[o->relocation_start+j].reference;
        if (r->kind==HAO_SWMD_REF_OBJECT && p->ready[r->index]!=1) return false;
    }
    return true;
}

/* No guest image registration, initializer or +load may have happened yet.
 * Only keys depending on this newly mapped main image can enter the map. */
static bool graph_install(context *c, const void *bytes, size_t size, unsigned *adopted)
{
    graph_placement p={.context=c};
    uint64_t started=clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
    if (!hao_swmd_graph_validate(bytes,size,&c->identity,&p.view) || c->guest->is_dylib ||
        c->guest->objc_prepared_early) return false;
    const void *(*cache_range)(size_t *)=dlsym(RTLD_DEFAULT,"_dyld_get_shared_cache_range");
    if (!cache_range) return false;
    p.cache=(uintptr_t)cache_range(&p.cache_size);
    uint64_t provider_offset=p.view.header->provider_offset;
    if (provider_offset>p.cache_size || sizeof(hao_swmd_provider)>p.cache_size-provider_offset ||
        provider_offset>UINTPTR_MAX-p.cache) return false;
    p.provider=(void *)(p.cache+provider_offset);
    if (!graph_memory((uintptr_t)p.provider,sizeof *p.provider,VM_PROT_READ|VM_PROT_WRITE) ||
        p.provider->magic!=HAO_SWMD_PROVIDER_MAGIC || p.provider->version!=HAO_SWMD_PROVIDER_VERSION ||
        p.provider->size!=sizeof *p.provider) return false;
    unsigned n=p.view.header->base.records;
    p.storage=malloc(p.view.data_size);p.values=calloc(n,sizeof *p.values);
    p.keys=calloc(p.view.header->keys,sizeof *p.keys);
    p.ready=calloc(n,1);p.guest_keys=calloc(n,1);
    uint8_t *why=calloc(n,1);
    p.entries=calloc(n,sizeof *p.entries);p.map=calloc(1,sizeof *p.map);
    if (!p.storage || !p.values || !p.keys || !p.ready || !p.guest_keys || !p.entries || !p.map || !why) goto invalid;
    memcpy(p.storage,p.view.data,p.view.data_size);
    /* Resolve constructors before sorting; no constructor is an owned object. */
    for (unsigned i=0;i<n;i++) {
        const hao_swmd_graph_object *o=&p.view.objects[i];
        const hao_swmd_graph_ref *key=&p.view.keys[o->key_start];
        uintptr_t constructor;bool guest;
        if ((key->kind!=HAO_SWMD_REF_GUEST && key->kind!=HAO_SWMD_REF_CACHE) ||
            !graph_reference(&p,i,key,&constructor,&guest) ||
            (o->family==HAO_SWMD_GENERIC && !graph_generic_shape(o,constructor))) goto invalid;
        p.entries[i]=(hao_swmd_provider_entry){constructor,p.keys+o->key_start+1,NULL,
                                              o->family,o->key_count-1,o->types,i+1};
    }
    /* Sorting pointers to entries would add a lookup indirection. Keep the
     * sorted entries and a temporary object-to-entry index instead. */
    hao_swmd_provider_entry **by_object=calloc(n,sizeof *by_object);
    unsigned *object_of=calloc(n,sizeof *object_of),*order=calloc(n,sizeof *order);
    p.arguments=calloc(p.view.header->keys,sizeof *p.arguments);
    if (!by_object || !object_of || !order || !p.arguments) {free(by_object);free(object_of);free(order);goto invalid;}
    qsort(p.entries,n,sizeof *p.entries,graph_entry_order);
    for (unsigned k=0;k<n;k++) {
        object_of[k]=p.entries[k].reserved-1;
        by_object[object_of[k]]=&p.entries[k];
        p.entries[k].reserved=0;
    }
    /* Phase 1 (contract 3b): relocate and validate every object with nothing
     * visible. The map is private until phase 2; lookups that must answer an
     * object are asked of a local provider whose head is this map, chained to
     * the maps already published. An accepted object's value is its own
     * storage, and its dependents are relocated against that. An object that
     * names a refused object is never accepted (reason: dependency). */
    p.map->entries=p.entries;p.map->count=n;
    p.map->next=__atomic_load_n(&p.provider->head,__ATOMIC_ACQUIRE);
    hao_swmd_provider local={p.provider->magic,p.provider->version,p.provider->size,p.map};
    unsigned accepted=0;
    for (unsigned pass=0;pass<n && accepted<n;pass++) {
        unsigned before=accepted;
        for (unsigned i=0;i<n;i++) {
            if (p.ready[i] || !graph_object_ready(&p,i)) continue;
            const hao_swmd_graph_object *o=&p.view.objects[i];
            bool valid=true,guest_key=false;
            for (unsigned j=0;j<o->key_count;j++) {
                bool guest=false;
                if (!graph_reference(&p,i,&p.view.keys[o->key_start+j],&p.keys[o->key_start+j],&guest)) {valid=false;break;}
                guest_key|=guest;
            }
            if (!valid || !guest_key) {p.ready[i]=2;why[i]=valid?GR_NO_GUEST_KEY:GR_KEY;continue;}
            for (unsigned j=0;j<o->relocation_count;j++) {
                const hao_swmd_graph_relocation *r=&p.view.relocations[o->relocation_start+j];
                uintptr_t value;bool guest;
                if (!graph_reference(&p,i,&r->reference,&value,&guest)) {valid=false;break;}
                memcpy(p.storage+o->data_offset+r->offset,&value,8);
            }
            if (!valid) {p.ready[i]=2;why[i]=GR_RELOCATION;continue;}
            uintptr_t candidate=(uintptr_t)p.storage+o->data_offset+o->address_point;
            hao_swmd_provider_entry *entry=by_object[i];
            uintptr_t *raw=p.arguments+o->key_start+1;
            memcpy(raw,p.keys+o->key_start+1,entry->count*sizeof *raw);
            if (o->family==HAO_SWMD_GENERIC) {
                /* Map keys hold a witness argument's conformance descriptor;
                 * requests (raw) hold the witness table. */
                for (unsigned j=o->types;j<entry->count;j++) {
                    if (!graph_memory(raw[j],8,VM_PROT_READ)) {valid=false;break;}
                    memcpy(p.keys+o->key_start+1+j,(const void *)raw[j],8);
                }
                if (!valid) {p.ready[i]=2;why[i]=GR_ARGUMENTS;continue;}
            }
            /* An object an earlier, immutable map already answers is used as is. */
            const void *existing=hao_swmd_provider_find(p.provider,o->family,entry->constructor,entry->count,raw);
            if (existing) {
                p.values[i]=(uintptr_t)existing;p.guest_keys[i]=1;p.ready[i]=1;order[accepted++]=i;
                continue;
            }
            if (hao_swmd_provider_find(&local,o->family,entry->constructor,entry->count,raw)) {
                p.ready[i]=2;why[i]=GR_DUPLICATE;continue;
            }
            unsigned shape=graph_object_shape(&p,i,raw);
            if (shape!=GR_OK) {p.ready[i]=2;why[i]=(uint8_t)shape;continue;}
            entry->value=(const void *)candidate;
            /* The lookup Swift's cache makes first (the request's form: witness
             * arguments by table) must answer this object, or Swift would
             * construct the type instead. */
            if (o->family==HAO_SWMD_GENERIC &&
                hao_swmd_provider_find(&local,HAO_SWMD_GENERIC,entry->constructor,0,raw)!=(const void *)candidate) {
                entry->value=NULL;p.ready[i]=2;why[i]=GR_SWIFT;continue;
            }
            p.values[i]=candidate;p.guest_keys[i]=1;p.ready[i]=1;order[accepted++]=i;
        }
        if (accepted==before) break;
    }
    /* Phase 2: one immutable map of the accepted objects only, published
     * atomically. Entries of refused objects and of objects an earlier map
     * answers are not in it. */
    unsigned kept=0;
    for (unsigned k=0;k<n;k++) if (p.entries[k].value) kept++;
    hao_swmd_provider_entry *published=kept?calloc(kept,sizeof *published):NULL;
    if (kept && !published) {free(by_object);free(object_of);free(order);goto invalid;}
    memset(by_object,0,n*sizeof *by_object);
    for (unsigned k=0,m=0;k<n;k++) if (p.entries[k].value) {
        published[m]=p.entries[k];
        by_object[object_of[k]]=&published[m++];
    }
    free(p.entries);p.entries=published;
    if (kept) {
        p.map->entries=published;p.map->count=kept;
        const hao_swmd_provider_map *head=__atomic_load_n(&p.provider->head,__ATOMIC_ACQUIRE);
        do {p.map->next=head;} while (!__atomic_compare_exchange_n(&p.provider->head,&head,p.map,false,
                                                                __ATOMIC_RELEASE,__ATOMIC_ACQUIRE));
    }
    /* Phase 3: register in dependency (acceptance) order. Swift's cache must
     * answer exactly this object; otherwise it and every accepted object that
     * depends on it are withdrawn before any of those registers. From
     * publication onward all storage is retained. */
    unsigned finished=0;
    for (unsigned k=0;k<accepted;k++) {
        unsigned i=order[k];
        if (p.ready[i]!=1) continue;
        hao_swmd_provider_entry *entry=by_object[i];
        if (!entry) {finished++;continue;}   /* answered by an earlier map */
        const hao_swmd_graph_object *o=&p.view.objects[i];
        uintptr_t candidate=p.values[i];
        bool registered=true;
        if (o->family==HAO_SWMD_GENERIC) {
            const uintptr_t *raw=p.arguments+o->key_start+1;
            md_response response={0};
            registered=hao_swmd_provider_find(p.provider,HAO_SWMD_GENERIC,entry->constructor,0,raw)==(const void *)candidate;
            if (registered) response=c->generic(0,(const void *const *)raw,(const void *)entry->constructor);
            registered=registered && response.value==(const void *)candidate && !response.state;
        }
        if (!registered) {
            __atomic_store_n(&entry->value,NULL,__ATOMIC_RELEASE);
            p.ready[i]=2;why[i]=GR_SWIFT;
            for (unsigned l=k+1;l<accepted;l++) {
                unsigned d=order[l];
                if (p.ready[d]!=1 || graph_object_ready(&p,d)) continue;
                if (by_object[d]) __atomic_store_n(&by_object[d]->value,NULL,__ATOMIC_RELEASE);
                p.ready[d]=2;why[d]=GR_DEPENDENCY;
            }
            continue;
        }
        (*adopted)++;
        hao_metacount_prebuilt(candidate);
        finished++;
    }
    free(object_of);free(order);free(p.arguments);
    HAO_LOG(1,"swmd graph: %u/%u records registered, %u prebuilt objects adopted, %llu us\n",finished,n,*adopted,
            (unsigned long long)((clock_gettime_nsec_np(CLOCK_UPTIME_RAW)-started)/1000));
    if (hao_verbose>=2) {
        /* Which records were admitted and why the others were not, as one
         * digest: two runs (or two builds) admitted the same set exactly when
         * these lines are equal. */
        uint64_t digest=14695981039346656037ull;
        for (unsigned i=0;i<n;i++) {
            unsigned outcome=p.ready[i]==1?GR_OK:why[i]?why[i]:GR_DEPENDENCY;
            uint32_t word[3]={i,p.view.objects[i].family,outcome};
            for (unsigned b=0;b<sizeof word;b++) digest=(digest^((const uint8_t *)word)[b])*1099511628211ull;
        }
        HAO_LOG(2,"swmd graph: outcome digest %016llx over %u records\n",(unsigned long long)digest,n);
    }
    if (finished<n && hao_verbose>=1) {
        /* Per family (generic value, witness table, other runtime-built type):
         * an object never attempted because an object it names never became
         * ready counts as "dependency". */
        unsigned counts[GR_COUNT][3]={{0}};
        for (unsigned i=0;i<n;i++) if (p.ready[i]!=1) {
            unsigned f=p.view.objects[i].family;
            counts[why[i]?why[i]:GR_DEPENDENCY][f==HAO_SWMD_GENERIC?0:f==HAO_SWMD_WITNESS?1:2]++;
        }
        char line[512];size_t used=0;line[0]=0;
        for (unsigned r=GR_DEPENDENCY;r<GR_COUNT && used<sizeof line;r++)
            if (counts[r][0]|counts[r][1]|counts[r][2]) {
                int w=snprintf(line+used,sizeof line-used," %s=%u/%u/%u",graph_reason_name[r],
                               counts[r][0],counts[r][1],counts[r][2]);
                if (w>0) used+=(size_t)w;
            }
        HAO_LOG(1,"swmd graph: unregistered by reason (generic/witness/other):%s\n",line);
    }
    free(by_object);free(p.values);free(p.ready);free(p.guest_keys);free(why);
    /* Nothing published: no storage is reachable. Either way this artifact
     * was the one for this image: do not try a further directory. */
    if (!kept) {free(p.storage);free(p.keys);free(p.entries);free(p.map);}
    return true;
invalid:
    free(p.arguments);free(p.storage);free(p.values);free(p.keys);free(p.ready);free(p.guest_keys);free(p.entries);free(p.map);free(why);
    return false;
}

void hao_swmd_graph_start(const hao_image *guest)
{
    if (!guest || guest->is_dylib || !guest->has_uuid || !guest->cdhash_type || guest->objc_prepared_early) return;
    char name[48]={0};
    for (unsigned i=0;i<16;i++) snprintf(name+i*2,3,"%02x",guest->uuid[i]);
    strlcat(name,".swmd",sizeof name);
    hao_aot_dir dirs[HAO_AOT_MAX_DIRS];int count=hao_aot_current_dirs(dirs);
    for (int i=0;i<count;i++) {
        if (dirs[i].kind!=HAO_AOT_SYS && dirs[i].kind!=HAO_AOT_SYS_RO) continue;
        struct stat st;char why[200];
        int fd=hao_aot_open_trusted(&dirs[i],name,&st,why,sizeof why);
        if (fd<0) continue;
        hao_swmd_header header;
        context c;
        /* A companion for another runtime, cache or guest build is refused
         * from its header, before the file is read. */
        if (pread(fd,&header,sizeof header,0)!=sizeof header || header.version!=HAO_SWMD_GRAPH_VERSION ||
            st.st_gid || st.st_size<(off_t)sizeof(hao_swmd_graph_header) || st.st_size>HAO_SWMD_GRAPH_MAX_BYTES ||
            !init_context(&c,guest) || memcmp(&header.identity,&c.identity,sizeof c.identity)) {close(fd);continue;}
        size_t size=(size_t)st.st_size,got=0;void *bytes=malloc(size);
        while (bytes && got<size) {
            ssize_t n=pread(fd,(char *)bytes+got,size-got,(off_t)got);
            if (n<0 && errno==EINTR) continue;
            if (n<=0) break;
            got+=(size_t)n;
        }
        close(fd);unsigned adopted=0;
        memset(graph_regions,0,sizeof graph_regions);graph_region_next=0;graph_regions_on=true;
        bool accepted=bytes && got==size && graph_install(&c,bytes,size,&adopted);
        graph_regions_on=false;
        free(bytes);
        if (accepted) return;
    }
}
