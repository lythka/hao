/* Prebuilt generic class instantiations checked against their descriptor,
 * pattern and superclass (swmd_class.h). Layouts: the Swift ABI
 * (include/swift/ABI/Metadata.h: TargetClassMetadata, TargetClassDescriptor,
 * TargetGenericClassMetadataPattern) and the Objective-C class_ro_t. */
#include "swmd_class.h"
#include <objc/runtime.h>
#include <string.h>

/* libobjc's registration of a class Swift instantiated (not in the SDK
 * headers; exported since macOS 10.10, called by SwiftObject.mm). */
struct objc_image_info;
extern Class objc_readClassPair(Class cls, const struct objc_image_info *info);

enum { HEADER = 10 };                           /* isa .. ivar destroyer */
enum { RO_FLAGS, RO_SIZE, RO_LAYOUT, RO_NAME, RO_METHODS, RO_PROTOCOLS, RO_IVARS, RO_WEAK, RO_PROPERTIES, RO_WORDS };
enum { OBJC_WORDS = 5 };                        /* isa, superclass, cache[2], data */
#define MAX_WORDS 2048u

static uint32_t u32(uintptr_t a) { uint32_t v; memcpy(&v, (const void *)a, 4); return v; }
static uint16_t u16(uintptr_t a) { uint16_t v; memcpy(&v, (const void *)a, 2); return v; }
static uintptr_t word(uintptr_t a) { uintptr_t v; memcpy(&v, (const void *)a, 8); return v; }
static uintptr_t relative(uintptr_t a) { int32_t r = (int32_t)u32(a); return r ? a + (intptr_t)r : 0; }

typedef struct { const hao_swmd_class_env *env; } reader;
static bool can(const hao_swmd_class_env *e, uintptr_t a, size_t n) { return a && a % 4 == 0 && e->readable(e->ctx, a, n); }
/* A relative pointer whose low bit says it names a pointer to the target. */
static bool indirectable(const hao_swmd_class_env *e, uintptr_t a, uintptr_t *target)
{
    int32_t r = (int32_t)u32(a);
    if (!r) return false;
    uintptr_t t = a + (intptr_t)(r & ~1);
    if (r & 1) {
        if (!can(e, t, 8)) return false;
        t = word(t);
    }
    *target = t;
    return t != 0;
}

const uint16_t *hao_swmd_class_generic_header(uintptr_t descriptor)
{
    /* Type context (20 bytes), SuperclassType, bounds, immediate members,
     * fields, field offset vector (to +44), instantiation cache, pattern. */
    return (const uint16_t *)(descriptor + 52);
}

typedef struct {
    uintptr_t descriptor, pattern, methods, overrides, canonical;
    uint32_t flags, negative, positive, immediate, fields, vector;   /* vector: word of the first field's offset */
    uint32_t vtable_offset, vtable_size, override_count, canonical_count;
    unsigned params, keys;
} class_layout;

/* Bounds and trailing objects of a class descriptor (generic or not) whose
 * bounds are fixed: no resilient superclass, no negative immediate members,
 * no instance prefix, no run-time metadata initialization. */
static const char *layout_of(const hao_swmd_class_env *e, uintptr_t d, class_layout *l)
{
    memset(l, 0, sizeof *l);
    if (!can(e, d, 44)) return "class descriptor unreadable";
    l->descriptor = d;
    l->flags = u32(d);
    uint32_t kind_flags = l->flags >> 16;
    if ((l->flags & 31) != 16) return "not a class descriptor";
    if (kind_flags & ((1u << 13) | (1u << 12) | (1u << 5)))
        return "class bounds depend on run time";
    if (kind_flags & 3) return "class needs run-time metadata initialization";
    l->negative = u32(d + 24); l->positive = u32(d + 28); l->immediate = u32(d + 32); l->fields = u32(d + 36);
    l->vector = u32(d + 40);
    if (l->negative < 2 || l->positive < HEADER || l->immediate > l->positive - HEADER ||
        l->negative + l->positive > MAX_WORDS) return "class bounds are smaller than its header";
    uintptr_t cursor = d + 44;
    if (l->flags & 0x80) {
        if (!can(e, d, 60)) return "class generic context unreadable";
        l->pattern = relative(d + 48);
        const uint16_t *g = hao_swmd_class_generic_header(d);
        l->params = g[0]; l->keys = g[2];
        if (g[3] || !l->keys || l->keys > 63 || l->params > l->keys) return "packs, values or unsupported class key arity";
        size_t parameters = ((size_t)l->params + 3) & ~(size_t)3;
        if (!can(e, d + 60, parameters + 12u * g[1])) return "class generic parameters unreadable";
        for (unsigned i = 0; i < l->params; i++)
            if (((const uint8_t *)(d + 60))[i] != 0x80) return "non-key, pack or value class parameter";
        cursor = d + 60 + parameters;
        unsigned witnesses = 0;
        for (unsigned i = 0; i < g[1]; i++) {
            uint32_t requirement = u32(cursor + 12 * i);
            if (requirement & 0x80) {
                if (requirement & 31) return "non-protocol class key requirement";
                witnesses++;
            }
        }
        if (l->params + witnesses != l->keys) return "class key layout differs";
        cursor += 12u * g[1];
    }
    if (kind_flags & (1u << 15)) {
        if (!can(e, cursor, 8)) return "class vtable header unreadable";
        l->vtable_offset = u32(cursor); l->vtable_size = u32(cursor + 4);
        if (l->vtable_offset < HEADER || l->vtable_size > l->positive ||
            l->vtable_offset + l->vtable_size > l->positive) return "class vtable outside its bounds";
        l->methods = cursor + 8;
        cursor = l->methods + 8u * l->vtable_size;
        if (!can(e, l->methods, 8u * l->vtable_size)) return "class method descriptors unreadable";
    }
    if (kind_flags & (1u << 14)) {
        if (!can(e, cursor, 4)) return "class override table unreadable";
        l->override_count = u32(cursor);
        l->overrides = cursor + 4;
        if (l->override_count > MAX_WORDS || !can(e, l->overrides, 12u * l->override_count))
            return "class override table unreadable";
        cursor = l->overrides + 12u * l->override_count;
    }
    if (kind_flags & (1u << 3)) {
        if (!can(e, cursor, 4)) return "class canonical prespecializations unreadable";
        l->canonical_count = u32(cursor);
        l->canonical = cursor + 4;
        if (l->canonical_count > MAX_WORDS || !can(e, l->canonical, 4u * l->canonical_count))
            return "class canonical prespecializations unreadable";
    }
    return NULL;
}

/* The superclass a generic class names when that name is a symbolic
 * reference to a non-generic class descriptor (its metadata is then the same
 * object for every instantiation). */
static const char *superclass_descriptor(const hao_swmd_class_env *e, uintptr_t d, uintptr_t *superclass)
{
    uintptr_t name = relative(d + 20);
    if (!name || !e->readable(e->ctx, name, 6)) return "class has no superclass name";
    const uint8_t *s = (const void *)name;
    if ((s[0] != 1 && s[0] != 2) || s[5]) return "superclass is not a plain symbolic reference";
    uintptr_t target = name + 1 + (intptr_t)(int32_t)u32(name + 1);
    if (s[0] == 2) {
        if (!can(e, target, 8)) return "superclass reference unreadable";
        target = word(target);
    }
    if (!can(e, target, 4) || (u32(target) & 31) != 16 || (u32(target) & 0x80))
        return "superclass is not a non-generic class";
    *superclass = target;
    return NULL;
}

/* The vtable slot of method descriptor METHOD in the class chain from
 * metadata CLS up: its owner's vtable offset plus its index. */
static const char *slot_of(const hao_swmd_class_env *e, uintptr_t cls, uintptr_t method, uint32_t *slot)
{
    for (unsigned depth = 0; cls && depth < 64; depth++) {
        if (!can(e, cls, 8 * HEADER)) return "ancestor metadata unreadable";
        uintptr_t data = word(cls + 32), description = word(cls + 64);
        if (!(data & 2) || !description) break;       /* not Swift metadata: no Swift vtable above */
        class_layout l;
        const char *why = layout_of(e, description, &l);
        if (why) return why;
        if (l.methods && method >= l.methods && method < l.methods + 8u * l.vtable_size) {
            if ((method - l.methods) % 8) return "override names a misaligned method";
            if (u32(method) & 0x60) return "override of an async, coroutine or dynamic method";
            *slot = l.vtable_offset + (uint32_t)((method - l.methods) / 8);
            return NULL;
        }
        cls = word(cls + 8);
    }
    return "overridden method is not in the superclass chain";
}

/* The pattern's ivar list, which completion clones: one entry per field
 * (offset pointer, name, type encoding, log2 alignment, size). */
enum { IVAR_WORDS = 4 };
static const char *pattern_ivars(const hao_swmd_class_env *e, const class_layout *l, uintptr_t ro_template, uintptr_t *list)
{
    *list = word(ro_template + 8 * RO_IVARS);
    if (!can(e, *list, 8 + 8u * IVAR_WORDS * l->fields) || u32(*list) != 8 * IVAR_WORDS || u32(*list + 4) != l->fields)
        return "class pattern ivar list differs from the descriptor";
    return NULL;
}
static bool same_text(const hao_swmd_class_env *e, uintptr_t a, uintptr_t b)
{
    for (size_t i = 0; a && b && i < 4096; i++) {
        if (((i == 0 || (a + i) % 4096 == 0) && !e->readable(e->ctx, a + i, 1)) ||
            ((i == 0 || (b + i) % 4096 == 0) && !e->readable(e->ctx, b + i, 1))) return false;
        char x = *(const char *)(a + i), y = *(const char *)(b + i);
        if (x != y) return false;
        if (!x) return true;
    }
    return false;
}

/* The stored properties, as completion lays them out after the superclass
 * (initClassFieldOffsetVector, initGenericObjCClass): each entry of the record's
 * own ivar list (at LIST, inside the record) has its field type's size and
 * alignment, which as in a value record are the capture's; everything derived
 * from them is recomputed. EXPECTED gets the field offset vector, *SIZE and
 * *MASK the instance's. An entry keeps the pattern's name, its type encoding and
 * alignment when its size is the pattern's, else no type; its offset pointer is
 * its slot of the vector. A field the pattern gives a global offset variable is
 * reached through it: one holding another value must be writable, for
 * registration to set as completion does. */
static const char *stored_properties(const hao_swmd_class_env *e, const class_layout *l, uintptr_t metadata,
                                     uintptr_t list, uintptr_t pattern, uintptr_t *expected, uint64_t *size, uint64_t *mask)
{
    if (u32(list) != 8 * IVAR_WORDS || u32(list + 4) != l->fields) return "class ivar list differs from the descriptor";
    for (uint32_t i = 0; i < l->fields; i++) {
        uintptr_t own = list + 8 + 8u * IVAR_WORDS * i, from = pattern + 8 + 8u * IVAR_WORDS * i, global = word(from);
        uint32_t log2 = u32(own + 24), bytes = u32(own + 28);
        if (log2 > 4) return "ivar alignment is not a Swift type's";
        uint64_t offset = 0, align = (1u << log2) - 1;
        if (bytes) {                                   /* an empty field keeps offset 0 and takes no room */
            offset = (*size + align) & ~align;
            *size = offset + bytes;
            if (align > *mask) *mask = align;
        }
        if (*size > UINT32_MAX) return "instance size overflows";
        if (word(own) != metadata + 8u * (l->vector + i)) return "ivar offset pointer is not its field offset slot";
        if (!same_text(e, word(own + 8), word(from + 8))) return "ivar name differs from its pattern";
        if (bytes == u32(from + 28) ? log2 != u32(from + 24) || !same_text(e, word(own + 16), word(from + 16)) : word(own + 16) != 0)
            return "ivar type or alignment differs from Swift's completion";
        if (global && (global % 8 || !can(e, global, 8))) return "field offset global unreadable";
        if (global && word(global) != offset && (!e->writable || !e->writable(e->ctx, global, 8)))
            return "field offset global holds another offset and is not writable";
        expected[l->vector + i] = offset;
    }
    return NULL;
}

const char *hao_swmd_class_check(uintptr_t metadata, size_t before, size_t after, uintptr_t descriptor,
                                 const uintptr_t *arguments, unsigned keys, const hao_swmd_class_env *e)
{
    class_layout l;
    const char *why = layout_of(e, descriptor, &l);
    if (why) return why;
    if (!(l.flags & 0x80) || !l.pattern) return "not a generic class";
    if (keys != l.keys) return "class key differs from its descriptor";
    if (l.fields && (l.vector < HEADER || l.fields > l.positive || l.vector > l.positive - l.fields))
        return "class field offsets outside its bounds";
    if (!can(e, l.pattern, 40)) return "class pattern unreadable";
    uint32_t pattern_flags = u32(l.pattern + 8);
    if (!(pattern_flags & 1) || (pattern_flags & 2)) return "class pattern has no extra data or trailing flags";
    uint32_t class_flags = u32(l.pattern + 20);
    if (class_flags & (8 | 16)) return "class is a compiler static specialization";
    unsigned ro_at = u16(l.pattern + 24), meta_at = u16(l.pattern + 26), meta_ro_at = u16(l.pattern + 28);
    unsigned extra_at = u16(l.pattern + 36), extra_words = u16(l.pattern + 38);
    unsigned extra_end = extra_at + extra_words;
    uintptr_t tpl = relative(l.pattern + 32);
    if (!tpl || !can(e, tpl, 8u * extra_words)) return "class extra data pattern unreadable";
    if (ro_at < extra_at || ro_at + RO_WORDS > extra_end || meta_ro_at < extra_at ||
        meta_ro_at + RO_WORDS > extra_end || meta_at < extra_at || meta_at + OBJC_WORDS > extra_end)
        return "class RO data or metaclass outside the extra data";
    /* Extent: Swift's one allocation. */
    if (before != 8u * l.negative || after < 8u * ((size_t)l.positive + extra_end))
        return "class allocation extent differs from its descriptor and pattern";
    const uintptr_t *m = (const void *)metadata;
    uintptr_t extra = metadata + 8u * l.positive;
    uintptr_t metaclass = extra + 8u * meta_at, ro = extra + 8u * ro_at, meta_ro = extra + 8u * meta_ro_at;
    const uintptr_t *t = (const void *)tpl;
#define TEMPLATE(at, k) (t[(at) - extra_at + (k)])
    /* Prefix: no layout string, the pattern's destroyer, class value witnesses. */
    for (unsigned i = 3; i <= l.negative; i++) if (m[-(intptr_t)i]) return "class prefix word is set";
    uintptr_t destroy = relative(l.pattern + 12), ivar_destroyer = relative(l.pattern + 16);
    if (!destroy || m[-2] != destroy) return "class destroyer differs from its pattern";
    if (m[-1] != e->native_witnesses && m[-1] != e->unknown_witnesses) return "class value witnesses are not a class's";
    /* Superclass: the one the descriptor names, static, Swift metadata; or,
     * for a class that names none, Swift's root object class, which is an
     * Objective-C class: no Swift members, and instances start with the heap
     * object header (initClassFieldOffsetVector). */
    uintptr_t super_descriptor = 0, super = m[1];
    bool root = e->root_class && !relative(descriptor + 20);
    if (root && super != e->root_class) return "root class's superclass is not Swift's object class";
    if (!root && (why = superclass_descriptor(e, descriptor, &super_descriptor))) return why;
    if (!super || !can(e, super, 8 * HEADER) || !e->static_class(e->ctx, super)) return "superclass is not static metadata";
    const uintptr_t *s = (const void *)super;
    if (!root && (!(s[4] & 2) || s[8] != super_descriptor)) return "superclass differs from the one the descriptor names";
    if (!can(e, s[0], 8) || !word(s[0])) return "superclass metaclass unreadable";
    uint32_t super_bounds = root ? 0 : (uint32_t)s[7], super_point = root ? 0 : (uint32_t)(s[7] >> 32);
    if (super_point % 8 || super_bounds % 8 || super_bounds < super_point ||
        (super_bounds - super_point) / 8 > l.positive) return "superclass bounds exceed the class's";
    size_t super_positive = (super_bounds - super_point) / 8;
    if (super_positive && !can(e, super, 8 * super_positive)) return "superclass members unreadable";
    /* Header. */
    if (m[0] != metaclass) return "class isa is not its own metaclass";
    if (m[2] != e->empty_cache || m[3]) return "class method cache is not empty";
    if (m[4] != (ro | 2)) return "class data is not its RO data with the Swift bit";
    if ((uint32_t)m[5] != class_flags) return "class flags differ from its pattern";
    /* Instance layout as Swift's completion computes it
     * (initClassFieldOffsetVector, Metadata.cpp 4394-4497 of the pinned
     * runtime): layout starts at the Swift superclass's instance size less its
     * address point, or at the pattern's RO instanceStart when that is larger.
     * That start is the RO instanceStart; the stored properties follow it, and
     * where they end is the RO instance size. The metadata's instance size adds
     * the address point (the pattern's instance prefix rounded up to the
     * superclass's alignment, initializeClassMetadataFromPattern); its alignment
     * is the largest of the superclass's and the fields'. */
    uint32_t super_size = root ? 16 : (uint32_t)s[6], super_instance_point = root ? 0 : (uint32_t)(s[5] >> 32);
    uint64_t align = root ? 7 : (uint16_t)(s[6] >> 32);
    if (super_size < super_instance_point) return "superclass instance size is below its address point";
    uint64_t start = super_size - super_instance_point, template_start = TEMPLATE(ro_at, RO_FLAGS) >> 32;
    if (template_start > start) start = template_start;
    uint64_t instance_point = (8u * (uint64_t)u16(l.pattern + 30) + align) & ~align;
    uint64_t size = start;
    uintptr_t expected[MAX_WORDS] = {0}, offsets[MAX_WORDS];
    if (l.fields) {
        uintptr_t list = word(ro + 8 * RO_IVARS), pattern_list, own = extra + 8u * extra_end;
        if ((why = pattern_ivars(e, &l, tpl + 8u * (ro_at - extra_at), &pattern_list))) return why;
        if (list % 8 || list < own || list - metadata > after || after - (list - metadata) < 8 + 8u * IVAR_WORDS * l.fields)
            return "class ivar list is not in its record";
        if ((why = stored_properties(e, &l, metadata, list, pattern_list, offsets, &size, &align))) return why;
    }
    if ((m[5] >> 32) != instance_point || (uint32_t)m[6] != size + instance_point ||
        (uint16_t)(m[6] >> 32) != align || (m[6] >> 48))
        return "instance size, alignment or address point differs from Swift's completion";
    /* Supported now: the superclass's address point (no own prefix). */
    if ((m[5] >> 32) != super_instance_point) return "instance address point differs from the superclass";
    if (m[7] != (8u * ((uint64_t)l.negative + l.positive) | (uint64_t)(8u * l.negative) << 32))
        return "class size or address point differs from its bounds";
    if (m[8] != descriptor) return "class description differs from its key";
    if (m[9] != ivar_destroyer) return "ivar destroyer differs from its pattern";
    /* Members: the superclass's words, own vtable entries and overrides, key arguments. */
    for (unsigned w = HEADER; w < l.positive; w++) expected[w] = w < super_positive ? s[w] : 0;
    for (uint32_t i = 0; i < l.vtable_size; i++) {
        uintptr_t md = l.methods + 8u * i;
        if (u32(md) & 0x60) return "class has an async, coroutine or dynamic method";
        /* No implementation (an initializer the class never calls through
         * its vtable): Swift leaves the slot null. */
        expected[l.vtable_offset + i] = relative(md + 4);
    }
    for (uint32_t i = 0; i < l.override_count; i++) {
        uintptr_t entry = l.overrides + 12u * i, method;
        if (!indirectable(e, entry + 4, &method)) return "override names no method";
        uint32_t slot;
        if ((why = slot_of(e, super, method, &slot))) return why;
        if (slot >= l.positive) return "override outside the class's bounds";
        /* Swift writes the override's implementation, null included. */
        expected[slot] = relative(entry + 8);
    }
    unsigned argument = l.positive - l.immediate;
    if (argument + keys > l.positive || argument < HEADER) return "class key arguments outside its bounds";
    for (unsigned i = 0; i < keys; i++) expected[argument + i] = arguments[i];
    for (uint32_t i = 0; i < l.fields; i++) expected[l.vector + i] = offsets[l.vector + i];
    for (unsigned w = HEADER; w < l.positive; w++) if (m[w] != expected[w]) return "class member word differs from Swift's";
    /* A key the compiler specialized has that object as its identity. */
    for (uint32_t i = 0; i < l.canonical_count; i++) {
        uintptr_t c = relative(l.canonical + 4u * i);
        if (!c || !can(e, c + 8u * argument, 8u * keys)) return "canonical prespecialization unreadable";
        if (!memcmp((const void *)(c + 8u * argument), arguments, 8u * keys))
            return "key has a compiler canonical specialization";
    }
    /* Metaclass: chained to the superclass's metaclass and the root metaclass. */
    const uintptr_t *mc = (const void *)metaclass;
    if (mc[0] != word(s[0]) || mc[1] != s[0]) return "metaclass is not chained to the superclass's";
    if (mc[2] != e->empty_cache || mc[3]) return "metaclass method cache is not empty";
    if (mc[4] != meta_ro) return "metaclass data is not its RO data";
    /* RO data: the pattern's, named lazily, its own ivars (above), sized as the metadata. */
    const uintptr_t *r = (const void *)ro, *mr = (const void *)meta_ro;
    if ((uint32_t)r[RO_FLAGS] != (uint32_t)TEMPLATE(ro_at, RO_FLAGS) || (r[RO_FLAGS] & 1))
        return "class RO flags differ from its pattern";
    /* Whole words: instanceStart and instance size as completion wrote them,
     * the reserved half as the pattern has it. */
    if ((r[RO_FLAGS] >> 32) != start) return "class RO instance start differs from Swift's completion";
    if ((uint32_t)r[RO_SIZE] != size || (r[RO_SIZE] >> 32) != (TEMPLATE(ro_at, RO_SIZE) >> 32))
        return "class RO instance size differs from Swift's completion";
    if (r[RO_LAYOUT] || r[RO_NAME] || (!l.fields && r[RO_IVARS]) || r[RO_WEAK]) return "class RO data has a name, layout or ivars";
    if (mr[RO_FLAGS] != TEMPLATE(meta_ro_at, RO_FLAGS) || mr[RO_SIZE] != TEMPLATE(meta_ro_at, RO_SIZE) ||
        !(mr[RO_FLAGS] & 1)) return "metaclass RO data differs from its pattern";
    if (mr[RO_LAYOUT] != metadata) return "metaclass RO data does not name its class";
    if (mr[RO_NAME] || mr[RO_IVARS] || mr[RO_WEAK]) return "metaclass RO data has a name or ivars";
    static const unsigned lists[] = {RO_METHODS, RO_PROTOCOLS, RO_PROPERTIES};
    for (unsigned k = 0; k < 3; k++)
        if (r[lists[k]] != TEMPLATE(ro_at, lists[k]) || mr[lists[k]] != TEMPLATE(meta_ro_at, lists[k]))
            return "RO method, protocol or property list differs from its pattern";
    /* Nothing else in the extra data. */
    for (unsigned w = 0; w < extra_at; w++) if (((const uintptr_t *)extra)[w]) return "class extra data word is set";
    for (unsigned w = extra_at; w < extra_end; w++) {
        bool owned = (w >= meta_at && w < meta_at + OBJC_WORDS) || (w >= ro_at && w < ro_at + RO_WORDS) ||
                     (w >= meta_ro_at && w < meta_ro_at + RO_WORDS);
        if (!owned && ((const uintptr_t *)extra)[w] != TEMPLATE(w, 0)) return "class extra data differs from its pattern";
    }
#undef TEMPLATE
    return NULL;
}

const char *hao_swmd_class_register(uintptr_t metadata)
{
    /* The image info Swift passes (SwiftObject.mm): no flags are read. */
    static const struct { uint32_t version, flags; } info = {0, 0};
    Class cls = (Class)(void *)metadata;
    if (!metadata) return "no class record";
    Class registered = objc_readClassPair(cls, (const struct objc_image_info *)(const void *)&info);
    if (registered != cls) return "the Objective-C runtime refused the class";
    /* Completion's one effect outside the metadata: the global offset variable
     * of each field whose offset no argument changes (checked above). */
    uintptr_t descriptor = word(metadata + 64);
    uint32_t fields = u32(descriptor + 36), vector = u32(descriptor + 40);
    uintptr_t pattern = relative(descriptor + 48), extra = relative(pattern + 32);
    uintptr_t list = fields ? word(extra + 8u * (u16(pattern + 24) - u16(pattern + 36)) + 8 * RO_IVARS) : 0;
    for (uint32_t i = 0; i < fields; i++) {
        uintptr_t *global = (uintptr_t *)word(list + 8 + 8u * IVAR_WORDS * i), offset = word(metadata + 8u * (vector + i));
        if (global && __atomic_load_n(global, __ATOMIC_RELAXED) != offset) __atomic_store_n(global, offset, __ATOMIC_RELAXED);
    }
    return NULL;
}
