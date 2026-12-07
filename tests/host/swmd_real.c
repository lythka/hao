/* Admission after launch (src/swmd_admit.h, "late") against the real Swift
 * runtime of this Mac, and singleton readiness (src/swmd_ready.h) on types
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
 * run without admission. */
#include "../../src/swmd_admit.h"
#include "../../src/swmd_ready.h"
#include <assert.h>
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
    *fix_late_enum(void), *fix_late_root(void), *fix_late_sub(void), *fix_late_resilient(void), *fix_pair_late(void),
    *fix_pair_late_root(void), *fix_pair_late2(void), *fix_pair_base(void);
extern void fix_behaviour(void), fix_class_behaviour(void);
extern const void *fix_plain2(void), *fix_plain_array_class(void);
typedef md_response __attribute__((swiftcall)) generic_fn(uintptr_t, const void *const *, const void *);
extern unsigned swmd_real_class_admit(uintptr_t image, hao_swmd_provider *provider, generic_fn *enroll, bool late,
                                      uintptr_t template, uintptr_t argument, uint32_t flip, uintptr_t *candidate);
extern bool swmd_real_guest_ready(uintptr_t image, uintptr_t address, bool late);   /* the runtime's check */

struct swmd_real_key { size_t count; const void *pointers[4]; };
struct swmd_real_entry { const struct swmd_real_key *key; const void *value; };
struct swmd_real_map { size_t count; struct swmd_real_entry entries[8]; };
extern struct swmd_real_map swmd_real_map;
extern struct swmd_real_key swmd_real_keys[8];
extern void (*swmd_real_after_miss)(void), (*swmd_real_in_completion)(void), (*swmd_real_class_after_miss)(void);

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

static unsigned prepare(void *ctx, unsigned i, uintptr_t *candidate)
{
    (void)ctx; (void)i;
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
static void class_admit(uint32_t flip)
{
    uintptr_t template = class_template();
    rec_descriptor = class_descriptor(); rec_argument = fix_plain();
    class_outcome = swmd_real_class_admit(image_of_fixture(), &provider, class_enroll, true, template,
                                          (uintptr_t)fix_plain(), flip, &class_candidate);
    mirror(rec_descriptor, rec_argument);                           /* withdrawn: none */
}
static void *class_admission_thread(void *unused) { (void)unused; class_admit(0); return NULL; }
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
        class_admit(0);
        assert(class_outcome == GR_OK && provider_answer() == (const void *)class_candidate);
        assert(unrealized(class_candidate));
        assert(fix_plain_array_class() == (const void *)class_candidate);
    } else if (!strcmp(name, "class-ordinary-first")) {
        const void *app = fix_plain_array_class();
        class_admit(0);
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
        class_admit(8);                                   /* class flags: a static specialization */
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
static uintptr_t cache_base(void)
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
    uintptr_t cache = cache_base(), args[64];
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

/* ---- each case in a fresh process ---- */

static int spawn(const char *self, const char *name, const char *data_path, char *out, size_t outsize)
{
    char e1[1100], e2[200];
    snprintf(e1, sizeof e1, "SWIFT_DEBUG_LIB_PRESPECIALIZED_PATH=%s", data_path ? data_path : "");
    snprintf(e2, sizeof e2, "SWMD_REAL_CASE=%s", name);
    char *env[] = {e1, e2, NULL};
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
                                        "class-owner-after-miss", "class-mutant"};
    for (unsigned i = 0; i < sizeof class_cases / sizeof *class_cases; i++) {
        int r = spawn(self, class_cases[i], info.dli_fname, out, sizeof out);
        if (r) { fprintf(stderr, "swmd_real: case %s failed (%d)\n%s", class_cases[i], r, out); return 1; }
        if (strcmp(out, class_native)) {
            fprintf(stderr, "swmd_real: %s behaviour differs\n%snative:\n%s", class_cases[i], out, class_native); return 1;
        }
    }
    printf("swmd_real class record (runtime admission: relocations, class check, Objective-C registration, Swift "
           "enrollment): admitted first, app first, owner held before its lookup and after a miss, mutant refused; "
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
