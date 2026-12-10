/* Direct payload enums. Source: Swift ABI Metadata.h, ReflectionRecords.h,
 * MetadataLookup.cpp, Enum.cpp and GenEnum.cpp. Keep the outer enum's
 * representation proof separate from its payload's Optional discriminator.
 *
 * Layout facts. Swift decides an enum's layout once per type: IRGen picks
 * an EnumImplStrategy (single payload, multi-payload with spare bits or an
 * extra tag byte) and the runtime lays out generic and resilient enums once
 * when it completes their metadata (Enum.cpp). Every value of the type is
 * then read by that one decision. This file proves the same decisions from
 * the metadata, and keeps them the same way: per type, never per value.
 *
 *  - The case table (enum_facts): one scan of the type's descriptor gives
 *    every case's payload metadata (resolved from its mangled name, as the
 *    runtime itself resolves it), which cases are indirect, the box type,
 *    the empty-case count and the largest payload. Every case-table
 *    question (any field kind, least count, boxed or not, the inline
 *    payloads) is answered from it, exactly as enum_cases_raw answers it.
 *  - The strategies: single payload, runtime multi-payload, fixed tag byte
 *    (boxed and direct), native spare bits and guest spare bits. Each is a
 *    slot of the type's facts, proved the first time it is asked and kept
 *    as "does not apply" or as that layout's parameters (tags, tag offset,
 *    masks, spare bits).
 *  - A value is read from its type's facts and its own bytes (through the
 *    type's own value witnesses where the layout says so): the active case
 *    is read afresh every time, never kept.
 *
 * Facts are kept per (metadata, walk memo generation): metadata is never
 * freed and a complete type's cases and value witnesses do not change; the
 * generation moves with the images (a payload type can resolve once its
 * image loads). A case that does not resolve keeps nothing: the question is
 * asked again next time. The test switch HAO_SV_ENUM_CHECK answers every
 * question again without facts and aborts on any difference. */
#include "Enum.h"
#include "Common.h"
#include <dlfcn.h>
#include <stddef.h>
#include <string.h>
#ifdef HAO_SWIFT_VALUE_RUNTIME
#include "hao/runtime.h"
#include "hao/macho.h"
#include "hao/dlsym_once.h"
#include "Facts.h"
#include "hao/aot.h"
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/mman.h>
#endif
#define SWIFT __attribute__((swiftcall))
typedef const void *SWIFT resolve_fn(const char *, size_t, const void *, const void *const *);
typedef uintptr_t SWIFT kind_fn(const void *);
typedef unsigned SWIFT case_fn(const void *, const void *);
typedef void SWIFT inject_fn(void *, unsigned, const void *);
typedef struct {
    void *functions[8]; uint64_t size, stride; uint32_t flags, extra;
} witnesses;
static uint32_t u32(const void *p) { uint32_t n; memcpy(&n, p, 4); return n; }
static uint16_t u16(const void *p) { uint16_t n; memcpy(&n, p, 2); return n; }
static const char *relative(const char *p) {
    int32_t offset; memcpy(&offset, p, 4);
    return offset ? p + offset : NULL;
}
static const witnesses *vwt(const void *type) { return ((const witnesses *const *)type)[-1]; }

enum { MAX_EMPTY = 1u << 16 };
/* The length of a mangled type name with symbolic references (their bytes
 * are not characters), or 4096 when it is that long or longer. */
static size_t mangled_length(const char *name)
{
    size_t length = 0;
    while (length < 4096 && name[length]) {
        unsigned c = (unsigned char)name[length++];
        if (c >= 1 && c <= 0x17) length += 4;
        else if (c >= 0x18 && c <= 0x1f) length += sizeof(void *);
    }
    return length;
}

/* The direct cases of an enum with LEAST..64 payload cases and at most
 * MAX_EMPTY empty cases, whose field descriptor has kind FIELD_KIND: Enum
 * (2), as the runtime-laid-out enums below have, or MultiPayloadEnum (3), the
 * compiler's fixed multi-payload layout. Each payload type resolved, the
 * largest payload size in *maximum. Returns the payload case count; zero
 * when the type is no such enum; -1 when a case's type did not resolve (its
 * image or a type it names may load later, so that "no" is not kept). The
 * other zeros follow from the descriptor and metadata, which do not change.
 * With BOXED, an indirect case's inline payload is its box: a pointer to a
 * native heap object (Builtin.NativeObject, whose metadata it gets). The
 * outputs are set only for a count. Says nothing about the layout. */
static int enum_cases_raw(const void *type, unsigned field_kind, unsigned least, const void **payloads,
                          unsigned *empty_out, uint64_t *maximum, int boxed)
{
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    resolve_fn *resolve = HAO_DLSYM("swift_getTypeByMangledNameInContext2");
    if (!type) return 0;
    if (!kind || !resolve) return -1;   /* unavailable runtime: retry, not a stable negative */
    if (kind(type) != 0x201) return 0;
    const void *const *m = type;
    const char *desc = m[1];
    const witnesses *v = vwt(type);
    /* Context kind Enum=18, generic flag bit7. */
    unsigned count = u32(desc + 20) & 0xffffff;
    unsigned empty = u32(desc + 24);
    if ((u32(desc) & 0x1f) != 0x12 || count < least || count > HAO_SV_MAX_ENUM_PAYLOADS || empty > MAX_EMPTY ||
        v->size < 2 || v->size > HAO_SV_AGGREGATE_LIMIT) return 0;
    const char *fields = relative(desc + 16);
    /* Direct cases only, ordinary 12-byte records. */
    if (!fields || u16(fields + 8) != field_kind || u16(fields + 10) != 12 || u32(fields + 12) != count + empty) return 0;
    for (unsigned e = 0; e < empty; ++e) {
        const char *record = fields + 16 + 12 * (count + e);
        if (u32(record) || relative(record + 4)) return 0;
    }
    uint64_t largest = 0;
    for (unsigned i = 0; i < count; ++i) {
        const char *record = fields + 16 + 12 * i;
        if (u32(record) & 1) {               /* indirect case */
            if (!boxed) return 0;
            const void *box = resolve_type_name("Bo", 2, desc, NULL);   /* Builtin.NativeObject */
            if (!box) return -1;
            if (kind(box) != 0x300 || vwt(box)->size != 8) return 0;
            payloads[i] = box;
            if (largest < 8) largest = 8;
            continue;
        }
        const char *name = relative(record + 4);
        if (!name) return 0;
        size_t length = mangled_length(name);
        if (length >= 4096) return 0;
        /* Non-generic runtime-sized enums have no generic argument vector.
         * Their tuple payloads can still depend on resilient external types;
         * the caller's layout checks apply. */
        payloads[i] = resolve_type_name(name, length, desc, (u32(desc) & 0x80) ? m + 2 : NULL);
        if (!payloads[i]) return -1;
        uint64_t size = vwt(payloads[i])->size;
        if (size > largest) largest = size;
    }
    *empty_out = empty;
    *maximum = largest;
    return (int)count;
}

static int enum_inline_raw(const void *type, const void **payloads)
{
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    resolve_fn *resolve = HAO_DLSYM("swift_getTypeByMangledNameInContext2");
    if (!type || !kind || !resolve || kind(type) != 0x201) return -1;
    const void *const *m = type;
    const char *desc = m[1];
    unsigned count = u32(desc + 20) & 0xffffff;
    if ((u32(desc) & 0x1f) != 0x12 || count > HAO_SV_MAX_ENUM_PAYLOADS) return -1;
    if (!count) return 0;
    const char *fields = relative(desc + 16);
    if (!fields || u16(fields + 10) != 12 || u32(fields + 12) < count) return -1;
    int n = 0;
    for (unsigned i = 0; i < count; ++i) {
        const char *record = fields + 16 + 12 * i;
        if (u32(record) & 1) continue;       /* indirect: boxed, not inline */
        const char *name = relative(record + 4);
        if (!name) return -1;
        size_t length = mangled_length(name);
        if (length >= 4096) return -1;
        const void *payload = resolve_type_name(name, length, desc, (u32(desc) & 0x80) ? m + 2 : NULL);
        if (!payload) return -1;
        payloads[n++] = payload;
    }
    return n;
}

/* ---- the facts of one type ---------------------------------------------- */

enum { EL_SINGLE, EL_RUNTIME_MULTI, EL_TAG_BYTE_BOXED, EL_TAG_BYTE_DIRECT, EL_NATIVE_SPARE, EL_GUEST_SPARE, EL_SLOTS };
#define EL_NO ((uintptr_t)1)
typedef struct {
    uint64_t gen;               /* the walk memo generation it holds for */
    uint32_t table;             /* 1: the case table below; 0: every case-table question answers 0 */
    uint32_t field_kind, count, empty;
    int box_ok, guest;          /* the box is Builtin.NativeObject's 8-byte metadata; the descriptor is a guest image's */
    uint64_t indirect;          /* bit I: case I is indirect (its inline payload is the box) */
    uint64_t largest_direct;    /* the largest direct payload */
    uint64_t largest_boxed;     /* the same with 8 for each indirect case's box */
    const void *box;            /* Builtin.NativeObject, when a case is indirect */
    uintptr_t slot[EL_SLOTS];   /* 0: not proved yet; EL_NO: does not apply; else that layout's parameters */
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];   /* the first COUNT kept; NULL for an indirect case */
} enum_facts;

/* The case table of TYPE into F: 1, 0 (no case-table question has a count:
 * F->table 0), or -1 (a case did not resolve: keep nothing). Every check of
 * enum_cases_raw that does not depend on its arguments, in its order; a
 * question then needs only F (enum_cases_of). */
static int enum_table(const void *type, enum_facts *f)
{
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    resolve_fn *resolve = HAO_DLSYM("swift_getTypeByMangledNameInContext2");
    memset(f, 0, sizeof *f);
    if (!type) return 0;
    if (!kind || !resolve) return -1;
    if (kind(type) != 0x201) return 0;
    const void *const *m = type;
    const char *desc = m[1];
    const witnesses *v = vwt(type);
    unsigned count = u32(desc + 20) & 0xffffff;
    unsigned empty = u32(desc + 24);
    /* every question asks for one payload case at least */
    if ((u32(desc) & 0x1f) != 0x12 || count < 1 || count > HAO_SV_MAX_ENUM_PAYLOADS || empty > MAX_EMPTY ||
        v->size < 2 || v->size > HAO_SV_AGGREGATE_LIMIT) return 0;
    const char *fields = relative(desc + 16);
    unsigned field_kind = fields ? u16(fields + 8) : 0;
    if (!fields || (field_kind != 2 && field_kind != 3) || u16(fields + 10) != 12 || u32(fields + 12) != count + empty)
        return 0;
    for (unsigned e = 0; e < empty; ++e) {
        const char *record = fields + 16 + 12 * (count + e);
        if (u32(record) || relative(record + 4)) return 0;
    }
    for (unsigned i = 0; i < count; ++i) {
        const char *record = fields + 16 + 12 * i;
        if (u32(record) & 1) {
            if (!f->box) {
                f->box = resolve_type_name("Bo", 2, desc, NULL);   /* Builtin.NativeObject */
                if (!f->box) return -1;
                f->box_ok = kind(f->box) == 0x300 && vwt(f->box)->size == 8;
            }
            f->indirect |= UINT64_C(1) << i;
            continue;
        }
        const char *name = relative(record + 4);
        if (!name) return 0;
        size_t length = mangled_length(name);
        if (length >= 4096) return 0;
        f->payloads[i] = resolve_type_name(name, length, desc, (u32(desc) & 0x80) ? m + 2 : NULL);
        if (!f->payloads[i]) return -1;
        uint64_t size = vwt(f->payloads[i])->size;
        if (size > f->largest_direct) f->largest_direct = size;
    }
    f->largest_boxed = f->indirect && f->largest_direct < 8 ? 8 : f->largest_direct;
    f->table = 1;
    f->field_kind = field_kind;
    f->count = count;
    f->empty = empty;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    f->guest = hao_image_for_addr((uint64_t)(uintptr_t)desc) != NULL;
#endif
    return 1;
}

/* enum_cases_raw's answer from F, or (F NULL) enum_cases_raw itself. */
static int enum_cases_of(const void *type, const enum_facts *f, unsigned field_kind, unsigned least,
                         const void **payloads, unsigned *empty_out, uint64_t *maximum, int boxed)
{
    if (!f) return enum_cases_raw(type, field_kind, least, payloads, empty_out, maximum, boxed);
    if (!f->table || f->field_kind != field_kind || f->count < least) return 0;
    if (f->indirect && (!boxed || !f->box_ok)) return 0;
    for (unsigned i = 0; i < f->count; ++i) payloads[i] = f->indirect >> i & 1 ? f->box : f->payloads[i];
    *empty_out = f->empty;
    *maximum = boxed ? f->largest_boxed : f->largest_direct;
    return (int)f->count;
}
/* Zero for every failure, so callers test !count before reading the outputs. */
static int enum_cases_boxed(const void *type, const enum_facts *f, unsigned field_kind, unsigned least,
                            const void **payloads, unsigned *empty_out, uint64_t *maximum, int boxed)
{
    int count = enum_cases_of(type, f, field_kind, least, payloads, empty_out, maximum, boxed);
    return count > 0 ? count : 0;
}

/* The facts of TYPE for the current generation, made on first use; NULL
 * when there are none to keep (a case did not resolve, the generation is
 * changing, or no memory): the caller then answers without facts. */
static const enum_facts *enum_facts_of(const void *type);
/* Layout S of TYPE into OUT (SIZE bytes): from F's slot, else proved by
 * LAYOUT and kept in it. 1: the layout holds; 0: it does not; -1: a case
 * did not resolve (nothing kept). F NULL: LAYOUT alone. */
typedef int layout_fn(const void *type, const enum_facts *f, const void *arg, void *out);
static int enum_layout(const void *type, const enum_facts *f, unsigned s, layout_fn *layout, const void *arg,
                       void *out, size_t size);

#ifdef HAO_SWIFT_VALUE_RUNTIME
/* (metadata, generation) -> its enum_facts. Records come from an mmap arena
 * (never malloc: hao's signal paths read these tables), are filled before
 * their key is published and are never freed (metadata is not either); a
 * slot is written once, under the lock, with a release store. */
static hao_gmap enum_facts_map = HAO_GMAP_INIT(3, 2, 8, 20);
static pthread_mutex_t facts_lock = PTHREAD_MUTEX_INITIALIZER;
static char *facts_arena;
static size_t facts_left;
static const enum_facts zero_facts;   /* table 0: every question answers 0, no slot is needed */
void hao_sv_enum_facts_fork_child(void) { facts_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER; }
static void *facts_alloc(size_t n)   /* under facts_lock */
{
    n = (n + 15) & ~(size_t)15;
    if (n > facts_left) {
        size_t chunk = n > (256u << 10) ? n : (256u << 10);
        void *m = mmap(NULL, chunk, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON, -1, 0);
        if (m == MAP_FAILED) return NULL;
        facts_arena = m;
        facts_left = chunk;
    }
    void *p = facts_arena;
    facts_arena += n;
    facts_left -= n;
    return p;
}

#ifdef HAO_VALUE_PROFILE
/* VALUE_PROFILE builds with HAO_METADATA_COUNT=1: per table and strategy,
 * facts made (holds / does not), answered from facts, and questions answered
 * without facts because a case did not resolve; with the time spent making
 * facts. Reported and reset with each metadata report (metacount.c). */
#include <mach/mach_time.h>
enum { EP_MADE_YES, EP_MADE_NO, EP_HIT, EP_UNRESOLVED, EP_TICKS, EP_N };
static uint64_t enum_profile[EL_SLOTS + 1][EP_N];   /* row EL_SLOTS: the case table */
static void ep_add(unsigned row, unsigned what, uint64_t n)
{
    if (hao_opt.metadata_count) __atomic_fetch_add(&enum_profile[row][what], n, __ATOMIC_RELAXED);
}
static uint64_t ep_now(void) { return hao_opt.metadata_count ? mach_absolute_time() : 0; }
void hao_sv_enum_facts_report(FILE *f)
{
    static const char *const names[EL_SLOTS + 1] = {"single-payload", "runtime-multi-payload", "tag-byte-boxed",
                                                    "tag-byte-direct", "native-spare-bits", "guest-spare-bits",
                                                    "case-table"};
    mach_timebase_info_data_t tb;
    mach_timebase_info(&tb);
    for (unsigned r = 0; r <= EL_SLOTS; ++r) {
        uint64_t v[EP_N];
        for (unsigned k = 0; k < EP_N; ++k) v[k] = __atomic_exchange_n(&enum_profile[r][k], 0, __ATOMIC_RELAXED);
        if (!v[EP_MADE_YES] && !v[EP_MADE_NO] && !v[EP_HIT] && !v[EP_UNRESOLVED]) continue;
        fprintf(f, "hao-enum-facts: %s made %llu (%llu hold, %llu do not) in %.3f ms, answered from facts %llu, "
                   "without facts (unresolved) %llu\n", names[r],
                (unsigned long long)(v[EP_MADE_YES] + v[EP_MADE_NO]), (unsigned long long)v[EP_MADE_YES],
                (unsigned long long)v[EP_MADE_NO], (double)v[EP_TICKS] * tb.numer / tb.denom / 1e6,
                (unsigned long long)v[EP_HIT], (unsigned long long)v[EP_UNRESOLVED]);
    }
}
#else
#define ep_add(row, what, n) ((void)(n))
#define ep_now() ((uint64_t)0)
#endif

static const enum_facts *enum_facts_of(const void *type)
{
    uint64_t gen = type ? walk_memo_generation() : 0, key[2] = {(uint64_t)(uintptr_t)type, gen};
    if (!gen) return NULL;
    const uint64_t *e = hao_gmap_get(&enum_facts_map, key);
    if (e) {
        ep_add(EL_SLOTS, EP_HIT, 1);
        return (const enum_facts *)(uintptr_t)e[2];
    }
    uint64_t start = ep_now();
    enum_facts made;
    int r = enum_table(type, &made);   /* outside the lock: resolving names runs the Swift runtime */
    if (r < 0) { ep_add(EL_SLOTS, EP_UNRESOLVED, 1); return NULL; }
    made.gen = gen;
    const enum_facts *out = NULL;
    hao_crit_enter(); pthread_mutex_lock(&facts_lock);
    if (gen == walk_memo_generation()) {
        bool fresh;
        uint64_t *slot = hao_gmap_claim(&enum_facts_map, key, &fresh);
        if (slot && !fresh) out = (const enum_facts *)(uintptr_t)slot[2];
        else if (slot) {
            enum_facts *kept = r ? facts_alloc(offsetof(enum_facts, payloads) + sizeof(void *) * made.count) : NULL;
            if (kept) memcpy(kept, &made, offsetof(enum_facts, payloads) + sizeof(void *) * made.count);
            out = r ? kept : &zero_facts;
            if (out) { slot[2] = (uint64_t)(uintptr_t)out; hao_gmap_publish(&enum_facts_map, slot, key); }
        }
    }
    pthread_mutex_unlock(&facts_lock); hao_crit_leave();
    if (out) { ep_add(EL_SLOTS, r ? EP_MADE_YES : EP_MADE_NO, 1); ep_add(EL_SLOTS, EP_TICKS, ep_now() - start); }
    return out;
}

static int enum_layout(const void *type, const enum_facts *f, unsigned s, layout_fn *layout, const void *arg,
                       void *out, size_t size)
{
    memset(out, 0, size);
    if (!f) return layout(type, NULL, arg, out);
    if (!f->table) return 0;
    uintptr_t v = __atomic_load_n(&f->slot[s], __ATOMIC_ACQUIRE);
    if (v == EL_NO) { ep_add(s, EP_HIT, 1); return 0; }
    if (v) { memcpy(out, (const void *)v, size); ep_add(s, EP_HIT, 1); return 1; }
    uint64_t start = ep_now();
    int r = layout(type, f, arg, out);
    if (r < 0) { ep_add(s, EP_UNRESOLVED, 1); return r; }
    hao_crit_enter(); pthread_mutex_lock(&facts_lock);
    uintptr_t *slot = (uintptr_t *)&((enum_facts *)(uintptr_t)f)->slot[s];   /* arena records are writable */
    if (!*slot && f->gen == walk_memo_generation()) {
        void *kept = r ? facts_alloc(size) : NULL;
        if (kept) memcpy(kept, out, size);
        if (!r || kept) __atomic_store_n(slot, r ? (uintptr_t)kept : EL_NO, __ATOMIC_RELEASE);
    }
    pthread_mutex_unlock(&facts_lock); hao_crit_leave();
    ep_add(s, r ? EP_MADE_YES : EP_MADE_NO, 1);
    ep_add(s, EP_TICKS, ep_now() - start);
    return r;
}

/* Test switch HAO_SV_ENUM_CHECK (a HAO_TEST_SWITCHES build): every question
 * is answered again without facts and must give the same answer. */
static int enum_check(void)
{
    static int on = -1;
    if (on < 0) { const char *v = hao_test_switches ? getenv("HAO_SV_ENUM_CHECK") : NULL; on = v && *v && strcmp(v, "0"); }
    return on;
}
static void enum_check_failed(const char *what, const void *type)
{
    fprintf(stderr, "hao: HAO_SV_ENUM_CHECK: %s differs with and without layout facts for metadata %p\n", what, type);
    abort();
}
#else
static const enum_facts *enum_facts_of(const void *type) { (void)type; return NULL; }
static int enum_layout(const void *type, const enum_facts *f, unsigned s, layout_fn *layout, const void *arg,
                       void *out, size_t size)
{
    (void)s; memset(out, 0, size);
    return layout(type, f, arg, out);
}
static int enum_check(void) { return 0; }
static void enum_check_failed(const char *what, const void *type) { (void)what; (void)type; }
#endif

/* ---- inline payloads ------------------------------------------------------ */

static int inline_payloads(const void *type, const enum_facts *f, const void **payloads)
{
    if (!f || !f->table) return enum_inline_raw(type, payloads);
    int n = 0;
    for (unsigned i = 0; i < f->count; ++i)
        if (!(f->indirect >> i & 1)) payloads[n++] = f->payloads[i];
    return n;
}
int enum_inline_payloads(const void *type, const void **payloads)
{
    int n = inline_payloads(type, enum_facts_of(type), payloads);
    if (enum_check()) {
        const void *again[HAO_SV_MAX_ENUM_PAYLOADS];
        int m = enum_inline_raw(type, again);
        if (m != n || (n > 0 && memcmp(again, payloads, sizeof *again * (size_t)n))) enum_check_failed("inline payloads", type);
    }
    return n;
}

/* ---- runtime-laid-out multi-payload enums -------------------------------- */

/* The tags of a runtime-laid-out multi-payload enum's extra tag byte:
 * Enum.cpp getEnumTagCounts, the same code in both runtimes. Each payload
 * case has a tag; the empty cases share tags, each holding 2^(8 * payload
 * size) of them by their index in the payload area, one tag for all from a
 * 4-byte payload up. */
static unsigned runtime_tags(uint64_t payload_size, unsigned payload_cases, unsigned empty)
{
    if (!empty) return payload_cases;
    if (payload_size >= 4) return payload_cases + 1;
    unsigned bits = 8 * (unsigned)payload_size;
    return payload_cases + (unsigned)((empty + (UINT64_C(1) << bits) - 1) >> bits);
}

typedef struct { uint64_t extent; unsigned count; } runtime_multi_layout;
static int runtime_multi_of(const void *type, const enum_facts *f, const void *arg, void *out_)
{
    (void)arg;
    runtime_multi_layout *out = out_;
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    void *runtime_tag = HAO_DLSYM("swift_getMultiPayloadEnumTagSinglePayload");
    if (!type) return 0;
    if (!kind || !runtime_tag) return -1;   /* unavailable runtime: retry */
    if (kind(type) != 0x201) return 0;
    const void *const *m = type;
    const char *desc = m[1];
    const witnesses *v = vwt(type);
    /* The payload-size word is the runtime layout's authority, not a guessed
     * offset at end of allocation. */
    unsigned count = u32(desc + 20) & 0xffffff;
    unsigned empty = u32(desc + 24);
    unsigned word_offset = u32(desc + 20) >> 24;
    if ((u32(desc) & 0x1f) != 0x12 || word_offset < 2 || word_offset > 64 || empty > MAX_EMPTY ||
        v->functions[6] != runtime_tag) return 0;
    uint64_t payload_extent = ((const uint64_t *)m)[word_offset];
    /* One extra tag byte: its unused values are the inhabitants (Enum.cpp
     * swift_initEnumMetadataMultiPayload). */
    unsigned tags = runtime_tags(payload_extent, count, empty);
    if (payload_extent + 1 != v->size || tags < 2 || tags > 255 || v->extra != 256 - tags) return 0;
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    uint64_t maximum;
    int n = enum_cases_of(type, f, 2, 2, payloads, &empty, &maximum, 0);
    if (n <= 0) return n;
    if (maximum != payload_extent) return 0;
    out->extent = payload_extent;
    out->count = (unsigned)n;
    return 1;
}
static int payloads_with(const void *type, const enum_facts *f, const void **payloads, uint64_t *extent)
{
    runtime_multi_layout l;
    if (enum_layout(type, f, EL_RUNTIME_MULTI, runtime_multi_of, NULL, &l, sizeof l) <= 0) return 0;
    unsigned empty;
    uint64_t maximum;
    if (enum_cases_boxed(type, f, 2, 2, payloads, &empty, &maximum, 0) != (int)l.count) return 0;
    *extent = l.extent;
    return (int)l.count;
}
int enum_payloads(const void *type, const void **payloads, uint64_t *extent)
{
    int n = payloads_with(type, enum_facts_of(type), payloads, extent);
    if (enum_check()) {
        const void *again[HAO_SV_MAX_ENUM_PAYLOADS];
        uint64_t e = 0;
        int m = payloads_with(type, NULL, again, &e);
        if (m != n || (n && (e != *extent || memcmp(again, payloads, sizeof *again * (size_t)n))))
            enum_check_failed("runtime multi-payload layout", type);
    }
    return n;
}

static int enum_case_with(const void *type, const enum_facts *f, const void *value, enum_case_plan *out)
{
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    uint64_t extent;
    if (!value) return 0;
    int count = payloads_with(type, f, payloads, &extent);
    if (!count) return 0;
    unsigned tag = ((const unsigned char *)value)[extent];
    if (tag >= (unsigned)count) {
        const char *desc = ((const void *const *)type)[1];
        unsigned empty = u32(desc + 24);
        case_fn *get_case = HAO_DLSYM("swift_getEnumCaseMultiPayload");
        /* Empty cases also use payload storage as a discriminator (their
         * index): a trailing tag alone does not establish validity, the
         * runtime's own reading must name an empty case. */
        if (tag >= runtime_tags(extent, (unsigned)count, empty) || !get_case) return 0;
        unsigned which = get_case(value,type);
        if (which < (unsigned)count || which >= (unsigned)count + empty) return 0;
        *out = (enum_case_plan){NULL, vwt(type)->size, 0, extent, tag, 0};
        return 1;
    }
    const witnesses *payload = vwt(payloads[tag]);
    *out = (enum_case_plan){payloads[tag], vwt(type)->size, payload->size,
                           extent, tag, payload->flags};
    return 1;
}
int discover_enum_case(const void *type, const void *value, enum_case_plan *out)
{
    enum_case_plan plan;
    memset(&plan, 0, sizeof plan);
    int r = enum_case_with(type, enum_facts_of(type), value, &plan);
    if (enum_check()) {
        enum_case_plan again;
        memset(&again, 0, sizeof again);
        if (enum_case_with(type, NULL, value, &again) != r || (r && memcmp(&again, &plan, sizeof plan)))
            enum_check_failed("runtime multi-payload case", type);
    }
    if (r) *out = plan;
    return r;
}

/* ---- compiler-laid-out multi-payload enums: an extra tag byte ------------ */

/* A compiler-laid-out multi-payload enum with an extra tag byte
 * (GenEnum.cpp MultiPayloadEnumImplStrategy::completeFixedLayout). It needs
 * extra tag bits when the payloads' common spare bits cannot hold the tag;
 * the extra tag then holds the case index shifted right by the spare bits
 * used, and its unused values are the extra inhabitants. So a one-byte extra
 * tag (size = largest payload + 1) with 256 - (payload cases + empty-case
 * tags) inhabitants uses no spare bit: the byte is the tag and the payload
 * sits unchanged at offset 0. Empty cases share tags: with no spare bit,
 * all USED = 8 * largest payload bits of the payload area hold an empty
 * case's index (getEmptyCasePayload), so empty case e has tag
 * payload cases + e / 2^USED and stores e % 2^USED from bit 0 of the
 * payload area; from 32 bits up, one tag holds every empty case, its index
 * in the payload's first 4 bytes. Measured identical in native arm64 and
 * x86_64 programs (tests/host/swiftlayout.swift) for String / (String,
 * String) with one, two and five empty cases, and Int / (Int, Int) with five
 * (size 33 or 17, xi 0xfd: tag byte = case index, the empty cases tag 2 with
 * their index in the payload's first bytes, the inhabitants tag bytes ff,
 * fe, ...). Layout-derived, so it also holds for a guest type whose
 * witnesses are arm64 code. An indirect case's payload is its box pointer
 * (8 bytes, a native heap object: walked as owned), measured the same in
 * native programs of both for an enum of an indirect (String, String), an
 * Int and a class reference with two empty cases (size 9, xi 0xfc).
 * ARG: non-NULL for the boxed form (indirect cases allowed), NULL for the
 * direct one (tag_byte_layout). */
typedef struct { uint64_t maximum, used; unsigned count, empty, empty_tags; } tag_byte_facts;
static int tag_byte_of(const void *type, const enum_facts *f, const void *arg, void *out_)
{
    tag_byte_facts *out = out_;
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    unsigned empty;
    uint64_t maximum;
    int count = enum_cases_of(type, f, 3, 2, payloads, &empty, &maximum, arg != NULL);
    if (count <= 0) return count;
    const witnesses *v = vwt(type);
    if (!maximum || v->size != maximum + 1) return 0;
    uint64_t used = 8 * maximum;
    unsigned empty_tags = !empty ? 0 : used >= 32 ? 1 : (unsigned)((empty + (UINT64_C(1) << used) - 1) >> used);
    if ((unsigned)count + empty_tags > 256 || v->extra != 256 - (unsigned)count - empty_tags) return 0;
    *out = (tag_byte_facts){maximum, used, (unsigned)count, empty, empty_tags};
    return 1;
}
static const char boxed_form = 1;
static int tag_byte_case(const void *type, const enum_facts *f, const unsigned char *value, fixed_enum_case *out)
{
    tag_byte_facts l;
    if (enum_layout(type, f, EL_TAG_BYTE_BOXED, tag_byte_of, &boxed_form, &l, sizeof l) <= 0) return 0;
    unsigned tag = value[l.maximum];
    if (tag >= l.count + l.empty_tags) { out->malformed = 1; return 0; }
    if (tag >= l.count) {
        uint32_t index = 0;
        memcpy(&index, value, l.maximum < 4 ? (size_t)l.maximum : 4);   /* little-endian */
        uint64_t e = l.used >= 32 ? index : (uint64_t)(tag - l.count) << l.used | index;
        if (e >= l.empty) { out->malformed = 1; return 0; }
        out->payload = NULL;   /* an empty case: nothing to walk */
    } else {
        const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
        unsigned empty;
        uint64_t maximum;
        if (enum_cases_boxed(type, f, 3, 2, payloads, &empty, &maximum, 1) != (int)l.count) return 0;
        out->payload = payloads[tag];
    }
    out->tag = tag;
    out->spare = 0;
    return 1;
}

static int tag_byte_layout_with(const void *type, const enum_facts *f, uint64_t *tag_offset, unsigned *tags)
{
    tag_byte_facts l;
    if (enum_layout(type, f, EL_TAG_BYTE_DIRECT, tag_byte_of, NULL, &l, sizeof l) <= 0) return 0;
    *tag_offset = l.maximum;
    *tags = l.count + l.empty_tags;
    return 1;
}
int tag_byte_layout(const void *type, uint64_t *tag_offset, unsigned *tags)
{
    uint64_t offset = 0;
    unsigned n = 0;
    int r = tag_byte_layout_with(type, enum_facts_of(type), &offset, &n);
    if (enum_check()) {
        uint64_t o = 0;
        unsigned t = 0;
        if (tag_byte_layout_with(type, NULL, &o, &t) != r || (r && (o != offset || t != n)))
            enum_check_failed("tag byte layout", type);
    }
    if (r) { *tag_offset = offset; *tags = n; }
    return r;
}

int spare_bit_xi(const unsigned char *spare, uint64_t area, unsigned payload_cases, unsigned empty,
                 uint32_t k, unsigned char *out)
{
    if (!area || area > 4096) return 0;
    uint64_t bits = 8 * area, count = 0;
    for (uint64_t i = 0; i < bits; ++i) count += spare[i >> 3] >> (i & 7) & 1;
    uint64_t used = bits - count;
    uint64_t empty_tags = !empty ? 0 : used >= 32 ? 1 : (empty + (UINT64_C(1) << used) - 1) >> used;
    uint64_t tags = payload_cases + empty_tags, tag_bits = 0;
    while ((UINT64_C(1) << tag_bits) < tags) ++tag_bits;
    if (!tag_bits) tag_bits = 1;
    if (!count || tag_bits > count) return 0;            /* extra tag bits: not this layout */
    uint32_t m = ~k;
    if (count != tag_bits && count - tag_bits < 32) {   /* rotate so the tag bits come last */
        unsigned shl = (unsigned)(count - tag_bits), shr = (unsigned)((count < 32 ? count : 32) - shl);
        if (count < 32) m &= (UINT32_C(1) << count) - 1;
        m = (uint32_t)((m >> shr) | ((uint64_t)m << shl));
    }
    if (count < 32) m &= (UINT32_C(1) << count) - 1;
    memset(out, 0, (size_t)area);
    for (uint64_t i = 0; i < bits && m; ++i)             /* scatter, lowest spare bit first */
        if (spare[i >> 3] >> (i & 7) & 1) {
            if (m & 1) out[i >> 3] |= (unsigned char)(1u << (i & 7));
            m >>= 1;
        }
    return 1;
}

#ifdef HAO_SWIFT_VALUE_RUNTIME
static int native_code(const void *f)
{
    uint64_t pc = (uint64_t)(uintptr_t)f;
    return pc && !hao_is_trap(pc) && !hao_image_for_code(pc) && !hao_guest_of_entry(pc);
}

/* ---- compiler-laid-out multi-payload enums: tags in native spare bits ---- */

/* A compiler-laid-out multi-payload enum whose tag lies in its payloads'
 * common spare bits (GenEnum.cpp: the highest ones), with native value
 * witnesses (spare-bit tags of a guest enum: guest_spare_bit_case).
 *
 * Without a table row (Tables.h): heap-pointer spare bits are
 * 0xF000000000000007 on arm64 and 0xFF00000000000007 on x86_64, so while the
 * tag needs at most bits 60-63 of a word both choose the same bits: measured
 * in native programs of both for a 16-byte enum of one class reference /
 * two class-reference words (case 1 sets bit 63 of word 1, live values
 * [p, 0] and [p, 0x8000000000000000 | p]) and a five-case enum of one class
 * reference (bits 61-63). A 17-case enum diverges (arm64 bit 2, x86_64 bit
 * 59), and empty cases are not covered: each payload case injected into
 * zeroed storage must set nothing but bits 60-63 of whole words, and there
 * is no empty case.
 *
 * With a row of the generated table for this type (mpenum_gen.inc: the
 * arm64 build's layout record compared to the x86_64 one) whose XI count is
 * the live one, the row decides instead: payload-case and empty-case
 * encodings identical (flags 1|2) admit the type wherever its tag bits lie
 * and whatever its empty cases; a row without flag 1 (a payload layout that
 * differs by architecture) or without flag 2 refuses it even where the bit
 * test above would pass. A row whose XI count is not the live one describes
 * a layout this type does not have (payloads that are not loadable get an
 * extra tag byte instead) and is ignored.
 *
 * Either way only native value witnesses are called, on zeroed storage that
 * holds no payload: each payload case, and with a row the first empty case
 * (index 0, so only its tag bits), is injected and must read back as that
 * case; the bits they set are the tag bits. They are the layout's, proved
 * once per type (native_spare_of). The live case comes from the native
 * getEnumTag; an empty case has nothing to walk, a payload case's payload
 * is walked in a copy with every tag bit cleared, and the live value is
 * never projected. ARG: the type's table row, or NULL. */
typedef struct { unsigned count, limit, words; uint64_t mask[HAO_SV_SPARE_WORDS]; } native_spare_facts;
static int native_spare_of(const void *type, const enum_facts *f, const void *arg, void *out_)
{
    native_spare_facts *out = out_;
    const mpenum_row *row = arg;
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    unsigned empty;
    uint64_t maximum;
    int count = enum_cases_of(type, f, 3, 2, payloads, &empty, &maximum, 0);
    if (count <= 0) return count;
    const witnesses *v = vwt(type);
    if (v->size < 8 || v->size > 8 * HAO_SV_SPARE_WORDS || v->stride < v->size ||
        !(v->flags & 0x00200000) || maximum > v->size) return 0;
    int tabled = row && row->xi == v->extra;
    if (tabled) {
        if (row->payload != (unsigned)count || row->empty != empty ||
            (row->flags & (MPENUM_CASES | MPENUM_EMPTY)) != (MPENUM_CASES | MPENUM_EMPTY)) return 0;
    } else if (empty || v->size % 8 || v->stride != v->size || (v->flags & 255) != 7) return 0;
    void *const *slots = (void *const *)v;
    for (unsigned k = 0; k <= 13; ++k)
        if ((k < 8 || k > 10) && !native_code(slots[k])) return 0;
    case_fn *get_tag = (case_fn *)slots[11];
    inject_fn *inject = (inject_fn *)slots[13];
    unsigned words = (unsigned)((v->size + 7) / 8);
    unsigned probes = (unsigned)count + (tabled && empty);
    for (unsigned c = 0; c < probes; ++c) {
        _Alignas(16) uint64_t scratch[HAO_SV_SPARE_WORDS];
        memset(scratch, 0, sizeof scratch);
        inject(scratch, c, type);   /* no payload: nothing is retained or released */
        if (get_tag(scratch, type) != c) return 0;
        for (unsigned w = 0; w < words; ++w) {
            if (!tabled && (scratch[w] & ~UINT64_C(0xf000000000000000))) return 0;
            out->mask[w] |= scratch[w];
        }
    }
    out->count = (unsigned)count;
    out->limit = (unsigned)count + (tabled ? empty : 0);
    out->words = words;
    return 1;
}
static int spare_bit_case(const void *type, const enum_facts *f, const void *value, fixed_enum_case *out,
                          const mpenum_row *row)
{
    native_spare_facts l;
    if (enum_layout(type, f, EL_NATIVE_SPARE, native_spare_of, row, &l, sizeof l) <= 0) return 0;
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    unsigned empty;
    uint64_t maximum;
    if (enum_cases_boxed(type, f, 3, 2, payloads, &empty, &maximum, 0) != (int)l.count) return 0;
    const witnesses *v = vwt(type);
    case_fn *get_tag = (case_fn *)((void *const *)v)[11];
    unsigned tag = get_tag(value, type);
    if (tag >= l.limit) { out->malformed = 1; return 0; }
    out->tag = tag;
    out->spare = 1;
    if (tag >= l.count) { out->payload = NULL; return 1; }   /* an empty case: nothing to walk */
    memcpy(out->copy, value, (size_t)v->size);
    for (unsigned w = 0; w < l.words; ++w) out->copy[w] &= ~l.mask[w];
    memcpy(out->mask, l.mask, sizeof l.mask);
    out->payload = payloads[tag];
    return 1;
}

/* ---- compiler-laid-out multi-payload enums: tags in guest spare bits ----- */

/* Bit I of a little-endian byte array: byte I / 8, bit I % 8. */
static unsigned bit_at(const unsigned char *bytes, uint64_t i) { return bytes[i >> 3] >> (i & 7) & 1; }

/* The common spare-bit mask over the payload area (AREA bytes, into SPARE)
 * of the guest enum whose descriptor is DESC, from its image's layout record
 * (__swift5_mpenum: ReflectionRecords.h MultiPayloadEnumDescriptor, emitted
 * by GenReflection.cpp for every fixed-layout multi-payload enum): a
 * relative pointer to the type's mangled name, a size/flags word (contents
 * size in words in bits 16-31, bit 0 UsesPayloadSpareBits), then the mask's
 * byte offset (bits 16-31) and byte count (0-15) and the mask bytes. The
 * name is a symbolic reference to the descriptor, direct (1) or through a
 * pointer slot (2). Returns 1 when the record exists and uses spare bits. */
/* The record of DESC in IMAGE's __swift5_mpenum, or NULL. A linear search of
 * the section with three image lookups per record: Control Center asked it
 * ~4,800 times per Wi-Fi expansion (~190,000 records read), so the answer
 * is kept per (descriptor, walk memo generation): the section is immutable
 * in a mapped image, and the generation changes with the guest images. */
static hao_gmap mpenum_records = HAO_GMAP_INIT(3, 2, 6, 16);   /* (desc, generation) -> record + 1, or 1: none */
static const char *mpenum_record_scan(hao_image *image, const char *desc);
static const char *mpenum_record(hao_image *image, const char *desc)
{
    uint64_t gen = walk_memo_generation(), key[2] = {(uint64_t)(uintptr_t)desc, gen};
    const uint64_t *e = gen ? hao_gmap_get(&mpenum_records, key) : NULL;
    if (e) return (const char *)(uintptr_t)(e[2] - 1);
    const char *p = mpenum_record_scan(image, desc);
    if (gen && gen == walk_memo_generation()) {
        uint64_t kept = (uint64_t)(uintptr_t)p + 1;
        sv_remember(&mpenum_records, key, &kept, 1);
    }
    return p;
}
static const char *mpenum_record_scan(hao_image *image, const char *desc)
{
    uint64_t size = 0, base = hao_image_section(image, NULL, "__swift5_mpenum", &size);
    if (!base || size > (1u << 24)) return NULL;
    const char *p = (const char *)(uintptr_t)base, *end = p + size;
    while (end - p >= 8) {
        uint32_t header = u32(p + 4), words = header >> 16;
        if (!words || (uint64_t)(end - p) < 4 + 4 * (uint64_t)words) return NULL;
        const char *name = relative(p), *target = NULL;
        if (name && hao_image_for_addr((uint64_t)(uintptr_t)name) == image &&
            hao_image_for_addr((uint64_t)(uintptr_t)name + 5) == image && (name[0] == 1 || name[0] == 2)) {
            const char *at = name + 1 + (int32_t)u32(name + 1);
            if (name[0] == 1) target = at;
            else if (hao_image_for_addr((uint64_t)(uintptr_t)at) == image) {
                uint64_t pointer;
                memcpy(&pointer, at, 8);
                target = (const char *)(uintptr_t)(pointer & ((UINT64_C(1) << 47) - 1));
            }
        }
        if (target == desc) return p;
        p += 4 + 4 * (uint64_t)words;
    }
    return NULL;
}
static int guest_spare_mask(hao_image *image, const char *desc, unsigned char *spare, uint64_t area)
{
    const char *p = mpenum_record(image, desc);
    if (p) {
        uint32_t header = u32(p + 4), words = header >> 16;
        if (!(header & 1) || words < 2) return 0;   /* no spare bit: an extra tag byte (tag_byte_case) */
        uint32_t placement = u32(p + 8);
        uint64_t offset = placement >> 16, bytes = placement & 0xffff;
        if (bytes > 4 * (uint64_t)(words - 2) || offset + bytes > area) return 0;
        memset(spare, 0, (size_t)area);
        memcpy(spare + offset, p + 12, (size_t)bytes);
        return 1;
    }
    return 0;
}

/* A guest-defined multi-payload enum whose tag lies in its payloads' common
 * spare bits. Its witnesses are arm64 code and guest code reads it only by
 * the arm64 layout, so the question is that layout alone, and it is decoded
 * from the image's own record without running a witness. GenEnum.cpp
 * MultiPayloadEnumImplStrategy (completeFixedLayout, getEmptyCasePayload,
 * getFixedExtraInhabitantCount), over a payload area of AREA = largest
 * payload bytes holding S common spare bits:
 *  - empty-case tags: none without empty cases, else one when the U = 8 *
 *    AREA - S other bits number 32 or more, else ceil(empty / 2^U); with the
 *    payload cases they make T tags, needing N bits for T - 1;
 *  - N <= S (else extra tag bits follow the payload: not decoded here): the
 *    tag is in all S spare bits when N = S, else in the N highest;
 *  - the enum has no extra tag byte (size = AREA) and 2^S - T extra
 *    inhabitants (at most 0x7fffffff); the live value witness table must
 *    say so, or the record does not describe this layout (payloads that are
 *    not loadable get an extra tag byte instead);
 *  - a payload case's value holds the case in the tag bits; an empty case
 *    holds tag T' and index i in the other bits, from the lowest: empty case
 *    (T' - payload cases) * 2^U + i (i from 32 bits at most when U >= 32);
 *    a tag of T or more is an extra inhabitant, not a value.
 * The payload of a payload case is walked in a copy with the tag bits
 * cleared; an empty case has nothing to walk. Checked against arm64 programs
 * (tests/guest/optwitness.swift) through native tuple witnesses: pointer
 * tags with an empty case, tags in a Bool's spare bits with empty cases, and
 * a 17-case enum whose tag needs bit 2. The layout (spare bits, tag bits,
 * counts) is the type's, kept in its facts. */
typedef struct {
    unsigned char spare[8 * HAO_SV_SPARE_WORDS], tag[8 * HAO_SV_SPARE_WORDS];
    uint64_t area, used, tags, tag_bits;
    unsigned empty;
    int count;
} guest_spare_layout;
static int guest_spare_layout_of(const void *type, const enum_facts *f, const void *arg, void *out)
{
    (void)arg;
    guest_spare_layout *g = out;
    const char *desc = ((const void *const *)type)[1];
    hao_image *image = desc ? hao_image_for_addr((uint64_t)(uintptr_t)desc) : NULL;
    if (!image) return 0;
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    g->count = enum_cases_of(type, f, 3, 2, payloads, &g->empty, &g->area, 0);
    if (g->count < 0) return -1;
    const witnesses *v = vwt(type);
    if (!g->count || !g->area || g->area > 8 * HAO_SV_SPARE_WORDS || v->size != g->area) return 0;
    if (!guest_spare_mask(image, desc, g->spare, g->area)) return 0;
    uint64_t bits = 8 * g->area, spares = 0;
    for (uint64_t i = 0; i < bits; ++i) spares += bit_at(g->spare, i);
    g->used = bits - spares;
    uint64_t empty_tags = !g->empty ? 0 : g->used >= 32 ? 1 : (g->empty + (UINT64_C(1) << g->used) - 1) >> g->used;
    g->tags = (uint64_t)g->count + empty_tags;
    g->tag_bits = 0;
    while ((UINT64_C(1) << g->tag_bits) < g->tags) ++g->tag_bits;
    if (!g->tag_bits) g->tag_bits = 1;
    if (!spares || g->tag_bits > spares) return 0;
    uint64_t xi = spares >= 31 ? 0x7fffffff : (UINT64_C(1) << spares) - g->tags;
    if (xi > 0x7fffffff) xi = 0x7fffffff;
    if (v->extra != xi) return 0;
    /* the tag bits: the TAG_BITS highest spare bits */
    for (uint64_t i = bits, need = g->tag_bits; i-- > 0 && need;)
        if (bit_at(g->spare, i)) { g->tag[i >> 3] |= (unsigned char)(1u << (i & 7)); --need; }
    return 1;
}

static int guest_spare_bit_case(const void *type, const enum_facts *f, const unsigned char *value,
                                fixed_enum_case *out)
{
    guest_spare_layout g;
    if (enum_layout(type, f, EL_GUEST_SPARE, guest_spare_layout_of, NULL, &g, sizeof g) <= 0) return 0;
    uint64_t bits = 8 * g.area;
    uint64_t t = 0;
    for (uint64_t i = 0, k = 0; i < bits; ++i)
        if (bit_at(g.tag, i)) t |= (uint64_t)bit_at(value, i) << k++;
    if (t >= g.tags) { out->malformed = 1; return 0; }
    out->spare = 1;
    if (t >= (uint64_t)g.count) {
        uint64_t index = 0;
        for (uint64_t i = 0, k = 0; i < bits && k < 32 && k < g.used; ++i)
            if (!bit_at(g.spare, i)) index |= (uint64_t)bit_at(value, i) << k++;
        uint64_t e = g.used >= 32 ? index : (t - (uint64_t)g.count) << g.used | index;
        if (e >= g.empty) { out->malformed = 1; return 0; }
        out->payload = NULL;   /* an empty case: nothing to walk */
        out->tag = (uint32_t)(g.count + e);
        return 1;
    }
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    unsigned empty;
    uint64_t maximum;
    if (enum_cases_boxed(type, f, 3, 2, payloads, &empty, &maximum, 0) != g.count) { out->spare = 0; return 0; }
    memcpy(out->copy, value, (size_t)g.area);
    memcpy(out->mask, g.tag, sizeof g.tag);
    unsigned char *copy = (unsigned char *)out->copy;
    for (uint64_t b = 0; b < g.area; ++b) copy[b] &= (unsigned char)~g.tag[b];
    out->payload = payloads[t];
    out->tag = (uint32_t)t;
    return 1;
}

static int guest_spare_bit_xi_with(const void *type, const enum_facts *f, uint32_t k, unsigned char *out)
{
    guest_spare_layout g;
    if (!type || !out || enum_layout(type, f, EL_GUEST_SPARE, guest_spare_layout_of, NULL, &g, sizeof g) <= 0 ||
        k >= vwt(type)->extra) return 0;
    return spare_bit_xi(g.spare, g.area, (unsigned)g.count, g.empty, k, out);
}
int guest_spare_bit_xi(const void *type, uint32_t k, unsigned char *out)
{
    unsigned char mine[8 * HAO_SV_SPARE_WORDS];
    int r = guest_spare_bit_xi_with(type, enum_facts_of(type), k, out ? mine : NULL);
    if (enum_check()) {
        unsigned char again[8 * HAO_SV_SPARE_WORDS];
        int a = guest_spare_bit_xi_with(type, NULL, k, out ? again : NULL);
        if (a != r || (r && memcmp(again, mine, (size_t)vwt(type)->size))) enum_check_failed("guest spare-bit inhabitant", type);
    }
    if (r) memcpy(out, mine, (size_t)vwt(type)->size);
    return r;
}

/* ---- single-payload enums ------------------------------------------------ */

/* An enum with one payload case whose empty cases are the payload's first
 * extra inhabitants (GenEnum.cpp SinglePayloadEnumImplStrategy with no extra
 * tag bits: the enum is the payload's size, and the payload's inhabitants
 * left over are the enum's), defined in any image (a native one's metadata
 * is the native runtime's: Enum.cpp swift_initEnumMetadataSinglePayload
 * gives the same rule). Asked per value (Control Center: ~118,000 times per
 * Wi-Fi expansion) about the type alone: a slot of its facts. */
typedef struct { const void *payload; unsigned empty; } single_layout;
static int single_payload_of(const void *type, const enum_facts *f, const void *arg, void *out_)
{
    (void)arg;
    single_layout *out = out_;
    if (!type || !((const void *const *)type)[1]) return 0;
    const void *payloads[HAO_SV_MAX_ENUM_PAYLOADS];
    uint64_t maximum;
    unsigned e;
    int cases = enum_cases_of(type, f, 2, 1, payloads, &e, &maximum, 0);
    if (cases < 0) return -1;
    if (cases != 1 || !e) return 0;
    const witnesses *v = vwt(type), *p = vwt(payloads[0]);
    if (v->size != p->size || p->extra < e || v->extra != p->extra - e) return 0;
    out->payload = payloads[0];
    out->empty = e;
    return 1;
}
/* GUEST: only an enum a guest image defines (its witnesses are arm64 code). */
static int single_payload_with(const void *type, const enum_facts *f, int guest, single_layout *l)
{
    const char *desc = type ? ((const void *const *)type)[1] : NULL;
    if (!desc) return 0;
    if (guest && !(f && f->table ? f->guest : hao_image_for_addr((uint64_t)(uintptr_t)desc) != NULL)) return 0;
    return enum_layout(type, f, EL_SINGLE, single_payload_of, NULL, l, sizeof *l) > 0;
}
static int single_payload_check(const void *type, int guest, const void **payload, unsigned *empty)
{
    single_layout l;
    int r = single_payload_with(type, type ? enum_facts_of(type) : NULL, guest, &l);
    if (enum_check()) {
        single_layout again;
        if (single_payload_with(type, NULL, guest, &again) != r || (r && memcmp(&again, &l, sizeof l)))
            enum_check_failed(guest ? "guest single-payload layout" : "single-payload layout", type);
    }
    if (!r) return 0;
    *payload = l.payload;
    *empty = l.empty;
    return 1;
}
int guest_single_payload_enum(const void *type, const void **payload, unsigned *empty)
{
    return single_payload_check(type, 1, payload, empty);
}
int single_payload_enum(const void *type, const void **payload, unsigned *empty)
{
    return single_payload_check(type, 0, payload, empty);
}
#else
int guest_spare_bit_xi(const void *type, uint32_t k, unsigned char *out)
{
    (void)type; (void)k; (void)out;
    return 0;
}
int guest_single_payload_enum(const void *type, const void **payload, unsigned *empty)
{
    (void)type; (void)payload; (void)empty;
    return 0;
}
int single_payload_enum(const void *type, const void **payload, unsigned *empty)
{
    (void)type; (void)payload; (void)empty;
    return 0;
}
#endif

/* ---- the case of one value of a fixed multi-payload enum ----------------- */

/* The layouts in their order: a tag byte decides alone (a value it holds
 * that is no case is malformed); else native spare bits, else guest spare
 * bits. F: the type's facts (NULL: none); ROW: the type's table row. */
static int fixed_case(const void *type, const enum_facts *f, const void *value, fixed_enum_case *out,
                      const mpenum_row *row)
{
    if (!type || !value || !out) return 0;
    memset(out, 0, sizeof *out);
    if (tag_byte_case(type, f, value, out)) return 1;
    if (out->malformed) return 0;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    if (spare_bit_case(type, f, value, out, row)) return 1;
    if (guest_spare_bit_case(type, f, value, out)) return 1;
#else
    (void)row;
#endif
    return 0;
}

int discover_fixed_enum_case(const void *type, const void *value, fixed_enum_case *out)
{
    mpenum_row row;
    int have = 0;
#ifdef HAO_SWIFT_VALUE_RUNTIME
    have = type && mpenum_type(type, &row);
#endif
    int r = fixed_case(type, type ? enum_facts_of(type) : NULL, value, out, have ? &row : NULL);
    if (enum_check() && type && value && out) {   /* fixed_case writes no output without them */
        fixed_enum_case again;
        if (fixed_case(type, NULL, value, &again, have ? &row : NULL) != r || memcmp(&again, out, sizeof again))
            enum_check_failed("fixed multi-payload case", type);
    }
    return r;
}

/* With a ROW chosen by a test: no facts (they hold the layout for the type's own row). */
int discover_fixed_enum_case_row(const void *type, const void *value, fixed_enum_case *out, const mpenum_row *row)
{
    return fixed_case(type, NULL, value, out, row);
}
