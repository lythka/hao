/* Admission after launch (src/bridge/swift/swmd_admit.h, "late") against the real Swift
 * runtime of this Mac, and singleton readiness (src/bridge/swift/swmd_ready.h) on types
 * the Swift compiler emitted (tests/host/swmd_real.swift).
 *
 * Generic identity. The real swift_getGenericMetadata registers each record
 * (the runtime's own enrollment call). Swift's generic cache consults a
 * prespecializations library from the allocating owner of an entry; the test
 * loads one (tests/host/swmd_real_data.c) whose pointer-keyed map holds, for
 * each key, the value the guest provider holds for it: written when
 * admission sets the provider's value, just before registration, and again
 * after admission returns (withdrawn: none). That is where the cache runtime
 * consults the provider on the target (its metadata lookup). Cases, each in a
 * fresh process: the app's own object first; admission first; the app's
 * owner held before it reads the map while admission publishes; the owner
 * held after a miss while admission publishes; registration asked without
 * blocking while the owner is held (an incomplete or empty answer). The
 * owner is held by making the map's page, or the argument's value witness
 * table's page, unreadable: its read faults and the handler waits until the
 * test releases it. Every pointer is kept and compared with later answers.
 *
 * Singleton readiness. For compiled structs, enums and classes with in-place
 * initialization: not complete before the first access, complete (at the same
 * address) after; a copy at another address and a class with a resilient
 * superclass are refused; a record naming such a type is refused before and
 * admitted after its initialization, and the program behaves the same as one
 * run without admission.
 *
 * First requests (provider version 3), through the runtime's own code
 * (tests/host/swmd_real_prod.c: graph_admit_entry, the hook graph_miss): a region
 * entry built from the fixture's own instantiations, found with
 * hao_swmd_region_find, admitted at launch with deferral; Swift's generic
 * cache reaches the provider and its hook from the allocating owner, as on
 * the target (the prespecializations data names a table Swift passes to
 * _dyld_find_pointer_hash_table_entry, which tests/host/swmd_real_data.c
 * interposes the way the cache runtime's metadata lookup is entered). Cases:
 * a fixed and a singleton argument; a record whose argument is another
 * record; an argument still initializing at the first request (refused for
 * good: Swift's object); eight first requesters at once; a witness argument;
 * foreign arguments, canonical and not (the app's own uniquing observed as
 * hao observes it). Every record's object is the one every requester gets,
 * and the program prints the same as without admission. Class records
 * (_ContiguousArrayStorage): at the first request and at launch; the
 * candidate's Objective-C registration held and answered for (order-*: no
 * public answer before registration returns, a refused registration refuses
 * the record and what names it); two class keys requested cold and at once
 * with every dlsym observed (first-class-cold, first-class-many). Costs: launch
 * against 10x and 100x records (deferred) and regions with 10x and 100x
 * entries; per call on Swift's hit path, on the hook without a record, and
 * per decision. */
#include "../../src/bridge/swift/swmd_admit.h"
#include "../../src/bridge/swift/swmd_ready.h"
#include "hao/swmd_region.h"
#include <assert.h>
#include <mach-o/loader.h>
#include <time.h>
#include <dlfcn.h>
#include <pthread.h>
#include <sched.h>
#include <signal.h>
#include <spawn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/wait.h>
#include <unistd.h>

extern char **environ;

/* ---- the Swift side and the prespecializations data ---- */

typedef struct { const void *value; uintptr_t state; } md_response;
extern md_response swift_getGenericMetadata(uintptr_t request, const void *const *arguments, const void *descriptor)
    __attribute__((swiftcall));
extern const void *fix_plain(void), *fix_pair_plain(void), *fix_pair_plain2(void), *fix_late_struct(void),
    *fix_late_enum(void), *fix_late_root(void), *fix_late_sub(void), *fix_late_resilient(void), *fix_fixed_class(void), *fix_pair_late(void),
    *fix_pair_late_root(void), *fix_pair_late2(void), *fix_pair_base(void);
extern void fix_behaviour(void), fix_class_behaviour(void);
extern const void *fix_plain2(void), *fix_plain_array_class(void);
typedef md_response __attribute__((swiftcall)) generic_fn(uintptr_t, const void *const *, const void *);
extern unsigned swmd_real_class_admit(uintptr_t image, hao_swmd_provider *provider, generic_fn *enroll, bool late,
                                      uintptr_t template, uintptr_t argument, size_t flip_at, uint64_t flip,
                                      uintptr_t *candidate);
extern bool swmd_real_guest_ready(uintptr_t image, uintptr_t address, bool late);   /* the runtime's check */

struct swmd_real_key { size_t count; const void *pointers[4]; };
struct swmd_real_entry { const struct swmd_real_key *key; const void *value; };
struct swmd_real_map { size_t count; struct swmd_real_entry entries[8]; };
extern struct swmd_real_map swmd_real_map;
extern struct swmd_real_key swmd_real_keys[8];
extern void (*swmd_real_after_miss)(void), (*swmd_real_in_completion)(void), (*swmd_real_class_after_miss)(void);

static const void *image_of(const void *address)
{
    Dl_info info;
    return dladdr(address, &info) ? info.dli_fbase : NULL;
}
static const void *symbol(const char *name)
{
    const void *p = dlsym(RTLD_DEFAULT, name);
    if (!p) { fprintf(stderr, "swmd_real: no %s\n", name); exit(2); }
    return p;
}

/* ---- the guest provider, mirrored into the map ---- */

static hao_swmd_provider provider = {HAO_SWMD_PROVIDER_MAGIC, HAO_SWMD_PROVIDER_VERSION, sizeof(hao_swmd_provider), 0};
static unsigned map_slot(const void *descriptor, const void *argument)
{
    for (unsigned i = 0; i < swmd_real_map.count; i++)
        if (swmd_real_keys[i].pointers[0] == descriptor && swmd_real_keys[i].pointers[1] == argument) return i;
    unsigned i = (unsigned)swmd_real_map.count;
    swmd_real_keys[i] = (struct swmd_real_key){2, {descriptor, argument}};
    swmd_real_map.entries[i] = (struct swmd_real_entry){&swmd_real_keys[i], NULL};
    __atomic_store_n(&swmd_real_map.count, i + 1, __ATOMIC_RELEASE);
    return i;
}
/* What the provider answers for (descriptor, argument), copied to the map. */
static const void *mirror(const void *descriptor, const void *argument)
{
    uintptr_t a = (uintptr_t)argument;
    const void *v = hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, (uintptr_t)descriptor, 0, &a);
    __atomic_store_n(&swmd_real_map.entries[map_slot(descriptor, argument)].value, v, __ATOMIC_RELEASE);
    return v;
}

/* ---- one generic record through the real admission ---- */

static const void *rec_descriptor, *rec_argument;
static uintptr_t rec_candidate, rec_request[2], rec_value;
static unsigned rec_why_prepare;                       /* nonzero: prepare refuses with it */
static bool (*rec_ready)(void);                        /* argument readiness, when checked */
static uintptr_t rec_request_kind;                     /* 0: blocking, complete; else non-blocking */
static md_response rec_answer;
static volatile int rec_publishing;                    /* set right before registration */
static hao_swmd_graph_object rec_object;
static hao_swmd_graph_ref rec_keys[2];
static uint8_t rec_ready_state[1], rec_why[1], rec_guest[1];

static unsigned prepare(void *ctx, unsigned i, uintptr_t *candidate, bool *guest_key)
{
    (void)ctx; (void)i;
    *guest_key = true;                                 /* its descriptor is the guest's */
    if (rec_why_prepare) return rec_why_prepare;
    if (rec_ready && !rec_ready()) return GR_GUEST_TYPE;
    *candidate = rec_candidate;
    return GR_OK;
}
static unsigned shape(void *ctx, unsigned i, const uintptr_t *request) { (void)ctx; (void)i; (void)request; return GR_OK; }
static const void *enroll(void *ctx, unsigned i, uintptr_t constructor, const uintptr_t *request, uintptr_t *state)
{
    (void)ctx; (void)i;
    mirror((const void *)constructor, (const void *)request[0]);   /* the value admission just set */
    __atomic_store_n(&rec_publishing, 1, __ATOMIC_RELEASE);
    md_response r = swift_getGenericMetadata(rec_request_kind, (const void *const *)request, (const void *)constructor);
    rec_answer = r;
    *state = r.state;
    return r.value;
}
static bool admit_record(unsigned *registered)
{
    rec_object = (hao_swmd_graph_object){.family = HAO_SWMD_GENERIC, .key_start = 0, .key_count = 2, .types = 1};
    rec_keys[0] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST};
    rec_keys[1] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST};
    /* A published entry keeps pointing at its key words: each admission owns
     * its own (the runtime keeps them for the life of the process). */
    uintptr_t *words = calloc(2, sizeof *words);
    words[0] = (uintptr_t)rec_descriptor; words[1] = (uintptr_t)rec_argument;
    rec_request[0] = 0; rec_request[1] = (uintptr_t)rec_argument;
    static hao_swmd_graph_view view;
    view = (hao_swmd_graph_view){.objects = &rec_object, .keys = rec_keys};
    hao_swmd_provider_entry *entry = calloc(1, sizeof *entry);
    *entry = (hao_swmd_provider_entry){(uintptr_t)rec_descriptor, &words[1], NULL, HAO_SWMD_GENERIC, 1, 1, 0};
    static hao_swmd_provider_entry *by_object[1];
    static unsigned object_of[1];
    by_object[0] = entry; object_of[0] = 0;
    rec_ready_state[0] = rec_why[0] = rec_guest[0] = 0;
    hao_swmd_admission a = {.view = &view, .n = 1, .provider = &provider, .map = calloc(1, sizeof(hao_swmd_provider_map)),
                            .entries = entry, .by_object = by_object, .object_of = object_of, .values = &rec_value,
                            .requests = rec_request, .ready = rec_ready_state, .why = rec_why, .guest_keys = rec_guest,
                            .late = true, .prepare = prepare, .shape = shape, .enroll = enroll};
    unsigned adopted;
    bool published;
    bool ok = hao_swmd_admit(&a, registered, &adopted, &published);
    mirror(rec_descriptor, rec_argument);                            /* withdrawn: none */
    return ok;
}
static const void *provider_answer(void)
{
    uintptr_t a = (uintptr_t)rec_argument;
    return hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, (uintptr_t)rec_descriptor, 0, &a);
}

/* A candidate for Pair<X>: Pair<Y>'s metadata (same layout) with its
 * argument replaced; its value witness table works through the argument. */
static uintptr_t candidate_from(const void *template_metadata, const void *argument)
{
    uintptr_t *copy = aligned_alloc(16, 256);
    memcpy(copy, (const uint8_t *)template_metadata - 8, 256);
    copy[3] = (uintptr_t)argument;                     /* [-1] witnesses, [0] kind, [1] descriptor, [2] argument */
    return (uintptr_t)(copy + 1);
}

/* ---- holding the owner ---- */

static volatile int held_arrived, held_release;
static uintptr_t held_page;
static size_t page_size;
static pthread_t owner_thread;
static __thread int is_owner;                          /* set by the app's requesting thread itself */
static void fault(int sig, siginfo_t *info, void *uc)
{
    (void)sig; (void)uc;
    uintptr_t at = (uintptr_t)info->si_addr & ~(page_size - 1);
    if (!held_page || at != held_page) { signal(SIGSEGV, SIG_DFL); signal(SIGBUS, SIG_DFL); return; }
    if (is_owner) {
        __atomic_store_n(&held_arrived, 1, __ATOMIC_RELEASE);
        while (!__atomic_load_n(&held_release, __ATOMIC_ACQUIRE)) sched_yield();
    }
    mprotect((void *)held_page, page_size, PROT_READ | PROT_WRITE);  /* the read is retried */
}
static void hold(const void *address)
{
    held_page = (uintptr_t)address & ~(page_size - 1);
    held_arrived = held_release = 0;
    assert(!mprotect((void *)held_page, page_size, PROT_NONE));
}
/* Called from the allocating owner after its map lookup missed. */
static void hold_owner_here(void)
{
    if (!is_owner) return;
    __atomic_store_n(&held_arrived, 1, __ATOMIC_RELEASE);
    while (!__atomic_load_n(&held_release, __ATOMIC_ACQUIRE)) sched_yield();
}
static void *app_pair_plain(void *unused) { (void)unused; is_owner = 1; return (void *)fix_pair_plain(); }
static void wait_flag(volatile int *flag) { while (!__atomic_load_n(flag, __ATOMIC_ACQUIRE)) sched_yield(); }

static void setup_pair_plain(void)
{
    const void *template = fix_pair_plain2();
    rec_descriptor = ((const void *const *)template)[1];
    rec_argument = fix_plain();
    rec_candidate = candidate_from(template, rec_argument);
}

static bool everything(void *ctx, uintptr_t address, size_t length);
static bool late_struct_ready(void);
static bool late_root_ready(void);
static bool production_ready(void);
static uintptr_t image_of_fixture(void);
static const void *late_struct_address(void);
static void *initialize_late_struct(void *unused);
static void *racing_admission(void *unused);
static volatile int race_go;
static unsigned admitted_count;
static void *admission_thread(void *unused) { (void)unused; admit_record(&admitted_count); return NULL; }
static void first_prelude(void), first_admitted(void), first_cost(bool installed), region_scale(void);
static void first_companion(void);
static void first_class(unsigned version);
static void class_order(const char *name, unsigned path, int mode);
static void class_cold(const char *name, bool many);
extern void fix_class3_behaviour(void), fix_class4_behaviour(void);
extern const void *fix_plain4(void);
static void first_scale(unsigned fillers, unsigned version);
extern void fix_first_behaviour(void);

/* ---- a generic class record through the runtime's own admission ---- */

static uintptr_t image_of_fixture(void);

/* Swift's registration as the runtime calls it, the provider mirrored into
 * the map first (as enroll above). */
static md_response __attribute__((swiftcall)) class_enroll(uintptr_t request, const void *const *arguments,
                                                           const void *descriptor)
{
    mirror(descriptor, arguments[0]);
    __atomic_store_n(&rec_publishing, 1, __ATOMIC_RELEASE);
    md_response r = swift_getGenericMetadata(request, arguments, descriptor);
    rec_answer = r;
    return r;
}
static const void *class_descriptor(void) { return symbol("$ss23_ContiguousArrayStorageCMn"); }
static uintptr_t class_template(void)
{
    const void *argument = fix_plain2();
    return (uintptr_t)swift_getGenericMetadata(0, &argument, class_descriptor()).value;
}
static uintptr_t class_candidate;
static unsigned class_outcome;
static void class_admit(size_t flip_at, uint64_t flip)
{
    uintptr_t template = class_template();
    rec_descriptor = class_descriptor(); rec_argument = fix_plain();
    class_outcome = swmd_real_class_admit(image_of_fixture(), &provider, class_enroll, true, template,
                                          (uintptr_t)fix_plain(), flip_at, flip, &class_candidate);
    mirror(rec_descriptor, rec_argument);                           /* withdrawn: none */
}
static void *class_admission_thread(void *unused) { (void)unused; class_admit(0, 0); return NULL; }
static void *app_storage_class(void *unused)
{
    (void)unused;
    is_owner = 1;
    const void *argument = fix_plain();
    return (void *)swift_getGenericMetadata(0, &argument, class_descriptor()).value;
}
/* Registered in place by admission: still unrealized (data = its RO | Swift bit). */
static bool unrealized(uintptr_t cls)
{
    uintptr_t data = ((const uintptr_t *)cls)[4];
    return (data & 3) == 2 && data > cls && data - cls < 4096;
}

static int class_case(const char *name)
{
    if (!strcmp(name, "class-native")) { fix_class_behaviour(); return 0; }
    if (!strcmp(name, "class-admission-first")) {
        class_admit(0, 0);
        assert(class_outcome == GR_OK && provider_answer() == (const void *)class_candidate);
        assert(unrealized(class_candidate));
        assert(fix_plain_array_class() == (const void *)class_candidate);
    } else if (!strcmp(name, "class-ordinary-first")) {
        const void *app = fix_plain_array_class();
        class_admit(0, 0);
        assert(class_outcome == GR_SWIFT && rec_answer.value == app && !provider_answer());
        assert(fix_plain_array_class() == app && app != (const void *)class_candidate);
    } else if (!strcmp(name, "class-owner-before-lookup")) {
        hold(&swmd_real_map);
        pthread_create(&owner_thread, NULL, app_storage_class, NULL);
        wait_flag(&held_arrived);
        pthread_t admission;
        pthread_create(&admission, NULL, class_admission_thread, NULL);
        wait_flag(&rec_publishing);
        __atomic_store_n(&held_release, 1, __ATOMIC_RELEASE);
        void *got;
        pthread_join(owner_thread, &got); pthread_join(admission, NULL);
        assert(class_outcome == GR_OK && got == (void *)class_candidate && rec_answer.value == got);
        assert(fix_plain_array_class() == got && provider_answer() == got);
    } else if (!strcmp(name, "class-owner-after-miss")) {
        /* The owner missed the map, allocated its own instance and is held
         * registering it with Objective-C in its completion; admission publishes meanwhile:
         * the owner's object wins, the candidate (registered with Objective-C,
         * never returned) is withdrawn. */
        __atomic_store_n(&swmd_real_class_after_miss, hold_owner_here, __ATOMIC_RELEASE);
        pthread_create(&owner_thread, NULL, app_storage_class, NULL);
        wait_flag(&held_arrived);
        pthread_t admission;
        pthread_create(&admission, NULL, class_admission_thread, NULL);
        wait_flag(&rec_publishing);
        __atomic_store_n(&held_release, 1, __ATOMIC_RELEASE);
        void *got;
        pthread_join(owner_thread, &got); pthread_join(admission, NULL);
        __atomic_store_n(&swmd_real_class_after_miss, NULL, __ATOMIC_RELEASE);
        assert(class_outcome == GR_SWIFT && got != (void *)class_candidate && rec_answer.value == got);
        assert(fix_plain_array_class() == got && !provider_answer());
    } else if (!strcmp(name, "class-mutant")) {
        class_admit(40, 8);                               /* class flags: a static specialization */
        assert(class_outcome == GR_CLASS_LAYOUT && !provider_answer());
        assert(fix_plain_array_class() != (const void *)class_candidate);
    } else if (!strcmp(name, "class-mutant-start")) {
        /* The RO data's instanceStart (high half of its first word) zero:
         * every other word as Swift's completion wrote it. */
        uintptr_t template = class_template(), data = ((const uintptr_t *)template)[4], ro = data & ~(uintptr_t)3;
        assert((data & 3) == 2 && ro > template && ro - template < 4096);          /* unrealized: its own RO data */
        uint64_t start = *(const uint64_t *)ro >> 32;
        assert(start);
        class_admit(ro - template, start << 32);
        assert(class_outcome == GR_CLASS_LAYOUT && !provider_answer());
        assert(fix_plain_array_class() != (const void *)class_candidate);
    } else {
        fprintf(stderr, "swmd_real: unknown case %s\n", name);
        return 2;
    }
    fix_class_behaviour();
    /* Objective-C realized the adopted record on first use (it writes the copy). */
    if (!strcmp(name, "class-admission-first") || !strcmp(name, "class-owner-before-lookup"))
        assert(!unrealized(class_candidate));
    return 0;
}

/* ---- the other kinds through the runtime's shape check ---- */

extern const void *fix_kind_tuple(void), *fix_kind_function(void), *fix_kind_existential(void),
    *fix_kind_class_existential(void), *fix_kind_metatype(void), *fix_kind_wrapper(void), *fix_int(void);
extern unsigned swmd_real_shape(uintptr_t image, uintptr_t metadata, uintptr_t constructor, const uintptr_t *args,
                                const uint32_t *kinds, unsigned count, int flip_word, uintptr_t flip);
static uintptr_t kinds_cache_base(void)
{
    size_t size;
    const void *(*range)(size_t *) = dlsym(RTLD_DEFAULT, "_dyld_get_shared_cache_range");
    return (uintptr_t)range(&size);
}
static uint32_t guest_or_cache(uintptr_t a)
{
    Dl_info info;
    return dladdr((const void *)a, &info) && (uintptr_t)info.dli_fbase == image_of_fixture() ? HAO_SWMD_REF_GUEST
                                                                                           : HAO_SWMD_REF_CACHE;
}
/* One kind: as made, accepted; KEY_WORD changed, refused as a key mismatch;
 * the kind word changed, refused; another kind's constructor, refused. */
static void kind_case(const char *name, const void *object, uintptr_t constructor, const uintptr_t *args, unsigned n,
                      int key_word, unsigned expect)
{
    uint32_t kinds[64];
    for (unsigned i = 0; i < n; i++) kinds[i] = guest_or_cache(args[i]);
    uintptr_t image = image_of_fixture(), m = (uintptr_t)object;
    unsigned why = swmd_real_shape(image, m, constructor, args, kinds, n, -1, 0);
    if (why != expect) { fprintf(stderr, "swmd_real kinds: %s as made: %u, expected %u\n", name, why, expect); exit(1); }
    if (expect == GR_OK) {
        unsigned key = swmd_real_shape(image, m, constructor, args, kinds, n, key_word, 8);
        unsigned kind = swmd_real_shape(image, m, constructor, args, kinds, n, 0, 3);
        uintptr_t other = (uintptr_t)symbol(constructor == (uintptr_t)symbol("swift_getMetatypeMetadata")
                                            ? "swift_getObjCClassMetadata" : "swift_getMetatypeMetadata");
        unsigned ctor = swmd_real_shape(image, m, other, args, kinds, n, -1, 0);
        if (key != GR_KEY_MISMATCH || kind == GR_OK || ctor == GR_OK) {
            fprintf(stderr, "swmd_real kinds: %s mutants: key %u kind %u constructor %u\n", name, key, kind, ctor); exit(1);
        }
    }
    printf("swmd_real kinds: %s %s\n", name, expect == GR_OK ? "accepted as made; key, kind and constructor mutants refused"
                                                            : "refused (class-bound existential with a superclass)");
}
static int kinds_case(void)
{
    uintptr_t cache = kinds_cache_base(), args[64];
    const uintptr_t *t = fix_kind_tuple();
    assert(t[0] == 0x301 && t[1] == 2);
    const char *labels = (const char *)t[2];
    uint32_t hash = 0x811c9dc5u; size_t length = 0;
    for (; labels && labels[length]; length++) hash = (hash ^ (unsigned char)labels[length]) * 0x01000193u;
    args[0] = t[3]; args[1] = t[5]; args[2] = cache + length; args[3] = cache + hash;
    kind_case("tuple (a: Int, b: Plain)", t, (uintptr_t)symbol("swift_getTupleTypeMetadata"), args, 4, 5, GR_OK);
    const uintptr_t *f = fix_kind_function();
    uint32_t flags = (uint32_t)f[1];
    assert(f[0] == 0x302 && (flags & 0xffff) == 1 && !(flags & 0x9a000000u));
    args[0] = cache + flags; args[1] = f[2]; args[2] = f[3];
    kind_case("function (Plain) -> Int", f, (uintptr_t)symbol("swift_getFunctionTypeMetadata"), args, 3, 3, GR_OK);
    const uintptr_t *e = fix_kind_existential();
    assert(e[0] == 0x303 && (e[1] >> 32) == 1);
    uint32_t ef = (uint32_t)e[1];
    args[0] = e[2];
    kind_case("existential any KindP", e, (uintptr_t)symbol("swift_getExistentialTypeMetadata") + ((ef & 0x80000000u) != 0),
              args, 1, 2, GR_OK);
    const uintptr_t *ce = fix_kind_class_existential();
    assert(ce[0] == 0x303 && ((uint32_t)ce[1] & 0x40000000u));
    uint32_t cf = (uint32_t)ce[1];
    args[0] = ce[2]; args[1] = ce[3];
    kind_case("existential any NSObject & KindP", ce,
              (uintptr_t)symbol("swift_getExistentialTypeMetadata") + (((cf & 0x80000000u) != 0) | 2), args, 2, 2,
              GR_CLASS_EXISTENTIAL);
    const uintptr_t *mt = fix_kind_metatype();
    assert(mt[0] == 0x304);
    args[0] = mt[1];
    kind_case("metatype Plain.Type", mt, (uintptr_t)symbol("swift_getMetatypeMetadata"), args, 1, 1, GR_OK);
    const uintptr_t *w = fix_kind_wrapper();
    assert(w[0] == 0x305);
    args[0] = w[1];
    kind_case("Objective-C class wrapper NSObject", w, (uintptr_t)symbol("swift_getObjCClassMetadata"), args, 1, 1, GR_OK);
    return 0;
}

/* ---- the cases ---- */

static int run_case(const char *name)
{
    unsigned registered;
    if (!strncmp(name, "class-", 6)) return class_case(name);
    if (!strcmp(name, "kinds")) return kinds_case();
    if (!strcmp(name, "ordinary-first")) {
        setup_pair_plain();
        const void *app = fix_pair_plain();               /* the runtime's own object */
        admit_record(&registered);
        assert(registered == 0 && rec_ready_state[0] == 2 && rec_why[0] == GR_SWIFT);
        assert(rec_answer.value == app && !provider_answer() && fix_pair_plain() == app && (uintptr_t)app != rec_candidate);
    } else if (!strcmp(name, "admission-first")) {
        setup_pair_plain();
        admit_record(&registered);
        assert(registered == 1 && rec_ready_state[0] == 1 && provider_answer() == (const void *)rec_candidate);
        assert(fix_pair_plain() == (const void *)rec_candidate && fix_pair_plain() == (const void *)rec_candidate);
    } else if (!strcmp(name, "owner-before-lookup")) {
        /* The app's owner reserved the entry and faults reading the map;
         * admission publishes and registers; released, the owner reads the
         * candidate: one object for both. */
        setup_pair_plain();
        hold(&swmd_real_map);
        pthread_create(&owner_thread, NULL, app_pair_plain, NULL);
        wait_flag(&held_arrived);
        pthread_t admission;
        pthread_create(&admission, NULL, admission_thread, NULL);
        wait_flag(&rec_publishing);
        __atomic_store_n(&held_release, 1, __ATOMIC_RELEASE);
        void *got;
        pthread_join(owner_thread, &got); pthread_join(admission, NULL);
        assert(got == (void *)rec_candidate && rec_answer.value == got && rec_ready_state[0] == 1);
        assert(fix_pair_plain() == got && provider_answer() == got);
    } else if (!strcmp(name, "owner-after-miss") || !strcmp(name, "nonblocking")) {
        /* The owner read the map (a miss) and faults laying out the
         * argument; admission publishes meanwhile. Blocking registration
         * answers the owner's object, which wins; asked without blocking it
         * answers the unfinished entry. Either way the candidate is
         * withdrawn and nobody ever gets it. */
        setup_pair_plain();
        if (!strcmp(name, "nonblocking")) rec_request_kind = 0x100;
        held_arrived = held_release = 0;
        /* Blocking: held right after the miss. Without blocking: held in
         * completion, the entry already holding the unfinished metadata (a
         * non-blocking request still waits for an entry being allocated). */
        if (rec_request_kind) __atomic_store_n(&swmd_real_in_completion, hold_owner_here, __ATOMIC_RELEASE);
        else __atomic_store_n(&swmd_real_after_miss, hold_owner_here, __ATOMIC_RELEASE);
        pthread_create(&owner_thread, NULL, app_pair_plain, NULL);
        wait_flag(&held_arrived);
        pthread_t admission;
        pthread_create(&admission, NULL, admission_thread, NULL);
        wait_flag(&rec_publishing);
        if (rec_request_kind) pthread_join(admission, NULL);          /* answers while the owner is held */
        __atomic_store_n(&held_release, 1, __ATOMIC_RELEASE);
        void *got;
        pthread_join(owner_thread, &got);
        if (!rec_request_kind) pthread_join(admission, NULL);
        if (getenv("SWMD_REAL_TRACE"))
            fprintf(stderr, "%s: got %p candidate %p answer %p state %lu ready %u why %u\n", name, got, (void *)rec_candidate,
                    rec_answer.value, (unsigned long)rec_answer.state, rec_ready_state[0], rec_why[0]);
        assert(got != (void *)rec_candidate && rec_ready_state[0] == 2 && rec_why[0] == GR_SWIFT && !provider_answer());
        if (rec_request_kind) assert(rec_answer.state != 0 && rec_answer.value != (void *)rec_candidate);
        else assert(rec_answer.value == got);
        assert(fix_pair_plain() == got);
        printf("swmd_real %s: registration answered %p state %lu\n", name, rec_answer.value, (unsigned long)rec_answer.state);
    } else if (!strcmp(name, "singleton")) {
        /* Compiled types with in-place initialization. */
        static const struct { const char *descriptor; const void *(*access)(void); unsigned trailing; bool in_place; } t[] = {
            {"$s8SwmdReal10LateStructVMn", fix_late_struct, 28, true},
            {"$s8SwmdReal8LateEnumOMn", fix_late_enum, 28, true},
            {"$s8SwmdReal8LateRootCMn", fix_late_root, 44, true},
            {"$s8SwmdReal8LateBaseCMn", NULL, 44, true},         /* initialized as LateSub's superclass */
            {"$s8SwmdReal7LateSubCMn", fix_late_sub, 44, true},
            {"$s8SwmdReal13LateResilientCMn", fix_late_resilient, 44, false},
        };
        const void *before[6];
        for (unsigned i = 0; i < 6; i++) {
            uintptr_t d = (uintptr_t)symbol(t[i].descriptor);
            uint32_t flags = *(const uint32_t *)d;
            assert(((flags >> 16) & 3) == 1 && !(flags & 0x80));          /* singleton initialization, not generic */
            assert(t[i].in_place == !((flags >> 29) & 1 && t[i].trailing == 44));
            uintptr_t at = d + t[i].trailing;
            before[i] = (const void *)(at + 4 + (intptr_t)*(const int32_t *)(at + 4));
            if (t[i].in_place) assert(!hao_swmd_singleton_complete((uintptr_t)before[i], everything, NULL));
            /* Its address is final before that; a relocated class's is not. */
            assert(hao_swmd_singleton_in_place((uintptr_t)before[i], everything, NULL) == t[i].in_place);
        }
        for (unsigned i = 0; i < 6; i++) if (t[i].access) {
            const void *m = t[i].access();
            if (t[i].in_place) {
                assert(m == before[i] && hao_swmd_singleton_complete((uintptr_t)m, everything, NULL));
                uintptr_t *copy = aligned_alloc(16, 512);
                memcpy(copy, (const uint8_t *)m - 16, 512);
                assert(!hao_swmd_singleton_complete((uintptr_t)(copy + 2), everything, NULL));   /* another address */
            } else {
                assert(m != before[i] && !hao_swmd_singleton_complete((uintptr_t)m, everything, NULL));  /* relocated */
            }
        }
        /* The superclass completed with its subclass. */
        assert(hao_swmd_singleton_complete((uintptr_t)before[3], everything, NULL));
        /* A class without metadata initialization: complete once realized. */
        uintptr_t fixed = (uintptr_t)symbol("$s8SwmdReal10FixedClassCN"), image = (uintptr_t)image_of((const void *)fixed);
        assert(!hao_swmd_class_realized(fixed, image, image + (64u << 20), everything, NULL));
        assert((uintptr_t)fix_fixed_class() == fixed);
        assert(hao_swmd_class_realized(fixed, image, image + (64u << 20), everything, NULL));
        assert(!hao_swmd_singleton_in_place(fixed, everything, NULL));
        assert(!hao_swmd_class_realized((uintptr_t)before[2], image, image + (64u << 20), everything, NULL));   /* initialized: the other rule */
    } else if (!strcmp(name, "race-held") || !strcmp(name, "race-release")) {
        /* LateStruct's first access runs on its own thread and is held inside
         * its initialization (swift_initStructMetadata). The runtime's check
         * (graph_fixed_guest_type, guest mapping and readiness) must refuse
         * the argument then; a record naming it must not be published. Held:
         * a pass before release refuses, a pass after admits. Release: the
         * pass and the release start together; refused or admitted, never
         * early, and a later pass admits what was refused. */
        uintptr_t image = image_of_fixture();
        const void *late = late_struct_address();
        assert(swmd_real_guest_ready(image, (uintptr_t)fix_plain(), false));          /* fixed struct: at launch */
        assert(!swmd_real_guest_ready(image, (uintptr_t)late, false));               /* singleton: never at launch */
        const void *template = fix_pair_late2();          /* built before anything is held */
        rec_descriptor = ((const void *const *)template)[1];
        rec_argument = late;
        rec_candidate = candidate_from(template, late);
        rec_ready = production_ready;
        held_arrived = held_release = 0;
        __atomic_store_n(&swmd_real_in_completion, hold_owner_here, __ATOMIC_RELEASE);
        pthread_t init;
        pthread_create(&init, NULL, initialize_late_struct, NULL);
        wait_flag(&held_arrived);
        assert(!swmd_real_guest_ready(image, (uintptr_t)late, true));               /* initializing: not ready */
        void *got;
        if (!strcmp(name, "race-held")) {
            admit_record(&registered);
            assert(registered == 0 && rec_why[0] == GR_GUEST_TYPE && !provider_answer());
            __atomic_store_n(&held_release, 1, __ATOMIC_RELEASE);
            pthread_join(init, &got);
            assert(got == late && swmd_real_guest_ready(image, (uintptr_t)late, true));
            admit_record(&registered);
            assert(registered == 1 && provider_answer() == (const void *)rec_candidate);
        } else {
            pthread_t admission;
            pthread_create(&admission, NULL, racing_admission, NULL);
            __atomic_store_n(&race_go, 1, __ATOMIC_RELEASE);
            __atomic_store_n(&held_release, 1, __ATOMIC_RELEASE);
            pthread_join(admission, NULL); pthread_join(init, &got);
            bool first = admitted_count == 1;
            if (!first) {
                assert(rec_why[0] == GR_GUEST_TYPE && !provider_answer());
                assert(swmd_real_guest_ready(image, (uintptr_t)late, true));
                admit_record(&registered);
                assert(registered == 1);
            } else {
                /* Admitted only if readiness was seen: initialization had completed. */
                assert(swmd_real_guest_ready(image, (uintptr_t)late, true));
            }
            assert(provider_answer() == (const void *)rec_candidate && got == late);
            printf("race-release: %s\n", first ? "admitted by the racing pass" : "refused, then admitted");
        }
        assert(fix_pair_late() == (const void *)rec_candidate && fix_pair_late() == (const void *)rec_candidate);
        /* Relocated and copied metadata stay refused through the same check. */
        assert(!swmd_real_guest_ready(image, (uintptr_t)fix_late_resilient(), true));
        uintptr_t *copy = aligned_alloc(16, 512);
        memcpy(copy, (const uint8_t *)late - 16, 512);
        assert(!swmd_real_guest_ready(image, (uintptr_t)(copy + 2), true));
        __atomic_store_n(&swmd_real_in_completion, NULL, __ATOMIC_RELEASE);
        fix_behaviour();
    } else if (!strcmp(name, "admitted-records") || !strcmp(name, "native-records")) {
        bool admit = !strcmp(name, "admitted-records");
        if (admit) {
            /* Pair<LateStruct>: refused while LateStruct is not initialized,
             * admitted once it is; Pair<LateRoot> likewise for a class. */
            const void *late = (const void *)((uintptr_t)symbol("$s8SwmdReal10LateStructVMn") + 28 + 4 +
                                              *(const int32_t *)((uintptr_t)symbol("$s8SwmdReal10LateStructVMn") + 32));
            const void *template = fix_pair_late2();
            rec_descriptor = ((const void *const *)template)[1];
            rec_argument = late;
            rec_candidate = candidate_from(template, late);
            rec_ready = late_struct_ready;
            admit_record(&registered);
            assert(registered == 0 && rec_why[0] == GR_GUEST_TYPE && !provider_answer());
            assert(fix_late_struct() == late);
            admit_record(&registered);
            assert(registered == 1 && fix_pair_late() == (const void *)rec_candidate);
            uintptr_t pair_late = rec_candidate;

            uintptr_t rd = (uintptr_t)symbol("$s8SwmdReal8LateRootCMn");
            const void *root = (const void *)(rd + 44 + 4 + *(const int32_t *)(rd + 48));
            template = fix_pair_base();
            rec_argument = root;
            rec_candidate = candidate_from(template, root);
            rec_ready = late_root_ready;
            admit_record(&registered);
            assert(registered == 0 && rec_why[0] == GR_GUEST_TYPE);
            assert(fix_late_root() == root);
            admit_record(&registered);
            assert(registered == 1 && fix_pair_late_root() == (const void *)rec_candidate);
            assert(fix_pair_late() == (const void *)pair_late);
        }
        fix_behaviour();
    } else if (!strcmp(name, "first-companion")) {
        first_companion();
    } else if (!strcmp(name, "first-native")) {
        first_prelude();
        fix_first_behaviour();
    } else if (!strcmp(name, "first-class-native")) {
        fix_class3_behaviour();
    } else if (!strcmp(name, "first-class") || !strcmp(name, "first-class-launch")) {
        first_class(!strcmp(name, "first-class") ? 3 : 2);
    } else if (!strncmp(name, "order-", 6)) {
        static const char *const modes[] = {"hold-", "null-", "other-"}, *const paths[] = {"v2-launch", "v2-late", "v3-first",
                                                                                          "v3-launch"};
        int mode = 0, path = -1;
        for (int k = 0; k < 3; k++) if (!strncmp(name + 6, modes[k], strlen(modes[k]))) mode = k + 1;
        if (mode) for (int k = 0; k < 4; k++) if (!strcmp(name + 6 + strlen(modes[mode - 1]), paths[k])) path = k;
        if (path < 0) { fprintf(stderr, "swmd_real: unknown case %s\n", name); return 2; }
        class_order(name, (unsigned)path, mode);
    } else if (!strcmp(name, "first-class-pair-native")) {
        fix_class3_behaviour();
        fix_class4_behaviour();
    } else if (!strcmp(name, "first-class-cold") || !strcmp(name, "first-class-many")) {
        class_cold(name, !strcmp(name, "first-class-many"));
    } else if (!strcmp(name, "first-admitted")) {
        first_admitted();
        fix_first_behaviour();
    } else if (!strcmp(name, "first-cost") || !strcmp(name, "first-cost-native")) {
        first_cost(!strcmp(name, "first-cost"));
    } else if (!strcmp(name, "first-scale")) {
        unsigned fillers = 0, version = 3;
        assert(getenv("SWMD_REAL_SCALE") && sscanf(getenv("SWMD_REAL_SCALE"), "%u %u", &fillers, &version) == 2);
        first_scale(fillers, version);
    } else if (!strcmp(name, "region-scale")) {
        region_scale();
    } else {
        fprintf(stderr, "swmd_real: unknown case %s\n", name);
        return 2;
    }
    return 0;
}

static bool everything(void *ctx, uintptr_t address, size_t length) { (void)ctx; (void)address; (void)length; return true; }
static bool late_struct_ready(void) { return hao_swmd_singleton_complete((uintptr_t)rec_argument, everything, NULL); }
static bool late_root_ready(void) { return hao_swmd_singleton_complete((uintptr_t)rec_argument, everything, NULL); }
static uintptr_t image_of_fixture(void)
{
    Dl_info info;
    assert(dladdr((const void *)fix_plain, &info) && info.dli_fbase);
    return (uintptr_t)info.dli_fbase;
}
/* The runtime's guest-argument check in a later pass, on the record's argument. */
static bool production_ready(void) { return swmd_real_guest_ready(image_of_fixture(), (uintptr_t)rec_argument, true); }
static const void *late_struct_address(void)
{
    uintptr_t d = (uintptr_t)symbol("$s8SwmdReal10LateStructVMn");
    return (const void *)(d + 28 + 4 + *(const int32_t *)(d + 32));
}
static void *initialize_late_struct(void *unused) { (void)unused; is_owner = 1; return (void *)fix_late_struct(); }
static void *racing_admission(void *unused)
{
    (void)unused;
    wait_flag(&race_go);
    admit_record(&admitted_count);
    return NULL;
}


/* ---- first requests (provider version 3) through the runtime's own code ---- */

extern bool swmd_real_prod_install(uintptr_t image, const uint8_t uuid[16], const uint8_t cdhash[20], const void *entry,
                                   size_t size, hao_swmd_provider *provider, bool late, unsigned *adopted);
extern unsigned swmd_real_prod_state(unsigned object, uintptr_t *value, unsigned *why);
extern void swmd_real_prod_counters(uint64_t out[6]);
extern void swmd_real_prod_track(uintptr_t image);
extern void hao_swmd_foreign_note(uintptr_t candidate, uintptr_t answer, uintptr_t state);
extern const void *(*swmd_real_lookup)(const void *descriptor, const void *const *arguments);
extern void (*swmd_real_foreign_answer)(uintptr_t candidate, uintptr_t answer, uintptr_t state);
extern const void *_dyld_get_shared_cache_range(size_t *length);
extern const void *fix_plain3(void), *fix_pair_plain3(void), *fix_pair_plain3t(void), *fix_late3(void),
    *fix_pair_late3(void), *fix_pair_late3t(void), *fix_late4(void), *fix_pair_late4(void), *fix_pair_pair_late4(void),
    *fix_pair_late4t(void), *fix_pair_pair_late4t(void), *fix_late5(void), *fix_pair_late5(void), *fix_pair_late5t(void),
    *fix_late6(void), *fix_pair_late6(void), *fix_pair_late6t(void), *fix_late7(void), *fix_keyed_late7(void),
    *fix_keyed_late7t(void), *fix_cpoint(void), *fix_pair_cpoint(void), *fix_pair_cpoint2(void), *fix_cmode(void),
    *fix_pair_cmode(void), *fix_pair_cmode2(void), *other_cmode(void);
extern void fix_first_behaviour(void);

static hao_swmd_provider hooked = {HAO_SWMD_PROVIDER_MAGIC, HAO_SWMD_PROVIDER_VERSION, sizeof(hao_swmd_provider), 0};
/* The cache runtime's metadata lookup, as patched for version 3: the guest
 * maps, then the hook (after the catalog, which this host has none of). */
static void seen_public(const void *value);
static const void *cache_lookup(const void *descriptor, const void *const *arguments)
{
    const void *found = hao_swmd_provider_find(&hooked, HAO_SWMD_GENERIC, (uintptr_t)descriptor, 0, (const uintptr_t *)arguments);
    if (!found) found = hao_swmd_provider_miss(&hooked, descriptor, arguments);
    seen_public(found);                                  /* the class-order cases stamp the candidate's first answer */
    return found;
}
/* hao's trap of the guest's swift_getForeignTypeMetadata (src/bridge/abi/objc.c). */
static uintptr_t foreign_candidate, foreign_answer;
static void foreign_seen(uintptr_t candidate, uintptr_t answer, uintptr_t state)
{
    foreign_candidate = candidate; foreign_answer = state ? 0 : answer;
    hao_swmd_foreign_note(candidate, answer, state);
}

/* A region entry built from the fixture's instantiations. */
static struct {
    hao_swmd_graph_object *objects; unsigned n;
    hao_swmd_graph_ref *keys; unsigned nkeys;
    hao_swmd_graph_relocation *relocs; unsigned nrelocs;
    uint8_t *data; size_t ndata;
    uint32_t features;
} B;
static uintptr_t fx_image, fx_text, fx_text_size, cache_base;
static size_t cache_size;
static uint8_t fx_uuid[16], fx_cdhash[20];

static void builder_init(unsigned capacity)
{
    free(B.objects); free(B.keys); free(B.relocs); free(B.data);
    memset(&B, 0, sizeof B);
    B.objects = calloc(capacity, sizeof *B.objects); B.keys = calloc(4 * capacity, sizeof *B.keys);
    B.relocs = calloc(24 * capacity, sizeof *B.relocs); B.data = calloc(capacity, 512);
    assert(B.objects && B.keys && B.relocs && B.data);
    fx_image = image_of_fixture();
    cache_base = (uintptr_t)_dyld_get_shared_cache_range(&cache_size);
    const struct mach_header_64 *h = (const void *)fx_image;
    const struct load_command *lc = (const void *)(h + 1);
    uintptr_t slide = 0;
    for (uint32_t i = 0; i < h->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
        if (lc->cmd == LC_UUID) memcpy(fx_uuid, ((const struct uuid_command *)lc)->uuid, 16);
        if (lc->cmd == LC_SEGMENT_64 && !strcmp(((const struct segment_command_64 *)lc)->segname, "__TEXT")) {
            const struct segment_command_64 *seg = (const void *)lc;
            slide = fx_image - seg->vmaddr;
            const struct section_64 *sec = (const void *)(seg + 1);
            for (uint32_t j = 0; j < seg->nsects; j++)
                if (!strcmp(sec[j].sectname, "__text")) { fx_text = sec[j].addr + slide; fx_text_size = sec[j].size; }
        }
    }
    memset(fx_cdhash, 0x5c, 20);
}
static hao_swmd_graph_ref ref_to(uintptr_t a)
{
    Dl_info info;
    if (dladdr((const void *)a, &info) && (uintptr_t)info.dli_fbase == fx_image)
        return (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST, .offset = a - fx_image};
    if (a - cache_base < cache_size) return (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_CACHE, .offset = a - cache_base};
    fprintf(stderr, "swmd_real: %p is neither the fixture's nor the shared cache's\n", (void *)a);
    exit(3);
}
static void reloc(size_t offset, hao_swmd_graph_ref r) { B.relocs[B.nrelocs++] = (hao_swmd_graph_relocation){offset, r}; }
typedef struct { uintptr_t address; int object; } record_arg;
/* A generic record: TEMPLATE's metadata (a same-layout instantiation) with
 * the key ARGS (an address, or another record's object); its value witness
 * table copied into the record. */
static unsigned add_record(const void *template, unsigned types, const record_arg *args, unsigned nargs)
{
    const uintptr_t *m = template, *w = (const uintptr_t *)m[-1];
    uintptr_t descriptor = m[1];
    const uint32_t *d = (const uint32_t *)descriptor;
    unsigned vw = (w[10] & 0x200000) ? 14 : 11, kind = d[0] & 31;
    size_t end = 2 + nargs;
    if (kind == 17 && d[6]) end = d[6] + (d[5] + 1) / 2;
    if (kind == 18 && d[5] >> 24) end = (d[5] >> 24) + 1;
    uintptr_t pattern = (uintptr_t)&d[8] + (intptr_t)(int32_t)d[8];
    if (*(const uint32_t *)(pattern + 8) & 2) end++;
    unsigned i = B.n++, rstart = B.nrelocs, kstart = B.nkeys;
    uint64_t *data = (uint64_t *)(B.data + B.ndata);
    for (unsigned k = 0; k < vw; k++) {
        data[k] = w[k];
        if (k >= 8 && k <= 10) continue;
        if (w[k]) { reloc(8 * k, ref_to(w[k])); data[k] = 0; }
    }
    data[vw] = 0; reloc(8 * vw, (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_LOCAL, .offset = 0});
    for (size_t k = 0; k < end; k++) data[vw + 1 + k] = m[k];
    data[vw + 2] = 0; reloc(8 * (vw + 2), ref_to(descriptor));
    B.keys[B.nkeys++] = ref_to(descriptor);
    for (unsigned a = 0; a < nargs; a++) {
        hao_swmd_graph_ref r = args[a].object >= 0 ? (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_OBJECT, .index = (uint32_t)args[a].object}
                                                   : ref_to(args[a].address);
        data[vw + 3 + a] = 0; reloc(8 * (vw + 3 + a), r);
        B.keys[B.nkeys++] = r;
    }
    size_t size = 8 * (vw + 1 + end);
    B.objects[i] = (hao_swmd_graph_object){HAO_SWMD_GENERIC, kstart, 1 + nargs, types, rstart, B.nrelocs - rstart,
                                           B.ndata, size, 8 * (vw + 1)};
    B.ndata += size;
    return i;
}
/* COUNT more records like SOURCE (one type argument) over arguments nobody
 * asks for: words of the fixture's code, refused at the type check if tried. */
static void add_fillers(unsigned source, unsigned count)
{
    const hao_swmd_graph_object *o = &B.objects[source];
    for (unsigned f = 0; f < count; f++) {
        unsigned i = B.n++, rstart = B.nrelocs, kstart = B.nkeys;
        hao_swmd_graph_ref arg = {.kind = HAO_SWMD_REF_GUEST, .offset = fx_text - fx_image + 8 * (f % (fx_text_size / 8))};
        memcpy(B.data + B.ndata, B.data + o->data_offset, o->data_size);
        for (unsigned r = 0; r < o->relocation_count; r++) {
            hao_swmd_graph_relocation x = B.relocs[o->relocation_start + r];
            if (x.offset == o->address_point + 16) x.reference = arg;
            B.relocs[B.nrelocs++] = x;
        }
        B.keys[B.nkeys++] = B.keys[o->key_start];
        B.keys[B.nkeys++] = arg;
        B.objects[i] = *o;
        B.objects[i].key_start = kstart; B.objects[i].relocation_start = rstart; B.objects[i].data_offset = B.ndata;
        B.ndata += o->data_size;
    }
}
/* A generic class record for TEMPLATE's descriptor over ARGUMENT, made from
 * TEMPLATE (an instantiation over another argument, by libswiftCore) as the
 * producer writes one: the whole unrealized allocation, every pointer a
 * relocation (LOCAL inside it, the Swift bit kept in the offset; CACHE; GUEST),
 * the key argument's slot a reference to ARGUMENT. Sets the entry's class
 * feature. */
static unsigned add_class_record(uintptr_t template, uintptr_t argument)
{
    const uintptr_t *tm = (const void *)template;
    uintptr_t descriptor = tm[8];
    const uint32_t *d = (const void *)descriptor;
    const uint16_t *pattern = (const void *)(descriptor + 48 + (intptr_t)(int32_t)d[12]);
    unsigned negative = d[6], positive = d[7], slot = positive - d[8];
    size_t before = 8u * negative, size = 8u * ((size_t)negative + positive + pattern[18] + pattern[19]);
    uintptr_t from = template - before;
    unsigned i = B.n++, rstart = B.nrelocs, kstart = B.nkeys;
    uint64_t *data = (uint64_t *)(B.data + B.ndata);
    for (size_t o = 0; o < size; o += 8) {
        uintptr_t w = *(const uintptr_t *)(from + o);
        data[o / 8] = 0;
        if (o == before + 8u * slot) reloc(o, ref_to(argument));
        else if (w >= from && w - from < size) reloc(o, (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_LOCAL, .offset = w - from});
        else {
            Dl_info info;
            if (w && (w - cache_base < cache_size ||
                      (dladdr((const void *)w, &info) && (uintptr_t)info.dli_fbase == fx_image))) reloc(o, ref_to(w));
            else data[o / 8] = w;
        }
    }
    B.keys[B.nkeys++] = ref_to(descriptor);
    B.keys[B.nkeys++] = ref_to(argument);
    B.objects[i] = (hao_swmd_graph_object){HAO_SWMD_GENERIC, kstart, 2, 1, rstart, B.nrelocs - rstart, B.ndata, size, before};
    B.ndata += size;
    B.features |= HAO_SWMD_GRAPH_CLASSES;
    return i;
}
static void *entry_bytes(size_t *size)
{
    size_t header = sizeof(hao_swmd_graph_header), objects = B.n * sizeof *B.objects, keys = B.nkeys * sizeof *B.keys,
           relocs = B.nrelocs * sizeof *B.relocs;
    *size = header + objects + keys + relocs + B.ndata;
    uint8_t *e = calloc(1, *size);
    hao_swmd_graph_header *h = (void *)e;
    memcpy(h->base.magic, HAO_SWMD_MAGIC, 8);
    h->base.version = HAO_SWMD_GRAPH_VERSION; h->base.header_size = sizeof *h; h->base.file_size = *size;
    memcpy(h->base.identity.guest, fx_uuid, 16); memcpy(h->base.identity.cdhash, fx_cdhash, 20); h->base.identity.hash_type = 2;
    h->base.records = B.n; h->keys = B.nkeys; h->relocations = B.nrelocs; h->features = B.features;
    h->images_offset = header; h->objects_offset = header;
    h->keys_offset = header + objects; h->relocations_offset = h->keys_offset + keys; h->data_offset = h->relocations_offset + relocs;
    memcpy(e + h->objects_offset, B.objects, objects); memcpy(e + h->keys_offset, B.keys, keys);
    memcpy(e + h->relocations_offset, B.relocs, relocs); memcpy(e + h->data_offset, B.data, B.ndata);
    h->base.payload_hash = hao_swmd_hash(e, *size);
    return e;
}
/* A region holding ENTRY for the fixture and OTHERS more apps' copies of it;
 * the fixture's entry as hao_swmd_region_find returns it. */
static const void *region_entry(const void *entry, size_t size, unsigned others, void **region, size_t *region_size,
                                size_t *found_size)
{
    unsigned n = others + 1;
    size_t stride = (size + 15) & ~(size_t)15, index = 64, first = (index + 72 * n + 15) & ~(size_t)15;
    *region_size = first + stride * n;
    uint8_t *r = NULL;
    assert(!posix_memalign((void **)&r, 16, *region_size));
    memset(r, 0, *region_size);
    hao_swmd_region_header *h = (void *)r;
    memcpy(h->magic, HAO_SWMD_REGION_MAGIC, 8);
    h->version = HAO_SWMD_REGION_VERSION; h->record_version = HAO_SWMD_REGION_RECORD_VERSION; h->header_size = 64;
    h->layout = HAO_SWMD_REGION_LAYOUT; h->entries = n; h->images_offset = 64; h->index_offset = index; h->size = *region_size;
    hao_swmd_region_index *rows = (void *)(r + index);
    for (unsigned i = 0; i < n; i++) {
        uint8_t *e = r + first + stride * i;
        memcpy(e, entry, size);
        hao_swmd_graph_header *eh = (void *)e;
        /* The others: the same app UUID with greater code directory hashes,
         * ascending with i (rows sorted, entries in row order). */
        if (i) { eh->base.identity.cdhash[0] = 0x5d; eh->base.identity.cdhash[1] = (uint8_t)(i >> 8);
                 eh->base.identity.cdhash[2] = (uint8_t)i; eh->base.payload_hash = hao_swmd_hash(e, size); }
        memcpy(rows[i].guest, eh->base.identity.guest, 16); memcpy(rows[i].cdhash, eh->base.identity.cdhash, 20);
        rows[i].hash_type = 2;
        rows[i].offset = first + stride * i; rows[i].size = size; rows[i].hash = hao_swmd_region_hash(e, size);
    }
    h->hash = 0;
    h->hash = hao_swmd_region_hash(r, first);
    *region = r;
    return hao_swmd_region_find(r, fx_uuid, fx_cdhash, 2, found_size);
}
static uint64_t now_ns(void) { return clock_gettime_nsec_np(CLOCK_UPTIME_RAW); }

/* The first-request records, built before any of their arguments is touched.
 * Returns the record indices in R. */
enum { F_PLAIN, F_LATE3, F_DEP, F_CHAIN, F_LATE5, F_LATE6, F_KEYED, F_CPOINT, F_CMODE, F_N };
static const void *singleton_address(const char *descriptor_symbol)
{
    uintptr_t d = (uintptr_t)symbol(descriptor_symbol);
    return (const void *)(d + 28 + 4 + *(const int32_t *)(d + 32));
}
static uintptr_t cpoint_copy, cmode_copy;
static void first_prelude(void)
{
    /* Foreign types: this library's copy of swmd_c_point is uniqued first
     * (canonical); another image's copy of swmd_c_mode is (this one is not). */
    swmd_real_prod_track(image_of_fixture());
    __atomic_store_n(&swmd_real_foreign_answer, foreign_seen, __ATOMIC_RELEASE);
    const void *cp = fix_cpoint();
    assert(foreign_candidate == (uintptr_t)cp && foreign_answer == (uintptr_t)cp);
    cpoint_copy = (uintptr_t)cp;
    const void *theirs = other_cmode(), *mine = fix_cmode();
    assert(mine == theirs && foreign_candidate != (uintptr_t)theirs && foreign_answer == (uintptr_t)theirs);
    cmode_copy = foreign_candidate;
}
static unsigned first_records(unsigned *r)
{
    record_arg a;
    a = (record_arg){(uintptr_t)fix_plain3(), -1};           r[F_PLAIN] = add_record(fix_pair_plain3t(), 1, &a, 1);
    a = (record_arg){(uintptr_t)singleton_address("$s8SwmdReal5Late3VMn"), -1};
    r[F_LATE3] = add_record(fix_pair_late3t(), 1, &a, 1);
    a = (record_arg){(uintptr_t)singleton_address("$s8SwmdReal5Late4VMn"), -1};
    r[F_DEP] = add_record(fix_pair_late4t(), 1, &a, 1);
    a = (record_arg){0, (int)r[F_DEP]};                      r[F_CHAIN] = add_record(fix_pair_pair_late4t(), 1, &a, 1);
    a = (record_arg){(uintptr_t)singleton_address("$s8SwmdReal5Late5VMn"), -1};
    r[F_LATE5] = add_record(fix_pair_late5t(), 1, &a, 1);
    a = (record_arg){(uintptr_t)singleton_address("$s8SwmdReal5Late6VMn"), -1};
    r[F_LATE6] = add_record(fix_pair_late6t(), 1, &a, 1);
    record_arg keyed[2] = {{(uintptr_t)singleton_address("$s8SwmdReal5Late7VMn"), -1},
                           {(uintptr_t)symbol("$s8SwmdReal5Late7VAA6TaggedAAWP"), -1}};   /* Late7: Tagged, static */
    r[F_KEYED] = add_record(fix_keyed_late7t(), 1, keyed, 2);
    a = (record_arg){cpoint_copy, -1};                       r[F_CPOINT] = add_record(fix_pair_cpoint2(), 1, &a, 1);
    a = (record_arg){cmode_copy, -1};                        r[F_CMODE] = add_record(fix_pair_cmode2(), 1, &a, 1);
    return B.n;
}
static uint64_t find_ns;                               /* of the last launch: region check and find */
static bool install_late;                              /* version 2: a later pass (graph_late_pass) instead of launch */
static unsigned install_built(unsigned version, uint64_t *launch_ns);
static unsigned first_install(unsigned fillers, unsigned version, uint64_t *launch_ns, unsigned *r)
{
    builder_init(F_N + fillers + 1);
    first_records(r);
    add_fillers(r[F_PLAIN], fillers);
    return install_built(version, launch_ns);
}
/* The entry built so far, in a region, installed through the runtime's own
 * launch admission with a provider of VERSION (2: at launch; 3: first requests). */
static unsigned install_built(unsigned version, uint64_t *launch_ns)
{
    size_t size, region_size, found_size;
    void *entry = entry_bytes(&size), *region;
    hooked.version = version; hooked.size = version == 2 ? HAO_SWMD_PROVIDER_V2_SIZE : sizeof hooked;
    assert(region_entry(entry, size, 0, &region, &region_size, &found_size));
    /* Launch: the region path's checks and find, then admission. */
    uint64_t t0 = now_ns();
    const void *found = hao_swmd_region_check(region, region_size) ?
                        hao_swmd_region_find(region, fx_uuid, fx_cdhash, 2, &found_size) : NULL;
    find_ns = now_ns() - t0;
    unsigned adopted = 0;
    /* The cache's lookup consults the provider from the start, as on the
     * target: launch admission's own registration (version 2) goes through it. */
    __atomic_store_n(&swmd_real_lookup, cache_lookup, __ATOMIC_RELEASE);
    bool ok = found && swmd_real_prod_install(fx_image, fx_uuid, fx_cdhash, found, found_size, &hooked, install_late,
                                              &adopted);
    if (launch_ns) *launch_ns = now_ns() - t0;
    assert(ok);
    return adopted;
}
static void *first_late5_owner(void *unused) { (void)unused; is_owner = 1; return (void *)fix_late5(); }
static const void *late5_pair_descriptor, *late5_argument;
static void *first_late5_request(void *unused)
{
    (void)unused;
    md_response r = swift_getGenericMetadata(0, &late5_argument, late5_pair_descriptor);
    return (void *)r.value;
}
static volatile int first_go;
static void *first_late6(void *unused) { (void)unused; wait_flag(&first_go); return (void *)fix_pair_late6(); }
static uintptr_t value_of(unsigned object, unsigned *state, unsigned *why)
{
    uintptr_t v = 0;
    *state = swmd_real_prod_state(object, &v, why);
    return v;
}

/* A witness record: CONFORMANCE for object HOST, its table the conformance
 * and, with NAMED >= 0, a word holding that object. */
static unsigned add_witness_record(uintptr_t conformance, unsigned host, int named)
{
    unsigned i = B.n++, rstart = B.nrelocs, kstart = B.nkeys;
    uint64_t *data = (uint64_t *)(B.data + B.ndata);
    data[0] = data[1] = 0;
    reloc(0, ref_to(conformance));
    if (named >= 0) reloc(8, (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_OBJECT, .index = (uint32_t)named});
    B.keys[B.nkeys++] = ref_to(conformance);
    B.keys[B.nkeys++] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_OBJECT, .index = host};
    B.objects[i] = (hao_swmd_graph_object){HAO_SWMD_WITNESS, kstart, 2, 0, rstart, B.nrelocs - rstart, B.ndata, 16, 0};
    B.ndata += 16;
    return i;
}
/* first-companion: witness records for Pair<Late4>, which is not ready at
 * launch, decided with it at its first request. One names Pair<Late3>, whose
 * argument's initializer never ran: asking Swift for that type would crash
 * Swift (it reads the empty singleton cache), so it must not be asked. */
static void first_companion(void)
{
    builder_init(8);
    record_arg a = {(uintptr_t)singleton_address("$s8SwmdReal5Late4VMn"), -1};
    unsigned host = add_record(fix_pair_late4t(), 1, &a, 1), state, why;
    a = (record_arg){(uintptr_t)singleton_address("$s8SwmdReal5Late3VMn"), -1};
    unsigned never = add_record(fix_pair_late3t(), 1, &a, 1);
    uintptr_t c1 = (uintptr_t)symbol("$s8SwmdReal5Late7VAA6TaggedAAMc"), c2 = (uintptr_t)symbol("$s8SwmdReal6Late7TVAA6TaggedAAMc");
    unsigned good = add_witness_record(c1, host, -1), bad = add_witness_record(c2, host, (int)never);
    assert(install_built(3, NULL) == 0);
    value_of(good, &state, &why);
    assert(state == HAO_SWMD_DEFERRED);
    fix_late4();
    uintptr_t type = (uintptr_t)fix_pair_late4(), record = value_of(host, &state, &why);
    assert(type == record && state == HAO_SWMD_ACCEPTED);
    uintptr_t table = value_of(good, &state, &why);
    assert(state == HAO_SWMD_ACCEPTED && *(const uintptr_t *)table == c1 &&
           hao_swmd_provider_find(&hooked, HAO_SWMD_WITNESS, c1, 1, &type) == (const void *)table);
    value_of(bad, &state, &why);
    assert(state == HAO_SWMD_REFUSED && why == GR_DEPENDENCY && !hao_swmd_provider_find(&hooked, HAO_SWMD_WITNESS, c2, 1, &type));
    /* The type it did not ask for is still its record's, once ready. */
    fix_late3();
    const void *got = fix_pair_late3();
    assert(got == (const void *)value_of(never, &state, &why) && state == HAO_SWMD_ACCEPTED);
    printf("first-companion: tables decided with their type; a type never initialized is not asked for\n");
}

/* first-class: a generic class record (_ContiguousArrayStorage<Plain3>, made
 * from the <Plain2> instantiation) through the runtime's own launch admission
 * and, with a version 3 provider, its first request: deferred at launch,
 * decided when Swift's allocating owner misses, registered with Objective-C
 * before it is returned (still unrealized), then used. Version 2: admitted at
 * launch. Behaviour equals a run without records. */
static void first_class(unsigned version)
{
    builder_init(4);
    const void *storage = symbol("$ss23_ContiguousArrayStorageCMn"), *other = fix_plain2(), *argument = fix_plain3();
    uintptr_t template = (uintptr_t)swift_getGenericMetadata(0, &other, storage).value;
    unsigned r = add_class_record(template, (uintptr_t)argument), state, why;
    unsigned adopted = install_built(version, NULL);
    uintptr_t record;
    if (version == 3) {
        value_of(r, &state, &why);
        assert(adopted == 0 && state == HAO_SWMD_DEFERRED);                    /* nothing at launch */
        md_response got = swift_getGenericMetadata(0, &argument, storage);
        record = value_of(r, &state, &why);
        assert(state == HAO_SWMD_ACCEPTED && got.value == (const void *)record && !got.state);
    } else {
        /* Admitted at launch: published in the provider's map and enrolled. */
        uintptr_t key = (uintptr_t)argument;
        record = (uintptr_t)hao_swmd_provider_find(&hooked, HAO_SWMD_GENERIC, (uintptr_t)storage, 0, &key);
        md_response got = swift_getGenericMetadata(0, &argument, storage);
        assert(adopted == 1 && record && got.value == (const void *)record && !got.state);
    }
    uintptr_t data = ((const uintptr_t *)record)[4];
    assert((data & 3) == 2 && data > record && data - record < 4096);          /* unrealized (registration: order-* cases) */
    fix_class3_behaviour();
    assert(swift_getGenericMetadata(0, &argument, storage).value == (const void *)record);
    assert(((const uintptr_t *)record)[4] != data);                             /* realized by its first use */
}

/* ---- class record cases: a failed requirement names its case ---- */
static const char *order_name;
#define REQUIRE(c, ...) do { if (!(c)) { fprintf(stderr, "swmd_real %s: ", order_name); fprintf(stderr, __VA_ARGS__); \
                                         fputc('\n', stderr); exit(1); } } while (0)
/* Until flag A (or B) is set, at most SECONDS. */
static bool wait_either(volatile int *a, volatile int *b, unsigned seconds)
{
    uint64_t end = now_ns() + seconds * 1000000000ull;
    while (!__atomic_load_n(a, __ATOMIC_ACQUIRE) && !(b && __atomic_load_n(b, __ATOMIC_ACQUIRE)))
        if (now_ns() > end) return false; else sched_yield();
    return true;
}

/* ---- a class record's Objective-C registration, observed ----
 *
 * Admission registers a class record with the Objective-C runtime
 * (objc_readClassPair, which tests/host/swmd_real_data.c interposes) before
 * any lookup can answer it or any request return it. The observer takes the
 * first registration of the class key under test (the candidate's: nothing
 * builds that key before admission tries it here) and holds it before the
 * Objective-C runtime runs. Meanwhile the test asks every public channel: the
 * provider's maps for the class key and for the record naming it, the cache
 * lookup Swift's allocating owner makes (maps, then the first-request hook),
 * and whether the admitting or requesting thread has returned: none may
 * answer the candidate. Then, by mode, the real registration (hold), or an
 * answer for the runtime: null, or another class (the superclass). A refused
 * registration refuses the record (class-register): Swift builds the type,
 * and the record naming the class is never published. Every public answer of
 * the candidate is stamped in one sequence with the registration's entry and
 * return. Paths: provider version 2 at launch and in a later pass (the
 * runtime's graph_late_pass call), version 3 at the first request and as a
 * launch dependency (named by an auxiliary record: admitted at launch).
 * Each case runs in a fresh process; its behaviour equals first-class-native. */
extern void *(*swmd_real_class_register)(void *cls, const void *info, void *(*registrar)(void *, const void *));
extern const void *swift_getMetatypeMetadata(const void *instance);
extern int hao_verbose;
extern char swmd_real_prod_log[];
enum { REG_HOLD = 1, REG_NULL, REG_OTHER };
enum { PATH_V2_LAUNCH, PATH_V2_LATE, PATH_V3_FIRST, PATH_V3_LAUNCH };
static int reg_mode;
static uintptr_t reg_descriptor, reg_argument, reg_candidate;   /* reg_candidate: atomic */
static unsigned reg_slot;
static volatile int reg_entered, reg_release;
static uint64_t order_seq, reg_enter_at, reg_return_at, visible_at;   /* atomic */
static uint64_t stamp(void) { return __atomic_add_fetch(&order_seq, 1, __ATOMIC_ACQ_REL); }
/* VALUE was answered by a public channel or returned to a requester. */
static void seen_public(const void *value)
{
    uintptr_t c = __atomic_load_n(&reg_candidate, __ATOMIC_ACQUIRE);
    uint64_t none = 0, now;
    if (c && (uintptr_t)value == c && !__atomic_load_n(&visible_at, __ATOMIC_ACQUIRE) && (now = stamp()))
        __atomic_compare_exchange_n(&visible_at, &none, now, false, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE);
}
static void *observe_register(void *cls, const void *info, void *(*registrar)(void *, const void *))
{
    const uintptr_t *m = cls;
    uintptr_t none = 0;
    if (m[8] != reg_descriptor || m[reg_slot] != reg_argument ||
        !__atomic_compare_exchange_n(&reg_candidate, &none, (uintptr_t)cls, false, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE))
        return registrar(cls, info);
    __atomic_store_n(&reg_enter_at, stamp(), __ATOMIC_RELEASE);
    __atomic_store_n(&reg_entered, 1, __ATOMIC_RELEASE);
    wait_flag(&reg_release);
    void *result = reg_mode == REG_NULL ? NULL : registrar(cls, info);
    if (reg_mode == REG_OTHER) result = (void *)m[1];           /* registered, but the runtime answers another class */
    __atomic_store_n(&reg_return_at, stamp(), __ATOMIC_RELEASE);
    return result;
}
static unsigned order_version, order_adopted;
static const void *order_storage, *order_argument;
static volatile int order_done;
static void *order_install(void *unused)
{
    (void)unused;
    order_adopted = install_built(order_version, NULL);
    __atomic_store_n(&order_done, 1, __ATOMIC_RELEASE);
    return NULL;
}
static void *order_request(void *unused)
{
    (void)unused;
    md_response r = swift_getGenericMetadata(0, &order_argument, order_storage);
    seen_public(r.value);
    __atomic_store_n(&order_done, 1, __ATOMIC_RELEASE);
    return (void *)r.value;
}
/* An auxiliary record: the metatype of record OBJECT (a class), made from
 * TEMPLATE (Swift's metatype of a class of the same kind). */
static unsigned add_metatype_record(const uintptr_t *template, unsigned object)
{
    unsigned i = B.n++, rstart = B.nrelocs, kstart = B.nkeys;
    uint64_t *data = (uint64_t *)(B.data + B.ndata);
    hao_swmd_graph_ref instance = {.kind = HAO_SWMD_REF_OBJECT, .index = object};
    data[0] = 0; reloc(0, ref_to(template[-1]));             /* value witnesses */
    data[1] = template[0];                                   /* kind: metatype */
    data[2] = 0; reloc(16, instance);
    B.keys[B.nkeys++] = ref_to((uintptr_t)symbol("swift_getMetatypeMetadata"));
    B.keys[B.nkeys++] = instance;
    B.objects[i] = (hao_swmd_graph_object){HAO_SWMD_AUXILIARY, kstart, 2, 0, rstart, B.nrelocs - rstart, B.ndata, 24, 8};
    B.ndata += 24;
    return i;
}

static void class_order(const char *name, unsigned path, int mode)
{
    order_name = name;
    hao_verbose = 1;                                          /* the runtime's refusal summary, in its log */
    builder_init(6);
    const void *storage = symbol("$ss23_ContiguousArrayStorageCMn"), *other = fix_plain2(), *argument = fix_plain3();
    uintptr_t template = (uintptr_t)swift_getGenericMetadata(0, &other, storage).value;
    unsigned c = add_class_record(template, (uintptr_t)argument), dependent, state, why;
    uintptr_t dependent_constructor;
    unsigned dependent_family = path == PATH_V3_LAUNCH ? HAO_SWMD_AUXILIARY : HAO_SWMD_GENERIC;
    if (path == PATH_V3_LAUNCH) {
        dependent = add_metatype_record(swift_getMetatypeMetadata((const void *)template), c);
        dependent_constructor = (uintptr_t)symbol("swift_getMetatypeMetadata");
        record_arg a = {(uintptr_t)fix_plain3(), -1};
        add_record(fix_pair_plain3t(), 1, &a, 1);             /* deferred: the first-request hook is stored */
    } else {
        record_arg a = {0, (int)c};
        const uintptr_t *pair = fix_pair_base();             /* Pair<a class>: the template of Pair<the record> */
        dependent = add_record(pair, 1, &a, 1);
        dependent_constructor = pair[1];
    }
    const uint32_t *d = storage;
    reg_mode = mode; reg_descriptor = (uintptr_t)storage; reg_argument = (uintptr_t)argument; reg_slot = d[7] - d[8];
    __atomic_store_n(&swmd_real_class_register, observe_register, __ATOMIC_RELEASE);
    order_storage = storage; order_argument = argument;
    order_version = path >= PATH_V3_FIRST ? 3 : 2;
    install_late = path == PATH_V2_LATE;
    pthread_t worker;
    if (path == PATH_V3_FIRST) {
        install_built(3, NULL);
        REQUIRE(swmd_real_prod_state(c, NULL, NULL) == HAO_SWMD_DEFERRED &&
                swmd_real_prod_state(dependent, NULL, NULL) == HAO_SWMD_DEFERRED, "records not deferred at launch");
        pthread_create(&worker, NULL, order_request, NULL);
    } else {
        pthread_create(&worker, NULL, order_install, NULL);
    }
    REQUIRE(wait_either(&reg_entered, &order_done, 60), "neither registration nor return within 60 s");
    REQUIRE(reg_entered, "the record was %s without its Objective-C registration",
            path == PATH_V3_FIRST ? "returned" : "admitted");
    /* Held inside the candidate's registration: nothing answers it yet. */
    uintptr_t candidate = __atomic_load_n(&reg_candidate, __ATOMIC_ACQUIRE), key = (uintptr_t)argument;
    REQUIRE(!hao_swmd_provider_find(&hooked, HAO_SWMD_GENERIC, (uintptr_t)storage, 0, &key),
            "the provider answers the class key during its registration");
    REQUIRE(!cache_lookup(storage, &argument), "the cache lookup answers the class key during its registration");
    REQUIRE(!hao_swmd_provider_find(&hooked, dependent_family, dependent_constructor,
                                    dependent_family == HAO_SWMD_GENERIC ? 0 : 1, &candidate),
            "the record naming the class answers during the class's registration");
    REQUIRE(!__atomic_load_n(&order_done, __ATOMIC_ACQUIRE), "the %s returned during the registration",
            path == PATH_V3_FIRST ? "request" : "admission");
    REQUIRE(!__atomic_load_n(&visible_at, __ATOMIC_ACQUIRE), "the candidate was answered before its registration returned");
    if (path == PATH_V3_FIRST) REQUIRE(swmd_real_prod_state(c, NULL, NULL) == HAO_SWMD_DECIDING, "not deciding");
    __atomic_store_n(&reg_release, 1, __ATOMIC_RELEASE);
    void *got = NULL;
    pthread_join(worker, &got);
    __atomic_store_n(&swmd_real_class_register, NULL, __ATOMIC_RELEASE);
    uintptr_t enter = reg_enter_at, returned = reg_return_at, visible = __atomic_load_n(&visible_at, __ATOMIC_ACQUIRE);
    md_response swift = swift_getGenericMetadata(0, &argument, storage);
    uintptr_t dependent_key = (uintptr_t)swift.value;
    const void *dependent_value = hao_swmd_provider_find(&hooked, dependent_family, dependent_constructor,
                                                         dependent_family == HAO_SWMD_GENERIC ? 0 : 1, &dependent_key);
    if (mode == REG_HOLD) {
        /* Registered, then published, then returned: in that order. */
        REQUIRE(enter && returned > enter && visible > returned,
                "order: registration entered %llu, returned %llu; first public answer %llu",
                (unsigned long long)enter, (unsigned long long)returned, (unsigned long long)visible);
        REQUIRE(swift.value == (const void *)candidate && !swift.state, "Swift's object is not the record");
        if (path == PATH_V3_FIRST) REQUIRE(got == (void *)candidate, "the first request did not return the record");
        if (path >= PATH_V3_FIRST)
            REQUIRE(value_of(c, &state, &why) == candidate && state == HAO_SWMD_ACCEPTED, "class state %u", state);
        else
            REQUIRE(hao_swmd_provider_find(&hooked, HAO_SWMD_GENERIC, (uintptr_t)storage, 0, &key) == (const void *)candidate &&
                    order_adopted == 2, "not admitted (adopted %u)", order_adopted);
        if (path == PATH_V3_FIRST) {
            const void *pair[1] = {(const void *)candidate};
            const void *p = swift_getGenericMetadata(0, pair, (const void *)dependent_constructor).value;
            REQUIRE(p == (const void *)value_of(dependent, &state, &why) && state == HAO_SWMD_ACCEPTED,
                    "the record naming the class was not admitted (state %u)", state);
        } else {
            REQUIRE(dependent_value, "the record naming the class was not published");
            if (path == PATH_V3_LAUNCH)
                REQUIRE(value_of(dependent, &state, &why) == (uintptr_t)dependent_value && state == HAO_SWMD_ACCEPTED,
                        "metatype record state %u", state);
            else {
                const void *pair[1] = {(const void *)candidate};
                REQUIRE(swift_getGenericMetadata(0, pair, (const void *)dependent_constructor).value == dependent_value,
                        "Swift's Pair of the record is not the record naming it");
            }
        }
        uintptr_t data = ((const uintptr_t *)candidate)[4];
        REQUIRE((data & 3) == 2 && data > candidate && data - candidate < 4096, "realized before its first use");
    } else {
        /* Refused at registration: never answered, Swift's own object, nothing naming it published. */
        REQUIRE(enter && returned > enter && !visible, "the refused candidate was answered (at %llu)",
                (unsigned long long)visible);
        REQUIRE(swift.value && swift.value != (const void *)candidate && !swift.state,
                "Swift did not build its own object");
        REQUIRE(!hao_swmd_provider_find(&hooked, HAO_SWMD_GENERIC, (uintptr_t)storage, 0, &key) &&
                !cache_lookup(storage, &argument), "the refused record is answered");
        REQUIRE(!dependent_value, "the record naming the refused class was published");
        if (path == PATH_V3_FIRST) {
            REQUIRE(got == swift.value, "the first request did not return Swift's object");
            value_of(c, &state, &why);
            REQUIRE(state == HAO_SWMD_REFUSED && why == GR_CLASS_REGISTER, "class state %u why %u", state, why);
            const void *pair[1] = {swift.value};
            const void *p = swift_getGenericMetadata(0, pair, (const void *)dependent_constructor).value;
            REQUIRE(p && p != (const void *)value_of(dependent, &state, &why) && state == HAO_SWMD_DEFERRED,
                    "the record naming the class answered Swift's Pair (state %u)", state);
        } else if (path == PATH_V3_LAUNCH) {
            value_of(c, &state, &why);
            REQUIRE(state == HAO_SWMD_REFUSED && why == GR_CLASS_REGISTER, "class state %u why %u", state, why);
            value_of(dependent, &state, &why);
            REQUIRE(state == HAO_SWMD_REFUSED && why == GR_DEPENDENCY, "metatype record state %u why %u", state, why);
        } else {
            REQUIRE(order_adopted == 0, "adopted %u", order_adopted);
            REQUIRE(strstr(swmd_real_prod_log, "class-register=1/0/0") && strstr(swmd_real_prod_log, "dependency=1/0/0"),
                    "the runtime's summary lacks class-register and dependency:\n%s", swmd_real_prod_log);
        }
    }
    hao_verbose = 0;
    fix_class3_behaviour();
}

/* ---- cold first requests of two class keys at once ----
 *
 * Two class records (_ContiguousArrayStorage<Plain3>, <Plain4>) deferred at
 * launch; nothing in the process has checked a class yet. Their allocating
 * owners run graph_miss concurrently (Swift serializes owners of one key only).
 * libswmd_real_sym.dylib (inserted) reports every dlsym: no runtime symbol may
 * be resolved on a requesting thread (graph_admit_entry resolves the set before
 * the hook is stored). "first-class-cold" holds a requester that resolves
 * $sBoWV (where a lazily built set is partly published) until the other
 * key's request returned; "first-class-many": 8 requesters behind a barrier.
 * Both records are admitted, each key's object is its record. */
static __thread int is_requester;
static void (**symbol_seen)(const char *);
static int requester_symbols;                           /* atomic */
static volatile int symbol_held, symbol_release;
static bool symbol_hold;                                /* first-class-cold: hold the first requester at $sBoWV */
static void on_symbol(const char *name)
{
    static const char *const names[] = {"dyld_image_header_containing_address", "_objc_empty_cache", "$sBoWV", "$sBOWV",
        "swift_getTupleTypeMetadata", "swift_getFunctionTypeMetadata", "swift_getExistentialTypeMetadata",
        "swift_getMetatypeMetadata", "swift_getObjCClassMetadata"};
    bool runtime = false;
    for (unsigned i = 0; i < sizeof names / sizeof *names; i++) runtime |= !strcmp(name, names[i]);
    if (!is_requester || !runtime) return;
    __atomic_add_fetch(&requester_symbols, 1, __ATOMIC_ACQ_REL);
    int none = 0;
    if (symbol_hold && !strcmp(name, "$sBoWV") &&
        __atomic_compare_exchange_n(&symbol_held, &none, 1, false, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE)) {
        uint64_t end = now_ns() + 10000000000ull;
        while (!__atomic_load_n(&symbol_release, __ATOMIC_ACQUIRE) && now_ns() < end) sched_yield();
    }
}
static const void *cold_storage, *cold_args[2];
static unsigned cold_records[2];
enum { COLD_MANY = 8 };
static const void *cold_got[COLD_MANY];
static volatile int cold_done[COLD_MANY];
static int cold_arrived;
static bool cold_barrier;
static void *cold_request(void *k)
{
    unsigned i = (unsigned)(uintptr_t)k;
    is_requester = 1;
    if (cold_barrier) {
        __atomic_add_fetch(&cold_arrived, 1, __ATOMIC_ACQ_REL);
        while (__atomic_load_n(&cold_arrived, __ATOMIC_ACQUIRE) < COLD_MANY) { }
    }
    cold_got[i] = swift_getGenericMetadata(0, &cold_args[i % 2], cold_storage).value;
    __atomic_store_n(&cold_done[i], 1, __ATOMIC_RELEASE);
    return NULL;
}
static void class_cold(const char *name, bool many)
{
    order_name = name;
    builder_init(4);
    cold_storage = symbol("$ss23_ContiguousArrayStorageCMn");
    const void *other = fix_plain2();
    uintptr_t template = (uintptr_t)swift_getGenericMetadata(0, &other, cold_storage).value;
    cold_args[0] = fix_plain3(); cold_args[1] = fix_plain4();
    for (unsigned k = 0; k < 2; k++) cold_records[k] = add_class_record(template, (uintptr_t)cold_args[k]);
    install_built(3, NULL);
    for (unsigned k = 0; k < 2; k++)
        REQUIRE(swmd_real_prod_state(cold_records[k], NULL, NULL) == HAO_SWMD_DEFERRED, "record %u not deferred", k);
    symbol_seen = dlsym(RTLD_DEFAULT, "swmd_real_symbol_seen");
    REQUIRE(symbol_seen, "libswmd_real_sym.dylib is not inserted");
    __atomic_store_n(symbol_seen, on_symbol, __ATOMIC_RELEASE);
    pthread_t t[COLD_MANY];
    unsigned threads = many ? COLD_MANY : 2;
    cold_barrier = many; symbol_hold = !many;
    if (many) {
        for (unsigned i = 0; i < threads; i++) pthread_create(&t[i], NULL, cold_request, (void *)(uintptr_t)i);
    } else {
        pthread_create(&t[0], NULL, cold_request, (void *)(uintptr_t)0);
        REQUIRE(wait_either(&symbol_held, &cold_done[0], 60), "the first request neither returned nor resolved symbols");
        pthread_create(&t[1], NULL, cold_request, (void *)(uintptr_t)1);
        REQUIRE(wait_either(&cold_done[1], NULL, 60), "the second request did not return");
        __atomic_store_n(&symbol_release, 1, __ATOMIC_RELEASE);
    }
    for (unsigned i = 0; i < threads; i++) pthread_join(t[i], NULL);
    __atomic_store_n(symbol_seen, NULL, __ATOMIC_RELEASE);
    bool failed = false;
    for (unsigned k = 0; k < 2; k++) {
        unsigned state, why;
        uintptr_t record = value_of(cold_records[k], &state, &why);
        if (state != HAO_SWMD_ACCEPTED) {
            fprintf(stderr, "swmd_real %s: class key %u refused (%s) at its first request\n", name, k,
                    why == GR_CLASS_LAYOUT ? "class-layout" : "other reason");
            failed = true;
        }
        for (unsigned i = k; i < threads; i += 2)
            if (cold_got[i] != (const void *)record) {
                fprintf(stderr, "swmd_real %s: requester %u of key %u got %p, the record is %p\n", name, i, k, cold_got[i],
                        (void *)record);
                failed = true;
            }
    }
    int resolved = __atomic_load_n(&requester_symbols, __ATOMIC_ACQUIRE);
    if (resolved) {
        fprintf(stderr, "swmd_real %s: %d runtime symbols resolved on requesting threads\n", name, resolved);
        failed = true;
    }
    if (failed) exit(1);
    fix_class3_behaviour();
    fix_class4_behaviour();
}

static void first_admitted(void)
{
    first_prelude();
    unsigned r[F_N], state, why;
    first_install(0, 3, NULL, r);
    for (unsigned i = 0; i < F_N; i++) assert(swmd_real_prod_state(r[i], NULL, NULL) == HAO_SWMD_DEFERRED);
    /* A fixed argument, and a singleton one completed before the first request. */
    assert(fix_pair_plain3() == (const void *)value_of(r[F_PLAIN], &state, &why) && state == HAO_SWMD_ACCEPTED);
    fix_late3();
    assert(fix_pair_late3() == (const void *)value_of(r[F_LATE3], &state, &why) && state == HAO_SWMD_ACCEPTED);
    /* A record whose argument is another record: Pair<Pair<Late4>>. */
    fix_late4();
    const void *chain = fix_pair_pair_late4();
    assert(chain == (const void *)value_of(r[F_CHAIN], &state, &why) && state == HAO_SWMD_ACCEPTED);
    assert(fix_pair_late4() == (const void *)value_of(r[F_DEP], &state, &why) && state == HAO_SWMD_ACCEPTED);
    assert(((const uintptr_t *)chain)[2] == (uintptr_t)fix_pair_late4());
    /* Its argument still initializing at the first request: refused for good;
     * Swift's own object, which every later request gets. */
    late5_argument = singleton_address("$s8SwmdReal5Late5VMn");
    late5_pair_descriptor = ((const void *const *)fix_pair_late5t())[1];
    held_arrived = held_release = 0;
    __atomic_store_n(&swmd_real_in_completion, hold_owner_here, __ATOMIC_RELEASE);
    pthread_t init, request;
    pthread_create(&init, NULL, first_late5_owner, NULL);
    wait_flag(&held_arrived);
    pthread_create(&request, NULL, first_late5_request, NULL);
    while (swmd_real_prod_state(r[F_LATE5], NULL, NULL) != HAO_SWMD_REFUSED) sched_yield();
    __atomic_store_n(&held_release, 1, __ATOMIC_RELEASE);
    void *swift5;
    pthread_join(init, NULL); pthread_join(request, &swift5);
    __atomic_store_n(&swmd_real_in_completion, NULL, __ATOMIC_RELEASE);
    uintptr_t never = value_of(r[F_LATE5], &state, &why);
    assert(state == HAO_SWMD_REFUSED && why == GR_GUEST_TYPE && swift5 && swift5 != (void *)never);
    assert(fix_pair_late5() == swift5);
    /* Eight first requesters at once: the owner's hook decides; one object. */
    fix_late6();
    pthread_t t[8];
    for (unsigned k = 0; k < 8; k++) pthread_create(&t[k], NULL, first_late6, NULL);
    __atomic_store_n(&first_go, 1, __ATOMIC_RELEASE);
    uintptr_t six = value_of(r[F_LATE6], &state, &why);
    for (unsigned k = 0; k < 8; k++) {
        void *got; pthread_join(t[k], &got);
        six = value_of(r[F_LATE6], &state, &why);
        assert(state == HAO_SWMD_ACCEPTED && got == (void *)six);
    }
    /* A witness argument (Late7: Tagged), matched by its conformance. */
    fix_late7();
    const void *keyed = fix_keyed_late7();
    uintptr_t keyed_record = value_of(r[F_KEYED], &state, &why);
    if (getenv("SWMD_REAL_TRACE"))
        fprintf(stderr, "keyed %p record %p state %u why %u args %p %p\n", keyed, (void *)keyed_record, state, why,
                (void *)((const uintptr_t *)keyed)[2], (void *)((const uintptr_t *)keyed)[3]);
    assert(keyed == (const void *)keyed_record && state == HAO_SWMD_ACCEPTED);
    /* Foreign: the canonical copy admits; the other copy refuses (asked here
     * directly: no requester has it, since it is not canonical). */
    assert(fix_pair_cpoint() == (const void *)value_of(r[F_CPOINT], &state, &why) && state == HAO_SWMD_ACCEPTED);
    const void *mode = (const void *)cmode_copy;
    md_response m = swift_getGenericMetadata(0, &mode, ((const void *const *)fix_pair_cmode2())[1]);
    uintptr_t refused = value_of(r[F_CMODE], &state, &why);
    assert(state == HAO_SWMD_REFUSED && why == GR_GUEST_TYPE && m.value && m.value != (const void *)refused);
    assert(fix_pair_cmode() != m.value);              /* the canonical copy's key: no record */
    uint64_t c[6];
    swmd_real_prod_counters(c);
    assert(c[2] == 7 && c[3] == 2);                   /* admitted: plain, late3, dep, chain, late6, keyed, cpoint */
    fflush(stdout);
}

/* Per-call costs with the hook installed (ns): Swift's hit path never reaches
 * it; the hook without a record for the key; one decision. */
static double per_call(const void *descriptor, const void *argument, unsigned rounds)
{
    uint64_t t0 = now_ns();
    for (unsigned i = 0; i < rounds; i++) {
        md_response x = swift_getGenericMetadata(0, &argument, descriptor);
        __asm__ volatile("" : : "r"(x.value) : "memory");
    }
    return (double)(now_ns() - t0) / rounds;
}
static double hook_call(const void *descriptor, const void *argument, unsigned rounds)
{
    hao_swmd_miss_fn *miss = __atomic_load_n(&hooked.miss, __ATOMIC_ACQUIRE);
    uint64_t t0 = now_ns();
    for (unsigned i = 0; i < rounds; i++) {
        const void *x = miss(descriptor, &argument);
        assert(!x);
    }
    return (double)(now_ns() - t0) / rounds;
}
/* Pair<S0> ... Pair<S63>: records (installed) or not; their first requests. */
extern const void *fix_pair_st(void);
static const void *s_metadata(unsigned k)
{
    char name[64];
    snprintf(name, sizeof name, "$s8SwmdReal%uS%uVN", k < 10 ? 2 : 3, k);
    return symbol(name);
}
static double first_requests_of_s(const void *pair)
{
    uint64_t t0 = now_ns();
    for (unsigned k = 0; k < 64; k++) {
        const void *arg = s_metadata(k);
        md_response x = swift_getGenericMetadata(0, &arg, pair);
        assert(x.value && !x.state);
    }
    return (double)(now_ns() - t0) / 64;
}
static void first_cost(bool installed)
{
    unsigned r[F_N];
    first_prelude();
    const void *st_pair = fix_pair_st();
    if (installed) {
        builder_init(F_N + 1000 + 64 + 1);
        first_records(r);
        add_fillers(r[F_PLAIN], 1000);
        for (unsigned k = 0; k < 64; k++) { record_arg a = {(uintptr_t)s_metadata(k), -1}; add_record(st_pair, 1, &a, 1); }
        size_t size, region_size, found_size;
        void *entry = entry_bytes(&size), *region;
        hooked.version = 3; hooked.size = sizeof hooked;
        const void *found = region_entry(entry, size, 0, &region, &region_size, &found_size);
        unsigned adopted = 0;
        assert(found && swmd_real_prod_install(fx_image, fx_uuid, fx_cdhash, found, found_size, &hooked, false, &adopted));
        __atomic_store_n(&swmd_real_lookup, cache_lookup, __ATOMIC_RELEASE);
    }
    const void *pair = ((const void *const *)fix_pair_plain3t())[1];
    const void *plain3t = fix_plain3(), *late3t = ((const void *const *)fix_pair_late3t())[2];
    fix_pair_plain3();
    printf("cost hit (Swift's cache, Pair<Plain3>): %.1f ns\n", per_call(pair, plain3t, 1000000));
    if (!installed) {
        printf("cost first request built by Swift (Pair<S0..S63>, no record): %.0f ns each\n",
               first_requests_of_s(((const void *const *)st_pair)[1]));
        return;
    }
    uint64_t before[6], after[6];
    swmd_real_prod_counters(before);
    double hit = per_call(pair, plain3t, 1000000);
    swmd_real_prod_counters(after);
    assert(after[0] == before[0]);                   /* the hit path never called the hook */
    printf("cost hit with the hook installed: %.1f ns, hook calls %llu\n", hit, (unsigned long long)(after[0] - before[0]));
    const void *optional = symbol("$sSqMn");
    printf("cost hook, constructor without records: %.1f ns\n", hook_call(optional, plain3t, 1000000));
    printf("cost hook, Pair over an argument without a record: %.1f ns\n", hook_call(pair, late3t, 1000000));
    const void *heap = fix_pair_plain3t();           /* a runtime-built type: no record can name it */
    printf("cost hook, argument no record can name: %.1f ns\n", hook_call(pair, heap, 1000000));
    fix_late3();
    swmd_real_prod_counters(before);
    uint64_t t0 = now_ns();
    fix_pair_late3();
    uint64_t admitted = now_ns() - t0;
    t0 = now_ns();
    fix_pair_plain2();
    uint64_t built = now_ns() - t0;
    swmd_real_prod_counters(after);
    printf("cost first request admitted (Pair<Late3>): %llu ns end to end, %llu ns in the hook; Swift building "
           "Pair<Plain2> (no record): %llu ns\n", (unsigned long long)admitted,
           (unsigned long long)(after[5] - before[5]), (unsigned long long)built);
    assert(after[2] == before[2] + 1);
    swmd_real_prod_counters(before);
    double each = first_requests_of_s(((const void *const *)st_pair)[1]);
    swmd_real_prod_counters(after);
    assert(after[2] == before[2] + 64);
    printf("cost first request admitted (Pair<S0..S63>): %.0f ns each end to end, %llu ns each in the hook\n", each,
           (unsigned long long)((after[5] - before[5]) / 64));
    /* Refusals: the fillers' keys asked of the hook directly (a refused
     * record's key; Swift is not asked: their arguments are not types). */
    hao_swmd_miss_fn *miss = __atomic_load_n(&hooked.miss, __ATOMIC_ACQUIRE);
    swmd_real_prod_counters(before);
    uint64_t t1 = now_ns();
    for (unsigned f = 0; f < 1000; f++) {
        const void *arg = (const void *)(fx_text + 8 * (f % (fx_text_size / 8)));
        assert(!miss(pair, &arg));
    }
    uint64_t spent = now_ns() - t1;
    swmd_real_prod_counters(after);
    printf("cost hook deciding a refusal (argument not a type): %llu ns each over %llu decisions\n",
           (unsigned long long)(spent / 1000), (unsigned long long)(after[3] - before[3]));
}
/* Launch with FILLERS more records (version 2: all at launch; 3: deferred),
 * and the first hook call (which builds the key index). */
static void first_scale(unsigned fillers, unsigned version)
{
    unsigned r[F_N];
    first_prelude();
    uint64_t launch;
    first_install(fillers, version, &launch, r);
    uint64_t first_miss = 0;
    if (version == 3) {
        const void *pair = ((const void *const *)fix_pair_plain3t())[1], *arg = fix_plain3();
        hao_swmd_miss_fn *miss = __atomic_load_n(&hooked.miss, __ATOMIC_ACQUIRE);
        uint64_t t0 = now_ns();
        (void)miss(pair, &arg);
        first_miss = now_ns() - t0;
    }
    printf("scale v%u records %u: launch %llu us (entry hash and region checks %llu us, admission %llu us), "
           "first hook call %llu us\n", version, F_N + fillers, (unsigned long long)(launch / 1000),
           (unsigned long long)(find_ns / 1000), (unsigned long long)((launch - find_ns) / 1000),
           (unsigned long long)(first_miss / 1000));
}
/* Finding the app's entry in regions of 1, 10, 100 and 1000 apps. */
static void region_scale(void)
{
    builder_init(F_N + 1);
    unsigned r[F_N];
    first_prelude();
    first_records(r);
    size_t size;
    void *entry = entry_bytes(&size);
    for (unsigned apps = 1; apps <= 1000; apps *= 10) {
        void *region;
        size_t region_size, found_size;
        assert(region_entry(entry, size, apps - 1, &region, &region_size, &found_size));
        uint64_t t0 = now_ns();
        for (unsigned k = 0; k < 100; k++) {
            assert(hao_swmd_region_check(region, region_size));
            assert(hao_swmd_region_find(region, fx_uuid, fx_cdhash, 2, &found_size));
        }
        printf("region apps %u (%zu bytes): check and find %llu us\n", apps, region_size,
               (unsigned long long)((now_ns() - t0) / 100000));
        free(region);
    }
}

/* ---- each case in a fresh process ---- */

static const char *spawn_extra;                       /* one more environment variable, or NULL */
static int spawn(const char *self, const char *name, const char *data_path, char *out, size_t outsize)
{
    char e1[1100], e2[200];
    snprintf(e1, sizeof e1, "SWIFT_DEBUG_LIB_PRESPECIALIZED_PATH=%s", data_path ? data_path : "");
    snprintf(e2, sizeof e2, "SWMD_REAL_CASE=%s", name);
    char *env[] = {e1, e2, (char *)spawn_extra, NULL};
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

/* Removes the "race-release:" line; 1 = the racing pass admitted first,
 * 0 = it was refused first, -1 = no such line (the held case). */
static int race_strip(char *out)
{
    char *line = strstr(out, "race-release: ");
    if (!line) return -1;
    int first = !strncmp(line + 14, "admitted", 8);
    char *end = strchr(line, '\n');
    end = end ? end + 1 : line + strlen(line);
    memmove(line, end, strlen(end) + 1);
    return first;
}

static int race_differs(const char *name, unsigned iteration, const char *out, const char *native, FILE *report)
{
    if (!strcmp(out, native)) return 0;
    fprintf(report, "swmd_real: behaviour in case %s iteration %u differs from native\n%s:\n%snative:\n%s",
            name, iteration, name, out, native);
    return 1;
}

int main(int argc, char **argv)
{
    (void)argc;
    page_size = (size_t)getpagesize();
    const char *which = getenv("SWMD_REAL_CASE");
    if (which) {
        struct sigaction sa = {0};
        sa.sa_sigaction = fault; sa.sa_flags = SA_SIGINFO;
        sigaction(SIGSEGV, &sa, NULL); sigaction(SIGBUS, &sa, NULL);
        /* The runtime found the data through the path: its map is consulted. */
        return run_case(which);
    }
    Dl_info info;
    assert(dladdr(&swmd_real_map, &info) && info.dli_fname);
    char self[1024];
    uint32_t size = sizeof self;
    extern int _NSGetExecutablePath(char *, uint32_t *);
    assert(!_NSGetExecutablePath(self, &size));
    static const char *cases[] = {"ordinary-first", "admission-first", "owner-before-lookup", "owner-after-miss",
                                  "nonblocking", "singleton", "kinds"};
    static char out[65536], native[65536];
    for (unsigned i = 0; i < sizeof cases / sizeof *cases; i++) {
        int rc = spawn(self, cases[i], info.dli_fname, out, sizeof out);
        if (rc) { fprintf(stderr, "swmd_real: case %s failed (%d)\n%s", cases[i], rc, out); return 1; }
        fputs(out, stdout);
    }
    /* A class record through the runtime's own admission code; each case's
     * behaviour equals a run without admission. */
    static char class_native[4096];
    int rc;
    if ((rc = spawn(self, "class-native", NULL, class_native, sizeof class_native))) {
        fprintf(stderr, "swmd_real: case class-native failed (%d)\n%s", rc, class_native); return 1;
    }
    static const char *class_cases[] = {"class-admission-first", "class-ordinary-first", "class-owner-before-lookup",
                                        "class-owner-after-miss", "class-mutant", "class-mutant-start"};
    for (unsigned i = 0; i < sizeof class_cases / sizeof *class_cases; i++) {
        int r = spawn(self, class_cases[i], info.dli_fname, out, sizeof out);
        if (r) { fprintf(stderr, "swmd_real: case %s failed (%d)\n%s", class_cases[i], r, out); return 1; }
        if (strcmp(out, class_native)) {
            fprintf(stderr, "swmd_real: %s behaviour differs\n%snative:\n%s", class_cases[i], out, class_native); return 1;
        }
    }
    printf("swmd_real class record (runtime admission: relocations, class check, Objective-C registration, Swift "
           "enrollment): admitted first, app first, owner held before its lookup and after a miss, class flags and "
           "RO instanceStart mutants refused; "
           "behaviour equal to native: %s", class_native);
    /* Every behaviour below is compared with a run without admission. */
    rc = spawn(self, "native-records", NULL, native, sizeof native);
    if (rc) { fprintf(stderr, "swmd_real: case native-records failed (%d)\n%s", rc, native); return 1; }
    rc = spawn(self, "admitted-records", info.dli_fname, out, sizeof out);
    if (rc) { fprintf(stderr, "swmd_real: case admitted-records failed (%d)\n%s", rc, out); return 1; }
    if (strcmp(out, native)) { fprintf(stderr, "swmd_real: behaviour differs\nadmitted:\n%snative:\n%s", out, native); return 1; }
    /* The races: held (deterministic), then released together with a pass
     * (either order), each in a fresh process; every child's behaviour is
     * compared with native, not only the last one. */
    static char race[65536], held[65536];
    unsigned admitted_first = 0, refused_first = 0;
    for (unsigned i = 0; i < 11; i++) {
        const char *c = i ? "race-release" : "race-held";
        int r = spawn(self, c, info.dli_fname, race, sizeof race);
        if (r) { fprintf(stderr, "swmd_real: case %s iteration %u failed (%d)\n%s", c, i, r, race); return 1; }
        int first = race_strip(race);
        if (first > 0) admitted_first++; else if (!first) refused_first++;
        if (race_differs(c, i, race, native, stderr)) return 1;
        if (!i) memcpy(held, race, sizeof held);
    }
    /* Self-check of that comparison: an earlier child's wrong behaviour fails,
     * with its case and iteration, whatever the later children print. */
    static char bad[65536];
    snprintf(bad, sizeof bad, "%sinjected: wrong behaviour\n", held);
    FILE *sink = fopen("/dev/null", "w");
    assert(sink);
    int caught = race_differs("race-held", 0, bad, native, sink);
    snprintf(bad, sizeof bad, "%s", held);
    char *nl = strchr(bad, '\n');
    if (nl && nl[1]) nl[1] = nl[1] == 'x' ? 'y' : 'x';
    caught &= race_differs("race-held", 0, bad, native, sink);
    caught &= !race_differs("race-held", 0, held, native, sink);
    fclose(sink);
    if (!caught) { fprintf(stderr, "swmd_real: the race comparison accepted an injected wrong early output\n"); return 1; }
    printf("swmd_real race: initialization held, a pass refused then admitted; released with a pass 10 times: "
           "%u admitted by that pass, %u refused then admitted; all 11 children equal to native (an injected "
           "wrong early output is caught)\n", admitted_first, refused_first);
    /* First requests: behaviour against native, then costs and scaling. */
    char hook_path[1100];
    snprintf(hook_path, sizeof hook_path, "%s", info.dli_fname);
    char *slash = strrchr(hook_path, '/');
    assert(slash);
    snprintf(slash + 1, sizeof hook_path - (size_t)(slash + 1 - hook_path), "libswmd_real_hook.dylib");
    static char first_native[65536];
    if ((rc = spawn(self, "first-native", NULL, first_native, sizeof first_native)))
        { fprintf(stderr, "swmd_real: case first-native failed (%d)\n%s", rc, first_native); return 1; }
    if ((rc = spawn(self, "first-admitted", hook_path, out, sizeof out)))
        { fprintf(stderr, "swmd_real: case first-admitted failed (%d)\n%s", rc, out); return 1; }
    if (strcmp(out, first_native)) {
        fprintf(stderr, "swmd_real: first-request behaviour differs\nadmitted:\n%snative:\n%s", out, first_native);
        return 1;
    }
    /* A class record at its first request (version 3) and at launch (version 2). */
    static char class3_native[4096];
    if ((rc = spawn(self, "first-companion", hook_path, out, sizeof out)))
        return printf("FAIL swmd_real first-companion: %d\n%s", rc, out), 1;
    if ((rc = spawn(self, "first-class-native", NULL, class3_native, sizeof class3_native)))
        { fprintf(stderr, "swmd_real: case first-class-native failed (%d)\n%s", rc, class3_native); return 1; }
    static const char *const class_first[] = {"first-class", "first-class-launch"};
    for (unsigned i = 0; i < 2; i++) {
        if ((rc = spawn(self, class_first[i], hook_path, out, sizeof out)))
            { fprintf(stderr, "swmd_real: case %s failed (%d)\n%s", class_first[i], rc, out); return 1; }
        if (strcmp(out, class3_native))
            { fprintf(stderr, "swmd_real: %s behaviour differs\n%snative:\n%s", class_first[i], out, class3_native); return 1; }
    }
    printf("swmd_real class record through launch admission and graph_miss: deferred, decided at the first request, "
           "registered unrealized, realized on use; at launch with provider v2; behaviour equal to native: %s", class3_native);
    /* The candidate's Objective-C registration held: nothing answers it until
     * registration returned; a refused registration refuses it and what names
     * it. Per path: provider v2 at launch and in a later pass, v3 at the first
     * request and as a launch dependency. */
    static const char *const order_modes[] = {"hold", "null", "other"}, *const order_paths[] = {"v2-launch", "v2-late",
                                                                                                "v3-first", "v3-launch"};
    for (unsigned m = 0; m < 3; m++)
        for (unsigned p = 0; p < 4; p++) {
            char order[64];
            snprintf(order, sizeof order, "order-%s-%s", order_modes[m], order_paths[p]);
            if ((rc = spawn(self, order, hook_path, out, sizeof out)))
                { fprintf(stderr, "swmd_real: case %s failed (%d)\n%s", order, rc, out); return 1; }
            if (strcmp(out, class3_native))
                { fprintf(stderr, "swmd_real: %s behaviour differs\n%snative:\n%s", order, out, class3_native); return 1; }
        }
    printf("swmd_real class registration before visibility (12 cases): held inside objc_readClassPair, no provider map, "
           "cache lookup or first-request hook answers the record or the record naming it, and the admitting or "
           "requesting thread has not returned; registered before its first public answer; a null or other "
           "registration answer refuses it (class-register), Swift builds the type, the record naming it is never "
           "published; v2 launch and later pass, v3 first request and launch dependency; behaviour equal to native\n");
    /* Cold first requests of two class keys at once, every dlsym observed. */
    char sym_env[1200];
    snprintf(sym_env, sizeof sym_env, "DYLD_INSERT_LIBRARIES=%s", hook_path);
    char *sym_slash = strrchr(sym_env, '/');
    assert(sym_slash);
    snprintf(sym_slash + 1, sizeof sym_env - (size_t)(sym_slash + 1 - sym_env), "libswmd_real_sym.dylib");
    static char pair_native[4096];
    if ((rc = spawn(self, "first-class-pair-native", NULL, pair_native, sizeof pair_native)))
        { fprintf(stderr, "swmd_real: case first-class-pair-native failed (%d)\n%s", rc, pair_native); return 1; }
    static const char *const cold[] = {"first-class-cold", "first-class-many"};
    for (unsigned i = 0; i < 2; i++) {
        spawn_extra = sym_env;
        rc = spawn(self, cold[i], hook_path, out, sizeof out);
        spawn_extra = NULL;
        if (rc) { fprintf(stderr, "swmd_real: case %s failed (%d)\n%s", cold[i], rc, out); return 1; }
        if (strcmp(out, pair_native))
            { fprintf(stderr, "swmd_real: %s behaviour differs\n%snative:\n%s", cold[i], out, pair_native); return 1; }
    }
    printf("swmd_real cold first requests of two class keys at once (one held where a lazily resolved symbol set is "
           "partly published; 8 behind a barrier): both admitted, one record per key, no runtime symbol resolved on "
           "a requesting thread; behaviour equal to native: %s", pair_native);
    if ((rc = spawn(self, "first-cost-native", NULL, out, sizeof out))) { fprintf(stderr, "first-cost-native failed\n%s", out); return 1; }
    printf("without the hook: %s", out);
    if ((rc = spawn(self, "first-cost", hook_path, out, sizeof out))) { fprintf(stderr, "first-cost failed\n%s", out); return 1; }
    fputs(out, stdout);
    static const unsigned fillers[] = {100, 1000, 10000};
    for (unsigned version = 2; version <= 3; version++)
        for (unsigned k = 0; k < 3; k++) {
            char scale[64];
            snprintf(scale, sizeof scale, "SWMD_REAL_SCALE=%u %u", fillers[k], version);
            spawn_extra = scale;
            rc = spawn(self, "first-scale", hook_path, out, sizeof out);
            spawn_extra = NULL;
            if (rc) { fprintf(stderr, "swmd_real: first-scale %u v%u failed (%d)\n%s", fillers[k], version, rc, out); return 1; }
            fputs(out, stdout);
        }
    if ((rc = spawn(self, "region-scale", hook_path, out, sizeof out))) { fprintf(stderr, "region-scale failed\n%s", out); return 1; }
    fputs(out, stdout);
    printf("swmd_real first requests: launch defers generic records; each key decided once by its owner's hook "
           "(fixed, singleton, record argument, still initializing refused for good, 8 requesters at once, witness "
           "argument, foreign canonical and not); behaviour equal to a run without admission\n");
    printf("swmd_real (%s): one object per key through the real runtime (app first, admission first, owner held "
           "before its map read and after a miss, non-blocking registration); singleton struct/enum/class readiness "
           "before and after initialization, copies and a resilient superclass refused; records naming them refused "
           "then admitted; behaviour equal to a run without admission\n",
#if defined(__arm64__)
           "arm64"
#else
           "x86_64"
#endif
    );
    (void)argv;
    return 0;
}
