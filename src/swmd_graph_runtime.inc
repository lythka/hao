/* Included by swmd_runtime.c, which holds the identity and range checks. */
#include "hao/swmd_graph.h"
#include "swmd_admit.h"
#include "swmd_ready.h"
#include "swmd_pack.h"
#include "swmd_class.h"
#include "hao/swmd_region.h"
#include <sys/stat.h>
#include <uuid/uuid.h>
#include <sys/mman.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <mach-o/loader.h>
#include <time.h>

/* Why a record stayed unregistered. Counted once per process at load and
 * printed with the summary, so coverage gaps are classified by observation
 * rather than inferred from the record count. */
static const char *const graph_reason_name[GR_COUNT]={
    "registered","dependency","key","no-guest-key","relocation","arguments",
    "guest-type-not-fixed","value-witnesses","key-mismatch","generic-layout",
    "constructor","class-bound-existential","layout","swift-refused","duplicate-key","late-unenrolled","pack",
    "class-layout","class-register"
};

typedef struct {
    context *context;
    hao_swmd_graph_view view;
    uintptr_t cache;
    size_t cache_size;
    uint8_t *storage;
    uintptr_t *values, *keys, *arguments;
    uint8_t *ready, *guest_keys;
    /* Parameter packs (swmd_pack.h): per object, its pack kind or -1; a
     * generic record whose descriptor has packs; a pack whose value is still
     * provisional; a value already final (the admission's settled). */
    int8_t *kind_of;
    uint8_t *packed, *provisional, *settled;
    hao_swmd_provider_entry *entries;
    hao_swmd_provider_map *map;
    hao_swmd_provider *provider;
} graph_placement;

/* Launch admission runs on the main image's loading thread before any guest
 * code; later passes run one at a time on their serial queue after it
 * (graph_late_pass); nothing else uses these. Leaf regions do not change
 * protection while one runs, so recent answers are kept instead of asking the
 * kernel again for each key, relocation and witness slot. */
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
    if (ref->kind==HAO_SWMD_REF_COUNT) {*value=(uintptr_t)ref->offset;return true;}   /* a shape-class length */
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
static bool graph_layout_readable(void *ctx, uintptr_t address, size_t length)
{
    (void)ctx;
    return graph_memory(address,length,VM_PROT_READ);
}
/* *PACKED: the descriptor has type packs; LAYOUT then holds its key layout,
 * which the object's key must match (graph_install, once every object's pack
 * kind is known). CLASSES: the entry declares class records (a class with
 * packs is not one of them). */
static bool graph_generic_shape(const hao_swmd_graph_object *o, uintptr_t descriptor, bool classes, bool *packed,
                                hao_swmd_pack_layout *layout)
{
    *packed=false;
    if (o->key_count<2 || !graph_memory(descriptor,60,VM_PROT_READ)) return false;
    const uint32_t *d=(const void *)descriptor;
    unsigned kind=d[0]&31;
    /* A class only in an entry that declares class records. */
    if (!(d[0]&128) || ((kind!=16 || !classes) && kind!=17 && kind!=18)) return false;
    /* The generic context header follows the type context: at +36 for a
     * struct or enum, at +52 for a class (superclass name, bounds, members,
     * fields and field offset vector come first). */
    size_t header=kind==16?52:36;
    const uint16_t *g=(const void *)(descriptor+header);
    if (g[3]&1) {
        if (kind==16) return false;
        return (*packed=hao_swmd_pack_layout_read(descriptor,graph_layout_readable,NULL,layout));
    }
    if (g[0]!=o->types || g[2]!=o->key_count-1 || g[3]&~2u) return false;
    unsigned params=g[0], requirements=g[1];
    size_t bytes=header+8+((params+3u)&~3u)+12u*requirements;
    if (bytes>65536 || !graph_memory(descriptor,bytes,VM_PROT_READ)) return false;
    const unsigned char *parameters=(const void *)(descriptor+header+8);
    for (unsigned i=0;i<params;i++) if (parameters[i]!=0x80) return false;
    const uint32_t *r=(const void *)(parameters+((params+3u)&~3u));
    unsigned keys=params;
    for (unsigned i=0;i<requirements;i++) if (r[3*i]&128) {
        if ((r[3*i]&31)!=0) return false;
        keys++;
    }
    return keys==g[2];
}
/* A generic class record (swmd_class.h): what it may read, which superclass
 * every process has at its address (cache metadata outside zero-fill: static
 * classes its image registers at load), and the runtime symbols it compares. */
static bool graph_class_readable(void *ctx, uintptr_t address, size_t length)
{
    (void)ctx;
    return graph_memory(address,length,VM_PROT_READ);
}
static bool graph_class_static(void *ctx, uintptr_t metadata)
{
    graph_placement *p=ctx;
    /* In an image this process loaded (the Objective-C runtime registered its
     * classes when dyld mapped it): cache bytes of an image never loaded hold
     * no registered class. */
    static const struct mach_header_64 *(*containing)(const void *);
    if (!containing) containing=dlsym(RTLD_DEFAULT,"dyld_image_header_containing_address");
    return metadata>=p->cache && metadata-p->cache<p->cache_size && graph_cache_static(metadata) &&
           containing && containing((const void *)metadata);
}
static bool graph_fixed_guest_type(const context *c, uintptr_t address);
static unsigned graph_class_shape(graph_placement *p, unsigned index, const uintptr_t *raw)
{
    static uintptr_t empty_cache, native, unknown;
    if (!empty_cache) {
        empty_cache=(uintptr_t)dlsym(RTLD_DEFAULT,"_objc_empty_cache");
        native=(uintptr_t)dlsym(RTLD_DEFAULT,"$sBoWV");unknown=(uintptr_t)dlsym(RTLD_DEFAULT,"$sBOWV");
    }
    const hao_swmd_graph_object *o=&p->view.objects[index];
    if (!empty_cache || !native || !unknown) return GR_CLASS_LAYOUT;
    /* Guest key types follow the rule of value records: complete before the
     * class that names them is published (graph_fixed_guest_type). */
    for (unsigned i=0;i<o->types;i++)
        if (p->view.keys[o->key_start+i+1].kind==HAO_SWMD_REF_GUEST &&
            !graph_fixed_guest_type(p->context,raw[i])) return GR_GUEST_TYPE;
    const uint8_t *begin=p->storage+o->data_offset;
    hao_swmd_class_env env={graph_class_readable,graph_class_static,p,empty_cache,native,unknown};
    const char *why=hao_swmd_class_check((uintptr_t)(begin+o->address_point),o->address_point,
                                         o->data_size-o->address_point,p->keys[o->key_start],raw,o->key_count-1,&env);
    if (why) HAO_LOG(2,"swmd graph: class record %u refused: %s\n",index,why);
    return why?GR_CLASS_LAYOUT:GR_OK;
}
/* Late passes (graph_schedule_late): set while one runs on its serial queue,
 * after launch admission finished; nothing else writes it or the region
 * cache below meanwhile. A late pass also accepts a guest argument whose
 * singleton metadata initialization has completed (swmd_ready.h), and
 * publishes generic objects only (swmd_admit.h). */
static bool graph_late;
static bool graph_readable(void *ctx, uintptr_t address, size_t length)
{
    const context *c=ctx;
    return guest_range(c->guest,address,length) && graph_memory(address,length,VM_PROT_READ);
}

static bool graph_fixed_guest_type(const context *c, uintptr_t address)
{
    if (address<8 || address%8 || !guest_range(c->guest,address-8,24) ||
        !graph_memory(address-8,24,VM_PROT_READ)) return false;
    if (graph_late && hao_swmd_singleton_complete(address,graph_readable,(void *)c)) return true;
    const uintptr_t *metadata=(const void *)address;
    /* A class is never fixed here: its metadata is complete only once the
     * runtimes registered it, after launch admission (its singleton
     * initialization, above, says when). */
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
    if (o->family==HAO_SWMD_PACK) return GR_OK;        /* graph_prepare_pack checked it */
    if (o->family==HAO_SWMD_GENERIC && (word32((const void *)constructor)&31)==16)
        return graph_class_shape(p,index,raw);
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


/* A pack object (swmd_pack.h): relocated count and elements equal its key;
 * guest metadata elements pass the check every guest type argument passes.
 * When every element is final, Swift's uniqued pack is the candidate now;
 * otherwise a provisional private pointer, settled in step 3. */
static unsigned graph_prepare_pack(graph_placement *p, unsigned i, uintptr_t *candidate)
{
    const hao_swmd_graph_object *o=&p->view.objects[i];
    unsigned n=o->key_count-1;
    for (unsigned j=0;j<o->relocation_count;j++) {
        const hao_swmd_graph_relocation *r=&p->view.relocations[o->relocation_start+j];
        uintptr_t value;bool guest;
        if (!graph_reference(p,i,&r->reference,&value,&guest)) return GR_RELOCATION;
        memcpy(p->storage+o->data_offset+r->offset,&value,8);
    }
    const uintptr_t *words=(const void *)(p->storage+o->data_offset), *elements=p->keys+o->key_start+1;
    if (words[0]!=n || (n && memcmp(words+1,elements,n*sizeof *elements))) return GR_PACK;
    bool final=true;
    for (unsigned j=0;j<n;j++) {
        const hao_swmd_graph_ref *r=&p->view.keys[o->key_start+1+j];
        if (r->kind==HAO_SWMD_REF_OBJECT) {
            if (p->kind_of[r->index]>=0) return GR_PACK;              /* no pack of packs */
            if (!p->settled[r->index]) final=false;
        } else if (r->kind==HAO_SWMD_REF_GUEST && p->kind_of[i]==HAO_SWMD_PACK_METADATA &&
                   !graph_fixed_guest_type(p->context,elements[j])) return GR_GUEST_TYPE;
        else if (r->kind!=HAO_SWMD_REF_GUEST && r->kind!=HAO_SWMD_REF_CACHE) return GR_PACK;
    }
    memcpy(p->arguments+o->key_start+1,elements,n*sizeof *elements);
    if (final) {
        uintptr_t pack=hao_swmd_pack_intern((unsigned)p->kind_of[i],elements,n);
        if (!pack) return GR_PACK;
        *candidate=pack;p->provisional[i]=0;
    } else {
        /* Private: never interned, published or returned; replaced before
         * any object naming it gets a value. */
        *candidate=((uintptr_t)p->storage+o->data_offset+8)|1;p->provisional[i]=1;
    }
    return GR_OK;
}
static bool graph_settle(void *ctx, unsigned i, uintptr_t candidate, uintptr_t *value)
{
    graph_placement *p=ctx;
    if (!p->provisional[i]) {*value=candidate;return true;}
    const hao_swmd_graph_object *o=&p->view.objects[i];
    /* The elements' values are final now: each registered as itself. */
    uintptr_t pack=hao_swmd_pack_intern((unsigned)p->kind_of[i],p->keys+o->key_start+1,o->key_count-1);
    if (!pack) return false;
    hao_swmd_pack_substitute(&p->view,i,candidate,pack,p->keys,p->arguments,p->storage);
    p->provisional[i]=0;
    *value=pack;
    return true;
}

/* hao_swmd_admit's callbacks (swmd_admit.h). */
static unsigned graph_prepare(void *ctx, unsigned i, uintptr_t *candidate)
{
    graph_placement *p=ctx;
    const hao_swmd_graph_object *o=&p->view.objects[i];
    bool guest_key=false;
    for (unsigned j=0;j<o->key_count;j++) {
        bool guest=false;
        if (!graph_reference(p,i,&p->view.keys[o->key_start+j],&p->keys[o->key_start+j],&guest)) return GR_KEY;
        guest_key|=guest;
    }
    /* A pack answers no lookup (swmd_admit.h): it needs no guest key. */
    if (o->family==HAO_SWMD_PACK) return graph_prepare_pack(p,i,candidate);
    if (!guest_key) return GR_NO_GUEST_KEY;
    for (unsigned j=0;j<o->relocation_count;j++) {
        const hao_swmd_graph_relocation *r=&p->view.relocations[o->relocation_start+j];
        uintptr_t value;bool guest;
        if (!graph_reference(p,i,&r->reference,&value,&guest)) return GR_RELOCATION;
        memcpy(p->storage+o->data_offset+r->offset,&value,8);
    }
    *candidate=(uintptr_t)p->storage+o->data_offset+o->address_point;
    unsigned count=o->key_count-1;
    uintptr_t *request=p->arguments+o->key_start+1;
    memcpy(request,p->keys+o->key_start+1,count*sizeof *request);
    if (o->family==HAO_SWMD_GENERIC && !p->packed[i])
        /* Map keys hold a witness argument's conformance descriptor;
         * requests hold the witness table. A record with packs keeps every
         * word as is: its entry compares them by identity (graph_install). */
        for (unsigned j=o->types;j<count;j++) {
            if (!graph_memory(request[j],8,VM_PROT_READ)) return GR_ARGUMENTS;
            memcpy(p->keys+o->key_start+1+j,(const void *)request[j],8);
        }
    return GR_OK;
}
static unsigned graph_shape(void *ctx, unsigned i, const uintptr_t *request)
{
    return graph_object_shape(ctx,i,request);
}
static const void *graph_enroll(void *ctx, unsigned i, uintptr_t constructor, const uintptr_t *request, uintptr_t *state)
{
    (void)i;
    graph_placement *p=ctx;
    md_response response=p->context->generic(0,(const void *const *)request,(const void *)constructor);
    *state=response.state;
    return response.value;
}
/* A class record is registered with the Objective-C runtime before anyone can
 * be handed it, as Swift's completion registers a class it instantiated
 * (swmd_class.h); its superclass is registered static metadata (checked). A
 * candidate later withdrawn stays registered, unrealized and unnamed: never
 * listed (the runtime lists realized classes), never found by name, its
 * storage never freed. */
static unsigned graph_publish(void *ctx, unsigned i, uintptr_t candidate)
{
    graph_placement *p=ctx;
    const hao_swmd_graph_object *o=&p->view.objects[i];
    if (o->family!=HAO_SWMD_GENERIC || (word32((const void *)p->keys[o->key_start])&31)!=16) return GR_OK;
    const char *why=hao_swmd_class_register(candidate);
    if (why) HAO_LOG(1,"swmd graph: class record %u not registered: %s\n",i,why);
    return why?GR_CLASS_REGISTER:GR_OK;
}
static void graph_adopted(void *ctx, uintptr_t value)
{
    (void)ctx;
    hao_metacount_prebuilt(value);
}

/* At launch no guest image registration, initializer or +load has happened
 * yet; a later pass (graph_late) runs while the app's threads do, and then
 * publishes generic records only (swmd_admit.h). Only keys depending on this
 * main image can enter the map. */
/* The bytes are a region entry (include/hao/swmd_region.h), bound to the app
 * only; PROVIDER_OFFSET comes from the cache family's sidecar. */
static bool graph_admit_entry(context *c, const void *bytes, size_t size, hao_swmd_provider *provider,
                              unsigned *adopted);
static bool graph_install(context *c, const void *bytes, size_t size, uint64_t provider_offset,
                          unsigned *adopted)
{
    const void *(*cache_range)(size_t *)=dlsym(RTLD_DEFAULT,"_dyld_get_shared_cache_range");
    if (!cache_range) return false;
    size_t cache_size=0;
    uintptr_t cache=(uintptr_t)cache_range(&cache_size);
    if (provider_offset>cache_size || HAO_SWMD_PROVIDER_V1_SIZE>cache_size-provider_offset ||
        provider_offset>UINTPTR_MAX-cache) return false;
    hao_swmd_provider *provider=(void *)(cache+provider_offset);
    /* Version 1 or 2: check the common 24 bytes, then the rest of a v2 header. */
    if (!graph_memory((uintptr_t)provider,HAO_SWMD_PROVIDER_V1_SIZE,VM_PROT_READ|VM_PROT_WRITE) ||
        (provider->version==HAO_SWMD_PROVIDER_VERSION &&
         (sizeof *provider>cache_size-provider_offset ||
          !graph_memory((uintptr_t)provider,sizeof *provider,VM_PROT_READ|VM_PROT_WRITE))) ||
        !hao_swmd_provider_valid(provider)) return false;
    return graph_admit_entry(c,bytes,size,provider,adopted);
}
/* An entry against PROVIDER, already found and checked in the cache (a host
 * fixture passes its own). */
static bool graph_admit_entry(context *c, const void *bytes, size_t size, hao_swmd_provider *provider,
                              unsigned *adopted)
{
    graph_placement p={.context=c,.provider=provider};
    uint64_t started=clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
    hao_swmd_identity app=c->identity;
    memset(app.generator,0,16);memset(app.cache,0,16);memset(app.swift,0,16);
    if (!hao_swmd_graph_validate_entry(bytes,size,&app,&p.view) ||
        c->guest->is_dylib || c->guest->objc_prepared_early) return false;
    const void *(*cache_range)(size_t *)=dlsym(RTLD_DEFAULT,"_dyld_get_shared_cache_range");
    if (!cache_range) return false;
    p.cache=(uintptr_t)cache_range(&p.cache_size);
    unsigned n=p.view.header->base.records;
    p.storage=malloc(p.view.data_size);p.values=calloc(n,sizeof *p.values);
    p.keys=calloc(p.view.header->keys,sizeof *p.keys);
    p.ready=calloc(n,1);p.guest_keys=calloc(n,1);
    p.kind_of=malloc(n);p.packed=calloc(n,1);p.provisional=calloc(n,1);p.settled=calloc(n,1);
    uint8_t *why=calloc(n,1);
    p.entries=calloc(n,sizeof *p.entries);p.map=calloc(1,sizeof *p.map);
    if (!p.storage || !p.values || !p.keys || !p.ready || !p.guest_keys || !p.entries || !p.map || !why ||
        !p.kind_of || !p.packed || !p.provisional || !p.settled) goto invalid;
    memset(p.kind_of,-1,n);
    memcpy(p.storage,p.view.data,p.view.data_size);
    /* Resolve constructors before sorting; no constructor is an owned object. */
    for (unsigned i=0;i<n;i++) {
        const hao_swmd_graph_object *o=&p.view.objects[i];
        const hao_swmd_graph_ref *key=&p.view.keys[o->key_start];
        uintptr_t constructor;bool guest;
        if ((key->kind!=HAO_SWMD_REF_GUEST && key->kind!=HAO_SWMD_REF_CACHE) ||
            !graph_reference(&p,i,key,&constructor,&guest)) goto invalid;
        if (o->family==HAO_SWMD_PACK) {
            /* The allocator is Swift's own, executable in the cache. */
            static const char *const allocator[2]={"swift_allocateMetadataPack","swift_allocateWitnessTablePack"};
            for (unsigned k=0;k<2;k++)
                if (key->kind==HAO_SWMD_REF_CACHE && key->target && constructor==(uintptr_t)dlsym(RTLD_DEFAULT,allocator[k]))
                    p.kind_of[i]=(int8_t)k;
            if (p.kind_of[i]<0) goto invalid;
        }
        p.entries[i]=(hao_swmd_provider_entry){constructor,p.keys+o->key_start+1,NULL,
                                              o->family,o->key_count-1,o->types,i+1};
    }
    /* Packs only where Swift's argument layout has them (swmd_pack.h). A
     * record with packs is answered only for exactly its words: its entry
     * compares every word by identity (no witness normalization), so a hit
     * needs the canonical packs and the same tables; anything else misses
     * and Swift builds as usual. */
    for (unsigned i=0;i<n;i++) {
        const hao_swmd_graph_object *o=&p.view.objects[i];
        hao_swmd_pack_layout layout;bool packed=false;
        if (o->family==HAO_SWMD_GENERIC &&
            !graph_generic_shape(o,p.entries[i].constructor,p.view.header->features&HAO_SWMD_GRAPH_CLASSES,&packed,&layout))
            goto invalid;
        if (packed ? !hao_swmd_pack_key_matches(&layout,&p.view,i,p.kind_of) : !hao_swmd_pack_free(&p.view,i,p.kind_of))
            goto invalid;
        if (packed) {p.packed[i]=1;p.entries[i].types=o->key_count-1;}
    }
    /* Sorting pointers to entries would add a lookup indirection. Keep the
     * sorted entries and a temporary object-to-entry index instead. */
    hao_swmd_provider_entry **by_object=calloc(n,sizeof *by_object);
    unsigned *object_of=calloc(n,sizeof *object_of);
    p.arguments=calloc(p.view.header->keys,sizeof *p.arguments);
    if (!by_object || !object_of || !p.arguments) {free(by_object);free(object_of);goto invalid;}
    qsort(p.entries,n,sizeof *p.entries,graph_entry_order);
    for (unsigned k=0;k<n;k++) {
        object_of[k]=p.entries[k].reserved-1;
        by_object[object_of[k]]=&p.entries[k];
        p.entries[k].reserved=0;
    }
    hao_swmd_admission a={.view=&p.view,.n=n,.provider=p.provider,.map=p.map,.entries=p.entries,
                          .by_object=by_object,.object_of=object_of,.values=p.values,.requests=p.arguments,
                          .ready=p.ready,.why=why,.guest_keys=p.guest_keys,.late=graph_late,.ctx=&p,
                          .prepare=graph_prepare,.shape=graph_shape,.enroll=graph_enroll,.adopted=graph_adopted,
                          .settled=p.settled,.settle=graph_settle,.publish=graph_publish};
    unsigned finished=0;bool kept=false;
    bool admitted=hao_swmd_admit(&a,&finished,adopted,&kept);
    p.entries=a.entries;
    free(object_of);free(p.arguments);p.arguments=NULL;
    if (!admitted) {free(by_object);goto invalid;}
    if (graph_late)
        HAO_LOG(1,"swmd late: %u/%u records registered, %u newly adopted, %llu us\n",finished,n,*adopted,
                (unsigned long long)((clock_gettime_nsec_np(CLOCK_UPTIME_RAW)-started)/1000));
    else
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
    free(p.kind_of);free(p.packed);free(p.provisional);free(p.settled);
    /* Nothing published: no storage is reachable. Either way this artifact
     * was the one for this image: do not try a further directory. */
    if (!kept) {free(p.storage);free(p.keys);free(p.entries);free(p.map);}
    return true;
invalid:
    free(p.arguments);free(p.storage);free(p.values);free(p.keys);free(p.ready);free(p.guest_keys);free(p.entries);free(p.map);free(why);
    free(p.kind_of);free(p.packed);free(p.provisional);free(p.settled);
    return false;
}

/* The protection of the one leaf region holding [address, address+size). */
static bool graph_protection(uintptr_t address, size_t size, vm_prot_t *protection)
{
    if (!address || size > UINTPTR_MAX-address) return false;
    mach_vm_address_t start;
    mach_vm_size_t length;
    vm_region_submap_short_info_data_64_t info;
    natural_t depth=0;
    kern_return_t result;
    for (;;) {
        start=address;length=0;
        mach_msg_type_number_t count=VM_REGION_SUBMAP_SHORT_INFO_COUNT_64;
        result=mach_vm_region_recurse(mach_task_self(),&start,&length,&depth,(vm_region_recurse_info_t)&info,&count);
        if (result!=KERN_SUCCESS || !info.is_submap) break;
        if (depth>=32) return false;
        depth++;
    }
    if (result!=KERN_SUCCESS || start>address || address-start>=length || size>length-(address-start)) return false;
    *protection=info.protection;
    return true;
}

/* The cache family's sidecar (docs/security-model.md): read only beside the
 * system's own cache file, root-owned and not writable by others, bound to
 * the UUID of the cache this process mapped. Gives the provider offset. */
static bool graph_sidecar(uint64_t *provider_offset)
{
    const char *(*cache_path)(void)=dlsym(RTLD_DEFAULT,"dyld_shared_cache_file_path");
    const char *path=cache_path?cache_path():NULL;
    static const char *const trusted[]={"/System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/",
                                         "/System/Library/dyld/"};
    const char *dir=NULL;
    for (unsigned i=0;path && i<2;i++) {
        size_t n=strlen(trusted[i]);
        if (!strncmp(path,trusted[i],n) && !strchr(path+n,'/')) dir=trusted[i];
    }
    /* Not named like a cache file: tools take every dyld_shared_cache_x86_64*
     * file for one. */
    char name[1024];
    if (!dir || (size_t)snprintf(name,sizeof name,"%shao-cache-provider",dir)>=sizeof name) return false;
    int fd=open(name,O_RDONLY|O_NOFOLLOW|O_CLOEXEC);
    if (fd<0) return false;
    struct stat st;
    struct { char magic[8]; uint32_t version, size; uint8_t cache[16]; uint64_t provider, reserved; } side;
    _Static_assert(sizeof side==48,"sidecar layout");
    bool good=!fstat(fd,&st) && S_ISREG(st.st_mode) && st.st_uid==0 && !(st.st_mode&(S_IWGRP|S_IWOTH)) &&
              st.st_size==(off_t)sizeof side && pread(fd,&side,sizeof side,0)==(ssize_t)sizeof side;
    close(fd);
    uuid_t loaded;
    if (!good || memcmp(side.magic,"HAOCACHE",8) || side.version!=1 || side.size!=sizeof side || side.reserved ||
        !side.provider || side.provider%8 || !_dyld_get_shared_cache_uuid(loaded) || memcmp(side.cache,loaded,16))
        return false;
    *provider_offset=side.provider;
    return true;
}

/* Every native image the region names is in the loaded cache with that UUID. */
typedef struct { uint64_t version, load_address, text_size; uint8_t uuid[16]; const char *path; uint64_t text_offset; } graph_text_info;
static int graph_uuid_order(const void *a, const void *b) { return memcmp(a,b,16); }
typedef struct { const uint8_t *list; size_t n; } graph_uuid_list;
static bool graph_cache_has(const uint8_t uuid[16], void *ctx)
{
    const graph_uuid_list *l=ctx;
    return l->list && bsearch(uuid,l->list,l->n,16,graph_uuid_order);
}
static bool graph_region_images(const void *region)
{
    int (*iterate)(const uuid_t, void (^)(const graph_text_info *))=dlsym(RTLD_DEFAULT,"dyld_shared_cache_iterate_text");
    uuid_t cache;
    if (!iterate || !_dyld_get_shared_cache_uuid(cache)) return false;
    __block size_t n=0,cap=0;
    __block uint8_t *list=NULL;
    __block bool failed=false;
    if (iterate(cache,^(const graph_text_info *info) {
            if (failed) return;
            if (n==cap) {
                uint8_t *grown=realloc(list,(cap=cap?2*cap:2048)*16);
                if (!grown) {failed=true;return;}
                list=grown;
            }
            memcpy(list+16*n++,info->uuid,16);
        }) || failed) {free(list);return false;}
    qsort(list,n,16,graph_uuid_order);
    graph_uuid_list found={list,n};
    bool ok=hao_swmd_region_images(region,graph_cache_has,&found);
    free(list);
    return ok;
}

/* Late passes over the same entry, on one serial queue, while the app runs:
 * what an earlier map holds is reused; a generic record whose guest arguments
 * completed since is published in a new map and registered through Swift's
 * cache, where an object the app already built wins (the candidate is then
 * withdrawn, never having been returned); witness tables and auxiliary
 * objects are not published late (swmd_admit.h). The times (seconds after
 * launch admission) are a bounded retry, an optimization: a type completing
 * after the last pass keeps being built by the runtime. */
static struct { context c; const void *entry; size_t size; uint64_t provider; } graph_pending;
static void graph_late_pass(void *unused)
{
    (void)unused;
    unsigned adopted=0;
    graph_late=true;
    memset(graph_regions,0,sizeof graph_regions);graph_region_next=0;graph_regions_on=true;
    graph_install(&graph_pending.c,graph_pending.entry,graph_pending.size,graph_pending.provider,&adopted);
    graph_regions_on=false;
    graph_late=false;
}
static void graph_schedule_late(const context *c, const void *entry, size_t size, uint64_t provider)
{
    static const unsigned seconds[]={2,6,15,40};
    graph_pending.c=*c;graph_pending.entry=entry;graph_pending.size=size;graph_pending.provider=provider;
    dispatch_queue_t queue=dispatch_queue_create("hao.swmd.late",DISPATCH_QUEUE_SERIAL);
    for (unsigned i=0;i<sizeof seconds/sizeof *seconds;i++)
        dispatch_after_f(dispatch_time(DISPATCH_TIME_NOW,(int64_t)seconds[i]*NSEC_PER_SEC),queue,NULL,graph_late_pass);
}

/* The region path: the provider found through the sidecar, checked in place
 * (v2, inside the cache, writable header, read-only region), the region and
 * its native-image binding checked, then this app's entry admitted. */
static bool graph_start_region(const hao_image *guest)
{
    uint64_t provider_offset;
    const void *(*cache_range)(size_t *)=dlsym(RTLD_DEFAULT,"_dyld_get_shared_cache_range");
    size_t cache_size=0;
    uintptr_t cache=cache_range?(uintptr_t)cache_range(&cache_size):0;
    if (!cache || !graph_sidecar(&provider_offset)) {HAO_LOG(1,"swmd region: no family sidecar for this cache\n");return false;}
    vm_prot_t protection;
    const hao_swmd_provider *provider=(const void *)(cache+provider_offset);
    if (provider_offset>cache_size || sizeof *provider>cache_size-provider_offset ||
        !graph_protection((uintptr_t)provider,sizeof *provider,&protection) ||
        (protection&(VM_PROT_READ|VM_PROT_WRITE))!=(VM_PROT_READ|VM_PROT_WRITE) ||
        provider->version!=HAO_SWMD_PROVIDER_VERSION || !hao_swmd_provider_valid(provider)) {
        HAO_LOG(1,"swmd region: provider header refused\n");return false;
    }
    /* The region file for this cache (guest records outside the cryptex),
     * else the region the family carries in the cache itself. */
    const void *region=NULL;
    size_t region_size=0;
    const char *where="file";
    uuid_t loaded;
    if (_dyld_get_shared_cache_uuid(loaded)) {
        char name[48]={0};
        for (unsigned i=0;i<16;i++) snprintf(name+i*2,3,"%02x",loaded[i]);
        strlcat(name,".region",sizeof name);
        hao_aot_dir dirs[HAO_AOT_MAX_DIRS];int count=hao_aot_current_dirs(dirs);
        for (int i=0;i<count && !region;i++) {
            if (dirs[i].kind!=HAO_AOT_SYS && dirs[i].kind!=HAO_AOT_SYS_RO) continue;
            struct stat st;char why[200];
            int fd=hao_aot_open_trusted(&dirs[i],name,&st,why,sizeof why);
            if (fd<0) continue;
            void *map=MAP_FAILED;
            if (!st.st_gid && st.st_size>(off_t)sizeof(hao_swmd_region_file_header) &&
                st.st_size<=(off_t)(HAO_SWMD_REGION_MAX+sizeof(hao_swmd_region_file_header)))
                map=mmap(NULL,(size_t)st.st_size,PROT_READ,MAP_PRIVATE,fd,0);
            close(fd);
            if (map==MAP_FAILED) continue;
            region=hao_swmd_region_file(map,(size_t)st.st_size,loaded,&region_size);
            if (!region) munmap(map,(size_t)st.st_size);   /* another cache's, or not a region file */
        }
    }
    if (!region && provider->region_offset) {
        where="cache";
        region=(const void *)(cache+provider->region_offset);region_size=provider->region_size;
        if (provider->region_offset>cache_size || provider->region_size>cache_size-provider->region_offset ||
            !graph_protection((uintptr_t)region,provider->region_size,&protection) ||
            !(protection&VM_PROT_READ) || (protection&VM_PROT_WRITE)) region=NULL;
    }
    if (!region || !hao_swmd_region_check(region,region_size) || !graph_region_images(region)) {
        HAO_LOG(1,"swmd region: region refused or absent\n");return false;
    }
    size_t size=0;
    const void *entry=hao_swmd_region_find(region,guest->uuid,guest->cdhash,guest->cdhash_type,&size);
    if (!entry) {HAO_LOG(1,"swmd region: no entry for this app\n");return false;}
    context c;
    if (!init_context(&c,guest)) return false;
    unsigned adopted=0;
    memset(graph_regions,0,sizeof graph_regions);graph_region_next=0;graph_regions_on=true;
    bool accepted=graph_install(&c,entry,size,provider_offset,&adopted);
    graph_regions_on=false;
    HAO_LOG(1,"swmd region: entry from the %s %s\n",where,accepted?"admitted":"refused");
    if (accepted) graph_schedule_late(&c,entry,size,provider_offset);
    return accepted;
}

void hao_swmd_graph_start(const hao_image *guest)
{
    if (!guest || guest->is_dylib || !guest->has_uuid || !guest->cdhash_type || guest->objc_prepared_early) return;
    graph_start_region(guest);
}
