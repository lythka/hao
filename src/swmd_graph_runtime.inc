/* Included by swmd_runtime.c, which holds the identity and range checks. */
#include "hao/swmd_graph.h"
#include "swmd_admit.h"
#include "swmd_ready.h"
#include "swmd_pack.h"
#include "swmd_class.h"
#include "hao/swmd_region.h"
#include <dlfcn.h>
#include <errno.h>
#include <string.h>
#include <sys/stat.h>
#include <uuid/uuid.h>
#include <sys/mman.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <mach-o/loader.h>
#include <time.h>
#include <pthread.h>

/* Why a record stayed unregistered. Counted once per process at load and
 * printed with the summary, so coverage gaps are classified by observation
 * rather than inferred from the record count. */
static const char *const graph_reason_name[GR_COUNT]={
    "registered","dependency","key","no-guest-key","relocation","arguments",
    "guest-type-not-fixed","value-witnesses","key-mismatch","generic-layout",
    "constructor","class-bound-existential","layout","swift-refused","duplicate-key","late-unenrolled","pack",
    "deferred","witness-arguments","class-layout","class-register"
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
    bool late;                  /* after launch: singleton and foreign arguments may be ready */
    struct graph_pack_value { uintptr_t value; unsigned object; } *packs;   /* accepted packs by value (first requests) */
    size_t npacks;
    uintptr_t request_kind;     /* registration: 0 blocking (launch, late pass); 0x100 at first request */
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

/* First requests run on any thread, for the life of the process: there the
 * only answers kept are about the shared cache and the main guest image,
 * which stay mapped and never lose read or execute permission once seen
 * (hao only adds write to guest pages for a moment, or removes it). Only
 * read and execute are answered from it. Insert-only: a slot is claimed,
 * filled, then marked ready (release); readers take ready slots only. */
#define GRAPH_STABLE 64
static struct { uintptr_t start, end; vm_prot_t protection; int ready; } graph_stable[GRAPH_STABLE];
static unsigned graph_stable_used;
static uintptr_t graph_stable_range[2][2];   /* cache, guest image: set before the hook is stored */

static bool graph_memory(uintptr_t address, size_t size, vm_prot_t protection)
{
    if (!address || size > UINTPTR_MAX-address) return false;
    if (graph_regions_on)
        for (unsigned i=0;i<GRAPH_REGIONS;i++)
            if (graph_regions[i].end && address>=graph_regions[i].start && address<graph_regions[i].end)
                return size<=graph_regions[i].end-address && (graph_regions[i].protection&protection)==protection;
    bool stable=!graph_regions_on && !(protection&VM_PROT_WRITE);
    if (stable) {
        unsigned used=__atomic_load_n(&graph_stable_used,__ATOMIC_ACQUIRE);
        for (unsigned i=0;i<used && i<GRAPH_STABLE;i++)
            if (__atomic_load_n(&graph_stable[i].ready,__ATOMIC_ACQUIRE) &&
                address>=graph_stable[i].start && address<graph_stable[i].end)
                return size<=graph_stable[i].end-address && (graph_stable[i].protection&protection)==protection;
    }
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
    if (stable && length<=UINTPTR_MAX-start)
        for (unsigned r=0;r<2;r++)
            if (start>=graph_stable_range[r][0] && start+length<=graph_stable_range[r][1]) {
                unsigned slot=__atomic_fetch_add(&graph_stable_used,1,__ATOMIC_ACQ_REL);
                if (slot<GRAPH_STABLE) {
                    graph_stable[slot].start=(uintptr_t)start;graph_stable[slot].end=(uintptr_t)(start+length);
                    graph_stable[slot].protection=info.protection&(VM_PROT_READ|VM_PROT_EXECUTE);
                    __atomic_store_n(&graph_stable[slot].ready,1,__ATOMIC_RELEASE);
                }
                break;
            }
    return size<=length-(address-start) && (info.protection&protection)==protection;
}

/* A cache offset names the same bytes in every process only outside zero-fill
 * sections: those (the Swift runtime's metadata pool among them) hold memory
 * each process allocates for itself. Data the cache build added belongs to no
 * image and stays admissible. */
/* The runtime symbols the checks below compare with or call, resolved as one
 * set (pthread_once publishes it whole) and first by graph_admit_entry on the
 * admitting thread, before a first-request hook can be stored: never lazily
 * on a requesting thread. Swift serializes the owners of one key only, so
 * owners of different keys check concurrently; a requester must not see part
 * of the set (a class check would refuse, and that refusal is kept), nor take
 * dyld's lock for dlsym inside Swift's allocation. No thread-local state. */
typedef struct {
    const struct mach_header_64 *(*containing)(const void *);
    uintptr_t empty_cache, native_witnesses, unknown_witnesses, root_class;   /* class records */
    uintptr_t constructors[5];      /* tuple, function, existential, metatype, Objective-C class wrapper */
} graph_symbol_set;
static graph_symbol_set graph_symbol_values;
static pthread_once_t graph_symbol_once=PTHREAD_ONCE_INIT;
static void graph_symbol_resolve(void)
{
    static const char *const constructors[5]={"swift_getTupleTypeMetadata","swift_getFunctionTypeMetadata",
        "swift_getExistentialTypeMetadata","swift_getMetatypeMetadata","swift_getObjCClassMetadata"};
    graph_symbol_set *s=&graph_symbol_values;
    s->containing=dlsym(RTLD_DEFAULT,"dyld_image_header_containing_address");
    s->empty_cache=(uintptr_t)dlsym(RTLD_DEFAULT,"_objc_empty_cache");
    s->native_witnesses=(uintptr_t)dlsym(RTLD_DEFAULT,"$sBoWV");
    s->unknown_witnesses=(uintptr_t)dlsym(RTLD_DEFAULT,"$sBOWV");
    s->root_class=(uintptr_t)dlsym(RTLD_DEFAULT,"OBJC_CLASS_$__TtCs12_SwiftObject");
    for (unsigned i=0;i<5;i++) s->constructors[i]=(uintptr_t)dlsym(RTLD_DEFAULT,constructors[i]);
}
static const graph_symbol_set *graph_symbols(void)
{
    pthread_once(&graph_symbol_once,graph_symbol_resolve);
    return &graph_symbol_values;
}

static bool graph_cache_static(uintptr_t address)
{
    const struct mach_header_64 *(*containing)(const void *)=graph_symbols()->containing;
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
        /* Publishing: its own companions name it before anyone else can. */
        uint8_t state=__atomic_load_n(&p->ready[ref->index],__ATOMIC_ACQUIRE);
        if (state!=HAO_SWMD_ACCEPTED && state!=HAO_SWMD_PUBLISHING) return false;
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
 * which the object's key must match (graph_record_shape, once every pack
 * object's kind is known). CLASSES: the entry declares class records (a class
 * with packs is not one of them). */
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
/* A generic record's descriptor and key against Swift's layout: packs only
 * where the layout has them (swmd_pack.h). A record with packs is answered
 * only for exactly its words (its entry and a first request compare every
 * word by identity: no witness normalization), so a hit needs the canonical
 * packs and the same tables; anything else misses and Swift builds as usual.
 * Sets the object's packed flag; every pack object's kind is known (packs are
 * tried at launch). Not a generic record: only no pack where none belongs. */
static unsigned graph_record_shape(graph_placement *p, unsigned i, uintptr_t constructor)
{
    const hao_swmd_graph_object *o=&p->view.objects[i];
    hao_swmd_pack_layout layout;bool packed=false;
    const char *why=NULL;
    if (o->family==HAO_SWMD_GENERIC &&
        !graph_generic_shape(o,constructor,p->view.header->features&HAO_SWMD_GRAPH_CLASSES,&packed,&layout))
        why="its key does not fit its constructor's generic signature";
    else if (packed ? !hao_swmd_pack_key_matches(&layout,&p->view,i,p->kind_of) :
             !hao_swmd_pack_free(&p->view,i,p->kind_of) &&
             (!(p->view.header->features&HAO_SWMD_GRAPH_WITNESS_PACKS) ||
              !hao_swmd_pack_witness_matches(constructor,graph_layout_readable,NULL,&p->view,i,p->kind_of)))
        why=packed?"its pack arguments are not the region's pack records of the signature's shape"
                  :"a pack argument where its signature has none";
    if (why) {
        if (hao_verbose) {
            Dl_info info;
            const char *name=constructor && dladdr((const void *)constructor,&info) && info.dli_sname &&
                             (uintptr_t)info.dli_saddr==constructor ? info.dli_sname : "?";
            HAO_LOG(1,"swmd region: record %u refused: %s (family %u, %u key words, %u types, constructor %s)\n",i,
                    why,(unsigned)o->family,(unsigned)o->key_count,(unsigned)o->types,name);
        }
        return GR_CONSTRUCTOR;
    }
    if (packed) p->packed[i]=1;
    return GR_OK;
}
/* After launch (a late pass, graph_schedule_late, or a first request,
 * graph_miss) a guest argument is also accepted when its singleton metadata
 * initialization has completed, or when it is a foreign copy the app's own
 * uniquing answered as canonical (swmd_ready.h); only generic objects are
 * published then (swmd_admit.h). */
/* A generic class record (swmd_class.h): what it may read, which superclass
 * every process has at its address (cache metadata outside zero-fill: static
 * classes its image registers at load), and the runtime symbols it compares. */
static bool graph_class_readable(void *ctx, uintptr_t address, size_t length)
{
    (void)ctx;
    return graph_memory(address,length,VM_PROT_READ);
}
static bool graph_class_writable(void *ctx, uintptr_t address, size_t length)
{
    (void)ctx;
    return graph_memory(address,length,VM_PROT_READ|VM_PROT_WRITE);
}
static bool graph_class_static(void *ctx, uintptr_t metadata)
{
    graph_placement *p=ctx;
    /* In an image this process loaded (the Objective-C runtime registered its
     * classes when dyld mapped it): cache bytes of an image never loaded hold
     * no registered class. */
    const struct mach_header_64 *(*containing)(const void *)=graph_symbols()->containing;
    return metadata>=p->cache && metadata-p->cache<p->cache_size && graph_cache_static(metadata) &&
           containing && containing((const void *)metadata);
}
static bool graph_fixed_guest_type(const context *c, uintptr_t address, bool late);
static unsigned graph_class_shape(graph_placement *p, unsigned index, const uintptr_t *raw)
{
    const graph_symbol_set *s=graph_symbols();
    const hao_swmd_graph_object *o=&p->view.objects[index];
    if (!s->empty_cache || !s->native_witnesses || !s->unknown_witnesses) return GR_CLASS_LAYOUT;
    /* Guest key types follow the rule of value records: complete before the
     * class that names them is published (graph_fixed_guest_type). */
    for (unsigned i=0;i<o->types;i++)
        if (p->view.keys[o->key_start+i+1].kind==HAO_SWMD_REF_GUEST &&
            !graph_fixed_guest_type(p->context,raw[i],p->late)) return GR_GUEST_TYPE;
    const uint8_t *begin=p->storage+o->data_offset;
    hao_swmd_class_env env={graph_class_readable,graph_class_static,p,s->empty_cache,s->native_witnesses,
                            s->unknown_witnesses,s->root_class,graph_class_writable};
    const char *why=hao_swmd_class_check((uintptr_t)(begin+o->address_point),o->address_point,
                                         o->data_size-o->address_point,p->keys[o->key_start],raw,o->key_count-1,&env);
    if (why) HAO_LOG(2,"swmd graph: class record %u refused: %s\n",index,why);
    return why?GR_CLASS_LAYOUT:GR_OK;
}
static bool graph_readable(void *ctx, uintptr_t address, size_t length)
{
    const context *c=ctx;
    return guest_range(c->guest,address,length) && graph_memory(address,length,VM_PROT_READ);
}

static bool graph_fixed_guest_type(const context *c, uintptr_t address, bool late)
{
    if (address<8 || address%8 || !guest_range(c->guest,address-8,24) ||
        !graph_memory(address-8,24,VM_PROT_READ)) return false;
    if (late && (hao_swmd_singleton_complete(address,graph_readable,(void *)c) ||
                 hao_swmd_class_realized(address,c->guest->base,c->guest->base+c->guest->vmsize,graph_readable,(void *)c) ||
                 (hao_swmd_foreign_canonical(address) && hao_swmd_foreign_type(address,graph_readable,(void *)c))))
        return true;
    const uintptr_t *metadata=(const void *)address;
    /* A class is never fixed here: its metadata is complete only once the
     * runtimes registered it, after launch admission (its singleton
     * initialization or its realization, above, says when). */
    if (metadata[0]!=0x200 && metadata[0]!=0x201 && metadata[0]!=0x202) return false;
    uintptr_t descriptor=metadata[1];
    if (!guest_range(c->guest,descriptor,28) || !graph_memory(descriptor,28,VM_PROT_READ)) return false;
    const uint32_t *d=(const void *)descriptor;
    /* A fixed compiler object, with no lazy or resilient initializer. Generic
     * compiler-specialized objects require a separate canonical admission. */
    return !(d[0]&0x80) && !((d[0]>>16)&3) && ((d[0]&31)==17 || (d[0]&31)==18);
}

/* For an object that holds only the type's address (swmd_ready.h). */
static bool graph_fixed_guest_address(const context *c, uintptr_t address, bool late)
{
    return graph_fixed_guest_type(c,address,late) || hao_swmd_singleton_in_place(address,graph_readable,(void *)c);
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
            !graph_fixed_guest_address(p->context,raw[0],p->late)) return GR_GUEST_TYPE;
        return available>=8 && m[0]==constructor?GR_OK:GR_LAYOUT;
    }
    if (o->address_point<8 || available<16) return GR_LAYOUT;
    uintptr_t witness=m[-1];
    /* A record's own copy of its witness table (a local reference) is this
     * entry's storage: readable without asking the kernel. */
    uintptr_t storage=(uintptr_t)p->storage;
    bool own=witness>=storage && witness-storage<=p->view.data_size && p->view.data_size-(witness-storage)>=14*8;
    if (!own && !graph_memory(witness,88,VM_PROT_READ)) return GR_VALUE_WITNESSES;
    const uintptr_t *w=(const void *)witness;
    if (!w[9] || w[8]>w[9] || (w[10]&0x400000)) return GR_VALUE_WITNESSES;
    unsigned slots=w[10]&0x200000?14:11;
    if (!own && !graph_memory(witness,slots*8,VM_PROT_READ)) return GR_VALUE_WITNESSES;
    for (unsigned i=0;i<slots;i++) if ((i<8 || i>10) && !graph_memory(w[i],1,VM_PROT_EXECUTE)) return GR_VALUE_WITNESSES;
    if (o->family==HAO_SWMD_GENERIC) {
        if (available<16+8*(o->key_count-1) || m[1]!=constructor ||
            (m[0]!=0x200 && m[0]!=0x201 && m[0]!=0x202)) return GR_LAYOUT;
        for (unsigned i=0;i<o->key_count-1;i++) if (m[2+i]!=raw[i]) return GR_KEY_MISMATCH;
        for (unsigned i=0;i<o->types;i++)
            if (p->view.keys[o->key_start+i+1].kind==HAO_SWMD_REF_GUEST &&
                !graph_fixed_guest_type(p->context,raw[i],p->late)) return GR_GUEST_TYPE;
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
    unsigned which=m[0]>=0x301 && m[0]<=0x305?(unsigned)(m[0]-0x301):5;
    uintptr_t expected=which<5?graph_symbols()->constructors[which]:0;
    if (!expected || (m[0]==0x303 ? constructor<expected || constructor-expected>3 : constructor!=expected)) return GR_CONSTRUCTOR;
    if (m[0]!=0x303) for (unsigned i=1;i<o->key_count;i++)
        if (p->view.keys[o->key_start+i].kind==HAO_SWMD_REF_GUEST &&
            !(m[0]==0x302 || m[0]==0x304?graph_fixed_guest_address:graph_fixed_guest_type)(p->context,raw[i-1],p->late))
            return GR_GUEST_TYPE;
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
                   !graph_fixed_guest_type(p->context,elements[j],p->late)) return GR_GUEST_TYPE;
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

/* hao_swmd_admit's callbacks (swmd_admit.h). *GUEST_KEY: a key word is a
 * guest reference, or an accepted object whose own bit is set (for a pack:
 * one of its elements). */
static unsigned graph_prepare(void *ctx, unsigned i, uintptr_t *candidate, bool *guest_key)
{
    graph_placement *p=ctx;
    const hao_swmd_graph_object *o=&p->view.objects[i];
    *guest_key=false;
    for (unsigned j=0;j<o->key_count;j++) {
        bool guest=false;
        if (!graph_reference(p,i,&p->view.keys[o->key_start+j],&p->keys[o->key_start+j],&guest)) return GR_KEY;
        *guest_key|=guest;
    }
    /* The object's bytes are copied when it is first tried, not at launch:
     * storage is only reserved for the entry (a deferred object costs nothing
     * until its first request). Only the thread trying an object writes it. */
    memcpy(p->storage+o->data_offset,p->view.data+o->data_offset,o->data_size);
    /* A pack answers no lookup (swmd_admit.h): it needs no guest key, and
     * reports its elements' bit, never more, to what names it. */
    if (o->family==HAO_SWMD_PACK) return graph_prepare_pack(p,i,candidate);
    if (!*guest_key) return GR_NO_GUEST_KEY;
    /* Checked at launch for every object launch admission tries; a deferred
     * object's first, here. */
    if ((p->view.keys[o->key_start].kind!=HAO_SWMD_REF_GUEST && p->view.keys[o->key_start].kind!=HAO_SWMD_REF_CACHE) ||
        graph_record_shape(p,i,p->keys[o->key_start])!=GR_OK) return GR_CONSTRUCTOR;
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
         * word as is: its entry compares them by identity (graph_record_shape). */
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
    md_response response=p->context->generic(p->request_kind,(const void *const *)request,(const void *)constructor);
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

/* hao_swmd_admit_request's callbacks (first requests). */
static bool graph_request(void *ctx, unsigned i, uintptr_t *key)
{
    graph_placement *p=ctx;
    const hao_swmd_graph_object *o=&p->view.objects[i];
    for (unsigned j=0;j<o->key_count;j++) {
        bool guest;
        if (!graph_reference(p,i,&p->view.keys[o->key_start+j],&key[j],&guest)) return false;
        /* Swift is asked for it: a guest type whose initializer never ran would
         * crash there (completeness is read from its empty singleton cache). */
        if (j && j<=o->types && p->view.keys[o->key_start+j].kind==HAO_SWMD_REF_GUEST &&
            !graph_fixed_guest_type(p->context,key[j],true)) return false;
    }
    return true;
}
static int graph_pack_order(const void *l, const void *r)
{
    const struct graph_pack_value *a=l,*b=r;
    return a->value<b->value?-1:a->value>b->value;
}
/* Requests name types by address: cache and guest-image data by their
 * offsets, an accepted object of this entry by its index. Nothing else can be
 * a record's key word. */
static int graph_object_at(const void *key, const void *element)
{
    uint64_t offset=*(const uint64_t *)key;
    const hao_swmd_graph_object *o=element;
    return offset<o->data_offset?-1:offset-o->data_offset>=o->data_size?1:0;
}
static bool graph_normalize(void *ctx, uintptr_t address, hao_swmd_graph_ref *out)
{
    graph_placement *p=ctx;
    *out=(hao_swmd_graph_ref){0};
    const hao_image *g=p->context->guest;
    /* A shape-class length (records with packs): never an address. */
    if (address<=HAO_SWMD_PACK_MAX) {out->kind=HAO_SWMD_REF_COUNT;out->offset=address;return true;}
    /* Swift's uniqued pack that a pack object of this entry holds (packs are
     * decided at launch only: this table does not change afterwards). First:
     * Swift allocates packs from its own pool, inside the cache's range. */
    for (size_t lo=0,hi=p->npacks;lo<hi;) {
        size_t mid=lo+(hi-lo)/2;
        if (p->packs[mid].value<address) lo=mid+1;
        else if (p->packs[mid].value>address) hi=mid;
        else {out->kind=HAO_SWMD_REF_OBJECT;out->index=p->packs[mid].object;return true;}
    }
    if (address-p->cache<p->cache_size) {out->kind=HAO_SWMD_REF_CACHE;out->offset=address-p->cache;return true;}
    if (address>=g->base && address-g->base<g->vmsize) {out->kind=HAO_SWMD_REF_GUEST;out->offset=address-g->base;return true;}
    if (address-(uintptr_t)p->storage<p->view.data_size) {
        uint64_t offset=address-(uintptr_t)p->storage;
        const hao_swmd_graph_object *o=bsearch(&offset,p->view.objects,p->view.header->base.records,sizeof *o,graph_object_at);
        if (!o) return false;
        unsigned i=(unsigned)(o-p->view.objects);
        if (__atomic_load_n(&p->ready[i],__ATOMIC_ACQUIRE)!=HAO_SWMD_ACCEPTED || p->values[i]!=address) return false;
        out->kind=HAO_SWMD_REF_OBJECT;out->index=i;return true;
    }
    return false;
}

/* The app's records after launch with a version 3 provider: the placement
 * and admission state launch admission leaves for first requests. Written
 * once on the loading thread before the hook is stored (release); read by
 * the hook (acquire) on any thread. */
static struct {
    graph_placement p;
    context c;                  /* the placement's context: the launch's own is on its stack */
    hao_swmd_admission a;
    uint64_t calls, unknown, admitted, refused, decide_ns, lookup_ns;   /* atomic */
} *graph_ondemand;

/* Provider version 3's hook (hao/swmd_provider.h): the allocating owner of a
 * generic key Swift is about to build, after every map missed. */
static const void *graph_miss(const void *descriptor, const void *const *arguments)
{
    __typeof__(graph_ondemand) d=__atomic_load_n(&graph_ondemand,__ATOMIC_ACQUIRE);
    if (!d) return 0;
    uint64_t started=clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
    bool decided=false;
    const void *answer=hao_swmd_admit_request(&d->a,(uintptr_t)descriptor,arguments,&decided);
    uint64_t spent=clock_gettime_nsec_np(CLOCK_UPTIME_RAW)-started;
    __atomic_fetch_add(&d->calls,1,__ATOMIC_RELAXED);
    if (!decided) {
        __atomic_fetch_add(&d->unknown,1,__ATOMIC_RELAXED);__atomic_fetch_add(&d->lookup_ns,spent,__ATOMIC_RELAXED);
    } else {
        __atomic_fetch_add(answer?&d->admitted:&d->refused,1,__ATOMIC_RELAXED);
        __atomic_fetch_add(&d->decide_ns,spent,__ATOMIC_RELAXED);
    }
    return answer;
}
/* What first requests decided so far, as one line (hao/runtime.h); false
 * when this process has no first-request records. */
bool hao_swmd_first_requests(char *line, size_t size)
{
    __typeof__(graph_ondemand) d=__atomic_load_n(&graph_ondemand,__ATOMIC_ACQUIRE);
    if (!d || !size) return false;
    unsigned counts[GR_COUNT]={0},deferred=0;
    for (unsigned i=0;i<d->a.n;i++) {
        uint8_t state=__atomic_load_n(&d->a.ready[i],__ATOMIC_ACQUIRE);
        if (state==HAO_SWMD_DEFERRED || state==HAO_SWMD_UNTRIED) deferred++;
        else if (state==HAO_SWMD_REFUSED && d->a.why[i]<GR_COUNT) counts[d->a.why[i]]++;
    }
    char reasons[384];size_t used=0;reasons[0]=0;
    for (unsigned r=GR_DEPENDENCY;r<GR_COUNT && used<sizeof reasons;r++) if (counts[r]) {
        int w=snprintf(reasons+used,sizeof reasons-used," %s=%u",graph_reason_name[r],counts[r]);
        if (w>0) used+=(size_t)w;
    }
    uint64_t calls=__atomic_load_n(&d->calls,__ATOMIC_RELAXED),unknown=__atomic_load_n(&d->unknown,__ATOMIC_RELAXED),
             decided=calls-unknown;
    snprintf(line,size,"swmd first requests: %llu hook calls (%llu without a record, %llu ns each), %llu admitted, "
             "%llu refused (%llu ns per decision); not requested %u; refused by reason:%s",
             (unsigned long long)calls,(unsigned long long)unknown,
             (unsigned long long)(unknown?__atomic_load_n(&d->lookup_ns,__ATOMIC_RELAXED)/unknown:0),
             (unsigned long long)__atomic_load_n(&d->admitted,__ATOMIC_RELAXED),
             (unsigned long long)__atomic_load_n(&d->refused,__ATOMIC_RELAXED),
             (unsigned long long)(decided?__atomic_load_n(&d->decide_ns,__ATOMIC_RELAXED)/decided:0),deferred,reasons);
    return true;
}
static void graph_ondemand_report(void)
{
    char line[640];
    if (hao_swmd_first_requests(line,sizeof line)) HAO_LOG(1,"%s\n",line);
}

/* At launch no guest image registration, initializer or +load has happened
 * yet; a later pass (LATE) runs while the app's threads do, and then
 * publishes generic records only (swmd_admit.h). Only keys depending on this
 * main image can enter the map. With a version 3 provider, launch admits only
 * the witness and auxiliary records and what they name, keeps the rest for
 * first requests and stores the hook.
 * The bytes are a region entry (include/hao/swmd_region.h) as
 * hao_swmd_region_find returned it (its hash checked), bound to the app
 * only; PROVIDER is the cache family's header, found through its sidecar and
 * checked in place by graph_start_region (inside the cache, writable); a host
 * fixture passes its own. */
/* Why an entry was refused (verbose): the check, and the record (1-based) it stopped at, or 0. */
static bool graph_refused(const char *what, unsigned record)
{
    if (record) HAO_LOG(1,"swmd region: entry refused: %s (record %u)\n",what,record-1);
    else HAO_LOG(1,"swmd region: entry refused: %s\n",what);
    return false;
}
/* The entries of the witness and auxiliary records left for their hosts
 * (swmd_admit.h, "Companions"), in a map published now, every value empty:
 * BY_OBJECT then names them. NULL when there are none or no memory (they
 * then stay unadmitted). */
static hao_swmd_provider_entry **graph_companion_map(graph_placement *p, hao_swmd_provider_entry **by_object)
{
    unsigned n=p->view.header->base.records,count=0,used=0;
    memset(by_object,0,n*sizeof *by_object);
    for (unsigned i=0;i<n;i++)
        count+=p->ready[i]==HAO_SWMD_DEFERRED && p->view.objects[i].family!=HAO_SWMD_GENERIC;
    hao_swmd_provider_entry *entries=count?calloc(count,sizeof *entries):NULL;
    hao_swmd_provider_map *map=count?calloc(1,sizeof *map):NULL;
    if (!entries || !map) {free(entries);free(map);free(by_object);return NULL;}
    for (unsigned i=0;i<n;i++) {
        const hao_swmd_graph_object *o=&p->view.objects[i];
        uintptr_t constructor;bool guest;
        if (p->ready[i]!=HAO_SWMD_DEFERRED || o->family==HAO_SWMD_GENERIC ||
            !graph_reference(p,i,&p->view.keys[o->key_start],&constructor,&guest)) continue;
        entries[used++]=(hao_swmd_provider_entry){constructor,p->keys+o->key_start+1,NULL,
                                                 o->family,o->key_count-1,o->types,i+1};
    }
    qsort(entries,used,sizeof *entries,graph_entry_order);
    for (unsigned k=0;k<used;k++) {by_object[entries[k].reserved-1]=&entries[k];entries[k].reserved=0;}
    map->entries=entries;map->count=used;
    const hao_swmd_provider_map *head=__atomic_load_n(&p->provider->head,__ATOMIC_ACQUIRE);
    do {map->next=head;} while (!__atomic_compare_exchange_n(&p->provider->head,&head,map,false,
                                                            __ATOMIC_RELEASE,__ATOMIC_ACQUIRE));
    return by_object;
}
static bool graph_admit_entry(context *c, const void *bytes, size_t size, hao_swmd_provider *provider, bool late,
                          unsigned *adopted)
{
    graph_placement p={.context=c,.late=late};
    const char *refusal="?";unsigned at=~0u;
    uint64_t started=clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
    /* Before any check, and before the hook below can be stored. */
    graph_symbols();
    hao_swmd_identity app=c->identity;
    memset(app.generator,0,16);memset(app.cache,0,16);memset(app.swift,0,16);
    if (!hao_swmd_graph_validate_hashed_entry(bytes,size,&app,&p.view)) return graph_refused("entry validation (hash, identity or bounds)",0);
    if (c->guest->is_dylib || c->guest->objc_prepared_early) return graph_refused("program kind or ObjC prepared early",0);
    const void *(*cache_range)(size_t *)=dlsym(RTLD_DEFAULT,"_dyld_get_shared_cache_range");
    if (!cache_range) return graph_refused("no shared cache range",0);
    p.cache=(uintptr_t)cache_range(&p.cache_size);
    p.provider=provider;
    /* Version 1, 2 or 3: check the common 24 bytes, then the rest. */
    if (!provider || !graph_memory((uintptr_t)provider,HAO_SWMD_PROVIDER_V1_SIZE,VM_PROT_READ|VM_PROT_WRITE) ||
        (provider->version>=2 && !graph_memory((uintptr_t)provider,provider->size,VM_PROT_READ|VM_PROT_WRITE)) ||
        !hao_swmd_provider_valid(provider)) return graph_refused("provider header",0);
    bool first_requests=!late && p.provider->version>=3;
    unsigned n=p.view.header->base.records;
    /* Reserved, not copied: graph_prepare copies an object when it is tried. */
    p.storage=malloc(p.view.data_size);p.values=calloc(n,sizeof *p.values);
    p.keys=calloc(p.view.header->keys,sizeof *p.keys);
    p.ready=calloc(n,1);p.guest_keys=calloc(n,1);
    p.kind_of=malloc(n);p.packed=calloc(n,1);p.provisional=calloc(n,1);p.settled=calloc(n,1);
    uint8_t *why=calloc(n,1);
    p.entries=calloc(n,sizeof *p.entries);p.map=calloc(1,sizeof *p.map);
    if (!p.storage || !p.values || !p.keys || !p.ready || !p.guest_keys || !p.entries || !p.map || !why ||
        !p.kind_of || !p.packed || !p.provisional || !p.settled) {refusal="no memory";goto invalid;}
    memset(p.kind_of,-1,n);
    /* With first requests, the generic records nothing published at launch
     * needs are deferred first: no work for them here, not even their
     * constructors (graph_prepare checks those at their first request). Pack
     * objects are never deferred (swmd_admit.h): what they name is admitted
     * at launch. */
    hao_swmd_admission a={.view=&p.view,.n=n,.provider=p.provider,.map=p.map,.values=p.values,.requests=NULL,
                          .ready=p.ready,.why=why,.guest_keys=p.guest_keys,.late=late,.ctx=&p,
                          .prepare=graph_prepare,.shape=graph_shape,.enroll=graph_enroll,.adopted=graph_adopted,
                          .settled=p.settled,.settle=graph_settle,.publish=graph_publish};
    unsigned deferred=first_requests?hao_swmd_admit_defer(&a):0,m=0;
    /* Resolve constructors before sorting; no constructor is an owned object. */
    for (unsigned i=0;i<n;i++) {
        if (p.ready[i]==HAO_SWMD_DEFERRED) continue;
        const hao_swmd_graph_object *o=&p.view.objects[i];
        const hao_swmd_graph_ref *key=&p.view.keys[o->key_start];
        uintptr_t constructor;bool guest;
        if ((key->kind!=HAO_SWMD_REF_GUEST && key->kind!=HAO_SWMD_REF_CACHE) ||
            !graph_reference(&p,i,key,&constructor,&guest)) {refusal="a record's constructor key";at=i;goto invalid;}
        if (o->family==HAO_SWMD_PACK) {
            /* The allocator is Swift's own, executable in the cache. */
            static const char *const allocator[2]={"swift_allocateMetadataPack","swift_allocateWitnessTablePack"};
            for (unsigned k=0;k<2;k++)
                if (key->kind==HAO_SWMD_REF_CACHE && key->target && constructor==(uintptr_t)dlsym(RTLD_DEFAULT,allocator[k]))
                    p.kind_of[i]=(int8_t)k;
            if (p.kind_of[i]<0) {refusal="a pack record's allocator";at=i;goto invalid;}
        }
        p.entries[m++]=(hao_swmd_provider_entry){constructor,p.keys+o->key_start+1,NULL,
                                                o->family,o->key_count-1,o->types,i+1};
    }
    /* Packs only where Swift's argument layout has them (swmd_pack.h). A
     * record with packs is answered only for exactly its words: its entry
     * compares every word by identity (no witness normalization), so a hit
     * needs the canonical packs and the same tables; anything else misses
     * and Swift builds as usual. */
    for (unsigned k=0;k<m;k++) {
        unsigned i=p.entries[k].reserved-1;
        if (graph_record_shape(&p,i,p.entries[k].constructor)!=GR_OK) {refusal="a record's key shape";at=i;goto invalid;}
        if (p.packed[i]) p.entries[k].types=p.view.objects[i].key_count-1;
    }
    /* Sorting pointers to entries would add a lookup indirection. Keep the
     * sorted entries and a temporary object-to-entry index instead. */
    hao_swmd_provider_entry **by_object=calloc(n,sizeof *by_object);
    unsigned *object_of=calloc(n,sizeof *object_of);
    p.arguments=calloc(p.view.header->keys,sizeof *p.arguments);
    if (!by_object || !object_of || !p.arguments) {free(by_object);free(object_of);refusal="no memory";goto invalid;}
    qsort(p.entries,m,sizeof *p.entries,graph_entry_order);
    for (unsigned k=0;k<m;k++) {
        object_of[k]=p.entries[k].reserved-1;
        by_object[object_of[k]]=&p.entries[k];
        p.entries[k].reserved=0;
    }
    a.entries=p.entries;a.entry_count=m;a.by_object=by_object;a.object_of=object_of;a.requests=p.arguments;
    unsigned finished=0;bool kept=false;
    bool admitted=hao_swmd_admit(&a,&finished,adopted,&kept);
    p.entries=a.entries;
    free(object_of);a.object_of=NULL;
    if (!admitted) {free(by_object);refusal="admission";goto invalid;}
    if (first_requests)
        /* A generic record launch admission tried for a witness or auxiliary
         * one and found an argument not yet ready (or never tried: something
         * it names was refused) is decided at its first request instead, and
         * a witness or auxiliary one never tried with such a record. */
        for (unsigned i=0;i<n;i++)
            if ((p.view.objects[i].family==HAO_SWMD_GENERIC && p.ready[i]==HAO_SWMD_REFUSED && why[i]==GR_GUEST_TYPE) ||
                (p.view.objects[i].family!=HAO_SWMD_PACK && p.ready[i]==HAO_SWMD_UNTRIED)) {
                p.ready[i]=HAO_SWMD_DEFERRED;why[i]=GR_DEFERRED;deferred++;
            }
    if (late)
        HAO_LOG(1,"swmd late: %u/%u records registered, %u newly adopted, %llu us\n",finished,n,*adopted,
                (unsigned long long)((clock_gettime_nsec_np(CLOCK_UPTIME_RAW)-started)/1000));
    else
        HAO_LOG(1,"swmd graph: %u/%u records registered, %u prebuilt objects adopted, %llu us%s\n",finished,n,*adopted,
                (unsigned long long)((clock_gettime_nsec_np(CLOCK_UPTIME_RAW)-started)/1000),
                first_requests?"; the other generic records at first request":"");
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
    if (finished+deferred<n && hao_verbose>=1) {
        /* Per family (generic value, witness table, other runtime-built type):
         * an object never attempted because an object it names never became
         * ready counts as "dependency". Deferred objects are not refusals. */
        unsigned counts[GR_COUNT][3]={{0}};
        for (unsigned i=0;i<n;i++) if (p.ready[i]!=HAO_SWMD_ACCEPTED && p.ready[i]!=HAO_SWMD_DEFERRED) {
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
    if (first_requests && deferred) {
        /* Kept for the process lifetime: the hook reads this state. */
        __typeof__(graph_ondemand) d=calloc(1,sizeof *d);
        if (d) {
            p.late=true;p.request_kind=0x100;      /* never block on a completion at a first request */
            graph_stable_range[0][0]=p.cache;graph_stable_range[0][1]=p.cache+p.cache_size;
            graph_stable_range[1][0]=c->guest->base;graph_stable_range[1][1]=c->guest->base+c->guest->vmsize;
            for (unsigned i=0;i<n;i++) if (p.kind_of[i]>=0 && p.ready[i]==HAO_SWMD_ACCEPTED) p.npacks++;
            p.packs=p.npacks?calloc(p.npacks,sizeof *p.packs):NULL;
            if (p.npacks && !p.packs) p.npacks=0;
            for (unsigned i=0,k=0;i<n && k<p.npacks;i++)
                if (p.kind_of[i]>=0 && p.ready[i]==HAO_SWMD_ACCEPTED) p.packs[k++]=(struct graph_pack_value){p.values[i],i};
            if (p.npacks) qsort(p.packs,p.npacks,sizeof *p.packs,graph_pack_order);
            d->p=p;
            d->c=*c;d->p.context=&d->c;
            d->a=a;
            d->a.ctx=&d->p;d->a.view=&d->p.view;d->a.late=true;d->a.entries=NULL;d->a.map=NULL;d->a.object_of=NULL;
            d->a.request=graph_request;d->a.normalize=graph_normalize;d->a.exact=d->p.packed;
            d->a.by_object=graph_companion_map(&d->p,by_object);
            if (!kept) {free(p.entries);free(p.map);d->p.entries=NULL;d->p.map=NULL;}
            __atomic_store_n(&graph_ondemand,d,__ATOMIC_RELEASE);
            __atomic_store_n(&p.provider->miss,graph_miss,__ATOMIC_RELEASE);
            if (hao_verbose>=1) atexit(graph_ondemand_report);
            return true;
        }
        /* No memory: deferred records stay unadmitted (ordinary construction). */
    }
    free(by_object);free(p.arguments);free(p.values);free(p.ready);free(p.guest_keys);free(why);
    free(p.kind_of);free(p.packed);free(p.provisional);free(p.settled);
    /* Nothing published: no storage is reachable. Either way this artifact
     * was the one for this image: do not try a further directory. */
    if (!kept) {free(p.storage);free(p.keys);free(p.entries);free(p.map);}
    return true;
invalid:
    graph_refused(refusal,at+1);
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
static struct { context c; const void *entry; size_t size; hao_swmd_provider *provider; } graph_pending;
static void graph_late_pass(void *unused)
{
    (void)unused;
    unsigned adopted=0;
    memset(graph_regions,0,sizeof graph_regions);graph_region_next=0;graph_regions_on=true;
    graph_admit_entry(&graph_pending.c,graph_pending.entry,graph_pending.size,graph_pending.provider,true,&adopted);
    graph_regions_on=false;
}
static void graph_schedule_late(const context *c, const void *entry, size_t size, hao_swmd_provider *provider)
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
    hao_swmd_provider *provider=(void *)(cache+provider_offset);
    /* Version 2 (40 bytes) or 3 (48): the header lies inside the cache, writable. */
    if (provider_offset>cache_size || HAO_SWMD_PROVIDER_V2_SIZE>cache_size-provider_offset ||
        !graph_protection((uintptr_t)provider,HAO_SWMD_PROVIDER_V2_SIZE,&protection) ||
        (provider->version>=3 && (provider->size>cache_size-provider_offset ||
                                  !graph_protection((uintptr_t)provider,provider->size,&protection))) ||
        (protection&(VM_PROT_READ|VM_PROT_WRITE))!=(VM_PROT_READ|VM_PROT_WRITE) ||
        provider->version<2 || !hao_swmd_provider_valid(provider)) {
        HAO_LOG(1,"swmd region: provider header refused\n");return false;
    }
    /* The region file for this cache (guest records outside the cryptex),
     * else the region the family carries in the cache itself. Folders in
     * hao_swmd_region_dirs' order: the first valid file for this cache wins.
     * The verbose lines name the file admitted (path, device, inode, size:
     * what a check compares against the installed file) and every earlier
     * candidate that could not be read (a sandbox's denial included). */
    const void *region=NULL;
    size_t region_size=0;
    const char *where="cache";
    char region_path[1100]="";
    struct stat region_st={0};
    uuid_t loaded;
    if (_dyld_get_shared_cache_uuid(loaded)) {
        char name[48]={0};
        for (unsigned i=0;i<16;i++) snprintf(name+i*2,3,"%02x",loaded[i]);
        strlcat(name,".region",sizeof name);
        hao_aot_dir dirs[HAO_SWMD_REGION_DIRS];int count=hao_swmd_region_dirs(dirs);
        for (int i=0;i<count && !region;i++) {
            struct stat st;char why[200];
            errno=0;
            int fd=hao_aot_open_trusted(&dirs[i],name,&st,why,sizeof why);
            int err=errno;
            if (fd<0) {
                if (!why[0] && err && err!=ENOENT && err!=ENOTDIR) snprintf(why,sizeof why,"%s",strerror(err));
                if (why[0]) HAO_LOG(1,"swmd region: %s/%s not read: %s\n",dirs[i].path,name,why);
                continue;
            }
            void *map=MAP_FAILED;
            if (!st.st_gid && st.st_size>(off_t)sizeof(hao_swmd_region_file_header) &&
                st.st_size<=(off_t)(HAO_SWMD_REGION_MAX+sizeof(hao_swmd_region_file_header)))
                map=mmap(NULL,(size_t)st.st_size,PROT_READ,MAP_PRIVATE,fd,0);
            close(fd);
            if (map==MAP_FAILED) {HAO_LOG(1,"swmd region: %s/%s not read: group, size or mapping\n",dirs[i].path,name);continue;}
            region=hao_swmd_region_file(map,(size_t)st.st_size,loaded,&region_size);
            if (!region) {   /* another cache's, or not a region file */
                munmap(map,(size_t)st.st_size);
                HAO_LOG(1,"swmd region: %s/%s not read: not a region file for this cache\n",dirs[i].path,name);
                continue;
            }
            where="file";region_st=st;
            snprintf(region_path,sizeof region_path,"%s/%s",dirs[i].path,name);
        }
    }
    if (!region && provider->region_offset) {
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
    /* Foreign copies of this image are observed from now on (swmd_ready.h). */
    hao_swmd_foreign_track(guest->base,guest->base+guest->vmsize);
    bool accepted=graph_admit_entry(&c,entry,size,provider,false,&adopted);
    graph_regions_on=false;
    if (region_path[0])
        HAO_LOG(1,"swmd region: entry from the file %s (dev %lld ino %llu size %lld) %s\n",region_path,
                (long long)region_st.st_dev,(unsigned long long)region_st.st_ino,(long long)region_st.st_size,
                accepted?"admitted":"refused");
    else HAO_LOG(1,"swmd region: entry from the %s %s\n",where,accepted?"admitted":"refused");
    /* Version 3: the other generic records are decided at first request
     * (graph_miss); version 2: bounded later passes. */
    if (accepted && provider->version<3) graph_schedule_late(&c,entry,size,provider);
    return accepted;
}

void hao_swmd_graph_start(const hao_image *guest)
{
    if (!guest || guest->is_dylib || !guest->has_uuid || !guest->cdhash_type || guest->objc_prepared_early) return;
    graph_start_region(guest);
}
