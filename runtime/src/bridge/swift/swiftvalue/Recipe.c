/* Bounded representation policy, operating on trusted initialized native
 * metadata supplied by the admitted callback or fixture. No arbitrary memory probing.
 * ABI: Metadata.h, ValueWitnessTable.h, ReflectionMirror.cpp, Reflection.h.
 * The selected XI field is the first with maximum XI count. An Array's
 * buffer word supplies only empty encodings here: its elements stay opaque. */
#include "Recipe.h"
#include "Common.h"
#include "Enum.h"
#include "Facts.h"
#include "hao/macho.h"
#include "hao/runtime.h"
#include "hao/aot.h"
#include "hao/gmap.h"
#include <dlfcn.h>
#include <pthread.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdlib.h>
#include <stdio.h>
#include <string.h>
#ifdef HAO_VALUE_PROFILE
#include <mach/mach_time.h>
#endif
#ifdef HAO_SWIFT_VALUE_RUNTIME
#include "hao/runtime.h"
#include "hao/dlsym_once.h"
#endif

#define SWIFT __attribute__((swiftcall))
typedef struct {
    void *functions[8];
    uint64_t size, stride;
    uint32_t flags, extra;
} witnesses;
typedef struct {
    const char *name;
    void (*free_name)(const char *);
    bool strong, var;
} field_info;
typedef uintptr_t SWIFT kind_fn(const void *);
typedef intptr_t SWIFT count_fn(const void *);
typedef intptr_t SWIFT offset_fn(const void *, intptr_t);
typedef const void *SWIFT field_fn(const void *, intptr_t, field_info *);
typedef unsigned SWIFT enum_tag_fn(const void *, const void *);
typedef void SWIFT inject_tag_fn(void *, unsigned, const void *);
typedef void SWIFT store_tag_fn(void *, unsigned, unsigned, const void *);
typedef struct {
    kind_fn *kind;
    count_fn *count;
    offset_fn *offset;
    field_fn *field;
    const void *array, *optional, *string;
    const void *unresolved;
    int existentials;   /* admit existential and Swift class payloads (guest calls of native witnesses only) */
    int (*known_layout)(const void *type);   /* if set: a struct (other than Array and String) whose layout
                                                it rejects ends the XI path (collect_inline_patches) */
    unsigned surveyed;  /* survey mode: refusing types printed (or, quiet, counted) so far (collect) */
    int survey;         /* 1 survey mode, 2 the same without printing (collect_partial_patches), 3 the same
                           listing the refusing types (collect_audit_patches) */
    unsigned passes;    /* HAO_SV_PASS_* classes by which the walk left parts of the value as found */
    unsigned boxed;     /* collect: existential payloads the walk is inside */
    unsigned opaque;    /* collect: native opaque types (native_opaque) the walk is inside */
    const void *chain[HAO_SV_AUDIT_CHAIN];   /* collect: the types from the root down to the current one */
    audit_entry *audit; /* survey mode 3: the innermost refusing types, at most naudit_max (collect_audit_patches) */
    unsigned naudit, naudit_max;
    /* Exact identities of the standard types selected() plans (nominals()): */
    const void *set, *dictionary;               /* nominal descriptors $sShMn, $sSDMn */
    const void *native_box, *unknown_box;       /* class reference witness tables $sBoWV, $sBOWV */
    const void *metatype_box;                   /* thick metatype witness table $sBomWV */
    const void *single[5];                      /* one-XI pointer nominals */
    int source;         /* HAO_SV_SOURCE_GUEST / _NATIVE: who wrote the value's bytes; 0 unknown or mixed */
    unsigned looking;   /* collect_inner: the partial walk is inside a type refused for fields not known */
    unsigned unknown;   /* collect_inner: types it refused there for their own fields not known */
    unsigned nest;      /* collect: collect_inner frames on the native stack */
    int noprune;        /* collect: walk settled types too (the differential check, collect_patches) */
    uint64_t gen;       /* collect_patches: the facts generation the walk began in (0: ask walk_memo_generation) */
#ifdef HAO_VALUE_PROFILE
    uint64_t profile[7]; /* collect, flat use, flat leaves, flat builds, fallback, inner, missing fields */
    const void *profile_missing;
    int profiling;
#endif
} reflection;
#ifdef HAO_VALUE_PROFILE
#define VP(r, i, n) do { if ((r)->profiling) (r)->profile[i] += (uint64_t)(n); } while (0)
enum { VP_CAP = 4096 };
typedef struct {
    const void *type, *missing;
    unsigned mode;
    uint64_t calls, ticks, patched, refused, metrics[7];
} value_profile_row;
static value_profile_row value_profile[VP_CAP];
static pthread_mutex_t value_profile_lock = PTHREAD_MUTEX_INITIALIZER;
static uint64_t value_profile_dropped;

/* Per-root inclusive walk time; nested native/guest callbacks can overlap.
 * No values are retained. Names are resolved only after a snapshot detaches
 * the counters. This deliberately adds overhead: never use it for frame
 * acceptance. The normal build contains none of this instrumentation. */
static void value_profile_note(const reflection *r, const void *type, uint64_t start, int result)
{
    if (!r->profiling || !type) return;
    uint64_t ticks = mach_absolute_time() - start;
    unsigned mode = (unsigned)r->existentials | (unsigned)r->source << 1 |
                    (unsigned)r->survey << 8 | (r->known_layout != NULL ? 1u << 16 : 0) |
                    (pthread_main_np() ? 1u << 17 : 0);
    unsigned at = (unsigned)(((uintptr_t)type >> 3) ^ mode) & (VP_CAP - 1);
    hao_crit_enter(); pthread_mutex_lock(&value_profile_lock);
    for (unsigned n = 0; n < VP_CAP; ++n, at = (at + 1) & (VP_CAP - 1)) {
        value_profile_row *p = &value_profile[at];
        if (p->type && (p->type != type || p->mode != mode)) continue;
        p->type = type; p->mode = mode;
        p->calls++; p->ticks += ticks;
        p->patched += result > 0; p->refused += result < 0;
        for (unsigned i = 0; i < 7; ++i) p->metrics[i] += r->profile[i];
        if (r->profile_missing) p->missing = r->profile_missing;
        pthread_mutex_unlock(&value_profile_lock); hao_crit_leave();
        return;
    }
    value_profile_dropped++;
    pthread_mutex_unlock(&value_profile_lock); hao_crit_leave();
}

void hao_sv_profile_report(FILE *f)
{
    value_profile_row *rows = malloc(sizeof value_profile);
    if (!rows) { fprintf(f,"hao-value-profile: snapshot allocation failed\n"); return; }
    hao_crit_enter(); pthread_mutex_lock(&value_profile_lock);
    memcpy(rows,value_profile,sizeof value_profile);
    memset(value_profile,0,sizeof value_profile);
    uint64_t dropped = value_profile_dropped;
    value_profile_dropped = 0;
    pthread_mutex_unlock(&value_profile_lock); hao_crit_leave();
    mach_timebase_info_data_t tb;
    mach_timebase_info(&tb);
    typedef struct { const char *text; uintptr_t length; } vp_name;
    typedef vp_name SWIFT name_fn(const void *, bool);
    name_fn *name = HAO_DLSYM("swift_getTypeName");
    fprintf(f,"hao-value-profile: dropped=%llu columns=mode,calls,ms,patched,refused,collect,flat,leaves,builds,fallback,inner,missing-fields,type,last-missing-type\n",
            (unsigned long long)dropped);
    for (unsigned n = 0; n < VP_CAP; ++n) {
        const value_profile_row *p = &rows[n];
        if (!p->calls) continue;
        vp_name t = name ? name(p->type,true) : (vp_name){"?",1};
        vp_name m = name && p->missing ? name(p->missing,true) : (vp_name){"-",1};
        fprintf(f,"hao-value-profile:\t%u\t%llu\t%.6f\t%llu\t%llu",p->mode,
                (unsigned long long)p->calls,(double)p->ticks * tb.numer / tb.denom / 1e6,
                (unsigned long long)p->patched,(unsigned long long)p->refused);
        for (unsigned i = 0; i < 7; ++i) fprintf(f,"\t%llu",(unsigned long long)p->metrics[i]);
        fprintf(f,"\t%.*s\t%.*s\n",(int)(t.length > 8000 ? 8000 : t.length),t.text,
                (int)(m.length > 8000 ? 8000 : m.length),m.text);
    }
    free(rows);
}
#else
#define VP(r, i, n) ((void)0)
#endif
static void nominals(reflection *r)
{
    r->set = HAO_DLSYM("$sShMn");
    r->dictionary = HAO_DLSYM("$sSDMn");
    r->native_box = HAO_DLSYM("$sBoWV");
    r->unknown_box = HAO_DLSYM("$sBOWV");
    r->metatype_box = HAO_DLSYM("$sBomWV");
    r->single[0] = HAO_DLSYM("$sSVMn");                       /* UnsafeRawPointer */
    r->single[1] = HAO_DLSYM("$sSvMn");                       /* UnsafeMutableRawPointer */
    r->single[2] = HAO_DLSYM("$ss13OpaquePointerVMn");
    r->single[3] = HAO_DLSYM("$sSOMn");                       /* ObjectIdentifier */
    r->single[4] = HAO_DLSYM("$s10ObjectiveC8SelectorVMn");   /* NULL until ObjectiveC is loaded */
}
static int guest_laid_listed(const void *type);
static int extended_existential(const void *type, int *class_bound, unsigned *tables);
static int guest_witnessed(reflection *r, const void *type);
static int holds_archdiff(reflection *r, const void *type, unsigned depth);
/* A refusal the walk knows to be right, not a missing rule (Recipe.h
 * HAO_SV_KNOWN_WRONG): a value native code would misread or that is no value
 * of its type, a REFUSE row, a nil past the patch capacity. */
#define WRONG(r) ((r)->passes |= HAO_SV_KNOWN_WRONG, 0)
static int scalar_only(reflection *r, const void *type, unsigned depth);
static int selected(reflection *r, const void *type, empty_plan *out, unsigned depth);
static int function_xi_word(reflection *r, const void *type, uint64_t *offset);
static int byte_value_xi(reflection *r, const void *type, uint64_t *offset, unsigned *first, uint32_t *xi);
static int guest_tag_witnesses(reflection *r, const void *g);
static int native_tag_witnesses(reflection *r, const void *payload);
static int native_empty_case(const void *payload, uint64_t offset, unsigned empty, uint64_t word);

static const witnesses *vwt(const void *type)
{
    return ((const witnesses *const *)type)[-1];
}

/* The number of a struct's or tuple's fields reflection reports, or -1:
 * more than HAO_SV_FIELD_LIMIT, or none for a value that has bytes (a struct compiled
 * without reflection metadata reports none: its fields are not known, which
 * is not the same as having none). A Clang-imported record reflection shows
 * no field of (common_c_record: a C union) has none to walk: its bytes are
 * C data. */
static intptr_t known_fields(reflection *r, const void *type)
{
    intptr_t count = r->count(type);
    if (count < 0 || count > HAO_SV_FIELD_LIMIT || (!count && vwt(type)->size && !common_c_record(type))) {
        VP(r,6,1);
#ifdef HAO_VALUE_PROFILE
        if (r->profiling) r->profile_missing = type;
#endif
        return -1;
    }
    return count;
}

/* Materialize a fresh empty case using the receiving type's own witness.
 * GenEnum.cpp emitStoreTag and the runtime single-payload injection use tag1
 * for Optional.none. No payload exists for this case: storage is uninitialized
 * and no reference ownership is created. Unlike querying foreign source bits,
 * this never passes an invalid receiving-domain value to getEnumTag.
 * Called only on a receiver_bits memo miss: noinline keeps its scratch
 * allocation out of the per-value callers (tools/hotpath-allow.txt). */
__attribute__((noinline)) static int receiver_empty_bits(const void *type, const empty_plan *plan, uint64_t *bits)
{
    if (plan->consumed == 1) { *bits = 0; return 1; }
    const witnesses *v = vwt(type);
    enum_tag_fn *tag = ((enum_tag_fn *const *)v)[11];
    inject_tag_fn *inject = ((inject_tag_fn *const *)v)[13];
    if (!tag || !inject || v->stride < v->size || v->stride > 8192) return 0;
    size_t alignment = (v->flags & 255) + 1;
    if (alignment < sizeof(void *)) alignment = sizeof(void *);
    void *scratch = NULL;
    if (posix_memalign(&scratch,alignment,(size_t)v->stride)) return 0;
    memset(scratch,0xa5,(size_t)v->stride);
    inject(scratch,1,type);
    uint64_t word; memcpy(&word,(const char *)scratch + plan->offset,8);
    int ok = (word == 1 || word == 2) && tag(scratch,type) == 1;
    free(scratch); /* A nil value owns no payload to destroy. */
    if (ok) *bits = word;
    return ok;
}

/* An existential metatype with witness tables (`any P.Type`, `(any P &
 * Q).Type`): Metadata.h TargetExistentialMetatypeMetadata is the kind, the
 * instance type, then ExistentialTypeFlags (witness tables in bits 0-23,
 * special protocol in 24-29). Its value is the dynamic type's metadata
 * pointer word and then one witness table pointer per table
 * (ExistentialMetatypeValueWitnesses<N>), POD, 8 * (1 + N) bytes. Its extra
 * inhabitants are the metadata word's, those of a thick metatype ($sBomWV,
 * planned below): XI0 0, XI k k on arm64 and 2k on x86_64, the table words
 * untouched; measured for `(any P.Type)??`, `(any P.Type)???` and a struct
 * whose most-inhabited field is `any P.Type`, in native programs of both
 * (tests/host/swiftlayout.swift section M). The words are pointers to
 * metadata and witness tables, immutable data both runtimes read alike. The
 * table count, or 0 for any other layout (the tableless one is $sBomWV's). */
static unsigned existential_metatype_tables(const void *type)
{
    const witnesses *v = vwt(type);
    uint32_t flags; memcpy(&flags,(const char *)type + 16,4);
    unsigned tables = flags & 0xffffff;
    if (!tables || tables > 64 || (flags & 0x3f000000u) || v->size != 8 * (1 + (uint64_t)tables) ||
        v->stride != v->size || (v->flags & 255) != 7 || (v->flags & 0x00310000) || v->extra != 0x7fffffff) return 0;
    return tables;
}

/* This follows only the selected XI path. It does not certify compatibility
 * of any live payload and must not be used to copy one. The path is followed
 * iteratively, as deep as it goes (Common.h caps): each Optional level
 * consumes one inhabitant of the level below (at most two in all), each
 * struct or tuple level selects its first most-inhabited field, and a leaf
 * rule (selected_leaf) says where its own inhabitants lie. A field lies
 * inside its parent, so the word lies inside every level once it lies
 * inside the innermost struct or tuple. */
static int selected_leaf(reflection *r, const void *type, uintptr_t kind, empty_plan *out);
static int selected_walk(reflection *r, const void *type, empty_plan *out, unsigned depth)
{
    uint64_t top = 0, offset = 0, last_size = 0, last_at = 0;
    unsigned consumed = 0;
    int structs = 0;
    for (;; ++depth) {
        if (depth > HAO_SV_DEPTH_LIMIT || guest_laid_listed(type)) return 0;   /* declared differently on arm64 */
        uintptr_t kind = r->kind(type);
        if (kind != 0x200 && kind != 0x202 && kind != 0x301 && kind != 0x305 && kind != 0x303 && kind != 0 &&
            kind != 0x304 && kind != 0x306 && kind != 0x307) return 0;
        const void *const *m = type;
        const witnesses *v = vwt(type);
        if (v->size < 8 || v->size > HAO_SV_AGGREGATE_LIMIT) return 0;
        if (!top) top = v->size;
        empty_plan leaf;
        int found = selected_leaf(r, type, kind, &leaf);
        if (!found) return 0;
        if (found > 0) {
            if (structs && (leaf.offset > last_size - 8 || last_at > last_size - 8 - leaf.offset)) return 0;
            *out = (empty_plan){top, offset + leaf.offset, consumed};
            return 1;
        }
        if (kind == 0x202) {
            if (m[1] != r->optional) return 0;
            const witnesses *payload = vwt(m[2]);
            if (!payload->extra || payload->extra - 1 != v->extra || payload->size != v->size || ++consumed > 2) return 0;
            type = m[2];
            continue;
        }
        if (r->known_layout && !r->known_layout(type)) return 0;
        intptr_t count = r->count(type);
        if (count < 1 || count > HAO_SV_FIELD_LIMIT) return 0;
        const void *best = NULL;
        uint32_t extra = 0;
        uint64_t at = 0;
        for (intptr_t i = 0; i < count; ++i) {
            field_info info = {0};
            const void *child = r->field(type, i, &info);
            intptr_t o = r->offset(type, i);
            if (info.free_name) info.free_name(info.name);
            if (!child || o < 0) return 0;
            const witnesses *cv = vwt(child);
            if ((uint64_t)o > v->size || cv->size > v->size - (uint64_t)o) return 0;
            if (cv->extra > extra) { best = child; extra = cv->extra; at = (uint64_t)o; }
        }
        if (!best || extra != v->extra) return 0;
        structs = 1; last_size = v->size; last_at = at;
        offset += at;
        type = best;
    }
}
/* A leaf of the selected path: 1 with its own plan (its size, the word's
 * offset, nothing consumed), 0 refused, -1 an Optional or a struct or tuple,
 * followed by selected. */
static int selected_leaf(reflection *r, const void *type, uintptr_t kind, empty_plan *out)
{
    const void *const *m = type;
    const witnesses *v = vwt(type);
    /* Existentials, Swift class references and metatypes, on every path
     * (published values too, since the nil probes of 26B131 applications;
     * before, only guest calls of native value witnesses). Only their own
     * word is planned: a present existential's contents and an object's
     * fields are not walked. Metadata.h
     * TargetExistentialTypeMetadata: after the kind a flags word (witness
     * tables in bits 0-23, special protocol in 24-29, superclass bit 30,
     * bit 31 set when not class-bound). The opaque container is three buffer
     * words, the type metadata word, the tables; the class-bound one the
     * object word, then the tables. That metadata or object word carries the
     * extra inhabitants: 0 first, then 1 on arm64 and 2 on x86_64, measured
     * for `(any P)??`, `(any Q: AnyObject)??` and `AnyObject??` in native
     * programs of both. The Error box (special protocol 1) and any other
     * special representation stay out. */
    /* A Swift class reference (MetadataKind::Class, its value witness table
     * Builtin.NativeObject's, or Builtin.UnknownObject's for a class with ObjC
     * ancestry such as NSKeyValueObservation): the same inhabitants, measured
     * for `C??` (1 arm64, 2 x86_64) and the XIs of both kinds (k, 2k). */
    if (kind == 0) {
        if (!v || (v != r->native_box && v != r->unknown_box) ||
            v->size != 8 || v->stride != 8 || (v->flags & 255) != 7 || v->extra < 2) return 0;
        *out = (empty_plan){8, 0, 0};
        return 1;
    }
    /* A thick metatype, concrete (`C.Type`) or existential (`Any.Type`,
     * `AnyObject.Type`): one metadata pointer word, value witness table the
     * Builtin metatype's ($sBomWV); XI0 0, XI k k on arm64 and 2k on x86_64,
     * measured for all three. */
    if (kind == 0x304 || kind == 0x306) {
        if (kind == 0x306 && existential_metatype_tables(type)) {
            *out = (empty_plan){v->size, 0, 0};
            return 1;
        }
        if (!v || v != r->metatype_box || v->size != 8 || v->stride != 8 || v->extra != 0x7fffffff) return 0;
        *out = (empty_plan){8, 0, 0};
        return 1;
    }
    /* An extended existential (`any P<A>`) of the opaque or class-bound
     * layout (extended_existential): the same words carry the same
     * inhabitants, measured for `(any P<Int>)??`, `(any P<Int>)???` and the
     * class-bound `(any Q<Int>)??` in native programs of both (0, then 1, 2
     * on arm64 and 2, 4 on x86_64). */
    if (kind == 0x307) {
        int class_bound;
        unsigned tables;
        if (!extended_existential(type, &class_bound, &tables)) return 0;
        *out = (empty_plan){v->size, class_bound ? 0 : 24, 0};
        return 1;
    }
    if (kind == 0x303) {
        uint32_t flags; memcpy(&flags, (const char *)type + 8, 4);
        uint64_t tables = flags & 0xffffff, offset = (flags & 0x80000000u) ? 24 : 0;
        if ((flags & 0x3f000000u) || (offset && (flags & 0x40000000u)) || tables > 64 ||
            v->size != 8 * ((offset ? 4 : 1) + tables) || v->stride != v->size ||
            (v->flags & 255) != 7 || v->extra < 2) return 0;
        *out = (empty_plan){v->size, offset, 0};
        return 1;
    }
    /* ObjCRetainableBox consumes null first, then ARM1/Intel2. Its exact
     * runtime witness identity distinguishes it from raw pointers, weak
     * references and class-bound existentials. Two consumed XIs remain the
     * bound: later empty encodings overlap and need explicit source domains. */
    if (kind == 0x305) {
        if (!common_objc_reference_type(type)) return 0;
        *out = (empty_plan){8, 0, 0};
        return 1;
    }
    /* Darwin64 String is frozen (_StringObject: count/flags then
     * Builtin.BridgeObject). Its XI0 is a zero second word; XI1 is 1 on
     * ARM and 2 on x86. Exact standard-library identity supplies this
     * contract, never a matching arbitrary pair of integers. */
    if (type == r->string && kind == 0x200) {
        if (v->size != 16 || v->stride != 16 || v->extra != 0x7fffffff ||
            (v->flags & 255) != 7 || (v->flags & 0x01900000)) return 0;
        *out = (empty_plan){16, 8, 0};
        return 1;
    }
    /* Set and Dictionary: one storage word, like Array's buffer word (size
     * 8, flags 0x10007, xi 0x7fffffff; XI0 0, XI k k on arm64 and 2k on
     * x86_64, measured for Set<String> and Dictionary<String, Int>). Only
     * the empty encodings are planned; a live one is not walked. */
    if (kind == 0x200 && m[1] && (m[1] == r->set || m[1] == r->dictionary)) {
        if (v->size != 8 || v->stride != 8 || v->extra != 0x7fffffff || (v->flags & 255) != 7) return 0;
        *out = (empty_plan){8, 0, 0};
        return 1;
    }
    /* Pointers with a single extra inhabitant, the zero word, identical on
     * both: UnsafeRawPointer, UnsafeMutableRawPointer, OpaquePointer,
     * ObjectIdentifier and Selector (size 8, xi 1, XI0 0, measured). Only
     * the first Optional: the next one has no inhabitant left and adds a tag
     * byte (the Optional branch below finds none). */
    if (kind == 0x200 && m[1]) {
        for (unsigned k = 0; k < sizeof r->single / sizeof *r->single; ++k)
            if (r->single[k] && m[1] == r->single[k]) {
                if (v->size != 8 || v->stride != 8 || v->extra != 1 || (v->flags & 255) != 7) return 0;
                *out = (empty_plan){8, 0, 0};
                return 1;
            }
    }
    if (kind == 0x200 && m[1] == r->array) {
        /* The buffer word's inhabitants do not depend on the Element:
         * measured in native arm64 and x86_64 programs for struct, enum,
         * Swift class, AnyObject, NSObject and Any Elements (size 8, flags
         * 0x10007, xi 0x7fffffff; XI0 0, XI k k on arm64 and 2k on x86_64).
         * This plans the empty encodings only. A live Array is not walked
         * (collect stops at its buffer word): nothing here certifies the
         * representation of its elements, which may be ObjC-bridged. */
        if (v->size != 8 || v->stride != 8 || v->extra != 0x7fffffff || (v->flags & 255) != 7) return 0;
        *out = (empty_plan){8, 0, 0};
        return 1;
    }
    return -1;   /* an Optional, a struct or a tuple */
}

static int discover(const void *type, empty_plan *out, int existentials)
{
    reflection r = {
        HAO_DLSYM("swift_getMetadataKind"),
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"), HAO_DLSYM("$sSSN"), NULL, existentials,
    };
    nominals(&r);
    if (!type || !r.kind || !r.count || !r.offset || !r.field || !r.array || !r.optional ||
        r.kind(type) != 0x202) return 0;
    empty_plan result;
    if (!selected(&r, type, &result, 0) || !result.consumed) return 0;
    *out = result;
    return 1;
}

int discover_empty_plan(const void *type, empty_plan *out) { return discover(type, out, 0); }
int discover_witness_plan(const void *type, empty_plan *out) { return discover(type, out, 1); }

int initialize_empty(void *destination, const void *source, const void *type, int arm)
{
    empty_plan plan;
    if (!discover_empty_plan(type, &plan)) return 0;
    uintptr_t d = (uintptr_t)destination, s = (uintptr_t)source;
    if (!d || !s || (d >= s ? d - s : s - d) < plan.size) return 0;
    uint64_t word;
    memcpy(&word, (const char *)source + plan.offset, 8);
    /* Complete outer Optional only. With two consumed XIs, 0 is an inner
     * nil with a live outer payload; this adapter must decline it. */
    if (plan.consumed == 1 ? word != 0 : (word != 1 && word != 2)) return 0;
    memset(destination, 0, plan.size);
    word = (plan.consumed - 1) * (arm ? 1u : 2u);
    memcpy((char *)destination + plan.offset, &word, 8);
    return 1;
}

/* A function value other than a block, under any number of Optionals
 * (Metadata.h TargetFunctionTypeMetadata: convention in flags bits 16-23,
 * Swift 0, block 1, thin 2, C 3). Measured in native arm64 and x86_64
 * programs: a Swift closure is a code word and a context word (16 bytes), a
 * thin or C function one code word, xi 0x7fffffff, and XI k is the code word
 * k on both, context untouched; each Optional consumes the next. So no nil in
 * such a value differs and nothing in it is patched; the context and its
 * captures are a separate heap object. A block is an ObjC reference: its XI k
 * is k on arm64 and 2k on x86_64, and it stays with the reference rules. */
static int function_value(reflection *r, const void *type)
{
    uint64_t size = vwt(type)->size;
    for (unsigned depth = 0; depth <= HAO_SV_DEPTH_LIMIT; ++depth) {
        const void *const *m = type;
        const witnesses *v = vwt(type);
        uintptr_t kind = r->kind(type);
        if (v->size != size || (v->flags & 255) != 7) return 0;
        if (kind == 0x302) {
            uint64_t flags; memcpy(&flags,(const char *)type + 8,8);
            unsigned convention = (unsigned)(flags >> 16) & 0xff;
            if (convention == 1 || convention > 3) return 0;
            return v->extra == 0x7fffffff && v->stride == size &&
                   size == (convention ? 8u : 16u);
        }
        if (kind != 0x202 || m[1] != r->optional) return 0;
        type = m[2];
    }
    return 0;
}

/* The offset of the code word that supplies TYPE's extra inhabitants, when
 * they come from a function value: Optionals take their payload's, a struct
 * or tuple its first field with the most (each step checked against the
 * value witness tables), down to a function value that is not a block
 * (function_value). Those inhabitants are code words 0..0x7ffffffe on both
 * architectures, so an Optional over such a type has the same nil on both. */
static int function_xi_word_walk(reflection *r, const void *type, uint64_t *offset)
{
    uint64_t at = 0;
    for (unsigned depth = 0; depth <= HAO_SV_DEPTH_LIMIT; ++depth) {
        const void *const *m = type;
        const witnesses *v = vwt(type);
        uintptr_t kind = r->kind(type);
        if (!v->extra) return 0;
        if (kind == 0x302) {
            if (!function_value(r,type)) return 0;
            *offset = at;
            return 1;
        }
        if (kind == 0x202 && m[1] == r->optional) {
            if (vwt(m[2])->extra != v->extra + 1) return 0;
            type = m[2];
            continue;
        }
        if (kind != 0x200 && kind != 0x301) return 0;
        intptr_t count = r->count(type);
        if (count < 1 || count > HAO_SV_FIELD_LIMIT) return 0;
        const void *best = NULL;
        intptr_t best_at = -1;
        for (intptr_t i = 0; i < count; ++i) {
            field_info info = {0};
            const void *child = r->field(type,i,&info);
            intptr_t o = r->offset(type,i);
            if (info.free_name) info.free_name(info.name);
            if (!child || o < 0 || (uint64_t)o + vwt(child)->size > v->size) return 0;
            if (!best || vwt(child)->extra > vwt(best)->extra) { best = child; best_at = o; }
        }
        if (vwt(best)->extra != v->extra) return 0;
        at += (uint64_t)best_at;
        type = best;
    }
    return 0;
}

/* Answers about a type alone (no value) the walk asks for every value of it, kept per (metadata, facts
 * generation): each was a search of the type's fields through reflection on every guest call of a native
 * witness (MenuBarAgent 2026-12-02: most of the walk's time). Only the reflection functions every walk uses
 * (reflect_count_fn ...) are asked, so the answers depend on nothing else; a generation of 0 (an image
 * changing) or one that moved while answering keeps nothing. */
static hao_gmap carriers = HAO_GMAP_INIT(5, 3, 8, 18);   /* (metadata, generation, known layout) -> carrier, offset */
static hao_gmap scalars = HAO_GMAP_INIT(3, 2, 8, 18);    /* (metadata, generation) -> scalar_only */
static void reflect_remember(hao_gmap *m, const uint64_t *key, const uint64_t *value, unsigned n);
static const void *xi_carrier_walk(reflection *r, const void *type, int known, uint64_t *offset);
static int scalar_only_walk(reflection *r, const void *type, unsigned depth);
static const void *xi_carrier(reflection *r, const void *type, int known, uint64_t *offset)
{
    if (r->noprune) return xi_carrier_walk(r,type,known,offset);
    uint64_t gen = r->gen ? r->gen : walk_memo_generation();
    uint64_t key[3] = {(uint64_t)(uintptr_t)type, gen, known && r->known_layout ? (uint64_t)(uintptr_t)r->known_layout : 0};
    const uint64_t *e = gen ? hao_gmap_get(&carriers,key) : NULL;
    if (e) {
        if (e[3]) *offset = e[4];
        return (const void *)(uintptr_t)e[3];
    }
    uint64_t at = 0;
    const void *carrier = xi_carrier_walk(r,type,known,&at);
    if (carrier) *offset = at;
    uint64_t value[2] = {(uint64_t)(uintptr_t)carrier, at};
    if (gen && type && gen == walk_memo_generation()) reflect_remember(&carriers,key,value,2);
    return carrier;
}
static int scalar_only(reflection *r, const void *type, unsigned depth)
{
    if (depth || r->noprune) return scalar_only_walk(r,type,depth);
    uint64_t gen = r->gen ? r->gen : walk_memo_generation();
    uint64_t key[2] = {(uint64_t)(uintptr_t)type, gen};
    const uint64_t *e = gen ? hao_gmap_get(&scalars,key) : NULL;
    if (e) return (int)e[2];
    int ok = scalar_only_walk(r,type,0);
    uint64_t value = (uint64_t)ok;
    if (gen && type && gen == walk_memo_generation()) reflect_remember(&scalars,key,&value,1);
    return ok;
}

/* The same kept answers for the plans the walk's rules read a value by: where an Optional's nil lies
 * (selected), the code word of a function payload (function_xi_word), and a byte-valued payload's
 * inhabitants (byte_value_xi). Each searched the type's fields on every value. */
static hao_gmap selections = HAO_GMAP_INIT(7, 3, 8, 18);   /* (metadata, generation, known layout) -> ok, size, offset, consumed */
static hao_gmap fn_words = HAO_GMAP_INIT(4, 2, 8, 18);     /* (metadata, generation) -> ok, offset */
static hao_gmap byte_xis = HAO_GMAP_INIT(6, 2, 8, 18);     /* (metadata, generation) -> ok, offset, first, xi */
static int selected_walk(reflection *r, const void *type, empty_plan *out, unsigned depth);
static int function_xi_word_walk(reflection *r, const void *type, uint64_t *offset);
static int byte_value_xi_walk(reflection *r, const void *type, uint64_t *offset, unsigned *first, uint32_t *xi);
static int selected(reflection *r, const void *type, empty_plan *out, unsigned depth)
{
    if (depth || r->noprune) return selected_walk(r,type,out,depth);
    uint64_t gen = r->gen ? r->gen : walk_memo_generation();
    uint64_t key[3] = {(uint64_t)(uintptr_t)type, gen, (uint64_t)(uintptr_t)r->known_layout};
    const uint64_t *e = gen ? hao_gmap_get(&selections,key) : NULL;
    if (e) {
        if (e[3]) *out = (empty_plan){e[4], e[5], (uint32_t)e[6]};
        return (int)e[3];
    }
    empty_plan p = {0, 0, 0};
    int ok = selected_walk(r,type,&p,0);
    if (ok) *out = p;
    uint64_t value[4] = {(uint64_t)ok, p.size, p.offset, p.consumed};
    if (gen && type && gen == walk_memo_generation()) reflect_remember(&selections,key,value,4);
    return ok;
}
static int function_xi_word(reflection *r, const void *type, uint64_t *offset)
{
    if (r->noprune) return function_xi_word_walk(r,type,offset);
    uint64_t gen = r->gen ? r->gen : walk_memo_generation();
    uint64_t key[2] = {(uint64_t)(uintptr_t)type, gen};
    const uint64_t *e = gen ? hao_gmap_get(&fn_words,key) : NULL;
    if (e) { if (e[2]) *offset = e[3]; return (int)e[2]; }
    uint64_t at = 0;
    int ok = function_xi_word_walk(r,type,&at);
    if (ok) *offset = at;
    uint64_t value[2] = {(uint64_t)ok, at};
    if (gen && type && gen == walk_memo_generation()) reflect_remember(&fn_words,key,value,2);
    return ok;
}
static int byte_value_xi(reflection *r, const void *type, uint64_t *offset, unsigned *first, uint32_t *xi)
{
    if (r->noprune) return byte_value_xi_walk(r,type,offset,first,xi);
    uint64_t gen = r->gen ? r->gen : walk_memo_generation();
    uint64_t key[2] = {(uint64_t)(uintptr_t)type, gen};
    const uint64_t *e = gen ? hao_gmap_get(&byte_xis,key) : NULL;
    if (e) {
        if (e[2]) { *offset = e[3]; *first = (unsigned)e[4]; *xi = (uint32_t)e[5]; }
        return (int)e[2];
    }
    uint64_t at = 0;
    unsigned f = 0;
    uint32_t x = 0;
    int ok = byte_value_xi_walk(r,type,&at,&f,&x);
    if (ok) { *offset = at; *first = f; *xi = x; }
    uint64_t value[4] = {(uint64_t)ok, at, f, x};
    if (gen && type && gen == walk_memo_generation()) reflect_remember(&byte_xis,key,value,4);
    return ok;
}

/* The enum (kind 0x201) whose extra inhabitants TYPE's are: TYPE itself, or
 * through Optionals and the first field with the most inhabitants of a
 * struct or tuple (with KNOWN, a struct only where r->known_layout admits
 * it), each step checked against the value witness tables. *OFFSET is the
 * enum's offset in TYPE. */
static const void *xi_carrier_walk(reflection *r, const void *type, int known, uint64_t *offset)
{
    uint64_t at = 0;
    for (unsigned depth = 0; depth <= HAO_SV_DEPTH_LIMIT; ++depth) {
        const void *const *m = type;
        const witnesses *v = vwt(type);
        uintptr_t kind = r->kind(type);
        if (!v->extra) return NULL;
        if (kind == 0x201) { *offset = at; return type; }
        if (kind == 0x202 && m[1] == r->optional) {
            if (vwt(m[2])->extra != v->extra + 1) return NULL;
            type = m[2];
            continue;
        }
        if (kind != 0x200 && kind != 0x301) return NULL;
        if (known && kind == 0x200 && r->known_layout && !r->known_layout(type)) return NULL;
        intptr_t count = r->count(type);
        if (count < 1 || count > HAO_SV_FIELD_LIMIT) return NULL;
        const void *best = NULL;
        intptr_t best_at = -1;
        for (intptr_t i = 0; i < count; ++i) {
            field_info info = {0};
            const void *child = r->field(type,i,&info);
            intptr_t o = r->offset(type,i);
            if (info.free_name) info.free_name(info.name);
            if (!child || o < 0 || (uint64_t)o + vwt(child)->size > v->size) return NULL;
            if (!best || vwt(child)->extra > vwt(best)->extra) { best = child; best_at = o; }
        }
        if (vwt(best)->extra != v->extra) return NULL;
        at += (uint64_t)best_at;
        type = best;
    }
    return NULL;
}

/* The offset of the tag byte that supplies TYPE's extra inhabitants, when
 * they come from a multi-payload enum with one extra tag byte and no spare
 * bit (Enum.c tag_byte_layout), found by xi_carrier. The enum's inhabitants
 * are the byte's values 255, 254, ... on both architectures (measured for
 * IndexPath, whose storage is such an enum, and String / (String, String)
 * enums), so an Optional over such a type has the same nil on both. *XI is
 * the enum's inhabitant count. */
static int tag_byte_xi(reflection *r, const void *type, uint64_t *offset, uint32_t *xi)
{
    uint64_t at, tag_at;
    unsigned tags;
    const void *e = xi_carrier(r, type, 0, &at);
    if (!e || vwt(e)->extra > 255 || !tag_byte_layout(e, &tag_at, &tags)) return 0;
    *offset = at + tag_at;
    *xi = vwt(e)->extra;
    return 1;
}

/* The native spare-bit enum whose extra inhabitants TYPE's are, when the
 * mpenum table (row format 2) says they differ between arm64 and x86_64 and
 * gives both layouts' masks, found by xi_carrier (a struct only where
 * known_layout admits it). The row must apply (live XI count = its x86_64
 * one; a payload that is not loadable gives a tag byte instead) and use no
 * extra tag bits on either side. *OFFSET is the enum's offset in TYPE. */
typedef struct { const void *type; uint64_t offset; mpenum_row row; } xi_enum;
static int translated_xi_enum(reflection *r, const void *type, xi_enum *out)
{
    uint64_t at;
    mpenum_row row;
    const void *e = xi_carrier(r, type, 1, &at);
    if (!e) return 0;
    const witnesses *v = vwt(e);
    if (!mpenum_type(e, &row) || (row.flags & MPENUM_XI) || row.xi != v->extra ||
        row.x86_extra_bits || row.arm_extra_bits || !row.mask_bytes || !row.x86_mask || !row.arm_mask ||
        v->size < 8 || v->size > 8 * HAO_SV_SPARE_WORDS ||
        (uint64_t)row.mask_offset + row.mask_bytes > v->size) return 0;
    *out = (xi_enum){e, at, row};
    return 1;
}

/* XI K of E on both architectures (Enum.c spare_bit_xi over each row mask). */
static int xi_patterns(const xi_enum *e, uint32_t k, unsigned char *x86, unsigned char *arm, int *have_arm)
{
    uint64_t area = vwt(e->type)->size;
    unsigned char xm[8 * HAO_SV_SPARE_WORDS] = {0}, am[8 * HAO_SV_SPARE_WORDS] = {0};
    memcpy(xm + e->row.mask_offset, e->row.x86_mask, e->row.mask_bytes);
    memcpy(am + e->row.mask_offset, e->row.arm_mask, e->row.mask_bytes);
    if (!spare_bit_xi(xm, area, e->row.payload, e->row.empty, k, x86)) return 0;
    *have_arm = k < e->row.arm_xi && spare_bit_xi(am, area, e->row.payload, e->row.empty, k, arm);
    return 1;
}

int translated_nil_type(const void *type)
{
    reflection r = {
        HAO_DLSYM("swift_getMetadataKind"),
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"), HAO_DLSYM("$sSSN"), NULL, 1,
    };
    xi_enum e;
    if (!type || !r.kind || !r.count || !r.offset || !r.field || !r.optional || r.kind(type) != 0x202 ||
        ((const void *const *)type)[1] != r.optional) return 0;
    return translated_xi_enum(&r, ((const void *const *)type)[2], &e);
}

/* The extra-inhabitant count TYPE has in arm64 code compiled against it:
 * the count a native frozen type's layout gives on arm64 (its fields'
 * maximum, as Metadata.cpp performBasicLayout takes it), where it holds a
 * native spare-bit enum whose row gives arm64's count (Data: 12 against
 * x86_64's 252); the live count for everything else (a resilient native
 * type, whose count guest code reads from its metadata at run time; a guest
 * type, whose table guest code or this rule made). Through tuples and
 * Optionals (payload count - 1). *MOVED is set where a row changed a
 * count; a type without one keeps its live count, so a field reflection
 * does not list (a Builtin's in Bool) never changes it. 0 if not known. */
static int arm_xi(reflection *r, const void *type, unsigned depth, uint32_t *out, int *moved)
{
    /* Post-order on an explicit stack, as deep as the types go (Common.h caps).
     * A frame is an Optional (count -1) waiting for its payload's count, or a
     * tuple or frozen native struct taking its fields' counts in turn. */
    typedef struct { const void *type; unsigned depth; intptr_t next, count; uint32_t best; int any; } frame;
    frame local[32], *s = local;
    size_t n = 0, cap = 32, visited = 0;
    uint32_t res = 0;
    int mv = 0, ok = 1, have = 0;   /* HAVE: RES and MV are the counts of the type last finished */
    *out = vwt(type)->extra;
    *moved = 0;
    while (ok) {
        if (!have) {   /* enter TYPE at DEPTH */
            const witnesses *v = vwt(type);
            const void *const *m = type;
            uintptr_t kind = r->kind(type);
            bool native = (kind == 0x200 || kind == 0x201) && m[1] && !hao_image_for_addr((uint64_t)(uintptr_t)m[1]);
            int optional = kind == 0x202 && m[1] == r->optional;
            int aggregate = kind == 0x301 || (kind == 0x200 && native && native_frozen_type(type) && type != r->string &&
                                              m[1] != r->array);
            if (depth > HAO_SV_DEPTH_LIMIT || ++visited > HAO_SV_NODE_LIMIT) { ok = 0; break; }
            if (optional || aggregate) {
                intptr_t count = optional ? -1 : r->count(type);
                if (aggregate && (count < 0 || count > HAO_SV_FIELD_LIMIT)) { ok = 0; break; }
                if (n == cap) {
                    frame *t = s == local ? malloc(2 * cap * sizeof *t) : realloc(s, 2 * cap * sizeof *t);
                    if (!t) { ok = 0; break; }
                    if (s == local) memcpy(t, local, sizeof local);
                    s = t; cap *= 2;
                }
                s[n++] = (frame){type, depth, 0, count, 0, 0};
                if (optional) { type = m[2]; depth++; continue; }
            } else {
                res = v->extra;
                mv = 0;
                if (kind == 0x201 && native && depth) {     /* inside a frozen struct: its layout is compiled in */
                    mpenum_row row;
                    if (mpenum_type(type, &row) && row.xi == v->extra && !(row.flags & MPENUM_XI) &&
                        !row.x86_extra_bits && !row.arm_extra_bits && row.arm_xi != v->extra) {
                        res = row.arm_xi;
                        mv = 1;
                    }
                }
                have = 1;
            }
        }
        if (!n) break;   /* the type asked about is finished */
        frame *f = &s[n - 1];
        const witnesses *fv = vwt(f->type);
        if (f->count < 0) {   /* an Optional of the payload just finished */
            if (mv) {
                if (!res) { ok = 0; break; }   /* a tag byte on arm64, inhabitants on x86_64: another size */
                res -= 1;
            } else res = fv->extra;
            n--;
            continue;
        }
        if (have) { f->any |= mv; if (res > f->best) f->best = res; have = 0; }   /* a field finished */
        if (f->next < f->count) {
            field_info info = {0};
            const void *child = r->field(f->type, f->next++, &info);
            if (info.free_name) info.free_name(info.name);
            if (!child) { ok = 0; break; }
            type = child;
            depth = f->depth + 1;
            continue;
        }
        if (f->any) { res = f->best; mv = f->best != fv->extra; } else { res = fv->extra; mv = 0; }
        n--;
        have = 1;
    }
    if (s != local) free(s);
    if (!ok) return 0;
    *out = res;
    *moved = mv;
    return 1;
}

int arm_struct_xi(const void *const *fields, const uint8_t *tags, size_t n, uint32_t *out)
{
    reflection r = {
        HAO_DLSYM("swift_getMetadataKind"),
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"), HAO_DLSYM("$sSSN"), NULL, 0,
    };
    if (!r.kind || !r.count || !r.field || !r.optional || n > 4096) return 0;
    uint32_t best = 0;
    int any = 0;
    for (size_t i = 0; i < n; ++i) {
        uint32_t c;
        int mv;
        if (tags[i] || !fields[i] || !arm_xi(&r, fields[i], 0, &c, &mv)) return 0;
        any |= mv;
        if (c > best) best = c;
    }
    if (!any) return 0;
    *out = best;
    return 1;
}

/* The byte that supplies TYPE's extra inhabitants, when they come from a
 * one-byte carrier whose inhabitants are byte values: Bool (exact $sSbN:
 * Builtin.Int1 in a byte, values 0 and 1, inhabitants 2...255) or an enum
 * with no payload case and N cases in one byte (values 0..N-1, inhabitants
 * N...255). IRGen gives both their inhabitants as the first value past the
 * cases plus the index (GenEnum.cpp NoPayloadEnumImplStrategy,
 * getFixedExtraInhabitantValue; GenType.cpp for integers with unused bits),
 * a rule of bit widths only, so XI k is the same byte on arm64 and x86_64.
 * Found through Optionals (payload count - 1) and, in a struct or tuple, its
 * first field with the most inhabitants (Metadata.cpp performBasicLayout),
 * each step checked against the value witness tables. That choice is the
 * same in arm64 code only where every field's arm64 count (arm_xi: a
 * native frozen type holding a spare-bit enum whose table row gives another
 * arm64 count) keeps the same field first: else 0. *OFFSET is the byte's
 * offset in TYPE, *FIRST the carrier's first inhabitant value, *XI its
 * count. Measured: `Optional<ToolbarItemGroup<V>>`, whose inhabitants are
 * its trailing Bool's (nil the byte 2 on both; tests/host/swiftlayout.swift
 * section M). */
static int byte_value_xi_walk(reflection *r, const void *type, uint64_t *offset, unsigned *first, uint32_t *xi)
{
    const void *boolean = HAO_DLSYM("$sSbN");
    uint64_t at = 0;
    for (unsigned depth = 0; depth <= HAO_SV_DEPTH_LIMIT; ++depth) {
        const void *const *m = type;
        const witnesses *v = vwt(type);
        uintptr_t kind = r->kind(type);
        if (!v->extra) return 0;
        if ((boolean && type == boolean) || kind == 0x201) {
            unsigned cases;
            if (kind != 0x201) cases = 2;
            else if (m[1] && !(*(const uint32_t *)((const char *)m[1] + 20) & 0xffffff))
                cases = *(const uint32_t *)((const char *)m[1] + 24);   /* no payload case: N empty cases */
            else return 0;
            if (v->size != 1 || v->stride != 1 || (v->flags & 0x001100ff) || cases < 2 || cases > 255 ||
                v->extra != 256 - cases) return 0;
            *offset = at; *first = cases; *xi = v->extra;
            return 1;
        }
        if (kind == 0x202 && m[1] == r->optional) {
            if (vwt(m[2])->extra != v->extra + 1 || vwt(m[2])->size != v->size) return 0;
            type = m[2];
            continue;
        }
        if (kind != 0x200 && kind != 0x301) return 0;
        intptr_t count = r->count(type);
        if (count < 1 || count > HAO_SV_FIELD_LIMIT) return 0;
        const void *best = NULL;
        intptr_t best_at = -1, best_i = -1, arm_i = -1;
        uint32_t arm_best = 0;
        for (intptr_t i = 0; i < count; ++i) {
            field_info info = {0};
            const void *child = r->field(type,i,&info);
            intptr_t o = r->offset(type,i);
            if (info.free_name) info.free_name(info.name);
            uint32_t c;
            int moved;
            if (!child || o < 0 || (uint64_t)o + vwt(child)->size > v->size || !arm_xi(r,child,1,&c,&moved)) return 0;
            if (!best || vwt(child)->extra > vwt(best)->extra) { best = child; best_at = o; best_i = i; }
            if (arm_i < 0 || c > arm_best) { arm_best = c; arm_i = i; }
        }
        if (vwt(best)->extra != v->extra || arm_i != best_i) return 0;
        at += (uint64_t)best_at;
        type = best;
    }
    return 0;
}

/* A type declared differently on arm64 (Tables.h archdiff_type,
 * src/archdiff_gen.inc) whose bytes guest code lays out: one its module
 * froze (frozenstruct_gen.inc), whose layout is compiled into guest code.
 * A resilient listed type is held by guest code only through its native
 * witnesses, so its bytes are x86_64 throughout and its native layout is the
 * right one to walk; its row is ignored. (No listed type is defined in a
 * guest image: the rows are x86_64 images'.) */
static int guest_laid_listed(const void *type)
{
    return archdiff_type(type) && native_frozen_type(type);
}

/* A native struct its module positively did not freeze (Tables.h
 * native_resilient_type): guest code holds it only through native
 * witnesses, so nothing inline in it is guest-laid-out. A native enum, or a
 * struct of an image the table does not cover, has no such evidence. */
static int native_opaque(reflection *r, const void *type)
{
    uintptr_t kind = r->kind(type);
    const void *const *m = type;
    if (kind != 0x200 || !m[1] || type == r->string || m[1] == r->array ||
        hao_image_for_addr((uint64_t)(uintptr_t)m[1])) return 0;
    return native_resilient_type(type);
}

/* A nominal type with generic arguments (its context descriptor's generic flag). */
static int generic_nominal(const void *type)
{
    const char *desc = ((const char *const *)type)[1];
    uint32_t flags;
    if (!desc) return 1;
    memcpy(&flags,desc,4);
    return (flags & 0x80) != 0;
}

/* A native struct positively resilient (native_opaque) with no generic
 * argument, or an Optional (of any depth) of one. Guest code cannot lay out
 * such a value or name its extra inhabitants: it is made and read only by
 * native witnesses (the Optional's ask the payload's), so every byte of it,
 * nils included, is in the native encoding. Its fields are not reached by
 * guest-laid-out values either (no generic argument brings one in). */
static int native_owned_opaque(reflection *r, const void *type)
{
    for (unsigned depth = 0; depth <= HAO_SV_DEPTH_LIMIT; ++depth) {
        const void *const *m = type;
        if (r->kind(type) == 0x202 && m[1] == r->optional && m[2]) { type = m[2]; continue; }
        return native_opaque(r,type) && !generic_nominal(type);
    }
    return 0;
}

/* A type built of integers and floats only: Builtin integers and floats
 * (no extra inhabitants, or under 8 bytes: Builtin.Int1), and structs,
 * tuples, Optionals and enums (inline payloads) of them, POD throughout and
 * holding no type declared differently on arm64 (a relaid one admitted).
 * No reference, metatype, function or raw pointer: their inhabitants and
 * spare bits are the ones that differ by architecture (a metatype's XI k is
 * k on arm64 and 2k on x86_64). A scalar's inhabitants and spare bits are
 * the same on both, so the compiler and the runtime lay out every enum of
 * them alike, and a value is the same bytes on both whatever its case. */
static int scalar_only_walk(reflection *r, const void *type, unsigned depth)
{
    /* Every type of the tree below TYPE, on an explicit stack, as deep as the
     * types go (Common.h caps). */
    typedef struct { const void *type; unsigned depth; } item;
    item local[64], *s = local;
    size_t n = 0, cap = 64, visited = 0;
    const void *children[HAO_SV_FIELD_LIMIT > HAO_SV_MAX_ENUM_PAYLOADS ? HAO_SV_FIELD_LIMIT : HAO_SV_MAX_ENUM_PAYLOADS];
    int ok = 1;
    s[n++] = (item){type, depth};
    while (ok && n) {
        item it = s[--n];
        const witnesses *v = vwt(it.type);
        const void *const *m = it.type;
        intptr_t count = 0;
        if (it.depth > HAO_SV_DEPTH_LIMIT || ++visited > HAO_SV_NODE_LIMIT || (v->flags & 0x10000) ||
            v->size > HAO_SV_AGGREGATE_LIMIT) { ok = 0; break; }
        if (guest_laid_listed(it.type)) { ok = hao_swift_relaid_type(it.type) != 0; continue; }
        switch (r->kind(it.type)) {
        case 0x300: ok = !v->extra || v->size < 8; continue;
        case 0x202: if (!m[2]) ok = 0; else children[count++] = m[2]; break;
        case 0x200: case 0x301:
            count = known_fields(r,it.type);
            if (count < 0) { ok = 0; break; }
            for (intptr_t i = 0; ok && i < count; ++i) {
                field_info info = {0};
                children[i] = r->field(it.type,i,&info);
                if (info.free_name) info.free_name(info.name);
                if (!children[i]) ok = 0;
            }
            break;
        case 0x201: {
            int k = enum_inline_payloads(it.type,children);
            if (k < 0) ok = 0; else count = k;
            break;
        }
        default: ok = 0;
        }
        if (!ok) break;
        if (n + (size_t)count > cap) {
            size_t want = cap;
            while (n + (size_t)count > want) want *= 2;
            item *t = s == local ? malloc(want * sizeof *t) : realloc(s, want * sizeof *t);
            if (!t) { ok = 0; break; }
            if (s == local) memcpy(t, local, sizeof local);
            s = t; cap = want;
        }
        for (intptr_t i = count; i-- > 0;) s[n++] = (item){children[i], it.depth + 1};
    }
    if (s != local) free(s);
    return ok;
}

int xi_native_owned(const void *type)
{
    reflection r = {
        HAO_DLSYM("swift_getMetadataKind"),
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"), HAO_DLSYM("$sSSN"), NULL, 1,
    };
    if (!type || !r.kind || !r.count || !r.field || !r.optional) return 0;
    for (unsigned depth = 0; depth <= HAO_SV_DEPTH_LIMIT; ++depth) {
        const void *const *m = type;
        const witnesses *v = vwt(type);
        uintptr_t kind = r.kind(type);
        if (native_owned_opaque(&r,type)) return 1;
        if (kind == 0x202 && m[1] == r.optional && m[2]) { type = m[2]; continue; }
        if (kind != 0x200 && kind != 0x301) return 0;
        intptr_t count = known_fields(&r,type);
        const void *best = NULL;
        for (intptr_t i = 0; i < count; ++i) {
            field_info info = {0};
            const void *child = r.field(type,i,&info);
            if (info.free_name) info.free_name(info.name);
            if (!child) return 0;
            if (!best || vwt(child)->extra > vwt(best)->extra) best = child;
        }
        if (!best || vwt(best)->extra != v->extra) return 0;
        type = best;
    }
    return 0;
}

int guest_owned_type(const void *type)
{
    reflection r = {
        HAO_DLSYM("swift_getMetadataKind"),
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"), HAO_DLSYM("$sSSN"), NULL, 1,
    };
    if (!type || !r.kind || !r.optional) return 0;
    const void *const *m = type;
    if (guest_witnessed(&r,type)) return 1;
    return r.kind(type) == 0x202 && m[1] == r.optional && m[2] && vwt(type)->size == vwt(m[2])->size &&
           guest_tag_witnesses(&r,m[2]) && guest_witnessed(&r,m[2]);
}

/* A multi-payload enum the runtime lays out (enum_payloads: swift_initEnumMetadataMultiPayload, no spare
 * bit, the payload area then one extra tag byte; Enum.cpp, the same code in both runtimes): its tag byte is
 * the case index on both, and an empty case's index sits in the payload area the same way (runtime_tags).
 * Guest code that knows such an enum's layout statically was compiled against this runtime layout (IRGen
 * lays a generic enum's bound instances as the runtime does). So the enum's own bytes read alike to both
 * witness sets, and only its payloads can differ: settled, as a struct is, with the payload cases as the
 * type graph's children (the graph builder enumerates them); whole when every payload is settled whole.
 * SwiftUI's Environment<V>.Content (a V or a KeyPath) is one, inside most modifier views: it alone kept
 * whole view types unsettled, walked at every guest copy and destroy. 0: not such an enum. */
static int runtime_laid_enum(reflection *r, const void *type, int *whole)
{
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    uint64_t extent;
    int n = enum_payloads(type,payloads,&extent);
    if (n <= 0) return 0;
    *whole = 1;
    for (int i = 0; i < n; ++i) {
        int w = 0;
        if (!payloads[i]) return 0;
        /* Do not recursively settle an enum payload here. The graph builder
         * already visits these children on a bounded heap stack and keeps
         * their results. Eager recursion repeats their whole subgraphs and
         * bypasses that stack/depth bound. A previously completed current-
         * epoch graph node is the only whole shortcut for a nested enum. */
        if (r->kind(payloads[i]) == 0x201) {
            if (!hao_sv_type_settled(payloads[i],0)) *whole = 0;
        } else if (!settled_node(payloads[i],&w) || !w) *whole = 0;
    }
    return 1;
}

int settled_node(const void *type, int *whole)
{
    reflection r = {
        HAO_DLSYM("swift_getMetadataKind"),
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"), HAO_DLSYM("$sSSN"), NULL, 1,
    };
    nominals(&r);
    *whole = 0;
    if (!type || !r.kind || !r.count || !r.offset || !r.field || !r.array || !r.optional) return 0;
    const witnesses *v = vwt(type);
    const void *const *m = type;
    uintptr_t kind = r.kind(type);
#ifdef HAO_SWIFT_VALUE_RUNTIME
    /* A row of the walk's facts table (Facts.h) decides first, before any
     * rule below (a REFUSE row on a small POD too): SAME settles the whole
     * type; CONVERT, DYNAMIC and REFUSE need the value (fact_verdict). */
    walk_fact f;
    if (walk_fact_of(type,&f)) {
        if (f.verdict != WALK_FACT_SAME) return 0;
        *whole = 1;
        return 1;
    }
#endif
    /* A listed type is settled only where hao gave its native metadata the
     * arm64 layout and verified it (Swift.Float16: src/swift.c). */
    if (guest_laid_listed(type) && !hao_swift_relaid_type(type)) return 0;
    /* A POD of fewer than 8 bytes with no extra inhabitants holds no pointer
     * and no nil: its bytes mean the same to both. */
    if (v->size < 8 && !(v->flags & 0x10000) && !v->extra) { *whole = 1; return 1; }
    if (scalar_only(&r,type,0)) { *whole = 1; return 1; }
    /* The walk's own rules for these (collect): no pointer word in fewer than 8 bytes; a native type its
     * module did not freeze, with no generic argument, and Optionals of it, made and read by native code only. */
    if (v->size < 8 || native_owned_opaque(&r,type)) { *whole = 1; return 1; }
    switch (kind) {
    case 0x200: case 0x301: return known_fields(&r,type) >= 0;   /* by its fields, where they are known */
    case 0x202: {                       /* by its payload, once its own nil reads alike */
        const witnesses *payload = vwt(m[2]);
        empty_plan plan;
        uint64_t at;
        uint32_t xi;
        unsigned first;
        if (function_value(&r,type)) { *whole = 1; return 1; }
        if (m[1] != r.optional) return 0;
        return !payload->extra ||                                                   /* a trailing tag byte */
               (selected(&r,type,&plan,0) && plan.consumed == 1) ||               /* a zero word */
               (v->extra + 1 == payload->extra && tag_byte_xi(&r,m[2],&at,&xi) && xi >= payload->extra) ||
               (v->extra + 1 == payload->extra && function_xi_word(&r,m[2],&at)) ||
               (v->extra + 1 == payload->extra && v->size == payload->size &&                 /* a byte value */
                byte_value_xi(&r,m[2],&at,&first,&xi) && xi >= payload->extra);
    }
    case 0x302:
        if (function_value(&r,type)) { *whole = 1; return 1; }
        {
            uint64_t flags; memcpy(&flags,(const char *)type + 8,8);
            if (((flags >> 16) & 0xff) != 1 || v->size != 8) return 0;
        }
        *whole = 1;
        return 1;                       /* a block: an ObjC object */
    case 0: case 0x305: case 0x203: case 0x204: case 0x300: case 0x304: case 0x306:
        *whole = 1;                     /* objects of the shared native domain, metatypes, Builtins */
        return 1;
    case 0x201:                         /* a runtime-laid multi-payload enum: by its payloads */
        return runtime_laid_enum(&r,type,whole);
    default:                            /* other enums, existentials, anything else: by the value */
        return 0;
    }
}

/* Whether TYPE is, or holds inline where guest code lays it out, a listed
 * frozen type: through struct fields, tuple elements, Optional payloads and
 * an enum's inline payload cases, stopping at a native opaque type. Such a
 * type's size and so its enclosing layouts can differ too, also where the
 * walk does not descend (an inactive Optional payload, an enum's inactive
 * cases). The search is bounded at 16 levels and 64 fields a level; what
 * lies beyond is not searched. 1 one is held, 2 fields not known (nothing
 * shows it holds none), else 0. A result the depth bound cut short is not
 * remembered: the same type searched from nearer the top (each level of
 * the walk searches again from depth 0) is searched in full. */
static int archdiff_search(reflection *r, const void *type, unsigned depth, int *cut)
{
    /* A kept answer exists only for a type that passed every check below (all of them by the type alone):
     * asked first, it saves them, the listed-type table lookup among them. Within the depth bound only, as
     * past it the search is cut before the answer is looked at. */
    if (depth <= 16) {
        int kept = holds_archdiff_memo(type);
        if (kept >= 0) return kept;
    }
    if (guest_laid_listed(type)) return 1;
    uintptr_t kind = r->kind(type);
    const void *const *m = type;
    if ((kind != 0x200 && kind != 0x201 && kind != 0x202 && kind != 0x301) ||
        type == r->string || (kind == 0x200 && m[1] == r->array) || native_opaque(r, type)) return 0;
    if (depth > 16) { *cut = 1; return 0; }
    int memo = holds_archdiff_memo(type);
    if (memo >= 0) return memo;
    int listed = 0, c, below = 0;
    if (kind == 0x202) listed = archdiff_search(r, m[2], depth + 1, &below);
    else if (kind == 0x201) {
        const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
        int n = enum_inline_payloads(type, payloads);
        for (int i = 0; i < n && listed != 1; ++i) if ((c = archdiff_search(r, payloads[i], depth + 1, &below))) listed = c;
    } else {
        intptr_t count = known_fields(r, type);
        if (count < 0) listed = 2;   /* fields not known: nothing shows it holds none */
        for (intptr_t i = 0; i < count && listed != 1; ++i) {
            field_info info = {0};
            const void *child = r->field(type, i, &info);
            if (info.free_name) info.free_name(info.name);
            if (child && (c = archdiff_search(r, child, depth + 1, &below))) listed = c;
        }
    }
    if (below && listed != 1) *cut = 1;   /* 1 is final; 0 or 2 may change past the bound */
    else holds_archdiff_remember(type, listed);
    return listed;
}
static int holds_archdiff(reflection *r, const void *type, unsigned depth)
{
    int cut = 0;
    return archdiff_search(r, type, depth, &cut);
}

/* A Common.c leaf rule (common_leaf_value): each one is a layout measured
 * identical on both architectures, live references in it the shared native
 * domain's. */
static int leaf(reflection *r, const void *type, const void *value)
{
    if (!common_leaf_value(type,value)) return 0;
    r->passes |= HAO_SV_PASS_IDENTICAL;
    return 1;
}

/* A live value of a kind other than a struct, tuple, enum, Optional, String,
 * ObjC class wrapper, or (published) existential and Swift object, which the
 * rules above take. Each kind passed as found names its class; a kind with
 * no rule here has no certified representation and refuses the value
 * (Metadata.h MetadataKind). */
static int other_kind(reflection *r, const void *type, uintptr_t kind)
{
    const witnesses *v = vwt(type);
    switch (kind) {
    case 0x300:   /* Builtin: an integer, float or vector is the same bits on both; an object reference
                     belongs to the native runtime that retains and releases it */
        r->passes |= (v->flags & 0x10000) ? HAO_SV_PASS_OWNED : HAO_SV_PASS_IDENTICAL;
        return 1;
    case 0x304: case 0x306:   /* a metatype: a pointer to the native runtime's metadata, which guest code uses too */
        r->passes |= HAO_SV_PASS_IDENTICAL;
        return 1;
    case 0x203: case 0x204:   /* a CF or foreign reference: the native runtime's object, retained by it */
        r->passes |= HAO_SV_PASS_OWNED;
        return 1;
    case 0x302: {             /* a block (function_value took every other function): an ObjC object */
        uint64_t flags; memcpy(&flags,(const char *)type + 8,8);
        if (((flags >> 16) & 0xff) != 1 || v->size != 8) return 0;
        r->passes |= HAO_SV_PASS_OWNED;
        return 1;
    }
    case 0:                   /* a Swift object (guest call of a native witness): the shared native domain's */
        if (!r->existentials) return 0;
        r->passes |= HAO_SV_PASS_OWNED;
        return 1;
    default:                  /* extended existentials, fixed-size arrays, anything newer: no rule */
        return 0;
    }
}

/* An Optional whose nil is an extra inhabitant of a guest-defined struct or
 * enum G whose single-payload tag witnesses (getEnumTagSinglePayload,
 * storeEnumTagSinglePayload) are guest code. The native Optional witnesses
 * learn the case only from those (Enum.cpp: a payload with extra
 * inhabitants decides a single-payload enum's case), so the guest's encoding
 * is read and written by the code that made it, and a present G is handed
 * whole to G's own witnesses; a guest call of a native witness rewrites
 * nothing inside a guest-defined type (swiftvalue.c guest_ranges). The whole
 * value then is opaque storage of its owner, whatever G's extra-inhabitant
 * count says on either architecture (hao_swift_struct_layout_done). Only for
 * that walk (r->existentials): a published value's native readers are not
 * shown to be G's witnesses. */
static int guest_witnessed_optional(reflection *r, const void *type)
{
    const void *const *m = type;
    if (!r->existentials || m[1] != r->optional || !m[2] || vwt(type)->size != vwt(m[2])->size) return 0;
    return guest_tag_witnesses(r,m[2]);
}
/* PAYLOAD's single-payload tag witnesses (getEnumTagSinglePayload,
 * storeEnumTagSinglePayload) are native code, as the runtime's tuple
 * witnesses are: not a guest image's, a trap or a guest entry.
 * Remembered per (metadata, both witness addresses): dladdr searches the
 * image's symbol table for the nearest name, and the walk asked it for
 * every value at every boundary, most of a SwiftUI process's CPU time in
 * its commit handlers. The answer depends only on the two addresses. */
static void reflect_remember(hao_gmap *m, const uint64_t *key, const uint64_t *value, unsigned n);
static hao_gmap tag_witness_kinds = HAO_GMAP_INIT(4, 2, 6, 14);   /* (metadata, getEnumTag) -> storeEnumTag, 1 native or 2 not */
static int native_tag_witnesses(reflection *r, const void *payload)
{
#ifdef HAO_SWIFT_VALUE_RUNTIME
    (void)r;
    if (!vwt(payload)->extra) return 0;
    uint64_t get = (uint64_t)(uintptr_t)vwt(payload)->functions[6], store = (uint64_t)(uintptr_t)vwt(payload)->functions[7];
    uint64_t key[2] = {(uint64_t)(uintptr_t)payload, get};
    const uint64_t *e = hao_gmap_get(&tag_witness_kinds,key);
    if (e && e[2] == store) return e[3] == 1;
    int native = 1;
    for (unsigned slot = 6; slot <= 7; ++slot) {
        uint64_t f = slot == 6 ? get : store;
        Dl_info info;
        if (!f || hao_is_trap(f) || hao_image_for_code(f) || hao_guest_of_entry(f) ||
            !dladdr((const void *)(uintptr_t)f,&info) || !info.dli_fname) { native = 0; break; }
    }
    uint64_t value[2] = {store, native ? 1 : 2};
    if (payload && get) reflect_remember(&tag_witness_kinds,key,value,2);
    return native;
#else
    (void)r; (void)payload;
    return 0;
#endif
}
/* Which of the first EMPTY + 8 inhabitants of PAYLOAD (an enum's EMPTY
 * empty cases, then an outer Optional's nils) the word WORD at OFFSET is,
 * each made in scratch storage by PAYLOAD's own native store witness (no
 * payload: nothing to own or destroy); EMPTY + 8 when none, -1 when a word
 * cannot be made. */
static int native_empty_case(const void *payload, uint64_t offset, unsigned empty, uint64_t word)
{
    const witnesses *pv = vwt(payload);
    store_tag_fn *store = (store_tag_fn *)pv->functions[7];
    unsigned cases = empty + 8;
    if (!store || empty > 64 || pv->extra < cases || pv->stride < pv->size || pv->stride > 8192 ||
        offset > pv->size - 8) return -1;
    size_t alignment = (pv->flags & 255) + 1;
    if (alignment < sizeof(void *)) alignment = sizeof(void *);
    void *scratch = NULL;
    if (posix_memalign(&scratch,alignment,(size_t)pv->stride)) return -1;
    int found = (int)cases;
    for (unsigned k = 0; k < cases; ++k) {
        memset(scratch,0,(size_t)pv->stride);
        store(scratch,k + 1,cases,payload);
        uint64_t made; memcpy(&made,(const char *)scratch + offset,8);
        if (made == word) { found = (int)k; break; }
    }
    free(scratch);
    return found;
}
/* The native type whose own tag witnesses write the empty cases of TYPE, a
 * guest single-payload enum with payload SINGLE whose empty cases are
 * SINGLE's extra inhabitants, when the walk can show it; *AT its offset in
 * SINGLE. TYPE's getEnumTag and destructiveInjectEnumTag witnesses must be
 * the native runtime's: those of a runtime-laid single-payload enum
 * (Enum.cpp swift_initEnumMetadataSinglePayload, or the layout-string
 * SinglePayloadEnumGeneric, whose xiType is the payload itself) ask the
 * payload's getEnumTagSinglePayload and storeEnumTagSinglePayload. A payload
 * whose own tag witnesses are guest code then decides by its layout: one the
 * runtime laid out from its fields' metadata (guest_runtime_laid) the guest
 * compiler could not lay out, so its witnesses hand the request to the first
 * field whose count is the struct's (the count the runtime gave it, its
 * fields' maximum, the first such field being performBasicLayout's), down to
 * a type with native tag witnesses: the empty cases are that type's native
 * encoding (a pointer's XI k: 2k on x86_64), read and written there only.
 * Any other payload, one with a layout the guest compiler fixed, writes its
 * inhabitants inline in arm64's encoding (the caller's rule). A field with a
 * count arm64 code has otherwise (arm_xi: Data) ends the search. */
#ifdef HAO_SWIFT_VALUE_RUNTIME
/* TYPE's enum tag witnesses (getEnumTag, destructiveInjectEnumTag) are native code: remembered per
 * (metadata, getEnumTag), the inject witness checked on each hit, as native_tag_witnesses is (the walk
 * asked dladdr for both at every value). */
static hao_gmap enum_tag_witness_kinds = HAO_GMAP_INIT(4, 2, 6, 14);   /* (metadata, getEnumTag) -> inject, 1 native or 2 not */
static bool native_enum_tag_witnesses(const void *type)
{
    uint64_t get = (uint64_t)(uintptr_t)((void *const *)vwt(type))[11], inject = (uint64_t)(uintptr_t)((void *const *)vwt(type))[13];
    uint64_t key[2] = {(uint64_t)(uintptr_t)type, get};
    const uint64_t *e = type && get ? hao_gmap_get(&enum_tag_witness_kinds,key) : NULL;
    if (e && e[2] == inject) return e[3] == 1;
    bool native = true;
    for (unsigned slot = 11; slot <= 13 && native; slot += 2) {
        uint64_t f = slot == 11 ? get : inject;
        Dl_info info;
        if (!f || hao_is_trap(f) || hao_image_for_code(f) || hao_guest_of_entry(f) ||
            !dladdr((const void *)(uintptr_t)f,&info) || !info.dli_fname) native = false;
    }
    uint64_t value[2] = {inject, native ? 1 : 2};
    if (type && get && !e) reflect_remember(&enum_tag_witness_kinds,key,value,2);
    return native;
}
#endif
static const void *native_xi_writer(reflection *r, const void *type, const void *single, uint64_t *at)
{
#ifdef HAO_SWIFT_VALUE_RUNTIME
    /* getEnumTag and destructiveInjectEnumTag native code */
    if (!(vwt(type)->flags & 0x00200000) || !native_enum_tag_witnesses(type)) return NULL;
    uint64_t off = 0;
    const void *t = single;
    for (unsigned depth = 0; depth <= HAO_SV_DEPTH_LIMIT; ++depth) {
        const witnesses *v = vwt(t);
        if (native_tag_witnesses(r,t)) { *at = off; return t; }
        if (r->kind(t) != 0x200 || !guest_runtime_laid(t) || !v->extra) return NULL;
        intptr_t count = known_fields(r,t);
        const void *next = NULL;
        intptr_t next_at = -1;
        for (intptr_t i = 0; i < count; ++i) {
            field_info info = {0};
            const void *child = r->field(t,i,&info);
            intptr_t o = r->offset(t,i);
            if (info.free_name) info.free_name(info.name);
            uint32_t c;
            int moved;
            if (!child || o < 0 || (uint64_t)o + vwt(child)->size > v->size || !arm_xi(r,child,1,&c,&moved) || moved)
                return NULL;
            if (!next && vwt(child)->extra == v->extra) { next = child; next_at = o; }
        }
        if (!next) return NULL;
        off += (uint64_t)next_at;
        t = next;
    }
    return NULL;
#else
    (void)r; (void)type; (void)single; (void)at;
    return NULL;
#endif
}
/* G is a guest-defined struct or enum with extra inhabitants whose single-
 * payload tag witnesses are guest code (guest_witnessed_optional). The same
 * holds for a guest single-payload enum whose empty cases are G's
 * inhabitants: its tag is asked of G's witnesses too. */
static int guest_tag_witnesses(reflection *r, const void *g)
{
#ifdef HAO_SWIFT_VALUE_RUNTIME
    const void *const *gm = g;
    uintptr_t k = r->kind(g);
    if ((k != 0x200 && k != 0x201) || !gm[1] || !hao_image_for_addr((uint64_t)(uintptr_t)gm[1]) ||
        !vwt(g)->extra) return 0;
    for (unsigned slot = 6; slot <= 7; ++slot) {
        uint64_t f = (uint64_t)(uintptr_t)vwt(g)->functions[slot];
        if (!f || (!hao_is_trap(f) && !hao_image_for_code(f) && !hao_guest_of_entry(f))) return 0;   /* guest code */
    }
    return 1;
#else
    (void)r; (void)g;
    return 0;
#endif
}

static int collect(reflection *r, const void *type, const unsigned char *value,
                   uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth);

/* A guest-defined struct or enum whose copy, move and destroy witnesses
 * (slots 0-5) are all guest code: native code holding one, an existential's
 * runtime included, reaches its bytes only through them. A POD witness the
 * runtime installed in such a type's table when it laid it out
 * (runtime_common_witness: swift_pod_copy as initializeWithTake) only moves
 * the bytes, so it counts with them. */
#ifdef HAO_SWIFT_VALUE_RUNTIME
static int guest_witnessed_now(reflection *r, const void *type)
{
    const void *const *m = type;
    uintptr_t k = r->kind(type);
    if ((k != 0x200 && k != 0x201) || !m[1] || !hao_image_for_addr((uint64_t)(uintptr_t)m[1])) return 0;
    for (unsigned slot = 0; slot <= 5; ++slot) {
        uint64_t f = (uint64_t)(uintptr_t)vwt(type)->functions[slot];
        if (!f || (!hao_is_trap(f) && !hao_image_for_code(f) && !hao_guest_of_entry(f) && !runtime_common_witness(f)))
            return 0;
    }
    return 1;
}
/* Asked per value walked (Control Center: ~84,000 times per Wi-Fi expansion, each a metadata-kind call and
 * up to 25 address lookups) about the type alone: its kind, its descriptor's image and its value witness
 * table, none of which changes once the metadata is complete (a value of it exists). Kept per (metadata,
 * walk memo generation), as the other per-type answers. */
static hao_gmap witnessed_answers = HAO_GMAP_INIT(3, 2, 7, 17);   /* (type, generation) -> answer + 1 */
#endif
static int guest_witnessed(reflection *r, const void *type)
{
#ifdef HAO_SWIFT_VALUE_RUNTIME
    uint64_t gen = r->gen ? r->gen : walk_memo_generation(), key[2] = {(uint64_t)(uintptr_t)type, gen};
    const uint64_t *e = gen && type ? hao_gmap_get(&witnessed_answers, key) : NULL;
    if (e) return (int)e[2] - 1;
    int ok = guest_witnessed_now(r, type);
    if (gen && type && gen == walk_memo_generation()) {
        uint64_t kept = (uint64_t)ok + 1;
        sv_remember(&witnessed_answers, key, &kept, 1);
    }
    return ok;
#else
    (void)r; (void)type;
    return 0;
#endif
}

/* An out-of-line existential value: the buffer's first word is a box
 * (swift_allocBox: a HeapObject, then the value at the header size rounded
 * up to its alignment). Copying the container only retains the box; but
 * destroying or assigning it can release the last reference, and the
 * runtime then destroys the value with the dynamic type's own witnesses. A
 * box is shared storage no conversion may rewrite, so its value must need
 * none: walked as the dynamic type, every nil in it already in the encoding
 * of the code that will read it. */
static int boxed_payload(reflection *r, const void *payload, const unsigned char *value, unsigned depth)
{
#ifdef HAO_SWIFT_VALUE_RUNTIME
    const witnesses *pv = vwt(payload);
    uint64_t box, word, mask = pv->flags & 255, at = (16 + mask) & ~mask;
    memcpy(&box,value,8);
    if (box < 4096 || (box & 7) || pv->size > 4096 || !hao_probe_read8(box,&word) ||
        (pv->size && !hao_probe_read8(box + at + ((pv->size - 1) & ~(uint64_t)7),&word))) return WRONG(r);   /* no box */
    empty_patch local[64];
    unsigned n = 0;
    r->boxed++;
    int ok = collect(r,payload,(const unsigned char *)(uintptr_t)(box + at),0,local,64,&n,depth + 1);
    r->boxed--;
    /* Each nil must already be in the encoding its reader takes: the
     * receiving witnesses' for a value native code gets, arm64's for one
     * guest code reads inline (r->known_layout). One that is not cannot be
     * converted in a shared box, also where the walk then failed. */
    for (unsigned i = 0; i < n && i < 64; ++i)
        if (local[i].bits != (r->known_layout ? local[i].arm_bits : local[i].receiver_bits)) {
            r->passes |= HAO_SV_UNCONVERTIBLE;
            return 0;
        }
    if (!ok) return 0;
    r->passes |= HAO_SV_PASS_OWNED;
    return 1;
#else
    (void)r; (void)payload; (void)value; (void)depth;
    return 0;
#endif
}

/* The contents of a live existential (Metadata.h TargetExistentialTypeMetadata,
 * ExistentialMetadataImpl.h). Native code copying, assigning or destroying
 * the container calls the dynamic type's own witnesses on an inline value,
 * so a guest-encoded nil inside it reaches them as it is: the inline value is
 * walked as a value of the dynamic type, at the container's offset 0. Passed
 * as found: a class-bound container's object (the shared native domain's),
 * and an out-of-line value whose boxed contents need no conversion
 * (boxed_payload). */
/* An extended existential (Metadata.h TargetExtendedExistentialTypeMetadata,
 * `any P<A>`: kind 0x307, then its shape, whose flags' low byte is the
 * special kind) of the ordinary layouts: kind 0, the opaque container (three
 * buffer words, the dynamic type's metadata word at 24, then the witness
 * tables), whose value witnesses are the opaque existential's (non-POD, out
 * of line); kind 1, class-bound (the object word, then the tables). The
 * table count is the rest of the size. Metatype and explicit layouts: 0. */
static int extended_existential(const void *type, int *class_bound, unsigned *tables)
{
    const witnesses *v = vwt(type);
    const char *shape = ((const char *const *)type)[1];
    uint32_t flags;
    if (!shape || (v->flags & 255) != 7 || v->stride != v->size || v->size % 8 || v->size > 8 * 68 ||
        v->extra < 2) return 0;
    memcpy(&flags,shape,4);
    switch (flags & 0xff) {
    case 0:
        if (v->size < 32 || (v->flags & 0x00130000) != 0x00030000) return 0;
        *class_bound = 0; *tables = (unsigned)((v->size - 32) / 8);
        return 1;
    case 1:
        *class_bound = 1; *tables = (unsigned)((v->size - 8) / 8);
        return 1;
    default:
        return 0;
    }
}
static int existential_payload(reflection *r, const void *type, const unsigned char *value, uint64_t base,
                               empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    uint32_t flags; memcpy(&flags,(const char *)type + 8,4);
    int class_bound = !(flags & 0x80000000u);
    unsigned tables;
    if (r->kind(type) == 0x307 && !extended_existential(type,&class_bound,&tables)) return 0;
    if (class_bound) { r->passes |= HAO_SV_PASS_OWNED; return 1; }   /* class-bound: an object word */
    uint64_t dynamic; memcpy(&dynamic,value + 24,8);
#ifdef HAO_SWIFT_VALUE_RUNTIME
    uint64_t table = 0;
    if (dynamic < 4096 || (dynamic & 7) || !hao_probe_read8(dynamic - 8,&table) || !table || (table & 7)) return WRONG(r);
#else
    return 0;
#endif
    const void *payload = (const void *)(uintptr_t)dynamic;
    const witnesses *pv = vwt(payload);
    int whole = 0;
    if (settled_node(payload,&whole) && whole) { r->passes |= HAO_SV_PASS_IDENTICAL; return 1; }   /* by its metadata */
    if (pv->flags & 0x00020000) return boxed_payload(r,payload,value,depth);   /* out of line: a box */
    if (pv->size > 24) return WRONG(r);   /* inline in a 3-word buffer only up to its size */
    r->boxed++;
    int ok = collect(r,payload,value,base,out,capacity,used,depth + 1);
    r->boxed--;
    return ok;
}

static int collect(reflection *r, const void *type, const unsigned char *value,
                   uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth);

/* receiver_empty_bits, kept per (metadata, offset, consumed, facts generation): each nil a guest call of a
 * native witness converted allocated scratch and ran the type's injection witness for the same answer. The
 * differential walk (noprune) asks the witness each time. */
static hao_gmap receivers = HAO_GMAP_INIT(6, 4, 8, 16);   /* (metadata, offset, consumed, generation) -> ok, bits */
static int receiver_bits(reflection *r, const void *type, const empty_plan *plan, uint64_t *bits)
{
    uint64_t gen = r->noprune ? 0 : r->gen ? r->gen : walk_memo_generation();
    uint64_t key[4] = {(uint64_t)(uintptr_t)type, plan->offset, plan->consumed, gen};
    const uint64_t *e = gen ? hao_gmap_get(&receivers,key) : NULL;
    if (e) { if (e[4]) *bits = e[5]; return (int)e[4]; }
    uint64_t b = 0;
    int ok = receiver_empty_bits(type,plan,&b);
    if (ok) *bits = b;
    uint64_t value[2] = {(uint64_t)ok, b};
    if (gen && gen == walk_memo_generation()) reflect_remember(&receivers,key,value,2);
    return ok;
}

/* The bytes the receiving witness set's destructiveInjectEnumTag writes for
 * the Optional TYPE's nil (case 1) over storage filled with 0xa5, N from
 * offset AT into OUT: 1, 0 where the type has no injection witness or a
 * stride out of range, -1 out of memory. Only on a receiver_nil memo miss:
 * noinline keeps the scratch allocation out of collect_body. */
__attribute__((noinline)) static int receiver_nil_injected(const void *type, uint64_t at, uint64_t n, unsigned char *out)
{
    const witnesses *v = vwt(type);
    inject_tag_fn *inject = ((inject_tag_fn *const *)v)[13];
    if (!inject || v->stride < v->size || v->stride > 8192 || at > v->stride || n > v->stride - at) return 0;
    size_t alignment = (v->flags & 255) + 1;
    if (alignment < sizeof(void *)) alignment = sizeof(void *);
    void *scratch = NULL;
    if (posix_memalign(&scratch,alignment,(size_t)v->stride)) return -1;
    memset(scratch,0xa5,(size_t)v->stride);
    inject(scratch,1,type);
    memcpy(out,(const char *)scratch + at,(size_t)n);
    free(scratch);   /* a nil owns no payload */
    return 1;
}
/* receiver_nil_injected, kept per (metadata, offset, size, facts generation) as receiver_bits keeps its
 * word: each nil of an Optional over a translated spare-bit enum (Data?) allocated scratch and ran the
 * type's injection witness for the same bytes. The differential walk (noprune) asks the witness each time;
 * an allocation failure is not kept. */
static hao_gmap receiver_nils = HAO_GMAP_INIT(5 + HAO_SV_SPARE_WORDS, 4, 6, 14);   /* (metadata, offset, size, generation) -> ok, bytes */
static int receiver_nil(reflection *r, const void *type, uint64_t at, uint64_t n, unsigned char *out)
{
    if (n > 8 * HAO_SV_SPARE_WORDS) return 0;
    uint64_t gen = r->noprune ? 0 : r->gen ? r->gen : walk_memo_generation();
    uint64_t key[4] = {(uint64_t)(uintptr_t)type, at, n, gen};
    const uint64_t *e = gen ? hao_gmap_get(&receiver_nils,key) : NULL;
    if (e) { if (e[4]) memcpy(out,e + 5,(size_t)n); return (int)e[4]; }
    uint64_t value[1 + HAO_SV_SPARE_WORDS] = {0};
    int ok = receiver_nil_injected(type,at,n,(unsigned char *)(value + 1));
    if (ok < 0) return 0;
    if (ok) memcpy(out,value + 1,(size_t)n);
    value[0] = (uint64_t)ok;
    if (gen && gen == walk_memo_generation()) reflect_remember(&receiver_nils,key,value,1 + HAO_SV_SPARE_WORDS);
    return ok;
}

/* An Optional TYPE whose nil is the pointer-word extra inhabitant PLAN
 * describes (consumed 1 or 2: XI0 0 on both, XI1 1 on arm64 and 2 on
 * x86_64, so either encoding is recognized): its nil is a patch into the
 * receiving witness set's encoding, anything else a present payload. */
static int pointer_xi_nil(reflection *r, const void *type, const empty_plan *plan, const unsigned char *value,
                               uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    if (!plan->consumed || plan->consumed > 2 || plan->offset > vwt(type)->size - 8) return 0;
    uint64_t word; memcpy(&word, value + plan->offset, 8);
    if (plan->consumed == 1 ? word == 0 : (word == 1 || word == 2)) {
        if (*used == capacity) return WRONG(r);
        /* Native generic containers may delegate to ARM field witnesses.
         * Their receiving encoding comes from the actual witness set,
         * independently of both the process architecture and source bits. */
        uint64_t receiver;
        if (!receiver_bits(r,type,plan,&receiver)) return WRONG(r);   /* a nil to convert, no encoding to convert to */
        out[(*used)++] = (empty_patch){base + plan->offset, word, receiver, plan->consumed, plan->consumed - 1u};
        return 1;                     /* inactive payload must remain opaque */
    }
    return -1;   /* a present payload: the caller must walk it */
}
static int pointer_xi_optional(reflection *r, const void *type, const empty_plan *plan, const unsigned char *value,
                               uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    int nil = pointer_xi_nil(r,type,plan,value,base,out,capacity,used,depth);
    if (nil >= 0) return nil;
    return collect(r, ((const void *const *)type)[2], value, base, out, capacity, used, depth + 1);
}

#ifdef HAO_SWIFT_VALUE_RUNTIME
/* The bytes TYPE's own destructiveInjectEnumTag writes for case WHICH over
 * zeroed storage (no payload: nothing retained or released), N from offset
 * AT into OUT. */
static int injected_over(const void *type, unsigned which, int fill, uint64_t at, uint64_t n, unsigned char *out);
/* (type, case | at << 32 | n << 56) -> the bytes and 1 + the answer, for n <= 8: destructiveInjectEnumTag on
 * zeroed scratch is a function of the type and case, asked per value (a nil's receiver word) and otherwise
 * an allocation and a witness call each time. Read without a lock, written under injected_lock. */
static hao_gmap injected_words = HAO_GMAP_INIT(4, 2, 6, 14);
static pthread_mutex_t injected_lock = PTHREAD_MUTEX_INITIALIZER;
static int injected(const void *type, unsigned which, uint64_t at, uint64_t n, unsigned char *out)
{
    if (!type || n > 8 || at >= (1ull << 24)) return injected_over(type,which,0,at,n,out);
    uint64_t key[2] = {(uint64_t)(uintptr_t)type, (uint64_t)which | at << 32 | n << 56};
    const uint64_t *e = hao_gmap_get(&injected_words,key);
    if (e) { memcpy(out,&e[2],(size_t)n); return (int)e[3] - 1; }
    uint64_t bytes = 0;
    int ok = injected_over(type,which,0,at,n,(unsigned char *)&bytes);
    memcpy(out,&bytes,(size_t)n);
    bool fresh;
    hao_crit_enter(); pthread_mutex_lock(&injected_lock);
    uint64_t *slot = hao_gmap_claim(&injected_words,key,&fresh);
    if (slot && fresh) { slot[2] = bytes; slot[3] = (uint64_t)ok + 1; hao_gmap_publish(&injected_words,slot,key); }
    pthread_mutex_unlock(&injected_lock); hao_crit_leave();
    return ok;
}
/* The whole value's bytes case WHICH writes over storage filled with FILL. */
static int injected_fill(const void *type, unsigned which, int fill, unsigned char *out)
{
    return injected_over(type,which,fill,0,vwt(type)->size,out);
}
static int injected_over(const void *type, unsigned which, int fill, uint64_t at, uint64_t n, unsigned char *out)
{
    const witnesses *v = vwt(type);
    inject_tag_fn *inject = ((inject_tag_fn *const *)v)[13];
    size_t alignment = (v->flags & 255) + 1;
    if (alignment < sizeof(void *)) alignment = sizeof(void *);
    void *scratch = NULL;
    if (!inject || !(v->flags & 0x00200000) || v->stride < v->size || v->stride > 8192 ||
        at > v->size || n > v->size - at || posix_memalign(&scratch,alignment,(size_t)v->stride)) return 0;
    memset(scratch,fill,(size_t)v->stride);
    inject(scratch,which,type);
    memcpy(out,(const char *)scratch + at,(size_t)n);
    free(scratch);
    return 1;
}

/* case_images' buffers, too big for a guest stack. */
static pthread_mutex_t images_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_mutex_t reflect_lock = PTHREAD_MUTEX_INITIALIZER;   /* reflect_counts, reflect_fields: writers */
void recipe_fork_child(void)
{
    images_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER;
    reflect_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER;
#ifdef HAO_VALUE_PROFILE
    value_profile_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER;
    memset(value_profile,0,sizeof value_profile);
    value_profile_dropped = 0;
#endif
    injected_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER;
}

/* The stored fields of a struct, tuple or class as the runtime's reflection
 * reports them (ReflectionMirror.cpp: swift_reflectionMirror_recursiveCount,
 * recursiveChildOffset, recursiveChildMetadata), remembered per metadata.
 * They depend on the metadata alone, which is never freed, and a value of
 * the type exists, so its metadata is complete. Each child lookup demangles
 * the field's type name (swift_getTypeByMangledName) and a walk asks it for
 * every field of every value at each guest call of a native witness: per
 * call, that was most of a SwiftUI process's CPU time in its commit
 * handlers. Field names are not kept (no caller reads them). A lookup that
 * fails is not remembered; a full table only stops remembering. */
static hao_gmap reflect_counts = HAO_GMAP_INIT(2, 1, 6, 14);   /* metadata -> count */
static hao_gmap reflect_fields = HAO_GMAP_INIT(5, 2, 8, 16);   /* (metadata, index) -> child, offset, strong | var << 1 */
static void reflect_remember(hao_gmap *m, const uint64_t *key, const uint64_t *value, unsigned n)
{
    if (m->keys + n > m->words) abort();   /* a table narrower than what it keeps: would overwrite the next entry */
    hao_crit_enter(); pthread_mutex_lock(&reflect_lock);
    bool fresh;
    uint64_t *slot = hao_gmap_claim(m,key,&fresh);
    if (slot && fresh) {
        memcpy(slot + m->keys,value,8 * (size_t)n);
        hao_gmap_publish(m,slot,key);
    }
    pthread_mutex_unlock(&reflect_lock); hao_crit_leave();
}
/* The same for the walk's other files (Common.c): one lock for every kept answer, reset in the fork child. */
void sv_remember(hao_gmap *m, const uint64_t *key, const uint64_t *value, unsigned n) { reflect_remember(m,key,value,n); }
static intptr_t SWIFT reflect_count(const void *type)
{
    const uint64_t *e = hao_gmap_get1(&reflect_counts,(uint64_t)(uintptr_t)type);
    if (e) return (intptr_t)e[1];
    count_fn *count = HAO_DLSYM("swift_reflectionMirror_recursiveCount");
    intptr_t n = count(type);
    uint64_t key = (uint64_t)(uintptr_t)type, value = (uint64_t)n;
    if (type && n >= 0) reflect_remember(&reflect_counts,&key,&value,1);
    return n;
}
static const uint64_t *reflect_entry(const void *type, intptr_t i)
{
    uint64_t key[2] = {(uint64_t)(uintptr_t)type, (uint64_t)i};
    const uint64_t *e = hao_gmap_get(&reflect_fields,key);
    if (e) return e;
    offset_fn *offset = HAO_DLSYM("swift_reflectionMirror_recursiveChildOffset");
    field_fn *field = HAO_DLSYM("swift_reflectionMirror_recursiveChildMetadata");
    field_info info = {0};
    const void *child = field(type,i,&info);
    if (info.free_name) info.free_name(info.name);
    intptr_t at = offset(type,i);
    if (!type || !child || at < 0) return NULL;
    uint64_t value[3] = {(uint64_t)(uintptr_t)child, (uint64_t)at, (uint64_t)info.strong | (uint64_t)info.var << 1};
    reflect_remember(&reflect_fields,key,value,3);
    return hao_gmap_get(&reflect_fields,key);
}
static intptr_t SWIFT reflect_offset(const void *type, intptr_t i)
{
    const uint64_t *e = reflect_entry(type,i);
    if (e) return (intptr_t)e[3];
    offset_fn *offset = HAO_DLSYM("swift_reflectionMirror_recursiveChildOffset");
    return offset(type,i);
}
static const void *SWIFT reflect_field(const void *type, intptr_t i, field_info *info)
{
    const uint64_t *e = reflect_entry(type,i);
    if (!e) {
        field_fn *field = HAO_DLSYM("swift_reflectionMirror_recursiveChildMetadata");
        return field(type,i,info);
    }
    *info = (field_info){NULL, NULL, (e[4] & 1) != 0, (e[4] & 2) != 0};
    return (const void *)(uintptr_t)e[2];
}
void *reflect_count_fn(void) { return HAO_DLSYM("swift_reflectionMirror_recursiveCount") ? (void *)reflect_count : NULL; }
void *reflect_offset_fn(void)
{
    return HAO_DLSYM("swift_reflectionMirror_recursiveChildOffset") &&
           HAO_DLSYM("swift_reflectionMirror_recursiveChildMetadata") ? (void *)reflect_offset : NULL;
}
void *reflect_field_fn(void)
{
    return HAO_DLSYM("swift_reflectionMirror_recursiveChildOffset") &&
           HAO_DLSYM("swift_reflectionMirror_recursiveChildMetadata") ? (void *)reflect_field : NULL;
}

/* A CONVERT row (Facts.h): an enum whose empty cases' encodings differ by
 * architecture, every case listed with each architecture's image and mask
 * (the bits its injection defines: the same over zeros and over ones). A
 * value is in an empty case when its bits under that case's mask are the
 * image's; zero bits of an image are bits like any other, and an empty case
 * whose mask is all zero is unproven: refused. The x86_64 image and mask are
 * checked against the type's own witness (injected over zeros and over
 * ones); a stale row is refused. Which architecture's encoding the bytes are
 * in is the value's source (pointer_word_xi); where a value of unknown source
 * reads as different cases it is refused. A recognized empty case is patched
 * word by word, only its defined bits rewritten (the payload bits kept), each
 * patched word wholly inside the value (sizes need not be a multiple of 8:
 * the last word ends at the value's end, and may not overlap an earlier
 * patched one). A value in no empty case is in the payload case, whose mask
 * is all zero (a single-payload enum): an Optional's payload is walked. A
 * payload case with a mask of its own (a multi-payload enum) is not walked
 * from the images, and a CONVERT row of another enum than an Optional is
 * refused. */
static int image_case(reflection *r, const void *type, const walk_fact *f, const unsigned char *value,
                      uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, int multi,
                      unsigned *found, uint64_t *defined_from);
static int case_images(reflection *r, const void *type, const walk_fact *f, const unsigned char *value,
                       uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    uintptr_t kind = r->kind(type);
    unsigned which;
    uint64_t from;
    if (kind != 0x202 || ((const void *const *)type)[1] != r->optional) return 0;
    int verdict = image_case(r,type,f,value,base,out,capacity,used,0,&which,&from);
    if (verdict >= 0) return verdict;
    return collect(r,((const void *const *)type)[2],value,base,out,capacity,used,depth + 1);
}
/* The case of VALUE by F's images: -1 in no case with an image of its own
 * (the payload case of a single-payload enum), 0 refused, 1 in case *FOUND
 * (its differing defined words patched; *DEFINED_FROM the first byte either
 * mask defines). Without MULTI as case_images says; with MULTI (a guest
 * enum's row) every case may have an image, payload cases too, and exactly
 * one must match; a case with no image is the one matched when none other is. */
static int image_case(reflection *r, const void *type, const walk_fact *f, const unsigned char *value,
                      uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, int multi,
                      unsigned *found, uint64_t *defined_from)
{
    const witnesses *v = vwt(type);
    uint64_t size = v->size;
    if (size < 8 || size > WALK_FACT_IMAGE_BYTES || !f->nimages) return 0;
    static unsigned char arm[WALK_FACT_IMAGE_BYTES], amask[WALK_FACT_IMAGE_BYTES], x86[WALK_FACT_IMAGE_BYTES],
                         xmask[WALK_FACT_IMAGE_BYTES], zeros[WALK_FACT_IMAGE_BYTES], ones[WALK_FACT_IMAGE_BYTES];
    int verdict = -1, matches = 0;   /* -1: in no case with an image (yet) */
    unsigned chosen = 0, unimaged = 0, nunimaged = 0;
    hao_crit_enter(); pthread_mutex_lock(&images_lock);
    for (unsigned i = 0; i < f->nimages && verdict != 0; ++i) {
        unsigned which;
        if (!walk_fact_image(f,i,&which,arm,amask,x86,xmask,size)) { verdict = 0; break; }
        int any_arm = 0, any_x86 = 0;
        for (uint64_t b = 0; b < size; ++b) { any_arm |= amask[b]; any_x86 |= xmask[b]; }
        if (!any_arm && !any_x86 && (multi || which == 0)) { unimaged = which; nunimaged++; continue; }
        if (which == 0 && !multi) { verdict = 0; break; }   /* an Optional's payload case with a mask: not a single payload */
        if (!any_arm || !any_x86 ||                  /* a case no bit proves */
            !injected_fill(type,which,0x00,zeros) || !injected_fill(type,which,0xff,ones)) { verdict = 0; break; }
        int stale = 0, is_arm = 1, is_x86 = 1;
        for (uint64_t b = 0; b < size; ++b) {
            stale |= zeros[b] != x86[b] || (unsigned char)~(zeros[b] ^ ones[b]) != xmask[b];
            is_arm &= ((value[b] ^ arm[b]) & amask[b]) == 0;
            is_x86 &= ((value[b] ^ x86[b]) & xmask[b]) == 0;
        }
        if (stale) { verdict = 0; break; }
        int reading = r->source == HAO_SV_SOURCE_GUEST ? is_arm : r->source == HAO_SV_SOURCE_NATIVE ? is_x86 :
                      is_arm == is_x86 ? is_arm : -1;
        if (reading < 0) { verdict = 0; break; }    /* unknown source, the readings differ */
        if (!reading) continue;
        if (matches++) { verdict = 0; break; }      /* two cases read alike: no case proven */
        chosen = i;
        if (!multi) break;
    }
    if (verdict && !matches) {
        verdict = multi && nunimaged == 1 ? 1 : nunimaged > 1 ? 0 : -1;
        if (verdict > 0) { *found = unimaged; *defined_from = size; }
        if (multi && !nunimaged) WRONG(r);   /* every case imaged, none matches: no case of this enum */
    } else if (verdict && matches == 1) {
        unsigned which;
        verdict = walk_fact_image(f,chosen,&which,arm,amask,x86,xmask,size);
        *found = which;
        *defined_from = size;
        for (uint64_t b = 0; b < size; ++b) if ((amask[b] | xmask[b]) && b < *defined_from) *defined_from = b;
        uint64_t last = 0;
        int patched = 0;
        for (uint64_t w = 0; w < size && verdict; w += 8) {
            uint64_t at = w + 8 <= size ? w : size - 8;
            int differs = 0;
            for (uint64_t b = at; b < at + 8; ++b) differs |= amask[b] != xmask[b] || ((arm[b] ^ x86[b]) & xmask[b]);
            if (!differs) continue;
            if ((patched && at < last + 8) || *used == capacity) { verdict = WRONG(r); break; }
            uint64_t word, guest = 0, receiver = 0;
            memcpy(&word,value + at,8);
            for (unsigned k = 0; k < 8; ++k) {
                unsigned char fb = value[at + k];
                receiver |= (uint64_t)(unsigned char)((fb & ~xmask[at + k]) | (x86[at + k] & xmask[at + k])) << (8 * k);
                guest |= (uint64_t)(unsigned char)((fb & ~amask[at + k]) | (arm[at + k] & amask[at + k])) << (8 * k);
            }
            out[(*used)++] = (empty_patch){base + at, word, receiver, which + 1, guest};
            last = at; patched = 1;
        }
        if (verdict && !multi) r->passes |= HAO_SV_PASS_INACTIVE;   /* an empty case: no payload */
    }
    pthread_mutex_unlock(&images_lock); hao_crit_leave();
    return verdict;
}

/* A guest-defined type's CONVERT row (Facts.h walk_fact_of): a struct by
 * its fields' rows, each field at its live offset (a SAME field as found, a
 * REFUSE one refused, any other walked by its own type's row or the rules);
 * an enum by its cases' images (image_case: the case, the tag words that
 * differ patched), then the active payload case by its row the same way,
 * walked only where no tag bit lies inside the payload's bytes. */
static int guest_convert(reflection *r, const void *type, const walk_fact *f, const unsigned char *value,
                         uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    uintptr_t kind = r->kind(type);
    uint64_t size = vwt(type)->size;
    char verdict;
    if (kind == 0x200) {
        intptr_t count = known_fields(r,type);
        if (count < 0) return 0;
        for (intptr_t i = 0; i < count; ++i) {
            field_info info = {0};
            const void *child = r->field(type,i,&info);
            if (info.free_name) info.free_name(info.name);
            intptr_t at = r->offset(type,i);
            if (!child || at < 0 || (uint64_t)at > size || vwt(child)->size > size - (uint64_t)at ||
                !walk_fact_field(f,(unsigned)i,&verdict)) return 0;
            if (verdict == WALK_FACT_REFUSE) return WRONG(r);
            if (verdict == WALK_FACT_SAME) { r->passes |= HAO_SV_PASS_IDENTICAL; continue; }
            if (!collect(r,child,value + at,base + (uint64_t)at,out,capacity,used,depth + 1)) return 0;
        }
        return 1;
    }
#ifdef HAO_SWIFT_VALUE_RUNTIME
    unsigned which;
    uint64_t from;
    const void *payload = NULL;
    int indirect = 0;
    if (kind != 0x201 || image_case(r,type,f,value,base,out,capacity,used,1,&which,&from) != 1 ||
        !walk_fact_field(f,which,&verdict)) return 0;
    if (verdict == WALK_FACT_REFUSE) return WRONG(r);
    if (verdict == WALK_FACT_SAME || !walk_fact_payload(type,which,&payload,&indirect)) {
        r->passes |= HAO_SV_PASS_IDENTICAL;   /* an empty case (its row SAME) or a payload the same on both */
        return verdict == WALK_FACT_SAME;
    }
    if (indirect || !payload || vwt(payload)->size > from) return 0;
    return collect(r,payload,value,base,out,capacity,used,depth + 1);
#else
    return 0;
#endif
}

/* An Optional the table does not list (a guest's instantiation over a
 * listed type), under any number of Optionals, whose innermost payload T has
 * a row of XI class POINTER (Facts.h): T's extra inhabitants differ only in
 * the pointer word at the row's offset, pointer XI q being q on arm64 and 2q
 * on x86_64 (Metadata.h swift_getHeapObjectExtraInhabitantIndex: arm64's
 * inhabitants are the low values, x86_64's the low even ones, the odd ones
 * being ObjC tagged pointers). Each Optional consumes the next: T uses
 * 0x7fffffff - xi(T) of them itself, and the Optional L levels above T has
 * nil p = that + L - 1. Measured for ModifiedContent<...ZStack<Optional<
 * Leaf>>...>?? on both (tests/guest/overlaynil.swift: nil at word 16, 2 on
 * arm64, 4 on x86_64). The row's word is checked against this Optional's own
 * witness first: its nil must be 2p there.
 *
 * The word is read in the encoding of the side that wrote the value
 * (r->source: guest storage the guest's, a value native code made the
 * native one). Below 4096 it is an inhabitant: arm64's q, or x86_64's q/2
 * (even values only); q == p this Optional's nil (a patch to 2p, arm64's p
 * beside it), q < p a present payload holding an inner nil (walked), q > p an
 * outer Optional's nil, no value of this type. The word 2p (p > 0) reads as
 * this nil in both encodings, since arm64's 2p is past p. From p = 2 on the
 * encodings overlap: arm64's p is x86_64's inner nil p/2 (native
 * T???.some(.none) is 2, arm64's T???.none). Such a word is decided by the
 * source, and refused when the source is not known; an odd word in native
 * bytes is no inhabitant and refused. -1: not such an Optional. */
static int pointer_word_xi(reflection *r, const void *type, const unsigned char *value,
                           uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    const void *t = type;
    unsigned levels = 0;
    while (r->kind(t) == 0x202 && ((const void *const *)t)[1] == r->optional && levels < 16) {
        const void *payload = ((const void *const *)t)[2];
        if (!payload || vwt(payload)->extra != vwt(t)->extra + 1 || vwt(payload)->size != vwt(t)->size) return -1;
        t = payload;
        ++levels;
    }
    walk_fact f;
    if (!levels || !walk_fact_of(t,&f) || f.xi_class != WALK_XI_POINTER || f.xi_offset < 0 || f.xi_offset % 8 ||
        (uint64_t)f.xi_offset + 8 > vwt(type)->size || vwt(t)->extra > 0x7fffffff) return -1;
    uint64_t inner = 0x7fffffffu - vwt(t)->extra, p = inner + levels - 1, at = (uint64_t)f.xi_offset, word;
    if (p >= 2048) return 0;
    uint64_t receiver;
    if (!injected(type,1,at,8,(unsigned char *)&receiver) || receiver != 2 * p) return 0;
    memcpy(&word,value + at,8);
    int nil = word == 2 * p;                        /* both encodings: this nil */
    if (!nil && word < 4096) {
        /* Each reading: no value of this type, or this nil, or a present
         * payload (an inner nil, walked at its own level). */
        int arm = word > p ? 0 : word == p ? 1 : 2;
        int x86 = (word & 1) || word / 2 > p ? 0 : 2;   /* word / 2 == p is 2p, taken above */
        int reading = r->source == HAO_SV_SOURCE_GUEST ? arm : r->source == HAO_SV_SOURCE_NATIVE ? x86 :
                      !arm ? x86 : !x86 || arm == x86 ? arm : 0;   /* unknown: two valid readings must agree */
        if (!reading) return r->source || (!arm && !x86) ? WRONG(r) : 0;   /* no value of this type (in the writer's encoding) */
        nil = reading == 1;
    }
    if (nil) {
        if (*used == capacity) return WRONG(r);
        out[(*used)++] = (empty_patch){base + at, word, receiver, (uint32_t)p + 1, p};
        r->passes |= HAO_SV_PASS_INACTIVE;
        return 1;
    }
    return collect(r,((const void *const *)type)[2],value,base,out,capacity,used,depth + 1);
}
#endif

/* TYPE's row in the walk's facts table (Facts.h), when it has one: -1 none
 * (or DYNAMIC: the rules below walk it), else the verdict on the value (0
 * refused, 1 certified, a conversion's patches appended). A row's verdict
 * replaces the rules for that type: the table's generator compared both
 * architectures' metadata and case images for it, which the rules infer. */
static int fact_verdict(reflection *r, const void *type, const unsigned char *value, uint64_t base,
                        empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
#ifdef HAO_SWIFT_VALUE_RUNTIME
    walk_fact f;
    if (!walk_fact_of(type,&f)) {
        /* An Optional of a guest row's type whose extra inhabitants are the
         * same on both (XI class SAME): its nil is the same bytes, the ones
         * its own witness injects (over zeros and ones, in scratch storage:
         * the defined bits); a value that is not nil is a payload, walked. */
        const void *const *m = type;
        const witnesses *v = vwt(type);
        uint64_t size = v->size;
        if (r->kind(type) != 0x202 || m[1] != r->optional || !m[2] || !walk_fact_of(m[2],&f) || !f.guest ||
            f.verdict == WALK_FACT_REFUSE || f.xi_class != WALK_XI_SAME || vwt(m[2])->size != size || vwt(m[2])->extra != v->extra + 1 || size > 4096)
            return -1;
        typedef struct { const void *metadata; uintptr_t state; } response;
        typedef response SWIFT generic_fn(uintptr_t, const void *const *, const void *);
        generic_fn *get = HAO_DLSYM("swift_getGenericMetadata");
        if (!get || get(0,m + 2,r->optional).metadata != type) return 0;   /* the runtime's Optional of it only */
        hao_crit_enter();
        unsigned char *zeros = malloc((size_t)size * 2 + 1), *ones = zeros ? zeros + size : NULL;
        int nil = 1, defined = 0;
        if (!zeros || !injected_fill(type,1,0x00,zeros) || !injected_fill(type,1,0xff,ones)) {
            free(zeros); hao_crit_leave(); return 0;
        }
        for (uint64_t b = 0; b < size; ++b) {
            unsigned char mask = (unsigned char)~(zeros[b] ^ ones[b]);
            nil &= ((value[b] ^ zeros[b]) & mask) == 0;
            defined |= mask;
        }
        free(zeros);
        hao_crit_leave();
        if (!defined) return 0;   /* a nil no bit tells */
        if (nil) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }
        return collect(r,m[2],value,base,out,capacity,used,depth + 1);
    }
    switch (f.verdict) {
    case WALK_FACT_SAME:
        r->passes |= HAO_SV_PASS_IDENTICAL;
        return 1;
    case WALK_FACT_DYNAMIC:     /* the existential and field rules certify the dynamic parts */
        return -1;
    case WALK_FACT_CONVERT:
        if (f.guest) return guest_convert(r,type,&f,value,base,out,capacity,used,depth);
        return case_images(r,type,&f,value,base,out,capacity,used,depth);
    default:                    /* WALK_FACT_REFUSE, or a verdict this runtime does not know */
        return WRONG(r);
    }
#else
    (void)r; (void)type; (void)value; (void)base; (void)out; (void)capacity; (void)used; (void)depth;
    return -1;
#endif
}

/* Field I of the struct or tuple TYPE in VALUE: its type and offset into
 * *CHILD and *AT, 1; 0 where the value is refused there (a field outside its
 * parent: known wrong; live weak ObjC storage). */
static int field_at(reflection *r, const void *type, intptr_t i, const unsigned char *value,
                    const void **child_out, intptr_t *at_out)
{
    const witnesses *v = vwt(type);
    field_info info = {0};
    const void *child = r->field(type, i, &info);
    intptr_t at = r->offset(type, i);
    if (info.free_name) info.free_name(info.name);
    if (!child || at < 0 || (uint64_t)at > v->size || vwt(child)->size > v->size - (uint64_t)at) return WRONG(r);
    /* Reflection exposes a weak field's referent type. Nonzero weak ObjC
     * storage is not the strong object pointer certified by the first-
     * Optional rule; only its common zero representation is admitted. */
    if (!info.strong && r->kind(child) == 0x202 &&
        ((const void *const *)child)[1] == r->optional &&
        r->kind(((const void *const *)child)[2]) == 0x305) {
        uint64_t bits;
        if (vwt(child)->size != 8) return 0;
        memcpy(&bits,value + at,8);
        if (bits) return 0;
    }
    *child_out = child;
    *at_out = at;
    return 1;
}

/* The first rule of collect_inner's Optional block (1-8; 9: none, the selected() plan) that applies to the
 * Optional TYPE, by the same type-only conditions the block tests, kept per (metadata, facts generation, layout
 * check). Each rule's conditions name the type's layout only; the value is read after. */
static hao_gmap optional_rules = HAO_GMAP_INIT(4, 3, 8, 18);   /* (metadata, generation, known layout) -> rule */
static unsigned optional_rule_judged(reflection *r, const void *type)
{
    const void *const *m = type;
    const witnesses *v = vwt(type), *payload = vwt(m[2]);
    if (common_byte_optional_planned(type,1) == 1) return 1;
    int prefix = m[1] == r->optional && payload->extra && v->extra + 1 == payload->extra;
    uint64_t at, at2;
    uint32_t xi;
    unsigned first_byte;
    if (prefix && function_xi_word(r,m[2],&at)) return 2;
    if (prefix && tag_byte_xi(r,m[2],&at,&xi) && xi >= payload->extra) return 3;
    xi_enum xe;
    if (prefix && translated_xi_enum(r,m[2],&xe) && vwt(xe.type)->extra >= payload->extra &&
        xe.offset + vwt(xe.type)->size <= payload->size) return 4;
    const void *guest_enum;
    unsigned char nil[8 * HAO_SV_SPARE_WORDS];
    if (prefix && (guest_enum = xi_carrier(r,m[2],0,&at2)) && vwt(guest_enum)->extra >= payload->extra &&
        at2 + vwt(guest_enum)->size <= payload->size &&
        guest_spare_bit_xi(guest_enum,vwt(guest_enum)->extra - payload->extra,nil)) return 5;
    if (prefix && v->size == payload->size && byte_value_xi(r,m[2],&at,&first_byte,&xi) && xi >= payload->extra) return 6;
    if (m[1] == r->optional && !payload->extra && !v->extra &&
        !(payload->flags & 0x01910000) && !(v->flags & 0x01910000) &&
        payload->size && payload->size < HAO_SV_AGGREGATE_LIMIT && v->size == payload->size + 1 &&
        (v->flags & 255) == (payload->flags & 255) &&
        v->stride == ((v->size + (v->flags & 255)) & ~(uint64_t)(v->flags & 255))) return 7;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    {   /* pointer_word_xi's type-only conditions (it answers -1 for a type they exclude) */
        const void *t = type;
        unsigned levels = 0;
        int out = 0;
        while (r->kind(t) == 0x202 && ((const void *const *)t)[1] == r->optional && levels < 16) {
            const void *p = ((const void *const *)t)[2];
            if (!p || vwt(p)->extra != vwt(t)->extra + 1 || vwt(p)->size != vwt(t)->size) { out = 1; break; }
            t = p;
            ++levels;
        }
        walk_fact f;
        if (!out && levels && walk_fact_of(t,&f) && f.xi_class == WALK_XI_POINTER && f.xi_offset >= 0 &&
            f.xi_offset % 8 == 0 && (uint64_t)f.xi_offset + 8 <= v->size && vwt(t)->extra <= 0x7fffffff) return 8;
    }
#endif
    return 9;
}
static unsigned optional_first_rule(reflection *r, const void *type)
{
    uint64_t gen = r->gen ? r->gen : walk_memo_generation();
    uint64_t key[3] = {(uint64_t)(uintptr_t)type, gen, (uint64_t)(uintptr_t)r->known_layout};
    const uint64_t *e = gen ? hao_gmap_get(&optional_rules,key) : NULL;
    if (e) return (unsigned)e[3];
    unsigned rule = optional_rule_judged(r,type);
    uint64_t value = rule;
    if (gen && gen == walk_memo_generation()) reflect_remember(&optional_rules,key,&value,1);
    return rule;
}

/* The type prefix is shared by the generic walker and compiled field operations.
 * The latter enter the value rules only after proving that prefix at plan time. */
static int collect_body(reflection *r, const void *type, uintptr_t kind, const unsigned char *value,
                        uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth);

static int collect_inner(reflection *r, const void *type, const unsigned char *value,
                   uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    /* One frame of this function per level the walk recurses through it
     * stays on the native stack: at most 32 (a struct or tuple walked by its
     * fields alone takes none: aggregate_walk). The levels of the value
     * itself and its bytes are bounded by the hard caps (Common.h). Past the
     * depth bound, only what
     * settles a type without descending: a SAME row, a POD too small for a
     * pointer word with no inhabitant, a type of integers and floats only
     * (scalar_only, bounded itself). */
    uintptr_t kind = r->kind(type);
    const witnesses *v = vwt(type);
    if (r->nest > 32 || depth > HAO_SV_DEPTH_LIMIT) {
#ifdef HAO_SWIFT_VALUE_RUNTIME
        walk_fact f;
        if (walk_fact_of(type,&f) && f.verdict == WALK_FACT_SAME) { r->passes |= HAO_SV_PASS_IDENTICAL; return 1; }
#endif
        if ((v->size < 8 && !(v->flags & 0x10000) && !v->extra) ||
            ((kind == 0x200 || kind == 0x201 || kind == 0x301) && scalar_only(r,type,0))) {
            r->passes |= HAO_SV_PASS_IDENTICAL;
            return 1;
        }
        return 0;
    }
    if (v->size > HAO_SV_AGGREGATE_LIMIT) return 0;
    int fact = fact_verdict(r,type,value,base,out,capacity,used,depth);
    if (fact >= 0) return fact;
    /* A type declared differently on arm64 that guest code lays out, or one
     * that holds such a type inline, has no representation both sides read
     * alike: refused under every rule below, the one for small values
     * included. Inside a native opaque type everything is native-laid-out. */
    int archdiff = r->opaque ? 0 : holds_archdiff(r, type, 0);
    if (archdiff == 1) return WRONG(r);
    if (archdiff == 2 && !r->looking) {
        /* Fields not known somewhere inside: refused as unproven. The partial
         * walk still walks the type by the rules below, for a known-wrong part
         * beside the unknown one or a nil to convert that the refusal would
         * leave unconverted (flags only; nothing is patched): only the
         * unknown types themselves may refuse for it to stay report-only. */
        if (!r->survey) return 0;
        unsigned mark = *used, refused = r->surveyed, unknown = r->unknown;
        r->looking++;
        int ok = collect_inner(r, type, value, base, out, capacity, used, depth);
        r->looking--;
        /* A part refused there for any other reason may hide such a nil
         * (an Optional around the unknown type whose case it cannot tell). */
        unsigned self = !ok && (kind == 0x200 || kind == 0x301) && known_fields(r,type) < 0;   /* the unknown type itself */
        if ((!ok && !self) || r->surveyed - refused > r->unknown - unknown - self) r->passes |= HAO_SV_KNOWN_WRONG;
        for (unsigned i = mark; i < *used; ++i)
            if (out[i].bits != (r->known_layout ? out[i].arm_bits : out[i].receiver_bits)) r->passes |= HAO_SV_KNOWN_WRONG;
        *used = mark;
        return 0;
    }
    /* A patch rewrites a whole pointer word. A value of fewer than 8 bytes
     * holds no pointer, so no nil in it has a pointer extra inhabitant and
     * the case it is in cannot hide one: there is nothing to patch. */
    if (v->size < 8) { r->passes |= HAO_SV_PASS_IDENTICAL; return 1; }
    /* A type built of integers and floats only (scalar_only), guest or
     * native (settled_node takes either whole): the same bytes on both
     * architectures, whatever its case. */
    const void *const *gm = type;
    if ((kind == 0x200 || kind == 0x201) && gm[1] && scalar_only(r,type,0)) { r->passes |= HAO_SV_PASS_IDENTICAL; return 1; }
    if ((kind == 0x302 || kind == 0x202) && function_value(r,type)) { r->passes |= HAO_SV_PASS_IDENTICAL; return 1; }
    return collect_body(r,type,kind,value,base,out,capacity,used,depth);
}

static int collect_body(reflection *r, const void *type, uintptr_t kind, const unsigned char *value,
                        uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    const witnesses *v = vwt(type);
    if (type == r->string) {
        empty_plan shape;
        if (!selected(r,type,&shape,0)) return 0;
        uint64_t bits; memcpy(&bits,value + shape.offset,8);
        /* An active String cannot be any admitted nil discriminator. Live
         * storage uses the existing native object/ARC domain; this is not a
         * validator for arbitrary string bytes or foreign-runtime objects. */
        r->passes |= HAO_SV_PASS_OWNED;
        return bits > 2 ? 1 : WRONG(r);
    }
    if (kind == 0x202) {
        const void *const *m = type;
        const witnesses *payload = vwt(m[2]);
        /* The rules below in order; each applies by the type alone (then reads the value and returns). The
         * first that applies is kept per type (optional_first_rule): the rules before it are skipped. */
        unsigned first = r->noprune ? 1 : optional_first_rule(r,type);
        int byte_case = first > 1 ? -1 : r->noprune ? common_byte_optional_case_fresh(type,value) :
                                                     common_byte_optional_case(type,value);
        if (byte_case >= 0) {
            if (byte_case) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; } /* inactive payload remains opaque */
            return collect(r,m[2],value,base,out,capacity,used,depth + 1);
        }
        /* A payload whose inhabitants are a function's code word: this
         * Optional's nil is that word equal to the inhabitants the payload
         * already consumed, the same on both architectures. */
        uint64_t code_at;
        if (first <= 2 && m[1] == r->optional && payload->extra && v->extra + 1 == payload->extra &&
            function_xi_word(r,m[2],&code_at)) {
            uint64_t word, none = 0x7fffffffu - payload->extra;
            memcpy(&word,value + code_at,8);
            if (word == none) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }   /* inactive payload remains opaque */
            if (word > none && word < 0x7fffffffu) return WRONG(r); /* an outer Optional's nil: not this type's value */
            return collect(r,m[2],value,base,out,capacity,used,depth + 1);
        }
        /* A payload whose inhabitants are an enum's tag byte: this
         * Optional's nil is the byte 255 - the inhabitants inner Optionals
         * consumed, the same on both architectures. */
        uint64_t tag_at;
        uint32_t enum_xi;
        if (first <= 3 && m[1] == r->optional && payload->extra && v->extra + 1 == payload->extra &&
            tag_byte_xi(r,m[2],&tag_at,&enum_xi) && enum_xi >= payload->extra) {
            unsigned tag = value[tag_at], none = 255 - (enum_xi - payload->extra);
            if (tag == none) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }    /* inactive payload remains opaque */
            if (tag >= 256 - enum_xi && tag < none) return WRONG(r); /* an outer Optional's nil */
            return collect(r,m[2],value,base,out,capacity,used,depth + 1);
        }
        /* A payload whose inhabitants are a native spare-bit enum's that
         * differ by architecture (Foundation's Data: its representation's
         * spare bits are one byte's top nibble on arm64, the whole byte on
         * x86_64): this Optional's nil is the enum's XI k, k the inhabitants
         * inner Optionals consumed, in either architecture's encoding. Each
         * word in which the two differ is a patch: the encoding found, the
         * receiving witness set's (materialized as receiver_empty_bits does)
         * and arm64's. An index past arm64's XI count has no arm64 encoding,
         * and an outer Optional's nil is no value of this one: both refuse. */
        xi_enum xe;
        if (first <= 4 && m[1] == r->optional && payload->extra && v->extra + 1 == payload->extra &&
            translated_xi_enum(r,m[2],&xe) && vwt(xe.type)->extra >= payload->extra &&
            xe.offset + vwt(xe.type)->size <= payload->size) {
            uint64_t size = vwt(xe.type)->size;
            uint32_t k = vwt(xe.type)->extra - payload->extra;
            unsigned char x86[8 * HAO_SV_SPARE_WORDS], arm[8 * HAO_SV_SPARE_WORDS];
            int have_arm;
            const unsigned char *found = value + xe.offset;
            if (!xi_patterns(&xe,k,x86,arm,&have_arm)) return 0;
            int is_x86 = !memcmp(found,x86,(size_t)size), is_arm = have_arm && !memcmp(found,arm,(size_t)size);
            if (!is_x86 && !is_arm) {
                for (uint32_t j = k + 1; j < vwt(xe.type)->extra && j < k + 9; ++j) {   /* an outer nil */
                    unsigned char ox[8 * HAO_SV_SPARE_WORDS], oa[8 * HAO_SV_SPARE_WORDS];
                    int oh;
                    if (xi_patterns(&xe,j,ox,oa,&oh) &&
                        (!memcmp(found,ox,(size_t)size) || (oh && !memcmp(found,oa,(size_t)size)))) return WRONG(r);
                }
                return collect(r,m[2],value,base,out,capacity,used,depth + 1);
            }
            if (!have_arm) return WRONG(r);   /* a nil arm64 cannot encode */
            if (xe.offset % 8) return 0;
            /* The receiving witness set's own nil (kept per type: receiver_nil). */
            unsigned char receiver[8 * HAO_SV_SPARE_WORDS];
            if (!receiver_nil(r,type,xe.offset,size,receiver)) return WRONG(r);
            int ok = !memcmp(receiver,x86,(size_t)size) || !memcmp(receiver,arm,(size_t)size);
            for (uint64_t w = 0; ok && w < size; w += 8) {
                if (!memcmp(x86 + w,arm + w,8)) continue;
                if (w + 8 > size || *used == capacity) { ok = WRONG(r); break; }
                uint64_t f, rb, ab;
                memcpy(&f,found + w,8); memcpy(&rb,receiver + w,8); memcpy(&ab,arm + w,8);
                out[(*used)++] = (empty_patch){base + xe.offset + w, f, rb, k + 1, ab};
            }
            return ok;
        }
        /* A payload whose inhabitants are a guest enum's whose tag lies in
         * its payloads' spare bits (Enum.c guest_spare_bit_case's layout,
         * decoded from the image's record). Its witnesses are arm64 code and
         * read the arm64 encoding guest code wrote, so this Optional's nil,
         * the enum's XI k (k the inhabitants inner Optionals consumed), needs
         * no patch: it is inactive. A deeper XI is an outer Optional's nil,
         * no value of this one. Anything else is a present payload, walked as
         * the enum's case. Without this rule the Optional is refused, and the
         * whole value with it: a sibling's nil then reaches native witnesses
         * in the arm64 encoding (swift_retain(0x1)). */
        uint64_t guest_at;
        const void *guest_enum;
        if (first <= 5 && m[1] == r->optional && payload->extra && v->extra + 1 == payload->extra &&
            (guest_enum = xi_carrier(r,m[2],0,&guest_at)) && vwt(guest_enum)->extra >= payload->extra &&
            guest_at + vwt(guest_enum)->size <= payload->size) {
            uint64_t size = vwt(guest_enum)->size;
            uint32_t k = vwt(guest_enum)->extra - payload->extra;
            unsigned char nil[8 * HAO_SV_SPARE_WORDS];
            if (guest_spare_bit_xi(guest_enum,k,nil)) {
                const unsigned char *found = value + guest_at;
                if (!memcmp(found,nil,(size_t)size)) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }   /* inactive payload */
                for (uint32_t j = k + 1; j < vwt(guest_enum)->extra && j < k + 9; ++j)
                    if (guest_spare_bit_xi(guest_enum,j,nil) && !memcmp(found,nil,(size_t)size)) return WRONG(r);
                return collect(r,m[2],value,base,out,capacity,used,depth + 1);
            }
        }
        /* A payload whose inhabitants are a byte carrier's values
         * (byte_value_xi): this Optional's nil is the carrier's first
         * inhabitant plus the inhabitants inner Optionals consumed, the same
         * byte on both architectures; the next ones are outer Optionals'
         * nils, no value of this type; anything else is a present payload. */
        uint64_t byte_at;
        unsigned byte_first;
        uint32_t byte_xi;
        if (first <= 6 && m[1] == r->optional && payload->extra && v->extra + 1 == payload->extra && v->size == payload->size &&
            byte_value_xi(r,m[2],&byte_at,&byte_first,&byte_xi) && byte_xi >= payload->extra) {
            unsigned found = value[byte_at], none = byte_first + (byte_xi - payload->extra);
            if (found == none) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }   /* inactive payload remains opaque */
            if (found > none) return WRONG(r);                                   /* an outer Optional's nil */
            return collect(r,m[2],value,base,out,capacity,used,depth + 1);
        }
        /* No payload extra inhabitants: Swift's single-payload enum layout
         * adds a trailing 0/1 tag. Admit POD payloads only, and still walk a
         * present payload so unknown active enum fields cannot hide behind
         * the outer tag. Inactive payload bytes are never inspected. */
        if (first <= 7 && m[1] == r->optional && !payload->extra && !v->extra &&
            !(payload->flags & 0x01910000) && !(v->flags & 0x01910000) &&
            payload->size && payload->size < HAO_SV_AGGREGATE_LIMIT && v->size == payload->size + 1 &&
            (v->flags & 255) == (payload->flags & 255) &&
            v->stride == ((v->size + (v->flags & 255)) & ~(uint64_t)(v->flags & 255))) {
            unsigned tag = value[payload->size];
            if (tag == 1) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }
            if (tag != 0) return WRONG(r);   /* no case of this Optional */
            return collect(r,m[2],value,base,out,capacity,used,depth + 1);
        }
#ifdef HAO_SWIFT_VALUE_RUNTIME
        int pointer = first <= 8 ? pointer_word_xi(r,type,value,base,out,capacity,used,depth) : -1;
        if (pointer >= 0) return pointer;
#endif
        empty_plan plan;
        /* Unknown Optional means unknown active payload. Reject the entire
         * plan, even if another sibling already supplied a valid patch. */
        if (!selected(r, type, &plan, 0) || !plan.consumed) {
            if (guest_witnessed_optional(r,type)) { r->passes |= HAO_SV_PASS_OWNED; return 1; }
            /* A nil a native witness made for guest code to read inline
             * (r->known_layout): over a type guest code cannot lay out, it
             * reads none inline; the native encoding stays. */
            if (r->known_layout && native_owned_opaque(r,type)) { r->passes |= HAO_SV_PASS_OWNED; return 1; }
            /* Whether guest code reads it inline or not (a native struct
             * the frozen table does not cover), a first Optional's nil that
             * is the pointer word's XI0 is the zero word on both (selected),
             * so the plan without the inline-layout bound decides it. */
            if (r->known_layout) {
                int (*known)(const void *) = r->known_layout;
                r->known_layout = NULL;
                int planned = selected(r,type,&plan,0) && plan.consumed == 1;
                r->known_layout = known;
                if (planned) return pointer_xi_optional(r,type,&plan,value,base,out,capacity,used,depth);
            }
            return leaf(r,type,value);
        }
        return pointer_xi_optional(r,type,&plan,value,base,out,capacity,used,depth);
    }
    if (kind == 0x201) {
        if (leaf(r,type,value)) return 1;
        /* A guest enum with one payload case whose empty cases are the
         * payload's first extra inhabitants (Enum.c guest_single_payload_enum),
         * when selected() finds the word that carries them: there XI k is the
         * word k on arm64 (k from the inhabitants the payload's own Optionals
         * consumed). The enum's witnesses are arm64 code and read the
         * encoding guest code wrote, so an empty case needs no patch and has
         * no payload; the next inhabitants are an outer Optional's nils, no
         * value of this type; anything else is the payload, walked. Without
         * this rule the enum is refused, and the whole value with it. */
        const void *single;
        unsigned empty_cases;
        empty_plan inner;
        if (r->existentials && guest_single_payload_enum(type,&single,&empty_cases) && guest_tag_witnesses(r,single) &&
            !selected(r,single,&inner,0)) {
            r->passes |= HAO_SV_PASS_OWNED;   /* its case asked of the payload's guest witnesses */
            return 1;
        }
        if (guest_single_payload_enum(type,&single,&empty_cases) && selected(r,single,&inner,0) &&
            inner.offset <= v->size - 8) {
            uint64_t word, first = inner.consumed;
            memcpy(&word,value + inner.offset,8);
            const void *writer = single;
            uint64_t writer_at = 0;
            if (native_tag_witnesses(r,single) ||
                ((writer = native_xi_writer(r,type,single,&writer_at)) && inner.offset >= writer_at &&
                 inner.offset - writer_at + 8 <= vwt(writer)->size)) {
                /* The payload's tag witnesses are native (a tuple's: its
                 * metadata is the runtime's), or hand the request to a
                 * field's native ones (native_xi_writer), so the enum's
                 * own witnesses store and read its empty cases through them,
                 * in the native encoding (XI k is the word 2k on x86_64 for
                 * a pointer): compared with the words those witnesses make. */
                int found = native_empty_case(writer,inner.offset - writer_at,empty_cases,word);
                if (found < 0) return leaf(r,type,value);   /* no word made: not known */
                if (found < (int)empty_cases) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }
                if (found < (int)empty_cases + 8) return WRONG(r);
                return collect(r,single,value,base,out,capacity,used,depth + 1);
            }
            if (word >= first && word < first + empty_cases) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }
            if (word >= first + empty_cases && word < first + empty_cases + 8) return WRONG(r);
            return collect(r,single,value,base,out,capacity,used,depth + 1);
        }
        /* A single-payload enum of any image whose one empty case is its
         * payload's first extra inhabitant, a pointer word's XI0
         * (selected, nothing consumed): the zero word on both
         * architectures, whoever writes or reads it (Enum.cpp: the payload's
         * inhabitants in order; a class reference's, an existential's or a
         * metatype's XI0 is 0 on both). A small nonzero word is another
         * inhabitant, an outer Optional's nil: no value of this enum.
         * Anything else is the payload, walked. */
        if (single_payload_enum(type,&single,&empty_cases) && empty_cases == 1 && selected(r,single,&inner,0) &&
            !inner.consumed && inner.offset <= v->size - 8) {
            uint64_t word;
            memcpy(&word,value + inner.offset,8);
            if (!word) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }
            if (word < 4096) return WRONG(r);
            return collect(r,single,value,base,out,capacity,used,depth + 1);
        }
        enum_case_plan active;
        if (discover_enum_case(type,value,&active)) {
            if (!active.payload) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }   /* an empty case */
            return collect(r,active.payload,value,base,out,capacity,used,depth + 1);
        }
        const void *runtime_payloads[HAO_SV_MAX_ENUM_PAYLOADS];
        uint64_t extent;
        if (enum_payloads(type,runtime_payloads,&extent)) return WRONG(r);   /* its layout holds, the value is no case */
        fixed_enum_case fixed;
        fixed.malformed = 0;
        if (!discover_fixed_enum_case(type,value,&fixed)) return fixed.malformed ? WRONG(r) : 0;
        if (!fixed.payload) { r->passes |= HAO_SV_PASS_INACTIVE; return 1; }   /* the empty case: no payload */
        if (!fixed.spare) return collect(r,fixed.payload,value,base,out,capacity,used,depth + 1);
        unsigned first = *used;
        if (!collect(r,fixed.payload,(const unsigned char *)fixed.copy,base,out,capacity,used,depth + 1)) return 0;
        /* A patch is written into the live value: one over a tag bit would
         * change the case. */
        for (unsigned i = first; i < *used; ++i) {
            uint64_t at = out[i].offset - base;
            for (uint64_t b = at; b < at + 8; ++b)
                if ((fixed.mask[b / 8] >> (8 * (b % 8))) & 0xff) return WRONG(r);
        }
        return 1;
    }
    if (kind == 0x305) {
        r->passes |= HAO_SV_PASS_OWNED;
        if (common_objc_reference_value(type,value)) return 1;
        return common_objc_reference_type(type) ? WRONG(r) : 0;   /* a reference word that is no object */
    }
    /* A live existential or Swift object in a published value (the plain
     * walk; selected() plans their nils there too): native code takes it, so
     * each witness table must be native, its conformance descriptor in no
     * guest image (a guest conformance's table is arm64 code; a generic one's
     * table is instantiated on the heap), and a Swift object word a heap
     * pointer. A guest call of a native witness only copies them. Not
     * certified, but nothing known wrong either: a special representation
     * (the Error box) and a guest conformance to a native protocol, whose
     * calls native code makes through hao's callbacks; its payload is still
     * walked for a part that is known wrong. */
    if ((kind == 0x303 || kind == 0) && !r->existentials) {
        r->passes |= HAO_SV_PASS_OWNED;
        if (kind == 0) {
            uint64_t bits; memcpy(&bits,value,8);
            return bits >= 4096 && !(bits & 7) ? 1 : WRONG(r);
        }
        uint32_t flags, protocols; memcpy(&flags,(const char *)type + 8,4); memcpy(&protocols,(const char *)type + 12,4);
        uint64_t tables = flags & 0xffffff, first = (flags & 0x80000000u) ? 32 : 8;
        if (flags & 0x3f000000u) return 0;   /* a special representation: no rule */
        if (first + 8 * tables > v->size) return WRONG(r);
        /* Every protocol a Swift protocol defined in a guest image
         * (TargetExistentialTypeMetadata: kind, flags, protocol count, then
         * the superclass constraint if flag bit 30, then the protocol
         * references, bit 0 set for an ObjC protocol): native code cannot
         * name such a protocol, so it never calls through these tables; it
         * only copies the container. Then a guest conformance's table is
         * admitted. A native protocol's table must stay native. */
        int guest_protocols = protocols && protocols <= 64 && !(flags & 0x40000000u);
        for (uint32_t i = 0; guest_protocols && i < protocols; ++i) {
            uint64_t ref; memcpy(&ref,(const char *)type + 16 + 8 * i,8);
            if ((ref & 1) || !hao_image_for_addr(ref)) guest_protocols = 0;
        }
        int guest_conformance = 0;
        for (uint64_t i = 0; i < tables; ++i) {
            uint64_t table, conformance = 0;
            memcpy(&table,value + first + 8 * i,8);
            if (!table || !hao_probe_read8(table,&conformance) || !conformance) return WRONG(r);   /* no conformance */
            guest_conformance |= !guest_protocols && (hao_image_for_addr(table) || hao_image_for_addr(conformance));
        }
        int ok = existential_payload(r,type,value,base,out,capacity,used,depth);
        return guest_conformance ? 0 : ok;   /* not certified, not known wrong */
    }
    /* An extended existential (`any P<A>`): the ordinary containers, each
     * as the plain existential's rules take it. Its protocols are in its
     * shape's requirement signature, not read here: in a published value
     * every table is checked to name a conformance and the value is
     * certified only where no table or conformance is a guest image's; at a
     * guest call of a native witness the witness only copies the tables. */
    if (kind == 0x307) {
        int class_bound;
        unsigned tables;
        if (!extended_existential(type,&class_bound,&tables)) return 0;
        uint64_t first = class_bound ? 8 : 32;
        int guest_conformance = 0;
        if (!r->existentials) {
            if (class_bound) {
                uint64_t bits; memcpy(&bits,value,8);
                if (bits < 4096 || (bits & 7)) return WRONG(r);
            }
            for (unsigned i = 0; i < tables; ++i) {
                uint64_t table, conformance = 0;
                memcpy(&table,value + first + 8 * i,8);
                if (!table || !hao_probe_read8(table,&conformance) || !conformance) return WRONG(r);   /* no conformance */
                guest_conformance |= hao_image_for_addr(table) || hao_image_for_addr(conformance);
            }
        }
        int ok = existential_payload(r,type,value,base,out,capacity,used,depth);
        return guest_conformance ? 0 : ok;   /* not certified, not known wrong */
    }
    if (kind == 0x303) {   /* a guest call of a native witness (r->existentials) */
        uint32_t flags; memcpy(&flags,(const char *)type + 8,4);
        if ((flags & 0x3f000000u) == 0x01000000u) { r->passes |= HAO_SV_PASS_OWNED; return 1; }   /* Error: a runtime box */
        if (flags & 0x3f000000u) return 0;
        return existential_payload(r,type,value,base,out,capacity,used,depth);
    }
    if (kind != 0x200 && kind != 0x301) return other_kind(r,type,kind);
    intptr_t count = known_fields(r,type);
    if (count < 0) { r->unknown += r->looking != 0; return 0; }   /* fields not known */
    for (intptr_t i = 0; i < count; ++i) {
        const void *child;
        intptr_t at;
        if (!field_at(r, type, i, value, &child, &at)) return 0;
        if (!collect(r, child, value + at, base + (uint64_t)at,
                     out, capacity, used, depth + 1)) return 0;
    }
    return 1;
}

/* Survey mode (collect_survey_patches): print a type the walk refuses at
 * value offset BASE and go on with its siblings, so that one refused value
 * names every refusing type in it. The value is still refused. Only the
 * innermost refusing types are printed: a type that refuses for its own
 * reason after a descendant was printed is not. */
static void survey(reflection *r, const void *type, uint64_t base, unsigned depth)
{
    r->surveyed++;
    if (r->survey == 3 && r->naudit < r->naudit_max) {
        audit_entry *e = &r->audit[r->naudit++];
        e->type = type; e->offset = base; e->depth = depth;
        for (unsigned k = 0; k < depth && k < HAO_SV_AUDIT_CHAIN; ++k) e->chain[k] = r->chain[k];
    }
    if (r->survey != 1) return;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    typedef struct { const char *text; uintptr_t length; } type_name;
    typedef type_name SWIFT name_fn(const void *, bool);
    name_fn *name = HAO_DLSYM("swift_getTypeName");
    type_name n = name ? name(type,true) : (type_name){"?",1};
    hao_diag_prefix(HAO_DIAG);
    fprintf(HAO_DIAG,"Swift value survey: refused at offset %llu depth %u: metadata=%p kind=%#lx size=%llu flags=%#x xi=%#x type=%.*s\n",
        (unsigned long long)base,depth,type,(unsigned long)r->kind(type),(unsigned long long)vwt(type)->size,
        vwt(type)->flags,vwt(type)->extra,(int)(n.length > 4096 ? 4096 : n.length),n.text);
#else
    (void)type; (void)base; (void)depth;
#endif
}

/* Whether collect takes TYPE, a struct or tuple, by its fields alone, as
 * collect_inner would once its rules decline it: no facts row decides it, it
 * holds no type declared differently on arm64 (searched as collect_inner
 * searches), no rule takes it whole (a String, a native opaque type, a guest
 * type of scalars only or one its own witnesses handle), it has the 8 bytes
 * a patch needs and its fields are known. */
static int plain_judged(reflection *r, const void *type)
{
    uintptr_t kind = r->kind(type);
    const witnesses *v = vwt(type);
    const void *const *m = type;
    if ((kind != 0x200 && kind != 0x301) || v->size < 8 || v->size > HAO_SV_AGGREGATE_LIMIT || type == r->string) return 0;
    if ((r->boxed || r->existentials) && guest_witnessed(r,type)) return 0;
    if (!r->opaque && native_opaque(r,type)) return 0;
    walk_fact f;
    if (walk_fact_of(type,&f) && f.verdict != WALK_FACT_DYNAMIC) return 0;
    if (!r->opaque && holds_archdiff(r,type,0)) return 0;
    if (kind == 0x200 && m[1] && hao_image_for_addr((uint64_t)(uintptr_t)m[1]) && scalar_only(r,type,0)) return 0;
    return known_fields(r,type) >= 0;
}
/* The same, judged once per metadata and walk mode (Tables.c memo): each
 * part depends only on the type, the facts epoch, whether the walk is
 * inside a native opaque type, and whether guest-witnessed types are taken
 * whole there. */
static int plain_aggregate(reflection *r, const void *type)
{
    uintptr_t kind = r->kind(type);
    if (kind != 0x200 && kind != 0x301) return 0;
    uint64_t mode = walk_facts_epoch() * 4 + (r->opaque ? 2 : 0) + (r->boxed || r->existentials ? 1 : 0);
    int plain = plain_aggregate_memo(type,mode);
    if (plain < 0) {
        plain = plain_judged(r,type);
        if (mode == walk_facts_epoch() * 4 + (mode & 3)) plain_aggregate_remember(type,mode,plain);
    }
    return plain;
}

/* A plain aggregate's flat plan: what aggregate_walk does over its fields and every plain aggregate below
 * them, judged once per (metadata, facts generation, depth, walk mode) instead of per value. Its leaves are
 * the fields aggregate_walk hands to collect, in the order it does; a leaf whose collect is decided by the
 * type alone (flat_leaf_static: the rules collect and collect_inner apply before they read a byte) is left
 * out, its pass class kept for the plan. Each value then walks only the leaves that read it. The walk of a
 * SwiftUI value visited ~100 fields per copy on every guest call of a native witness (MenuBarAgent
 * 2026-12-02: most of its main thread); its plan has a few. Not in a survey (whose bookkeeping is per
 * aggregate) nor under the differential check (noprune). */
enum { FLAT_COLLECT, FLAT_WEAK };   /* WEAK: live weak ObjC storage refuses (field_at), else collect */
enum { FIELD_GENERIC, FIELD_BODY, FIELD_STRING, FIELD_POINTER_OPTIONAL,
       FIELD_FUNCTION_OPTIONAL, FIELD_TAG_OPTIONAL, FIELD_BYTE_OPTIONAL, FIELD_POD_OPTIONAL };
typedef struct {
    uint16_t op, opaque;
    union { uint32_t metadata_kind, payload_pass; };
    union {
        empty_plan empty;
        struct { uint64_t at, none, limit; };
    };
} field_operation;
typedef struct flat_plan flat_plan;
typedef struct {
    uint64_t offset;
    const void *type, *parent;
    uint32_t depth, kind;
    field_operation operation;
    flat_plan *payload;   /* owned, immutable present-payload program; never a live value */
} flat_leaf;
struct flat_plan { uint32_t n, passes, aggregate; flat_leaf leaf[]; };
enum { FLAT_MAX_LEAVES = 4096, FLAT_PAYLOAD_DEPTH = 16 };
static hao_gmap flat_plans = HAO_GMAP_INIT(5, 4, 8, 16);   /* (metadata, generation, depth|mode, known_layout) -> plan */

/* collect of TYPE (a field at DEPTH) where it is settled by the type alone: 1 with *PASS its pass class;
 * 0 where collect would read the value (or refuse). */
static int flat_leaf_static(reflection *r, const void *type, unsigned depth, unsigned *pass)
{
    if ((r->boxed || r->existentials) && guest_witnessed(r,type)) { *pass = HAO_SV_PASS_OWNED; return 1; }
    if (depth > HAO_SV_DEPTH_LIMIT || r->nest + 1 > 32) return 0;
    if (plain_aggregate(r,type)) return 0;
    const witnesses *v = vwt(type);
    uintptr_t kind = r->kind(type);
    const void *const *m = type;
    if (v->size > HAO_SV_AGGREGATE_LIMIT) return 0;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    walk_fact f;
    if (walk_fact_of(type,&f)) {
        if (f.verdict == WALK_FACT_SAME) { *pass = HAO_SV_PASS_IDENTICAL; return 1; }
        if (f.verdict != WALK_FACT_DYNAMIC) return 0;
    } else if (kind == 0x202 && m[1] == r->optional && m[2] && walk_fact_of(m[2],&f)) return 0;
#endif
    int opaque = r->opaque || native_opaque(r,type);
    if (!opaque && holds_archdiff(r,type,0)) return 0;
    if (v->size < 8) { *pass = HAO_SV_PASS_IDENTICAL; return 1; }
    if ((kind == 0x200 || kind == 0x201) && m[1] && scalar_only(r,type,0)) { *pass = HAO_SV_PASS_IDENTICAL; return 1; }
    if ((kind == 0x302 || kind == 0x202) && function_value(r,type)) { *pass = HAO_SV_PASS_IDENTICAL; return 1; }
    /* At witness/storage boundaries, an ordinary class-bound existential is
     * owner-opaque: collect_body -> existential_payload returns OWNED without
     * reading its object or conformance words. Publication still checks the
     * live conformance tables; opaque and extended existentials keep their
     * dynamic payload walk. The facts/archdiff/size prefix above still wins. */
    if (kind == 0x303 && r->existentials) {
        uint32_t flags; memcpy(&flags,(const char *)type + 8,4);
        if (!(flags & 0xbf000000u)) { *pass = HAO_SV_PASS_OWNED; return 1; }
    }
    /* Kinds no rule of collect_inner reads before other_kind, which takes them by the type alone: a Swift
     * object at a guest call of a native witness, a CF or foreign reference, a builtin. */
    if (type == r->string || kind == 0x202 || kind == 0x201 || kind == 0x305 || kind == 0x307 || kind == 0x303 ||
        kind == 0x200 || kind == 0x301) return 0;
    if (kind == 0 && r->existentials) { *pass = HAO_SV_PASS_OWNED; return 1; }
    if (kind == 0x203 || kind == 0x204) { *pass = HAO_SV_PASS_OWNED; return 1; }
    if (kind == 0x300) { *pass = (v->flags & 0x10000) ? HAO_SV_PASS_OWNED : HAO_SV_PASS_IDENTICAL; return 1; }
    return 0;
}

/* flat_leaf_static's answer, kept per (metadata, facts generation, walk mode): asked at every collect, not
 * only in plans (an Optional's payload, an enum's, an existential's). Depth and nesting are checked by the
 * caller (within bounds the answer does not depend on them). */
static hao_gmap statics = HAO_GMAP_INIT(5, 4, 8, 18);   /* (metadata, generation, mode, known layout) -> word */
/* the word: 1 not settled, 3 not settled and a plain aggregate (plain_aggregate), PASS + 4 settled with PASS */
static int static_outcome(reflection *r, const void *type, unsigned *pass, int *plain)
{
    uint64_t gen = r->gen ? r->gen : walk_memo_generation();
    if (!gen) return 0;
    uint64_t mode = (uint64_t)(r->existentials ? 1 : 0) | (uint64_t)(r->boxed ? 1 : 0) << 1 |
                    (uint64_t)(r->opaque ? 1 : 0) << 2 | (uint64_t)(unsigned)r->source << 8;
    uint64_t key[4] = {(uint64_t)(uintptr_t)type, gen, mode, (uint64_t)(uintptr_t)r->known_layout};
    const uint64_t *e = hao_gmap_get(&statics,key);
    uint64_t word;
    if (e) word = e[4];
    else {
        unsigned p = 0;
        word = flat_leaf_static(r,type,0,&p) ? (uint64_t)p + 4 : plain_aggregate(r,type) ? 3 : 1;
        if (gen == walk_memo_generation()) reflect_remember(&statics,key,&word,1);
    }
    if (word < 4) { *plain = word == 3; return 0; }
    *pass = (unsigned)(word - 4);
    return 1;
}

/* Compile only type decisions. No live value, object, enum case, existential
 * payload or patch is retained. The enclosing plan binds these decisions to
 * the metadata/facts generation, source direction, mode and layout callback.
 * Unproven prefixes continue through collect, including all conversion rows. */
static field_operation field_operation_for(reflection *r, const void *type, unsigned depth)
{
    field_operation p = {0};
    if (depth > HAO_SV_DEPTH_LIMIT) return p;
    if ((r->boxed || r->existentials) && guest_witnessed(r,type)) return p;
    if (!r->known_layout && !r->existentials && !r->boxed && !r->source && hao_sv_type_settled(type,0)) return p;
    const witnesses *v = vwt(type);
    uintptr_t kind = r->kind(type);
    const void *const *m = type;
    if (v->size < 8 || v->size > HAO_SV_AGGREGATE_LIMIT) return p;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    walk_fact f;
    if (walk_fact_of(type,&f)) {
        if (f.verdict != WALK_FACT_DYNAMIC) return p;
    } else if (kind == 0x202 && m[1] == r->optional && m[2] && walk_fact_of(m[2],&f)) {
        return p;   /* fact_verdict may inspect this Optional's current nil */
    }
#endif
    p.opaque = !r->opaque && native_opaque(r,type);
    if (!r->opaque && !p.opaque && holds_archdiff(r,type,0)) return (field_operation){0};
    if ((kind == 0x200 || kind == 0x201) && m[1] && scalar_only(r,type,0)) return (field_operation){0};
    if ((kind == 0x302 || kind == 0x202) && function_value(r,type)) return (field_operation){0};
    p.op = FIELD_BODY;
    p.metadata_kind = kind;
    /* These proofs must use the same opaque context as collect_body. */
    r->opaque += p.opaque;
    if (type == r->string) {
        if (selected(r,type,&p.empty,0)) p.op = FIELD_STRING;
    } else if (kind == 0x202) {
        const witnesses *payload = vwt(m[2]);
        unsigned rule = optional_first_rule(r,type);
        uint32_t xi;
        unsigned first;
        switch (rule) {
        case 2:
            if (function_xi_word(r,m[2],&p.at)) {
                p.op = FIELD_FUNCTION_OPTIONAL;
                p.none = 0x7fffffffu - payload->extra;
                p.limit = 0x7fffffffu;
            }
            break;
        case 3:
            if (tag_byte_xi(r,m[2],&p.at,&xi) && xi >= payload->extra) {
                p.op = FIELD_TAG_OPTIONAL;
                p.none = 255 - (xi - payload->extra);
                p.limit = 256 - xi;
            }
            break;
        case 6:
            if (byte_value_xi(r,m[2],&p.at,&first,&xi) && xi >= payload->extra) {
                p.op = FIELD_BYTE_OPTIONAL;
                p.none = first + (xi - payload->extra);
            }
            break;
        case 7:
            p.op = FIELD_POD_OPTIONAL;
            p.at = payload->size;
            p.none = 1;
            break;
        case 9:
            if (selected(r,type,&p.empty,0) && p.empty.consumed) p.op = FIELD_POINTER_OPTIONAL;
            break;
        default: break;   /* other value rules keep their existing implementation */
        }
    }
    if (kind == 0x202 && p.op != FIELD_BODY) {
        /* Only a payload settled by its type can be omitted. The live outer
         * discriminator is still checked before taking this pass class. */
        p.payload_pass = 0;
        unsigned pass = 0;
        if (depth < HAO_SV_DEPTH_LIMIT && flat_leaf_static(r,m[2],depth + 1,&pass)) {
            p.payload_pass = pass;
            if (!r->known_layout && !r->existentials && !r->boxed && !r->source && hao_sv_type_settled(m[2],0))
                p.payload_pass = HAO_SV_PASS_IDENTICAL;
        }
    }
    r->opaque -= p.opaque;
    return p;
}

static int flat_walk(reflection *r, const flat_plan *plan, const unsigned char *value, uint64_t base,
                     empty_patch *out, unsigned capacity, unsigned *used);

static int field_value(reflection *r, const flat_leaf *l, const unsigned char *value, uint64_t base,
                       empty_patch *out, unsigned capacity, unsigned *used)
{
    const field_operation *p = &l->operation;
    uint64_t word;
    switch (p->op) {
    case FIELD_STRING:
        memcpy(&word,value + p->empty.offset,8);
        r->passes |= HAO_SV_PASS_OWNED;
        return word > 2 ? 1 : WRONG(r);
    case FIELD_POINTER_OPTIONAL: {
        int nil = pointer_xi_nil(r,l->type,&p->empty,value,base,out,capacity,used,l->depth);
        if (nil >= 0) return nil;
        goto payload;
    }
    case FIELD_FUNCTION_OPTIONAL:
        memcpy(&word,value + p->at,8);
        if (word == p->none) break;
        if (word > p->none && word < p->limit) return WRONG(r);
        goto payload;
    case FIELD_TAG_OPTIONAL:
        word = value[p->at];
        if (word == p->none) break;
        if (word >= p->limit && word < p->none) return WRONG(r);
        goto payload;
    case FIELD_BYTE_OPTIONAL:
    case FIELD_POD_OPTIONAL:
        word = value[p->at];
        if (word == p->none) break;
        if (word > p->none) return WRONG(r);
        goto payload;
    default:
        return collect_body(r,l->type,p->metadata_kind,value,base,out,capacity,used,l->depth);
    }
    r->passes |= HAO_SV_PASS_INACTIVE;
    return 1;
payload:
    if (p->payload_pass && r->nest < 32) {
        r->passes |= p->payload_pass;
        return 1;
    }
    if (l->payload && r->nest < 32) {
        /* collect counts a plain aggregate once without taking a native-stack
         * frame; a single-field payload counts itself in field_walk instead. */
        if (l->payload->aggregate) VP(r,0,1);
        return flat_walk(r,l->payload,value,base,out,capacity,used);
    }
    return collect(r,((const void *const *)l->type)[2],value,base,out,capacity,used,l->depth + 1);
}

/* Preserve collect's dynamic context and refusal provenance. Bounds depend on
 * the enclosing value, not just its type, and are checked on every execution. */
static int field_walk(reflection *r, const flat_leaf *l, const unsigned char *value, uint64_t base,
                      empty_patch *out, unsigned capacity, unsigned *used)
{
    if (!l->operation.op || r->nest >= 32)
        return collect(r,l->type,value,base,out,capacity,used,l->depth);
    VP(r,0,1);
    r->opaque += l->operation.opaque;
    if (l->depth < HAO_SV_AUDIT_CHAIN) r->chain[l->depth] = l->type;
    r->nest++;
    int ok = field_value(r,l,value,base,out,capacity,used);
    r->nest--;
    r->opaque -= l->operation.opaque;
    if (!ok && !r->unresolved) r->unresolved = l->type;
    return ok;
}

/* The plan of the plain aggregate TYPE entered at DEPTH, or NULL where aggregate_walk must walk it (a field
 * outside its parent, too many leaves, no memory). Fields in aggregate_walk's order: depth first. */
static flat_plan *flat_build_nested(reflection *r, const void *type, unsigned depth,
                                    unsigned level, unsigned *remaining);

static void flat_free(flat_plan *plan)
{
    if (!plan) return;
    for (uint32_t i = 0; i < plan->n; ++i) flat_free(plan->leaf[i].payload);
    free(plan);
}

/* A present Optional payload has its own immutable program. These are owned
 * by the enclosing plan, not separately published: one generation/mode/layout
 * key covers the whole tree. The construction depth and shared leaf budget
 * bound even recursive or pathological metadata; a declined subtree simply
 * takes collect at execution time. No payload byte is read while building. */
static flat_plan *flat_payload(reflection *r, const flat_leaf *parent, unsigned level, unsigned *remaining)
{
    const field_operation *p = &parent->operation;
    if (p->op < FIELD_POINTER_OPTIONAL || p->payload_pass || parent->depth >= HAO_SV_DEPTH_LIMIT ||
        level >= FLAT_PAYLOAD_DEPTH || !*remaining) return NULL;
    const void *type = ((const void *const *)parent->type)[2];
    unsigned depth = parent->depth + 1;
    if (!r->known_layout && !r->existentials && !r->boxed && !r->source && hao_sv_type_settled(type,0)) return NULL;
    r->opaque += p->opaque;
    flat_plan *plan = NULL;
    if (plain_aggregate(r,type)) {
        plan = flat_build_nested(r,type,depth,level + 1,remaining);
    } else {
        field_operation operation = field_operation_for(r,type,depth);
        if (operation.op && (plan = malloc(sizeof *plan + sizeof(flat_leaf)))) {
            *remaining -= 1;
            plan->n = 1; plan->passes = 0; plan->aggregate = 0;
            flat_leaf *l = &plan->leaf[0];
            *l = (flat_leaf){.type = type, .parent = parent->type, .depth = depth, .operation = operation};
            l->payload = flat_payload(r,l,level + 1,remaining);
        }
    }
    r->opaque -= p->opaque;
    return plan;
}

static flat_plan *flat_build_nested(reflection *r, const void *type, unsigned depth,
                                    unsigned level, unsigned *remaining)
{
    VP(r,3,1);
    typedef struct { const void *type; uint64_t base; unsigned depth; intptr_t next, count; } frame;
    frame local[16], *s = local;
    size_t n = 0, cap = 16, nl = 0, lcap = 32;
    flat_plan *plan = malloc(sizeof *plan + lcap * sizeof(flat_leaf));
    unsigned passes = 0;
    int ok = plan != NULL;
    if (plan) { plan->n = 0; plan->aggregate = 1; }
    if (ok) s[n++] = (frame){type, 0, depth, 0, known_fields(r,type)};
    while (ok && n) {
        frame *f = &s[n - 1];
        if (f->count < 0) { ok = 0; break; }
        if (f->next >= f->count) { n--; continue; }
        intptr_t i = f->next++;
        const witnesses *v = vwt(f->type);
        field_info info = {0};
        const void *child = r->field(f->type,i,&info);
        intptr_t at = r->offset(f->type,i);
        if (info.free_name) info.free_name(info.name);
        if (!child || at < 0 || (uint64_t)at > v->size || vwt(child)->size > v->size - (uint64_t)at) { ok = 0; break; }
        uint64_t off = f->base + (uint64_t)at;
        /* field_at's weak rule: the field's bytes decide; then collect as any field */
        int weak = !info.strong && r->kind(child) == 0x202 && ((const void *const *)child)[1] == r->optional &&
                   r->kind(((const void *const *)child)[2]) == 0x305;
        if (weak && vwt(child)->size != 8) { ok = 0; break; }   /* refused per value: aggregate_walk says so */
        if (!weak && f->depth < HAO_SV_DEPTH_LIMIT && plain_aggregate(r,child)) {
            if (n == cap) {
                frame *t = s == local ? malloc(2 * cap * sizeof *t) : realloc(s,2 * cap * sizeof *t);
                if (!t) { ok = 0; break; }
                if (s == local) memcpy(t,local,sizeof local);
                s = t; cap *= 2; f = &s[n - 1];
            }
            s[n++] = (frame){child, off, f->depth + 1, 0, known_fields(r,child)};
            continue;
        }
        unsigned pass = 0;
        if (!weak && flat_leaf_static(r,child,f->depth + 1,&pass)) { passes |= pass; continue; }
        if (!*remaining) { ok = 0; break; }
        if (nl == lcap) {
            flat_plan *t = realloc(plan,sizeof *plan + 2 * lcap * sizeof(flat_leaf));
            if (!t) { ok = 0; break; }
            plan = t; lcap *= 2;
        }
        flat_leaf *l = &plan->leaf[nl++];
        *l = (flat_leaf){.offset = off, .type = child, .parent = f->type, .depth = f->depth + 1,
                         .kind = weak ? FLAT_WEAK : FLAT_COLLECT};
        *remaining -= 1;
        plan->n = (uint32_t)nl;   /* flat_free also owns fully built subtrees on failure */
        l->operation = field_operation_for(r,child,l->depth);
        l->payload = flat_payload(r,l,level,remaining);
    }
    if (s != local) free(s);
    if (!ok) { flat_free(plan); return NULL; }
    flat_plan *t = realloc(plan,sizeof *plan + (nl ? nl : 1) * sizeof(flat_leaf));
    if (t) plan = t;
    plan->n = (uint32_t)nl;
    plan->passes = passes;
    return plan;
}

/* TYPE's plan for this walk (flat_build), made once; NULL where there is none or none may be kept. */
static flat_plan *flat_plan_for(reflection *r, const void *type, unsigned depth)
{
    uint64_t gen = r->gen ? r->gen : walk_memo_generation();
    if (!gen) return NULL;
    uint64_t mode = (uint64_t)depth | (uint64_t)(r->existentials ? 1 : 0) << 16 | (uint64_t)(r->boxed ? 1 : 0) << 17 |
                    (uint64_t)(r->opaque ? 1 : 0) << 18 | (uint64_t)(unsigned)r->source << 20;
    uint64_t key[4] = {(uint64_t)(uintptr_t)type, gen, mode, (uint64_t)(uintptr_t)r->known_layout};
    const uint64_t *e = hao_gmap_get(&flat_plans,key);
    if (e) return (flat_plan *)(uintptr_t)e[4];
    unsigned remaining = FLAT_MAX_LEAVES;
    flat_plan *plan = flat_build_nested(r,type,depth,0,&remaining);
    if (gen != walk_memo_generation()) { flat_free(plan); return NULL; }
    uint64_t value = (uint64_t)(uintptr_t)plan;
    reflect_remember(&flat_plans,key,&value,1);
    e = hao_gmap_get(&flat_plans,key);
    if (e && e[4] != value) { flat_free(plan); return (flat_plan *)(uintptr_t)e[4]; }   /* another thread's, kept */
    if (!e) { flat_free(plan); return NULL; }                                             /* the table is full */
    return plan;   /* kept for the life of the process (never freed) */
}

/* aggregate_walk of TYPE at VALUE by its plan: the same patches, result, unresolved type and pass classes. */
static int flat_walk(reflection *r, const flat_plan *plan, const unsigned char *value, uint64_t base,
                     empty_patch *out, unsigned capacity, unsigned *used)
{
    VP(r,1,1);
    r->passes |= plan->passes;
    for (uint32_t i = 0; i < plan->n; ++i) {
        VP(r,2,1);
        const flat_leaf *l = &plan->leaf[i];
        if (l->kind == FLAT_WEAK) {
            uint64_t bits;
            memcpy(&bits,value + l->offset,8);
            if (bits) { if (!r->unresolved) r->unresolved = l->parent; return 0; }
        }
        if (!field_walk(r,l,value + l->offset,base + l->offset,out,capacity,used)) {
            if (!r->unresolved) r->unresolved = l->parent;
            return 0;
        }
    }
    return 1;
}

/* collect of a plain aggregate (plain_aggregate) and of every plain
 * aggregate below it, on an explicit stack instead of the native one: a
 * view type nested hundreds of structs deep costs one native frame. Each
 * aggregate ends as collect ends it (survey mode: surveyed when it refuses
 * and nothing inside it was; else the innermost refusing type is the
 * unresolved one). Other fields go to collect. */
typedef struct {
    const void *type;
    const unsigned char *value;
    uint64_t base;
    unsigned depth, first, before;
    intptr_t next, count;
} aggregate_frame;
static int aggregate_walk(reflection *r, const void *type, const unsigned char *value, uint64_t base,
                          empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    aggregate_frame local[8], *s = local;
    size_t n = 0, cap = 8;
    int result = 1;
    for (;;) {
        if (type) {   /* enter TYPE at VALUE: a frame */
            if (depth < HAO_SV_AUDIT_CHAIN) r->chain[depth] = type;
            s[n++] = (aggregate_frame){type,value,base,depth,*used,r->surveyed,0,known_fields(r,type)};
            type = NULL;
        }
        aggregate_frame *f = &s[n - 1];
        int ok = 1;
        if (f->next < f->count) {
            const void *child;
            intptr_t at;
            if ((ok = field_at(r,f->type,f->next++,f->value,&child,&at))) {
                if (f->depth < HAO_SV_DEPTH_LIMIT && plain_aggregate(r,child)) {
                    if (n == cap) {   /* grow the stack; without memory the child is walked by collect */
                        aggregate_frame *t = s == local ? malloc(2 * cap * sizeof *t) : realloc(s,2 * cap * sizeof *t);
                        if (t && s == local) memcpy(t,local,sizeof local);
                        if (t) { s = t; cap *= 2; }
                    }
                    if (n < cap) {
                        type = child; value = s[n - 1].value + at; base = s[n - 1].base + (uint64_t)at; depth = s[n - 1].depth + 1;
                        continue;
                    }
                    f = &s[n - 1];
                }
                ok = collect(r,child,f->value + at,f->base + (uint64_t)at,out,capacity,used,f->depth + 1);
                if (ok) continue;
            }
        }
        /* The aggregate ends: complete (OK), or refused at a field. */
        n--;
        if (r->survey && (!ok || r->surveyed != f->before)) {
            if (!ok && r->surveyed == f->before) {
                if (!r->unresolved) r->unresolved = f->type;
                *used = f->first;   /* nothing inside a refusing type is patched */
                survey(r,f->type,f->base,f->depth);
            }
            ok = 1;   /* keep walking */
        }
        if (!ok) {
            if (!r->unresolved) r->unresolved = f->type;
            result = 0;
            break;
        }
        if (!n) break;
    }
    if (s != local) free(s);
    return result;
}

static int collect(reflection *r, const void *type, const unsigned char *value,
                   uint64_t base, empty_patch *out, unsigned capacity, unsigned *used, unsigned depth)
{
    VP(r,0,1);
    /* Inside an existential, a guest type its own (guest) witnesses handle
     * whole: the guest's encoding is read by the code that wrote it. */
    if (r->boxed && guest_witnessed(r,type)) { r->passes |= HAO_SV_PASS_OWNED; return 1; }
    /* Also at a guest call of a native witness (r->existentials): the native
     * witness hands such a value whole to its own guest witnesses, as
     * swiftvalue.c guest_ranges takes it. */
    if (r->existentials && guest_witnessed(r,type)) { r->passes |= HAO_SV_PASS_OWNED; return 1; }
    /* A type its kept graph node settles, with all below it, needs no walk: no patch and no refusal can come
     * from it. The walk asked reflection for every field of it on every crossing (most of a SwiftUI value's
     * fields). Not in a survey or audit, nor with a layout check (known_layout), which refuse on the way;
     * nor where existential payloads are walked (r->existentials, inside a box): what a box holds is a
     * dynamic type the static graph cannot know; nor for a value of a known writer (r->source): the graph
     * settles a type for values of either encoding, and a native-written one's nils may still need the
     * guest's encoding (Weather: HAO_SV_PRUNE_CHECK found the native-source walk patching under a settled
     * node). */
    if (!r->noprune && !r->survey && !r->known_layout && !r->existentials && !r->boxed && !r->source &&
        hao_sv_type_settled(type,0)) {
        r->passes |= HAO_SV_PASS_IDENTICAL;
        return 1;
    }
    unsigned settled_pass;
    int plain = -1;   /* unknown: asked of plain_aggregate below */
    if (!r->noprune && !r->survey && depth <= HAO_SV_DEPTH_LIMIT && r->nest + 1 <= 32 &&
        static_outcome(r,type,&settled_pass,&plain)) {
        r->passes |= settled_pass;
        return 1;
    }
    if (depth <= HAO_SV_DEPTH_LIMIT && (plain >= 0 ? plain : plain_aggregate(r,type))) {
        flat_plan *plan = !r->survey && !r->noprune && r->nest <= 31 ? flat_plan_for(r,type,depth) : NULL;
        if (plan) return flat_walk(r,plan,value,base,out,capacity,used);
        VP(r,4,1);
        return aggregate_walk(r,type,value,base,out,capacity,used,depth);
    }
    int opaque = !r->opaque && native_opaque(r,type);
    r->opaque += (unsigned)opaque;
    unsigned before = r->surveyed, first = *used;
    if (depth < HAO_SV_AUDIT_CHAIN) r->chain[depth] = type;
    r->nest++;
    VP(r,5,1);
    int ok = collect_inner(r,type,value,base,out,capacity,used,depth);
    r->nest--;
    r->opaque -= (unsigned)opaque;
    if (r->survey && (!ok || r->surveyed != before)) {
        if (!ok && r->surveyed == before) {
            if (!r->unresolved) r->unresolved = type;
            *used = first;  /* nothing inside a refusing type is patched: its layout is not known */
            survey(r,type,base,depth);
        }
        return 1;           /* keep walking; collect_patches refuses the value */
    }
    if (!ok && !r->unresolved) r->unresolved = type;
    return ok;
}

/* swift_getMetadataKind without the call into libswiftCore (Metadata.h getEnumeratedMetadataKind): the
 * first word, any value past the last enumerated kind (0x7ff) an ObjC isa, a class (0). Asked for every node
 * of every walk; the native call was the walk's largest single cost once fields were planned. */
static uintptr_t SWIFT metadata_kind(const void *type)
{
    uintptr_t k = *(const uintptr_t *)type;
    return k > 0x7ff ? 0 : k;
}

static int collect_patches_run(const void *type, const void *value, empty_patch *out,
                               unsigned capacity, const void **unresolved, int existentials,
                               int (*known_layout)(const void *), int survey_mode, unsigned *passes, int noprune)
{
#ifdef HAO_VALUE_PROFILE
    uint64_t profile_start = hao_opt.metadata_count && !noprune ? mach_absolute_time() : 0;
#endif
    reflection r = {
        HAO_DLSYM("swift_getMetadataKind") ? metadata_kind : NULL,
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"), HAO_DLSYM("$sSSN"), NULL, existentials,
        known_layout, 0, survey_mode,
    };
#ifdef HAO_VALUE_PROFILE
    r.profiling = profile_start != 0;
#endif
    nominals(&r);
    r.source = existentials & (HAO_SV_SOURCE_GUEST | HAO_SV_SOURCE_NATIVE);
    r.existentials = existentials & 1;
    r.noprune = noprune;
    r.gen = walk_memo_generation();   /* once per walk: every kept answer below is looked up under it */
    unsigned used = 0;
    if (passes) *passes = 0;
    if (unresolved) *unresolved = type;
    if (!type || !value || !out || !r.kind || !r.count || !r.offset || !r.field || !r.array || !r.optional) return -1;
    if (!collect(&r, type, value, 0, out, capacity, &used, 0) || (r.surveyed && survey_mode != 2)) {
        if (unresolved && r.unresolved) *unresolved = r.unresolved;
        if (passes) *passes = r.passes & (HAO_SV_UNCONVERTIBLE | HAO_SV_KNOWN_WRONG);
#ifdef HAO_VALUE_PROFILE
        value_profile_note(&r,type,profile_start,-1);
#endif
        return -1;
    }
    if (unresolved) *unresolved = NULL;
    if (passes) *passes = r.passes;
#ifdef HAO_VALUE_PROFILE
    value_profile_note(&r,type,profile_start,(int)used);
#endif
    return (int)used;
}

/* Test switch HAO_SV_PRUNE_CHECK (a HAO_TEST_SWITCHES build): every walk runs again without pruning settled
 * types (collect) and must give the same result and patches, or the process aborts naming the type. */
static int prune_check(void)
{
    static int on = -1;
    if (on < 0) { const char *v = hao_test_switches ? getenv("HAO_SV_PRUNE_CHECK") : NULL; on = v && *v && strcmp(v, "0"); }
    return on;
}
static int collect_patches(const void *type, const void *value, empty_patch *out,
                           unsigned capacity, const void **unresolved, int existentials,
                           int (*known_layout)(const void *), int survey_mode, unsigned *passes)
{
    int n = collect_patches_run(type,value,out,capacity,unresolved,existentials,known_layout,survey_mode,passes,0);
    if (!prune_check() || survey_mode) return n;   /* a survey prints; it neither prunes nor plans */
    empty_patch *full = calloc(capacity ? capacity : 1, sizeof *full);
    if (!full) return n;
    unsigned full_passes = 0;
    const void *full_unresolved = NULL;
    int m = collect_patches_run(type,value,full,capacity,&full_unresolved,existentials,known_layout,survey_mode,&full_passes,1);
    /* pass classes: the same refusal classes always; on success the full walk's (a pruned or planned walk
     * may name IDENTICAL for a part the full walk certifies otherwise, never anything else) */
    unsigned mine = passes ? *passes : full_passes;
    unsigned refuse = HAO_SV_UNCONVERTIBLE | HAO_SV_KNOWN_WRONG;
    int pass_diff = (mine & refuse) != (full_passes & refuse) ||
                    (n >= 0 && (mine & ~(unsigned)HAO_SV_PASS_IDENTICAL & ~full_passes));
    if (m != n || pass_diff || (unresolved && *unresolved != full_unresolved) ||
        (n > 0 && memcmp(out, full, (size_t)n * sizeof *full))) {
        fprintf(stderr, "hao: HAO_SV_PRUNE_CHECK: pruned walk differs for metadata %p: %d vs %d patches, passes %#x vs %#x, unresolved %p vs %p (existentials %d)\n",
                type, n, m, mine, full_passes, unresolved ? *unresolved : NULL, full_unresolved, existentials);
        abort();
    }
    free(full);
    return n;
}

int collect_empty_patches_detail(const void *type, const void *value, empty_patch *out,
                                 unsigned capacity, const void **unresolved)
{
    return collect_patches(type,value,out,capacity,unresolved,0,NULL,0,NULL);
}

int collect_value_patches(const void *type, const void *value, empty_patch *out, unsigned capacity,
                          const void **unresolved, int existentials, int (*known_layout)(const void *),
                          unsigned *passes)
{
    return collect_patches(type,value,out,capacity,unresolved,existentials,known_layout,0,passes);
}

int collect_survey_patches(const void *type, const void *value, empty_patch *out,
                           unsigned capacity, const void **unresolved)
{
    return collect_patches(type,value,out,capacity,unresolved,0,NULL,1,NULL);
}

int collect_partial_patches(const void *type, const void *value, empty_patch *out, unsigned capacity,
                            int existentials, int (*known_layout)(const void *), unsigned *passes)
{
    return collect_patches(type,value,out,capacity,NULL,existentials,known_layout,2,passes);
}

int collect_audit_patches(const void *type, const void *value, empty_patch *out, unsigned capacity, int existentials,
                          audit_entry *entries, unsigned max, unsigned *n)
{
    reflection r = {
        HAO_DLSYM("swift_getMetadataKind"),
        reflect_count_fn(),
        reflect_offset_fn(),
        reflect_field_fn(),
        HAO_DLSYM("$sSaMn"), HAO_DLSYM("$sSqMn"), HAO_DLSYM("$sSSN"), NULL, existentials,
        NULL, 0, 3,
    };
    nominals(&r);
    r.source = existentials & (HAO_SV_SOURCE_GUEST | HAO_SV_SOURCE_NATIVE);
    r.existentials = existentials & 1;
    r.audit = entries; r.naudit_max = max;
    unsigned used = 0;
    *n = 0;
    if (!type || !value || !out || !r.kind || !r.count || !r.offset || !r.field || !r.array || !r.optional) return -1;
    (void)collect(&r, type, value, 0, out, capacity, &used, 0);
    *n = r.naudit;
    return (int)used;
}

int collect_witness_patches(const void *type, const void *value, empty_patch *out, unsigned capacity)
{
    return collect_patches(type,value,out,capacity,NULL,1,NULL,0,NULL);
}

int collect_inline_patches(const void *type, const void *value, empty_patch *out, unsigned capacity,
                           int (*known_layout)(const void *))
{
    return collect_patches(type,value,out,capacity,NULL,1,known_layout,0,NULL);
}

int collect_empty_patches(const void *type, const void *value, empty_patch *out, unsigned capacity)
{
    return collect_empty_patches_detail(type,value,out,capacity,NULL);
}
