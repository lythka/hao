#include "Common.h"
#include "Facts.h"
#include "Enum.h"
#ifdef HAO_SWIFT_VALUE_RUNTIME
#include "NativeLeaf.h"
#include "Tables.h"
#endif
#include <dlfcn.h>
#include <mach-o/getsect.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#ifdef HAO_SWIFT_VALUE_RUNTIME
#include "hao/macho.h"
#include "hao/dlsym_once.h"
#include "hao/gmap.h"
#include "hao/runtime.h"
#include <pthread.h>
bool hao_probe_read8(uint64_t a, uint64_t *out);   /* hao/runtime.h */
#endif
#define SWIFT __attribute__((swiftcall))
typedef struct { void *fn[8]; uint64_t size, stride; uint32_t flags, extra; } witnesses;
typedef struct { const char *name; void (*free_name)(const char *); bool strong, var; } field_info;
typedef uintptr_t SWIFT kind_fn(const void *);
typedef intptr_t SWIFT count_fn(const void *);
typedef intptr_t SWIFT offset_fn(const void *, intptr_t);
typedef const void *SWIFT field_fn(const void *, intptr_t, field_info *);
typedef const void *SWIFT resolve_fn(const char *, size_t, const void *, const void *const *);
typedef unsigned SWIFT tag_fn(const void *, const void *);
typedef unsigned SWIFT single_tag_fn(const void *, unsigned, const void *);
static uint32_t u32(const void *p) { uint32_t n; memcpy(&n,p,4); return n; }
static uint64_t u64(const void *p) { uint64_t n; memcpy(&n,p,8); return n; }
static const char *relative(const void *p) { int32_t n; memcpy(&n,p,4); return n ? (const char *)p + n : NULL; }
static const witnesses *vwt(const void *m) { return ((const witnesses *const *)m)[-1]; }

#ifdef HAO_SWIFT_VALUE_RUNTIME
/* swift_getTypeByMangledNameInContext2, remembered per (name, generic arguments or context): the
 * walk resolves enum payload and field type names at every node of every value it meets, and each
 * resolution demangles the name and looks its context up again. The answer depends on the name's
 * bytes, the context and the arguments (a metadata's own words, never freed), so it is kept with the
 * guest image generation (hao_image_generation): a name in a guest image may name another type after
 * that image goes. A NULL answer is not kept (its image may load later). Readers take no lock; a
 * writer clears the generation, stores the type, then the generation (release), and a reader uses
 * the type only when it reads the same expected generation before and after it. */
static hao_gmap resolved_names = HAO_GMAP_INIT(4, 2, 7, 16);   /* (name, args or context) -> type, generation */
static pthread_mutex_t names_lock = PTHREAD_MUTEX_INITIALIZER;
void resolve_names_fork_child(void) { names_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER; }
const void *resolve_type_name(const char *name, size_t n, const void *desc, const void *const *args)
{
    resolve_fn *resolve = HAO_DLSYM("swift_getTypeByMangledNameInContext2");
    if (!resolve || !name) return NULL;
    uint64_t key[2] = {(uint64_t)(uintptr_t)name, args ? (uint64_t)(uintptr_t)args : (uint64_t)(uintptr_t)desc};
    uint64_t gen = hao_image_generation();
    const uint64_t *e = key[1] ? hao_gmap_get(&resolved_names, key) : NULL;
    if (e && __atomic_load_n(&e[3], __ATOMIC_ACQUIRE) == gen) {
        uint64_t v = __atomic_load_n(&e[2], __ATOMIC_RELAXED);
        __atomic_thread_fence(__ATOMIC_ACQUIRE);
        if (__atomic_load_n(&e[3], __ATOMIC_RELAXED) == gen) return (const void *)(uintptr_t)v;
    }
    const void *type = resolve(name, n, desc, args);
    if (!type || !key[1] || gen != hao_image_generation()) return type;
    hao_crit_enter(); pthread_mutex_lock(&names_lock);
    bool fresh;
    uint64_t *slot = hao_gmap_claim(&resolved_names, key, &fresh);
    if (slot) {
        __atomic_store_n(&slot[3], 0, __ATOMIC_RELAXED);   /* no generation while the type changes */
        __atomic_thread_fence(__ATOMIC_RELEASE);
        __atomic_store_n(&slot[2], (uint64_t)(uintptr_t)type, __ATOMIC_RELAXED);
        __atomic_store_n(&slot[3], gen, __ATOMIC_RELEASE);
        if (fresh) hao_gmap_publish(&resolved_names, slot, key);
    }
    pthread_mutex_unlock(&names_lock); hao_crit_leave();
    return type;
}
#else
const void *resolve_type_name(const char *name, size_t n, const void *desc, const void *const *args)
{
    resolve_fn *resolve = (resolve_fn *)dlsym(RTLD_DEFAULT, "swift_getTypeByMangledNameInContext2");
    return resolve && name ? resolve(name, n, desc, args) : NULL;
}
#endif

/* Int, Float and Double use every payload bit pattern, including NaNs. Their
 * first Optional therefore has a separate trailing tag byte on both targets
 * (Enum.cpp, swift_initEnumMetadataSinglePayload). Ordinary one-field wrappers
 * with identical storage preserve that rule; no pointer spare-bit proof is
 * inherited. This includes CGFloat's native Double field on 64-bit targets. */
static bool scalar_shape(const void *m, unsigned depth)
{
    if (depth > 8) return false;
    const witnesses *v = vwt(m);
    if (v->extra || (v->flags & 0x01910000) ||
        (v->size != 4 && v->size != 8) || v->stride != v->size ||
        (v->flags & 255) != v->size - 1) return false;
    if (m == HAO_DLSYM("$sSiN") || m == HAO_DLSYM("$sSfN") ||
        m == HAO_DLSYM("$sSdN")) return true;
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    count_fn *count = reflect_count_fn();
    offset_fn *offset = reflect_offset_fn();
    field_fn *field = reflect_field_fn();
    if (!kind || !count || !offset || !field || kind(m) != 0x200 || count(m) != 1 || offset(m,0)) return false;
    field_info info = {0};
    const void *child = field(m,0,&info);
    if (info.free_name) info.free_name(info.name);
    return child && vwt(child)->size == v->size && scalar_shape(child,depth + 1);
}

/* First Optional over exactly one strong Swift reference, possibly wrapped
 * by single-field structs. Weak/unknown/ObjC references and another Optional
 * are separate contracts. The first consumed XI is null in both ABIs. */
static bool reference_shape(const void *m, unsigned depth)
{
    if (depth > 8) return false;
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    const witnesses *v = vwt(m);
    if (v->size != 8 || v->stride != 8 || v->extra != 0x7fffffff ||
        (v->flags & 255) != 7 || (v->flags & 0x01900000)) return false;
    uintptr_t k = kind(m);
    if (k == 0) {
        /* ObjC-compatible ClassMetadata: Data at32 identifies Swift type
         * metadata (old/new Swift bit); ClassFlags at40 selects Swift RC. */
        return (u64((const char *)m + 32) & 3) && (u32((const char *)m + 40) & 2);
    }
    if (k != 0x200) return false;
    count_fn *count = reflect_count_fn();
    offset_fn *offset = reflect_offset_fn();
    field_fn *field = reflect_field_fn();
    if (!count || !offset || !field || count(m) != 1 || offset(m,0) != 0) return false;
    field_info info = {0};
    const void *child = field(m,0,&info);
    if (info.free_name) info.free_name(info.name);
    return child && info.strong && reference_shape(child, depth + 1);
}

/* Imported Objective-C classes have runtime wrapper metadata and the exact
 * ObjCRetainableBox witnesses (Metadata.cpp, MetadataImpl.h). First Optional
 * consumes only null on both Darwin64 targets. Live references already belong
 * to the shared native ObjC domain, including its tagged pointers: preserve
 * their bits and let their existing witnesses retain/release them. This helper
 * does not itself adapt Optional tags or admit weak storage, existential or
 * ForeignClass metadata.
 * The witness checks XI bits without dereferencing/retaining the object. */
int common_objc_reference_type(const void *m)
{
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    if (!m || !kind || kind(m) != 0x305) return 0;
    const witnesses *v = vwt(m);
    if (!((const void *const *)m)[1] ||
        v != HAO_DLSYM("$sBOWV") || v->size != 8 || v->stride != 8 ||
        v->flags != 0x10007 || v->extra != 0x7fffffff || !v->fn[6]) return false;
    return 1;
}

/* AnyObject: the class-bound existential with no protocol and no witness
 * table (ExistentialTypeMetadata flags 0, zero protocols), one object word
 * with the Builtin.UnknownObject witnesses. Measured identical on arm64 and
 * x86_64 (size 8, flags 0x10007, xi 0x7fffffff; its first Optional: size 8,
 * flags 0x210007, nil 0). A live value is any object of the shared native
 * domain (Swift or ObjC, tagged pointers included), as for an imported ObjC
 * class: the same value rule applies. */
static int anyobject_type(const void *m)
{
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    if (!m || !kind || kind(m) != 0x303 || u32((const char *)m + 8) || u32((const char *)m + 12)) return 0;
    const witnesses *v = vwt(m);
    return v == HAO_DLSYM("$sBOWV") && v->size == 8 && v->stride == 8 &&
           v->flags == 0x10007 && v->extra == 0x7fffffff && v->fn[6];
}

static int unknown_object_value(const void *m, const void *value)
{
    const witnesses *v = vwt(m);
    uint64_t bits = u64(value);
    if (!bits) return true;
    if (bits <= 2) return false;
    return ((single_tag_fn *)v->fn[6])(value,1,m) == 0;
}

/* The case count of a one-byte enum with no payload case (its own leaf rule
 * in common_leaf_value), else 0. */
static unsigned payload_free_enum_cases(const void *m)
{
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    if (!m || !kind || kind(m) != 0x201) return 0;
    const char *desc = ((const void *const *)m)[1];
    if (!desc || (u32(desc) & 31) != 18 || (u32(desc + 20) & 0xffffff)) return 0;
    unsigned cases = u32(desc + 24);
    const witnesses *v = vwt(m);
    if (!cases || cases > 256 || v->size != 1 || v->stride != 1 || (v->flags & 0x100ff) ||
        v->extra != 256 - cases) return 0;
    return cases;
}

int common_objc_reference_value(const void *m, const void *value)
{
    if (!common_objc_reference_type(m)) return 0;
    const witnesses *v = vwt(m);
    uint64_t bits = u64(value);
    if (!bits) return true;
    if (bits <= 2) return false;
    return ((single_tag_fn *)v->fn[6])(value,1,m) == 0;
}

/* One-witness class-constrained Swift existential: object/weak-reference
 * word followed by an inactive witness word for nil (ExistentialContainer.h,
 * ExistentialMetadataImpl.h). The first Optional consumes XI0, null on both
 * Darwin64 targets. Reflection reports weak fields as their referent type;
 * a zero WeakReference is also nil, but nonzero weak storage is not a strong
 * object pointer. Admit only nil and never inspect the inactive witness word.
 * Error, extended/composed/superclass existentials and nested Optionals need
 * independent contracts. */
static bool one_witness_class_existential(const void *m)
{
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    if (!m || !kind || kind(m) != 0x303) return false;
    const witnesses *v = vwt(m);
    if (v->size != 16 || v->stride != 16 || v->flags != 0x10007 ||
        v->extra != 0x7fffffff || u32((const char *)m + 8) != 1 ||
        u32((const char *)m + 12) != 1 || !v->fn[6]) return false;
    const char *protocol = ((const char *const *)m)[2];
    if (!protocol || ((uintptr_t)protocol & 1)) return false; /* Swift, not ObjC */
    uint32_t flags = u32(protocol);
    return (flags & 31) == 3 && !(flags & (1u << 16));
}

/* A struct whose only field, at offset 0 and of the struct's size, is such an
 * existential (Foundation.URL: `_url: any _URLProtocol`, measured identical in
 * native arm64 and x86_64 programs: struct size 16, xi 0x7fffffff; its
 * Optional flags 0x2210007, nil = a zero object word). A struct is never weak
 * storage, so its nonzero object word is a strong reference. */
static const void *existential_wrapper(const void *m)
{
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    count_fn *count = reflect_count_fn();
    offset_fn *offset = reflect_offset_fn();
    field_fn *field = reflect_field_fn();
    if (!m || !kind || !count || !offset || !field || kind(m) != 0x200 || count(m) != 1 || offset(m,0) != 0) return NULL;
    field_info info = {0};
    const void *child = field(m,0,&info);
    if (info.free_name) info.free_name(info.name);
    if (!child || !info.strong || !one_witness_class_existential(child)) return NULL;
    const witnesses *v = vwt(m);
    return v->size == 16 && v->stride == 16 && (v->flags & ~0x2000000u) == 0x10007 && v->extra == 0x7fffffff ? child : NULL;
}

/* The first Optional of either consumes XI0, a null object word, on both
 * Darwin64 targets; nil never inspects the inactive witness word. A live
 * value is admitted only in the struct wrapper (a bare existential field may
 * be weak), only in the runtime, and only when its conformance is native:
 * a guest conformance's table is arm64 code. A table in no guest image is
 * not enough, since a generic conformance's table is instantiated on the
 * heap; its first word (the protocol conformance descriptor) must lie in no
 * guest image either. Error,
 * extended/composed/superclass existentials and nested Optionals need
 * independent contracts. */
static bool class_existential_value(const void *m, const void *value)
{
    const void *wrapped = existential_wrapper(m);
    if (!wrapped && !one_witness_class_existential(m)) return false;
    if (!u64(value)) return true;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    uint64_t table = u64((const char *)value + 8), conformance = 0;
    if (!wrapped || !table || hao_image_for_addr(table)) return false;
    if (!hao_probe_read8(table, &conformance) || !conformance || hao_image_for_addr(conformance)) return false;
    return ((single_tag_fn *)vwt(wrapped)->fn[6])(value,1,wrapped) == 0;
#else
    return false;
#endif
}

static bool no_generic_context(const char *desc)
{
    for (unsigned depth = 0; desc && depth < 16; depth++) {
        if (u32(desc) & 0x80) return false;
        const char *parent = relative(desc + 4);
        if ((uintptr_t)parent & 1) return false;
        desc = parent;
        if (!desc) return true;
    }
    return false;
}

/* Registered reflection data supplies a compiler-emitted no-payload-spare-
 * bits statement. Match its exact symbolic typeref to the field descriptor;
 * never select a record merely because its numeric layout resembles this one. */
static bool no_payload_spare_bits_find(const char *desc, const char *type_name,
                                       uint32_t size, uint32_t stride, uint32_t extra);
#ifdef HAO_SWIFT_VALUE_RUNTIME
/* Remembered per (descriptor, type name) with the layout asked about and the guest image generation:
 * the answer reads only the descriptor's image (dladdr, two section scans), and the walk asked it for
 * every Optional of a 9-byte multi-payload enum it met. */
static hao_gmap spare_bits_answers = HAO_GMAP_INIT(5, 2, 6, 14);   /* (desc, name) -> size | stride << 32, extra, generation << 1 | answer */
#endif
static bool no_payload_spare_bits(const char *desc, const char *type_name,
                                  uint32_t size, uint32_t stride, uint32_t extra)
{
#ifdef HAO_SWIFT_VALUE_RUNTIME
    uint64_t key[2] = {(uint64_t)(uintptr_t)desc, (uint64_t)(uintptr_t)type_name};
    uint64_t layout = size | (uint64_t)stride << 32, gen = hao_image_generation();
    const uint64_t *e = desc && type_name ? hao_gmap_get(&spare_bits_answers, key) : NULL;
    if (e && e[2] == layout && e[3] == extra && e[4] >> 1 == gen) return e[4] & 1;
    bool ok = no_payload_spare_bits_find(desc, type_name, size, stride, extra);
    if (!e && desc && type_name && gen == hao_image_generation()) {
        hao_crit_enter(); pthread_mutex_lock(&names_lock);
        bool fresh;
        uint64_t *slot = hao_gmap_claim(&spare_bits_answers, key, &fresh);
        if (slot && fresh) {
            slot[2] = layout; slot[3] = extra; slot[4] = gen << 1 | ok;
            hao_gmap_publish(&spare_bits_answers, slot, key);
        }
        pthread_mutex_unlock(&names_lock); hao_crit_leave();
    }
    return ok;
#else
    return no_payload_spare_bits_find(desc, type_name, size, stride, extra);
#endif
}
static bool no_payload_spare_bits_find(const char *desc, const char *type_name,
                                       uint32_t size, uint32_t stride, uint32_t extra)
{
    Dl_info info = {0};
    if (!dladdr(desc,&info) || !info.dli_fbase || !type_name) return false;
    unsigned long bytes = 0;
    const unsigned char *p = getsectiondata(info.dli_fbase,"__TEXT","__swift5_mpenum",&bytes);
    if (!p || bytes > (1u << 24)) return false;
    size_t at = 0;
    bool found = false;
    while (at < bytes) {
        if (bytes - at < 8) return false;
        uint32_t sf = u32(p + at + 4), words = sf >> 16;
        size_t size = 4 + (size_t)words * 4;
        if (!words || size > bytes - at) return false;
        if (relative(p + at) == type_name) {
            if (found || sf != 0x10000) return false;
            found = true;
        }
        at += size;
    }
    if (!found) return false;
    p = getsectiondata(info.dli_fbase,"__TEXT","__swift5_builtin",&bytes);
    if (!p || bytes > (1u << 24) || bytes % 20) return false;
    found = false;
    for (at = 0; at < bytes; at += 20) {
        if (relative(p + at) != type_name) continue;
        if (found || u32(p + at + 4) != size || u32(p + at + 8) != 0x10008 ||
            u32(p + at + 12) != stride || u32(p + at + 16) != extra) return false;
        found = true;
    }
    return found;
}

static const void *field_type(const char *record, const char *desc)
{
    if (u32(record)) return NULL; /* direct ordinary case, no unknown flags */
    const char *name = relative(record + 4);
    if (!name) return NULL;
    size_t n = 0;
    while (n < 4096 && name[n]) {
        unsigned c = (unsigned char)name[n++];
        if (c >= 1 && c <= 0x17) n += 4;
        else if (c >= 0x18 && c <= 0x1f) n += sizeof(void *);
    }
    return n < 4096 ? resolve_type_name(name,n,desc,NULL) : NULL;
}

/* A separate XI class from the Array-pointer empty_plan: fixed multipayload
 * enums count their trailing-byte XIs down from ff on both targets. A native
 * reflection record alone cannot prove the guest layout; require a direct,
 * full-extent payload with no spare bits in either Darwin64 ABI. Array has
 * frozen BridgeObject storage (GenObjC.cpp gives it zero fixed spare bits).
 * This checks metadata only, never the inactive payload's object word. */
typedef struct {
    kind_fn *kind;
    count_fn *count;
    offset_fn *offset;
    field_fn *field;
    const void *array, *optional, *integer, *real, *float32, *uint32;
} byte_xi_reflection;
typedef struct { uint64_t offset; unsigned consumed; } byte_xi_plan;

/* Runtime-sized direct enums use the same trailing-byte XI sequence in both
 * Darwin ABIs. The existing enum classifier checks the canonical runtime tag
 * witness, exact payload extent and direct case descriptors before this path
 * may use that byte. Payload ownership is still checked when the value is live. */
static bool runtime_byte_enum(const void *type, uint64_t *offset)
{
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    uint64_t extent;
    if (!enum_payloads(type,payloads,&extent)) return false;
    *offset = extent;
    return true;
}

static bool zero_spare_word(byte_xi_reflection *r, const void *type, unsigned depth)
{
    if (!type || depth > 8) return false;
    const witnesses *v = vwt(type);
    if (v->size != 8 || v->stride != 8 || (v->flags & 255) != 7 ||
        (v->flags & 0x01d00000)) return false;
    if (type == r->integer || type == r->real)
        return !v->extra && !(v->flags & 0x10000);
    const void *const *m = type;
    if (r->kind(type) != 0x200) return false;
    if (m[1] == r->array) return v->extra == 0x7fffffff;
    if (!m[1] || (u32(m[1]) & 31) != 17 || r->count(type) != 1 ||
        r->offset(type,0) != 0) return false;
    field_info info = {0};
    const void *child = r->field(type,0,&info);
    if (info.free_name) info.free_name(info.name);
    return child && info.strong && vwt(child)->extra == v->extra &&
           zero_spare_word(r,child,depth + 1);
}

static bool fixed_byte_enum(byte_xi_reflection *r, const void *type)
{
    const witnesses *v = vwt(type);
    const char *desc = ((const char *const *)type)[1];
    if (!desc || (u32(desc) & 31) != 18 || !no_generic_context(desc) ||
        v->size != 9 || v->stride != 16 || (v->flags & 255) != 7 ||
        (v->flags & 0x01d00000)) return false;
    /* A nonzero high byte is a runtime payload-size metadata offset, outside
     * this fixed-layout rule. Twelve empty cases, for example, share one tag
     * and use the eight-byte payload area to distinguish their indices. */
    uint32_t payloads = u32(desc + 20), empties = u32(desc + 24);
    if (payloads < 2 || payloads > 64 || empties > 64 - payloads ||
        v->extra != 256 - payloads - !!empties) return false;
    const char *fields = relative(desc + 16);
    if (!fields || u32(fields + 8) != (12u << 16 | 3) ||
        u32(fields + 12) != payloads + empties ||
        !no_payload_spare_bits(desc,relative(fields),9,16,v->extra)) return false;
    bool anchor = false;
    for (uint32_t i = 0; i < payloads + empties; i++) {
        const char *record = fields + 16 + i * 12;
        uint32_t flags = u32(record);
        if (i >= payloads) {
            if (flags || relative(record + 4)) return false;
            continue;
        }
        if (!relative(record + 4)) return false;
        if (flags == 1) continue; /* indirect payload lowers to an eight-byte box */
        if (flags) return false;
        const void *child = field_type(record,desc);
        if (!child) return false;
        const witnesses *cv = vwt(child);
        if (cv->size != 8 || cv->stride != 8 || (cv->flags & 255) != 7 ||
            (cv->flags & 0x01d00000)) return false;
        bool zero = zero_spare_word(r,child,0);
        if (!zero && r->kind(child) != 0) return false;
        anchor |= zero;
    }
    return anchor;
}

/* The native winner is not enough: an unrelated sibling enum could have
 * more XIs on ARM and change the selected field. Certify every sibling's XI
 * count, retaining the caller's ordinary matching field-layout contract.
 * One type's own condition (stable_byte_xi_count walks the tree). */
static bool stable_byte_xi_node(byte_xi_reflection *r, const void *type, const void **children, intptr_t *n)
{
    *n = 0;
    const witnesses *v = vwt(type);
    if (v->size > HAO_SV_AGGREGATE_LIMIT || (v->flags & 0x01d00000)) return false;
    unsigned scalar_size = type == r->integer || type == r->real ? 8 :
                           type == r->float32 || type == r->uint32 ? 4 : 0;
    if (scalar_size)
        return v->size == scalar_size && v->stride == scalar_size &&
               (v->flags & 255) == scalar_size - 1 &&
               !(v->flags & 0x10000) && !v->extra;
    uintptr_t k = r->kind(type);
    const void *const *m = type;
    if (k == 0x201) {
        const char *desc = m[1];
        if (!desc || (u32(desc) & 31) != 18) return false;
        uint32_t cases = u32(desc + 24);
        if (!u32(desc + 20) && cases && cases <= 256 &&
            no_generic_context(desc) && v->size == 1 && v->stride == 1 &&
            !(v->flags & 0x100ff) && v->extra == 256 - cases) return true;
        uint64_t offset;
        return fixed_byte_enum(r,type) || runtime_byte_enum(type,&offset);
    }
    if (k == 0x202) {
        if (m[1] != r->optional || !m[2]) return false;
        const witnesses *pv = vwt(m[2]);
        uint64_t size = pv->size + !pv->extra, align_mask = pv->flags & 255;
        if (v->size != size || (v->flags & 255) != align_mask ||
            v->stride != ((size + align_mask) & ~align_mask) ||
            v->extra != (pv->extra ? pv->extra - 1 : 0)) return false;
        children[(*n)++] = m[2];
        return true;
    }
    if (k != 0x200 && k != 0x301) return false;
    if (k == 0x200 && (!m[1] || (u32(m[1]) & 31) != 17)) return false;
    intptr_t count = r->count(type);
    if (count < 0 || count > HAO_SV_FIELD_LIMIT) return false;
    uint32_t extra = 0;
    for (intptr_t i = 0; i < count; i++) {
        field_info info = {0};
        const void *child = r->field(type,i,&info);
        intptr_t at = r->offset(type,i);
        if (info.free_name) info.free_name(info.name);
        if (!child || !info.strong || at < 0 || (uint64_t)at > v->size ||
            vwt(child)->size > v->size - (uint64_t)at) return false;
        if (vwt(child)->extra > extra) extra = vwt(child)->extra;
        children[(*n)++] = child;
    }
    return extra == v->extra;
}
/* Every type of the tree below TYPE (its Optionals' payloads, its fields)
 * meets its condition, searched on an explicit stack: as deep as the types
 * go, within the walk's hard caps (Common.h). */
static bool stable_byte_xi_count(byte_xi_reflection *r, const void *type, unsigned depth)
{
    typedef struct { const void *type; unsigned depth; } item;
    item local[64], *s = local;
    size_t n = 0, cap = 64, visited = 0;
    const void *children[HAO_SV_FIELD_LIMIT];
    bool ok = type != NULL;
    if (ok) s[n++] = (item){type,depth};
    while (ok && n) {
        item it = s[--n];
        intptr_t count;
        if (it.depth > HAO_SV_DEPTH_LIMIT || ++visited > HAO_SV_NODE_LIMIT ||
            !stable_byte_xi_node(r,it.type,children,&count)) { ok = false; break; }
        if (n + (size_t)count > cap) {
            size_t want = cap;
            while (n + (size_t)count > want) want *= 2;
            item *t = s == local ? malloc(want * sizeof *t) : realloc(s,want * sizeof *t);
            if (!t) { ok = false; break; }
            if (s == local) memcpy(t,local,sizeof local);
            s = t; cap = want;
        }
        for (intptr_t i = count; i-- > 0;) {
            if (!children[i]) { ok = false; break; }
            s[n++] = (item){children[i],it.depth + 1};
        }
    }
    if (s != local) free(s);
    return ok;
}

/* Follow only the first maximum-XI field, including Optional reductions.
 * No sibling value bytes are read: an outer nil may leave them arbitrary.
 * One path, followed iteratively as deep as it goes (Common.h caps): each
 * Optional level consumes one inhabitant of the level below, each struct or
 * tuple level selects its first most-inhabited field. A field lies inside
 * its parent, so the byte lies inside every level once it lies inside the
 * innermost struct or tuple and its own type. */
static bool selected_byte_xi(byte_xi_reflection *r, const void *type,
                             byte_xi_plan *out, unsigned depth)
{
    uint64_t offset = 0, last_size = 0, last_at = 0, last_field = 0;
    unsigned consumed = 0;
    bool structs = false;
    for (;; ++depth) {
        if (!type || depth > HAO_SV_DEPTH_LIMIT) return false;
        const witnesses *v = vwt(type);
        if (v->size < 9 || v->size > HAO_SV_AGGREGATE_LIMIT || !v->extra ||
            (v->flags & 0x01d00000)) return false;
        uintptr_t k = r->kind(type);
        const void *const *m = type;
        if (k == 0x201) {
            uint64_t at = 8;
            if (!fixed_byte_enum(r,type) && !runtime_byte_enum(type,&at)) return false;
            if (structs && (at >= last_field || at >= last_size - last_at)) return false;
            *out = (byte_xi_plan){offset + at,consumed};
            return true;
        }
        if (k == 0x202) {
            if (m[1] != r->optional || !m[2]) return false;
            const witnesses *pv = vwt(m[2]);
            if (!pv->extra || pv->extra - 1 != v->extra || pv->size != v->size ||
                pv->stride != v->stride || (pv->flags & 255) != (v->flags & 255)) return false;
            consumed++;
            type = m[2];
            continue;
        }
        if (k != 0x200 && k != 0x301) return false;
        if (k == 0x200 && (!m[1] || (u32(m[1]) & 31) != 17)) return false;
        intptr_t count = r->count(type);
        if (count < 1 || count > HAO_SV_FIELD_LIMIT) return false;
        const void *best = NULL;
        uint32_t extra = 0;
        uint64_t at = 0;
        for (intptr_t i = 0; i < count; i++) {
            field_info info = {0};
            const void *child = r->field(type,i,&info);
            intptr_t o = r->offset(type,i);
            if (info.free_name) info.free_name(info.name);
            if (!child || !info.strong || o < 0 || (uint64_t)o > v->size ||
                vwt(child)->size > v->size - (uint64_t)o) return false;
            if (!stable_byte_xi_count(r,child,depth + 1)) return false;
            if (vwt(child)->extra > extra) {
                best = child; extra = vwt(child)->extra; at = (uint64_t)o;
            }
        }
        if (!best || extra != v->extra) return false;
        /* The level below's byte must lie inside it and inside this level past the field. */
        structs = true; last_size = v->size; last_at = at; last_field = vwt(best)->size;
        offset += at;
        type = best;
    }
}

static hao_gmap byte_cases = HAO_GMAP_INIT(5, 2, 8, 18);   /* (metadata, generation) -> ok, offset, consumed */
static int byte_case(const void *type, const void *value, int keep, int plan_only);
int common_byte_optional_case(const void *type, const void *value) { return byte_case(type,value,1,0); }
int common_byte_optional_case_fresh(const void *type, const void *value) { return byte_case(type,value,0,0); }
int common_byte_optional_planned(const void *type, int keep) { return byte_case(type,NULL,keep,1); }
/* PLAN_ONLY: whether TYPE has the plan (1) or not (0), no value read */
static int byte_case(const void *type, const void *value, int keep, int plan_only)
{
    if (!type || (!value && !plan_only)) return -1;
    /* the plan of TYPE alone, kept per (metadata, facts generation): it was searched on every value */
    uint64_t gen = keep ? walk_memo_generation() : 0, key[2] = {(uint64_t)(uintptr_t)type, gen};
    const uint64_t *e = gen ? hao_gmap_get(&byte_cases,key) : NULL;
    if (e) {
        if (plan_only) return e[2] ? 1 : 0;
        if (!e[2]) return -1;
        return ((const unsigned char *)value)[e[3]] == 256 - e[4];
    }
    byte_xi_reflection r = {
        HAO_DLSYM("swift_getMetadataKind"),
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"),
        HAO_DLSYM("$sSiN"), HAO_DLSYM("$sSdN"),
        HAO_DLSYM("$sSfN"), HAO_DLSYM("$ss6UInt32VN"),
    };
    byte_xi_plan plan;
    int ok = r.kind && r.count && r.offset && r.field && r.array && r.optional &&
             r.integer && r.real && r.float32 && r.uint32 &&
             r.kind(type) == 0x202 && ((const void *const *)type)[1] == r.optional &&
             selected_byte_xi(&r,type,&plan,0) &&
             plan.consumed && plan.consumed <= 255;
    if (gen && gen == walk_memo_generation()) {
        uint64_t kept[3] = {(uint64_t)ok, ok ? plan.offset : 0, ok ? plan.consumed : 0};
        sv_remember(&byte_cases,key,kept,3);
    }
    if (plan_only) return ok ? 1 : 0;
    if (!ok) return -1;
    return ((const unsigned char *)value)[plan.offset] == 256 - plan.consumed;
}

static bool string_reference_enum(const void *m, const void *value, const char *desc)
{
    const witnesses *v = vwt(m);
    if (!no_generic_context(desc) || u32(desc + 20) != 2 || u32(desc + 24) ||
        v->size != 17 || v->stride != 24 || (v->flags & 255) != 7 || v->extra != 254) return false;
    const char *fields = relative(desc + 16);
    if (!fields || u32(fields + 8) != (12u << 16 | 3) || u32(fields + 12) != 2 ||
        !no_payload_spare_bits(desc,relative(fields),17,24,254)) return false;
    const void *string = HAO_DLSYM("$sSSN");
    if (!string || vwt(string)->size != 16 || vwt(string)->stride != 16 || (vwt(string)->flags & 255) != 7) return false;
    const void *a = field_type(fields + 16, desc), *b = field_type(fields + 28, desc);
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    bool layout = (a == string && b && kind(b) == 0 && reference_shape(b,0)) ||
                  (b == string && a && kind(a) == 0 && reference_shape(a,0));
    return layout && ((const unsigned char *)value)[16] < 2;
}

static bool compact_strong_enum(const void *m, const void *value, const char *desc)
{
    const witnesses *v = vwt(m);
    void *const *slots = (void *const *)v;
    if (u32(desc + 20) != 2 || u32(desc + 24) != 4 || v->size != 8 || v->stride != 8 ||
        (v->flags & 255) != 7 || slots[1] != HAO_DLSYM("swift_cvw_destroy") ||
        slots[2] != HAO_DLSYM("swift_cvw_initWithCopy") ||
        slots[11] != HAO_DLSYM("swift_cvw_enumFn_getEnumTag")) return false;
    const char *p = ((const char *const *)m)[-2];
    if (!p || u64(p + 16) != (UINT64_C(0x14) << 56) || u64(p + 32) != 2 ||
        u64(p + 40) != 32 || u64(p + 48) != 8 || u64(p + 56) != 0 || u64(p + 64) != 16 ||
        u64(p + 72) != (UINT64_C(2) << 56) || u64(p + 80) ||
        u64(p + 88) != (UINT64_C(2) << 56) || u64(p + 96) || u64(p + 104)) return false;
    /* Callable ownership/tag callbacks and native-pointer-domain live fields
     * are explicit caller preconditions, independently tested by
     * swift-compact-boundary. No native static enum interpretation is claimed. */
    return ((tag_fn *)slots[11])(value,m) < 6;
}

/* A Clang-imported enum is an integer: foreign metadata initialization plus
 * __C identifies the compiler's C enum strategy, and exact canonical integer
 * witnesses prove POD width/alignment and no extra inhabitants. It holds no
 * pointer word, so no nil can hide in it, whichever side's metadata
 * describes it (a guest's own or a native framework's). No foreign frozen
 * nominal declaration is inferred from native reflection. */
static bool c_integer_enum(const void *type)
{
    const void *const *m = type;
    const char *desc = m[1];
    if ((uintptr_t)m[0] != 0x201 || !desc ||
        (u32(desc) & 0x3009f) != 0x20012 || u32(desc + 16) || u32(desc + 20)) return false;
    const char *parent = relative(desc + 4);
    if (!parent || ((uintptr_t)parent & 1) || (u32(parent) & 31)) return false;
    const char *module = relative(parent + 8);
    if (!module || strcmp(module,"__C")) return false;
    const witnesses *v = vwt(type);
    const void *integers[] = {HAO_DLSYM("$ss4Int8VN"),HAO_DLSYM("$ss5Int16VN"),HAO_DLSYM("$ss5Int32VN"),HAO_DLSYM("$sSiN")};
    for (unsigned i = 0; i < 4; ++i) {
        const void *integer = integers[i];
        if (integer && v == vwt(integer) && v->size == (1u << i) &&
            v->stride == v->size && v->flags == v->size - 1 && !v->extra) return true;
    }
    return false;
}

/* A Clang-imported record whose fields reflection does not report (a C
 * union, or a struct with a member Swift does not import): a struct
 * descriptor with foreign metadata initialization nested in the __C module
 * (directly or in another imported record), POD and bitwise-takable with no
 * extra inhabitant. Its bytes are C data: no Swift reference, no nil and no
 * enum tag lie in them (Clang-imported layouts give an enclosing enum
 * neither spare bits nor inhabitants: it adds a tag), so they mean the same
 * to both architectures' code wherever the C declaration is the same.
 * Types declared differently on arm64 stay with the archdiff rows. */
int common_c_record(const void *type)
{
    const void *const *m = type;
    const char *desc = m ? m[1] : NULL;
    const witnesses *v = m ? vwt(type) : NULL;
    if (!desc || (uintptr_t)m[0] != 0x200 || (u32(desc) & 0x3009f) != 0x20011 || v->extra ||
        (v->flags & 0x01910000) || v->stride < v->size || archdiff_type(type)) return 0;
    for (unsigned depth = 0; depth < 8; ++depth) {
        int32_t rel; memcpy(&rel,desc + 4,4);
        if (!rel || (rel & 1)) return 0;   /* no parent, or an indirect one */
        const char *parent = desc + 4 + rel;
        uint32_t kind = u32(parent) & 31;
        if (kind == 0) {                    /* a module */
            const char *module = relative(parent + 8);
            return module && !strcmp(module,"__C");
        }
        if (kind != 17 || (u32(parent) & 0x30000) != 0x20000) return 0;   /* only inside another imported record */
        desc = parent;
    }
    return 0;
}

/* Canonical scalars, their Optional trailing tags and structural tuples.
 * Do not infer a foreign nominal wrapper's guest layout from native metadata.
 * CGFloat's Darwin64 Double identity is separately proved against both
 * original cache slices and the SDK; require its exact metadata and VWT. */
static bool scalar_record(const void *type, const unsigned char *value, unsigned depth)
{
    if (!type || depth > 8) return false;
    const witnesses *v = vwt(type);
    if (!v->size || v->size > 64 || v->extra || (v->flags & 0x01910000)) return false;
    const void *integer = HAO_DLSYM("$sSiN");
    const void *real = HAO_DLSYM("$sSdN");
    const void *floating = HAO_DLSYM("$sSfN");
    unsigned bytes = type == floating ? 4 : type == integer || type == real ? 8 : 0;
    const void *cgfloat = HAO_DLSYM("$s12CoreGraphics7CGFloatVN");
    if (cgfloat && type == cgfloat && real && v == vwt(real)) bytes = 8;
    if (bytes) return v->size == bytes && v->stride == bytes && (v->flags & 255) == bytes - 1;
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    if (!kind) return false;
    const void *const *m = type;
    uintptr_t k = kind(type);
    if (k == 0x202 && m[1] == HAO_DLSYM("$sSqMn")) {
        const witnesses *p = vwt(m[2]);
        if (!scalar_record(m[2],NULL,depth + 1) || v->size != p->size + 1 ||
            (v->flags & 255) != (p->flags & 255) ||
            v->stride != ((v->size + (v->flags & 255)) & ~(uint64_t)(v->flags & 255))) return false;
        if (!value) return true;
        unsigned tag = value[p->size];
        return tag == 1 || (tag == 0 && scalar_record(m[2],value,depth + 1));
    }
    if (k != 0x301) return false;
    count_fn *count = reflect_count_fn();
    offset_fn *offset = reflect_offset_fn();
    field_fn *field = reflect_field_fn();
    if (!count || !offset || !field || count(type) != 1 || offset(type,0)) return false;
    field_info info = {0};
    const void *child = field(type,0,&info);
    if (info.free_name) info.free_name(info.name);
    return child && info.strong && vwt(child)->size == v->size &&
        vwt(child)->stride == v->stride && (vwt(child)->flags & 255) == (v->flags & 255) &&
        scalar_record(child,value,depth + 1);
}

/* GenEnum.cpp SinglePayloadEnumImplStrategy puts the payload first and
 * asks its getEnumTagSinglePayload witness for a semantic index. With this
 * separately proved zero-XI scalar payload both architectures use the same
 * trailing tag and empty-case encoding. Reference spare bits are excluded. */
static bool scalar_single_enum(const void *type, const void *value, const char *desc)
{
    const witnesses *v = vwt(type);
    unsigned empty = u32(desc + 24);
    if (u32(desc + 20) != 1 || !empty || empty > 64 || !no_generic_context(desc) ||
        v->extra || (v->flags & 0x01910000)) return false;
    const char *fields = relative(desc + 16);
    if (!fields || u32(fields + 8) != (12u << 16 | 2) || u32(fields + 12) != empty + 1) return false;
    for (unsigned i = 1; i <= empty; ++i)
        if (u32(fields + 16 + 12*i) || relative(fields + 20 + 12*i)) return false;
    const void *payload = field_type(fields + 16,desc);
    if (!payload || !scalar_record(payload,NULL,0)) return false;
    const witnesses *p = vwt(payload);
    if (v->size != p->size + 1 || (v->flags & 255) != (p->flags & 255) ||
        v->stride != ((v->size + (v->flags & 255)) & ~(uint64_t)(v->flags & 255)) || !p->fn[6]) return false;
    unsigned tag = ((single_tag_fn *)p->fn[6])(value,empty,payload);
    return tag <= empty && (tag || scalar_record(payload,value,0));
}

/* Frozen String and tuples made solely of String have no fixed payload
 * spare bits in either Darwin64 ABI. Unlike arbitrary aggregate shapes this
 * proof follows exact String identity and every tuple member. */
static bool string_payload(const void *m, const unsigned char *value, unsigned depth)
{
    if (!m || depth > 8) return false;
    const witnesses *v = vwt(m);
    if (!v->size || v->size > 1024 || v->stride != v->size ||
        (v->flags & 255) != 7 || (v->flags & 0x01900000) || v->extra != 0x7fffffff) return false;
    if (m == HAO_DLSYM("$sSSN"))
        return v->size == 16 && (!value || u64(value + 8) > 2);
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    count_fn *count = reflect_count_fn();
    offset_fn *offset = reflect_offset_fn();
    field_fn *field = reflect_field_fn();
    if (!kind || !count || !offset || !field || kind(m) != 0x301) return false;
    intptr_t n = count(m);
    if (n < 1 || n > 64) return false;
    uint64_t end = 0;
    for (intptr_t i = 0; i < n; i++) {
        field_info info = {0};
        const void *child = field(m,i,&info);
        intptr_t at = offset(m,i);
        if (info.free_name) info.free_name(info.name);
        if (!child || !info.strong || at < 0 || (uint64_t)at != end || end > v->size ||
            vwt(child)->size > v->size - end ||
            !string_payload(child,value ? value + end : NULL,depth + 1)) return false;
        end += vwt(child)->size;
    }
    return end == v->size;
}

#ifdef HAO_SWIFT_VALUE_RUNTIME
/* The enum tag belongs to the native owner, while a client may initialize its
 * exposed payload. Restrict this leaf to exactly String (or String tuples),
 * whose live representation already shares the native String ownership domain.
 * Do not recursively admit arbitrary foreign payloads just because their
 * enclosing enum is resilient. No discriminator bytes are guessed here. */
static bool resilient_string_enum(const void *type,const char *desc)
{
    unsigned payloads = u32(desc + 20), empties = u32(desc + 24);
    const char *fields = relative(desc + 16);
    if (payloads != 1 || !empties || empties > 63 || !fields ||
        u32(fields + 8) != (12u << 16 | 2) || u32(fields + 12) != 1 + empties ||
        !string_payload(field_type(fields + 16,desc),NULL,0)) return false;
    for (unsigned i = 1; i <= empties; ++i)
        if (u32(fields + 16 + 12*i) || relative(fields + 20 + 12*i)) return false;
    return hao_sv_native_resilient_enum(type);
}
#endif

int common_leaf_value(const void *type, const void *value)
{
#ifdef DISABLE_COMMON_LEAVES
    (void)type; (void)value;
    return 0;
#endif
    if (!type || !value) return 0;
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    if (!kind) return 0;
    uintptr_t k = kind(type);
    const witnesses *v = vwt(type);
    if (v->flags & 0x01900000) return 0;
    const void *const *m = type;
    if (k == 0x201 && c_integer_enum(type)) return 1;
    if (k == 0x202 && m[1] == HAO_DLSYM("$sSqMn")) {
        const witnesses *payload = vwt(m[2]);
        if (v->size == 16 && v->stride == 16 && (v->flags & ~0x2000000u) == 0x210007 &&
            v->extra == 0x7ffffffe && class_existential_value(m[2],value)) return 1;
        if (scalar_shape(m[2],0) && v->size == payload->size + 1 &&
            v->stride == payload->size * 2 && !v->extra && !(v->flags & 0x10000) &&
            (v->flags & 255) == (payload->flags & 255))
            return ((const unsigned char *)value)[payload->size] < 2;
        if (v->size == 8 && v->stride == 8 && v->extra == 0x7ffffffe &&
            (v->flags & 255) == 7 && reference_shape(m[2],0)) {
            uint64_t bits = u64(value);
            return !bits || (bits >= 4096 && !(bits & 7));
        }
        if (v->size == 8 && v->stride == 8 && v->flags == 0x210007 &&
            v->extra == 0x7ffffffe && common_objc_reference_value(m[2],value)) return 1;
        if (v->size == 8 && v->stride == 8 && v->flags == 0x210007 &&
            v->extra == 0x7ffffffe && anyobject_type(m[2]) && unknown_object_value(m[2],value)) return 1;
        /* First Optional of a no-payload enum of n <= 255 cases: one byte, a
         * case is 0..n-1 and nil is n, measured identical in native arm64 and
         * x86_64 programs (no pointer extra inhabitants are involved). */
        unsigned cases = payload_free_enum_cases(m[2]);
        if (cases && cases < 256 && v->size == 1 && v->stride == 1 && !(v->flags & 0x100ff) &&
            v->extra == payload->extra - 1)
            return ((const unsigned char *)value)[0] <= cases;
        return common_byte_optional_case(type,value) == 1;
    }
    if (k != 0x201) return 0;
    const char *desc = m[1];
    if ((u32(desc) & 31) != 18) return 0;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    if (resilient_string_enum(type,desc)) return 1;
#endif
    unsigned cases = u32(desc + 24);
    if (!(u32(desc + 20) & 0xffffff) && cases > 0 && cases <= 256 && v->size == 1 &&
        v->stride == 1 && !(v->flags & 0x100ff) && v->extra == 256 - cases)
        return *(const unsigned char *)value < cases;
    return scalar_single_enum(type,value,desc) || string_reference_enum(type,value,desc) || compact_strong_enum(type,value,desc);
}
