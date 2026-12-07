/* Admission while the app runs (src/swmd_admit.h, "late"): one canonical
 * object per key, checked against a model of Swift's generic metadata cache.
 *
 * The model keeps one entry per key, reserved by the first requester (its
 * allocating owner); only the owner consults the provider, the way the
 * cache runtime's metadata lookup does (Swift's own answer first, then the
 * guest map), and every other requester waits for the owner. Requests run on
 * real threads held at barriers, never timed sleeps; every pointer any
 * requester got is kept and must equal every later answer for its key.
 *
 * 1. Generic records: the app's object first (the candidate is withdrawn and
 *    never answered); admission first; the app's owner held before it
 *    consults the provider while admission publishes (the candidate wins);
 *    the owner held after a miss while admission publishes (the app's object
 *    wins); registration answering another object, incomplete or none.
 * 2. Witness and auxiliary records are not published late, nor what names
 *    them; ones published at launch are reused.
 * 3. Repeated passes over one graph: an object of an earlier map reused, a
 *    dependent newly admitted, a refused dependency, a duplicate key, a type
 *    that never becomes ready; a further pass changes no answer.
 * 4. Singleton readiness (src/swmd_ready.h): cache zero (not yet, or in
 *    progress), complete, another address, the wrong descriptor kinds, a
 *    resilient superclass, and a record whose arguments are not all ready.
 * 5. At first request (provider version 3): the model's owner calls the
 *    provider's miss hook after its map lookup missed, as the cache runtime
 *    does. Launch defers every generic object no witness names; a first
 *    request admits the key's object (one hook decision per key, every
 *    requester gets it); an argument that is another record's object; a
 *    dependency by relocation registered through the cache on the same thread
 *    (its own hook decides it); not ready at the first request: refused for
 *    good, and so is what names it; a cycle refused without waiting; witness
 *    arguments matched by conformance; many first requesters at once; an
 *    owner held inside its decision while others ask for the key and for a
 *    key that needs it. Foreign readiness observation (src/swmd_ready.h). */
#include "../../src/swmd_admit.h"
#include "../../src/swmd_ready.h"
#include <assert.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static hao_swmd_provider provider = {HAO_SWMD_PROVIDER_MAGIC, HAO_SWMD_PROVIDER_VERSION, sizeof(hao_swmd_provider), 0};

/* ---- the model of Swift's generic cache ---- */

typedef struct { pthread_mutex_t m; pthread_cond_t c; int arrived, open; } gate;
static void gate_init(gate *g) { pthread_mutex_init(&g->m, NULL); pthread_cond_init(&g->c, NULL); g->arrived = g->open = 0; }
static void gate_pass(gate *g)
{
    if (!g) return;
    pthread_mutex_lock(&g->m);
    g->arrived = 1; pthread_cond_broadcast(&g->c);
    while (!g->open) pthread_cond_wait(&g->c, &g->m);
    pthread_mutex_unlock(&g->m);
}
static void gate_wait_arrived(gate *g)
{
    pthread_mutex_lock(&g->m);
    while (!g->arrived) pthread_cond_wait(&g->c, &g->m);
    pthread_mutex_unlock(&g->m);
}
static void gate_open(gate *g) { pthread_mutex_lock(&g->m); g->open = 1; pthread_cond_broadcast(&g->c); pthread_mutex_unlock(&g->m); }

#define SLOTS 32
static struct { uintptr_t descriptor, argument; const void *value; int state; } slots[SLOTS];
static unsigned nslots, waiters;
static pthread_mutex_t cache_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t cache_changed = PTHREAD_COND_INITIALIZER;
static gate *hold_before_lookup, *hold_after_lookup;   /* the next owner stops here */
static int ordinary[SLOTS];                            /* objects the app's own construction makes */

/* Every answer any requester got, per key. */
static struct { uintptr_t descriptor, argument; const void *value; } seen[256];
static unsigned nseen;
static void note(uintptr_t d, uintptr_t a, const void *v)
{
    pthread_mutex_lock(&cache_lock);
    for (unsigned i = 0; i < nseen; i++)
        if (seen[i].descriptor == d && seen[i].argument == a) assert(seen[i].value == v);
    seen[nseen++] = (typeof(seen[0])){d, a, v};
    pthread_mutex_unlock(&cache_lock);
}

static void cache_reset(void)
{
    memset(slots, 0, sizeof slots); nslots = waiters = nseen = 0;
    hold_before_lookup = hold_after_lookup = NULL;
    __atomic_store_n(&provider.head, NULL, __ATOMIC_RELEASE);
}

/* swift_getGenericMetadata over the model. */
static const void *swift_get(uintptr_t descriptor, uintptr_t argument)
{
    pthread_mutex_lock(&cache_lock);
    unsigned i = 0;
    for (; i < nslots && (slots[i].descriptor != descriptor || slots[i].argument != argument); i++) {}
    if (i < nslots) {
        while (slots[i].state == 1) {
            waiters++; pthread_cond_broadcast(&cache_changed);
            pthread_cond_wait(&cache_changed, &cache_lock);
            waiters--;
        }
        const void *v = slots[i].value;
        pthread_mutex_unlock(&cache_lock);
        note(descriptor, argument, v);
        return v;
    }
    assert(nslots < SLOTS);
    slots[i] = (typeof(slots[0])){descriptor, argument, NULL, 1}; nslots++;
    gate *before = hold_before_lookup, *after = hold_after_lookup;
    hold_before_lookup = hold_after_lookup = NULL;
    pthread_mutex_unlock(&cache_lock);
    gate_pass(before);
    /* The owner: the original answer (none here), then the guest map. */
    const void *found = hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, descriptor, 0, &argument);
    if (!found) {
        const void *const words[1] = {(const void *)argument};
        found = hao_swmd_provider_miss(&provider, (const void *)descriptor, words);
    }
    gate_pass(after);
    const void *v = found ? found : &ordinary[i];
    pthread_mutex_lock(&cache_lock);
    slots[i].value = v; slots[i].state = 2;
    pthread_cond_broadcast(&cache_changed);
    pthread_mutex_unlock(&cache_lock);
    note(descriptor, argument, v);
    return v;
}
static void wait_for_waiter(void)
{
    pthread_mutex_lock(&cache_lock);
    while (!waiters) pthread_cond_wait(&cache_changed, &cache_lock);
    pthread_mutex_unlock(&cache_lock);
}

/* ---- graphs ---- */

#define MAX 12
enum { REGISTER, ANSWER_OTHER, ANSWER_INCOMPLETE, ANSWER_NONE };
typedef struct {
    unsigned n;
    unsigned family[MAX];
    int names[MAX];          /* the object it names by key (-1: none) */
    int alias[MAX];          /* shares this object's key (-1: own key) */
    unsigned refuse[MAX];    /* prepare refuses with this reason (0: no) */
    unsigned answer[MAX];    /* how registration answers */
} graph;

static const graph *g;
static hao_swmd_graph_object objects[MAX];
static hao_swmd_graph_ref keys[2 * MAX];
static uintptr_t words[2 * MAX], requests[2 * MAX], constructor[MAX], values[MAX];
static int storage[3][MAX], elsewhere;                 /* one storage per pass: a reused object keeps its pass */
static unsigned pass;
static uint8_t ready[MAX], why[MAX], guest_keys[MAX];

static unsigned key_of(unsigned i) { return g->alias[i] >= 0 ? (unsigned)g->alias[i] : i; }
static unsigned prepare(void *ctx, unsigned i, uintptr_t *candidate)
{
    (void)ctx;
    if (g->refuse[i]) return g->refuse[i];
    *candidate = (uintptr_t)&storage[pass][i];
    return GR_OK;
}
static unsigned shape(void *ctx, unsigned i, const uintptr_t *request) { (void)ctx; (void)i; (void)request; return GR_OK; }
static const void *enroll(void *ctx, unsigned i, uintptr_t c, const uintptr_t *request, uintptr_t *state)
{
    (void)ctx;
    *state = 0;
    switch (g->answer[i]) {
    case ANSWER_OTHER: return &elsewhere;
    case ANSWER_INCOMPLETE: *state = 1; return &elsewhere;
    case ANSWER_NONE: return NULL;
    default: return swift_get(c, request[0]);
    }
}
static int by_constructor(const void *l, const void *r)
{
    const hao_swmd_provider_entry *a = l, *b = r;
    return a->constructor < b->constructor ? -1 : a->constructor > b->constructor;
}

/* One admission pass of graph G (late or at launch) on the live provider. */
static bool admit(const graph *G, bool late, unsigned *registered)
{
    g = G;
    unsigned n = G->n;
    memset(objects, 0, sizeof objects); memset(keys, 0, sizeof keys);
    memset(words, 0, sizeof words); memset(requests, 0, sizeof requests); memset(values, 0, sizeof values);
    memset(ready, 0, sizeof ready); memset(why, 0, sizeof why); memset(guest_keys, 0, sizeof guest_keys);
    for (unsigned i = 0; i < n; i++) {
        unsigned k = key_of(i);
        constructor[i] = 0x1000 + 16 * k;
        objects[i] = (hao_swmd_graph_object){.family = G->family[i], .key_start = 2 * i, .key_count = 2,
                                             .types = G->family[i] == HAO_SWMD_GENERIC ? 1 : 0};
        keys[2 * i] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST};
        keys[2 * i + 1] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_SCALAR, .offset = 7};
        words[2 * i + 1] = 7 + k;
        if (G->names[i] >= 0) {
            unsigned d = (unsigned)G->names[i];
            keys[2 * i + 1] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_OBJECT, .index = d};
            /* Its key names the object the dependency answers (an earlier pass's when reused). */
            const void *answer = hao_swmd_provider_find(&provider, G->family[d], 0x1000 + 16 * key_of(d), 1,
                                                        (uintptr_t[]){7 + key_of(d)});
            words[2 * i + 1] = answer ? (uintptr_t)answer : (uintptr_t)&storage[pass][d];
        }
        requests[2 * i + 1] = words[2 * i + 1];
    }
    static hao_swmd_graph_view view;
    view = (hao_swmd_graph_view){.objects = objects, .keys = keys};
    hao_swmd_provider_entry *entries = calloc(n, sizeof *entries);
    for (unsigned i = 0; i < n; i++)
        entries[i] = (hao_swmd_provider_entry){constructor[i], &words[2 * i + 1], NULL, G->family[i], 1, objects[i].types, i + 1};
    qsort(entries, n, sizeof *entries, by_constructor);
    static hao_swmd_provider_entry *by_object[MAX];
    static unsigned object_of[MAX];
    for (unsigned k = 0; k < n; k++) {
        object_of[k] = entries[k].reserved - 1;
        by_object[object_of[k]] = &entries[k];
        entries[k].reserved = 0;
    }
    hao_swmd_admission a = {.view = &view, .n = n, .provider = &provider, .map = calloc(1, sizeof(hao_swmd_provider_map)),
                            .entries = entries, .by_object = by_object, .object_of = object_of, .values = values,
                            .requests = requests, .ready = ready, .why = why, .guest_keys = guest_keys, .late = late,
                            .prepare = prepare, .shape = shape, .enroll = enroll};
    unsigned adopted;
    bool published;
    assert(hao_swmd_admit(&a, registered, &adopted, &published));
    return published;
}

/* What the provider answers for object I's key now. */
static const void *answer(unsigned i)
{
    unsigned k = key_of(i);
    return hao_swmd_provider_find(&provider, g->family[i], 0x1000 + 16 * k, 1, &words[2 * i + 1]);
}

/* ---- 1: generic identity ---- */

static const graph one_generic = {.n = 1, .family = {HAO_SWMD_GENERIC}, .names = {-1}, .alias = {-1}};
static const graph one_answering[3] = {
    {.n = 1, .family = {HAO_SWMD_GENERIC}, .names = {-1}, .alias = {-1}, .answer = {ANSWER_OTHER}},
    {.n = 1, .family = {HAO_SWMD_GENERIC}, .names = {-1}, .alias = {-1}, .answer = {ANSWER_INCOMPLETE}},
    {.n = 1, .family = {HAO_SWMD_GENERIC}, .names = {-1}, .alias = {-1}, .answer = {ANSWER_NONE}},
};
#define KEY0 0x1000, 7

static void *late_pass(void *G)
{
    unsigned registered;
    admit(G, true, &registered);
    return NULL;
}
static void *app_request(void *unused) { (void)unused; return (void *)swift_get(KEY0); }

static void generic_identity(void)
{
    /* The app's object first: registration answers it, the candidate is
     * withdrawn, and nothing ever answers the candidate. */
    cache_reset(); pass = 0;
    const void *app = swift_get(KEY0);
    unsigned registered;
    admit(&one_generic, true, &registered);
    assert(registered == 0 && ready[0] == 2 && why[0] == GR_SWIFT && !answer(0));
    assert(swift_get(KEY0) == app && app != &storage[0][0]);

    /* Admission first: the candidate becomes the canonical object. */
    cache_reset(); pass = 0;
    admit(&one_generic, true, &registered);
    assert(registered == 1 && ready[0] == 1 && answer(0) == &storage[0][0]);
    assert(swift_get(KEY0) == &storage[0][0]);

    /* The app's owner reserved the key and is held before it consults the
     * provider; admission publishes and waits in registration; released, the
     * owner finds the candidate: one object for everyone. */
    cache_reset(); pass = 0;
    gate before; gate_init(&before); hold_before_lookup = &before;
    pthread_t app_thread, admission;
    pthread_create(&app_thread, NULL, app_request, NULL);
    gate_wait_arrived(&before);
    pthread_create(&admission, NULL, late_pass, (void *)&one_generic);
    wait_for_waiter();                        /* registration waits on the app's entry */
    assert(answer(0) == &storage[0][0]);      /* published, value set */
    gate_open(&before);
    void *got;
    pthread_join(app_thread, &got); pthread_join(admission, NULL);
    assert(got == &storage[0][0] && ready[0] == 1 && swift_get(KEY0) == got);

    /* The owner consulted the provider (a miss) and is held while admission
     * publishes: the app's object wins registration; the candidate, set
     * meanwhile, is withdrawn and no requester ever got it. */
    cache_reset(); pass = 0;
    gate after; gate_init(&after); hold_after_lookup = &after;
    pthread_create(&app_thread, NULL, app_request, NULL);
    gate_wait_arrived(&after);
    pthread_create(&admission, NULL, late_pass, (void *)&one_generic);
    wait_for_waiter();
    gate_open(&after);
    pthread_join(app_thread, &got); pthread_join(admission, NULL);
    assert(got != &storage[0][0] && ready[0] == 2 && why[0] == GR_SWIFT && !answer(0));
    assert(swift_get(KEY0) == got);
    for (unsigned i = 0; i < nseen; i++) assert(seen[i].value != &storage[0][0]);

    /* Registration answering another object, incomplete or none: withdrawn;
     * the app later gets its own object, never the candidate. */
    for (unsigned c = 0; c < 3; c++) {
        cache_reset(); pass = 0;
        admit(&one_answering[c], true, &registered);
        assert(registered == 0 && ready[0] == 2 && why[0] == GR_SWIFT && !answer(0));
        const void *own = swift_get(KEY0);
        assert(own != &storage[0][0] && swift_get(KEY0) == own);
    }
}

/* ---- 2: witness and auxiliary records ---- */

enum { W, X, AUX, Y, G0 };
static const graph mixed = {
    .n = 5,
    .family = {[W] = HAO_SWMD_WITNESS, [X] = HAO_SWMD_GENERIC, [AUX] = HAO_SWMD_AUXILIARY, [Y] = HAO_SWMD_GENERIC,
               [G0] = HAO_SWMD_GENERIC},
    .names = {[W] = -1, [X] = W, [AUX] = -1, [Y] = AUX, [G0] = -1},
    .alias = {-1, -1, -1, -1, -1},
};

static void witness_and_auxiliary(void)
{
    cache_reset(); pass = 0;
    unsigned registered;
    admit(&mixed, true, &registered);
    /* Late: the witness and auxiliary objects are refused and never answer,
     * what names them is never tried, the independent generic object registers. */
    assert(ready[W] == 2 && why[W] == GR_LATE && !answer(W));
    assert(ready[AUX] == 2 && why[AUX] == GR_LATE && !answer(AUX));
    assert(ready[X] == 0 && ready[Y] == 0 && !answer(X) && !answer(Y));
    assert(ready[G0] == 1 && answer(G0) == &storage[0][G0] && registered == 1);

    /* Published at launch (before any app code), they are reused later. */
    cache_reset(); pass = 0;
    admit(&mixed, false, &registered);
    assert(registered == 5 && answer(W) == &storage[0][W] && answer(AUX) == &storage[0][AUX]);
    pass = 1;
    bool published = admit(&mixed, true, &registered);
    assert(!published && registered == 5);
    for (unsigned i = 0; i < mixed.n; i++) assert(ready[i] == 1 && answer(i) == &storage[0][i]);
}

/* ---- 3: repeated passes ---- */

enum { RA, RB, RC, RD, RE, RE2, RF };
static graph repeat = {
    .n = 7,
    .family = {HAO_SWMD_GENERIC, HAO_SWMD_GENERIC, HAO_SWMD_GENERIC, HAO_SWMD_GENERIC, HAO_SWMD_GENERIC,
               HAO_SWMD_GENERIC, HAO_SWMD_GENERIC},
    .names = {[RA] = -1, [RB] = RA, [RC] = RD, [RD] = -1, [RE] = -1, [RE2] = -1, [RF] = -1},
    .alias = {[RA] = -1, [RB] = -1, [RC] = -1, [RD] = -1, [RE] = -1, [RE2] = RE, [RF] = -1},
    .refuse = {[RF] = GR_GUEST_TYPE},
    .answer = {[RD] = ANSWER_OTHER},
};
static const graph only_a = {.n = 1, .family = {HAO_SWMD_GENERIC}, .names = {-1}, .alias = {-1}};

static void repeated_passes(void)
{
    cache_reset();
    unsigned registered;
    /* Launch: A alone. */
    pass = 0;
    admit(&only_a, false, &registered);
    const void *a = answer(0);
    assert(registered == 1 && a == &storage[0][0]);

    /* Pass 1: A reused (its object, not this pass's storage); B, which names
     * A, newly admitted with A's object in its key; D refused by
     * registration and C, naming D, refused with it (never set); E admitted and E2, the same
     * key, a duplicate answering E's object; F never ready. */
    pass = 1;
    admit(&repeat, true, &registered);
    assert(ready[RA] == 1 && answer(RA) == a && values[RA] == (uintptr_t)a);
    assert(ready[RB] == 1 && answer(RB) == &storage[1][RB] && words[2 * RB + 1] == (uintptr_t)a);
    assert(ready[RD] == 2 && why[RD] == GR_SWIFT && !answer(RD));
    assert(ready[RC] == 2 && why[RC] == GR_DEPENDENCY && !answer(RC));
    assert(ready[RE] == 1 && answer(RE) == &storage[1][RE]);
    assert(ready[RE2] == 2 && why[RE2] == GR_DUPLICATE && answer(RE2) == &storage[1][RE]);
    assert(ready[RF] == 2 && why[RF] == GR_GUEST_TYPE && !answer(RF));
    const void *b = answer(RB), *e = answer(RE);

    /* Pass 2: F still not ready; D, which the app built meanwhile, loses
     * registration again; every earlier answer is unchanged and Swift's
     * objects equal the provider's. */
    pass = 2;
    repeat.answer[RD] = REGISTER;              /* D: the app built it meanwhile */
    swift_get(0x1000 + 16 * RD, 7 + RD);
    admit(&repeat, true, &registered);
    assert(answer(RA) == a && answer(RB) == b && answer(RE) == e && answer(RE2) == e);
    assert(!answer(RD) && !answer(RC) && !answer(RF) && why[RF] == GR_GUEST_TYPE && why[RD] == GR_SWIFT);
    assert(swift_get(0x1000, 7) == a && swift_get(0x1000 + 16 * RB, (uintptr_t)a) == b);
    repeat.answer[RD] = ANSWER_OTHER;
}

/* ---- 4: singleton readiness ---- */

static bool everything_readable(void *ctx, uintptr_t address, size_t length) { (void)ctx; (void)address; (void)length; return true; }

typedef struct {
    uintptr_t cache[2];
    uint32_t descriptor[16];
    uintptr_t metadata[10];
} singleton;
static void make_value(singleton *s, unsigned kind, uint32_t init)
{
    memset(s, 0, sizeof *s);
    s->metadata[0] = 0x200; s->metadata[1] = (uintptr_t)s->descriptor;
    s->descriptor[0] = kind | (init << 16);
    uintptr_t at = (uintptr_t)s->descriptor + 28;
    *(int32_t *)at = (int32_t)((intptr_t)s->cache - (intptr_t)at);
    *(int32_t *)(at + 4) = (int32_t)((intptr_t)s->metadata - (intptr_t)(at + 4));
}
static void make_class(singleton *s, uint32_t flags)
{
    memset(s, 0, sizeof *s);
    s->metadata[0] = 0x100000; s->metadata[4] = 0x1000 | 2; s->metadata[8] = (uintptr_t)s->descriptor;
    s->descriptor[0] = 16 | (1u << 16) | flags;
    uintptr_t at = (uintptr_t)s->descriptor + 44;
    *(int32_t *)at = (int32_t)((intptr_t)s->cache - (intptr_t)at);
    *(int32_t *)(at + 4) = (int32_t)((intptr_t)s->metadata - (intptr_t)(at + 4));
}
static bool ready_now(singleton *s) { return hao_swmd_singleton_complete((uintptr_t)s->metadata, everything_readable, NULL); }

static void singleton_readiness(void)
{
    static singleton s, other;
    make_value(&s, 17, 1);
    assert(!ready_now(&s));                                     /* zero: not yet, or in progress */
    __atomic_store_n(&s.cache[0], (uintptr_t)s.metadata, __ATOMIC_RELEASE);
    assert(ready_now(&s));                                      /* complete */
    s.cache[0] = (uintptr_t)other.metadata;
    assert(!ready_now(&s));                                     /* another object */
    make_value(&s, 18, 1); s.cache[0] = (uintptr_t)s.metadata;
    assert(ready_now(&s));                                      /* enum */
    make_value(&s, 17, 0); s.cache[0] = (uintptr_t)s.metadata;
    assert(!ready_now(&s));                                     /* no singleton initialization */
    make_value(&s, 17, 2); s.cache[0] = (uintptr_t)s.metadata;
    assert(!ready_now(&s));                                     /* foreign initialization */
    make_value(&s, 17 | 0x80, 1); s.cache[0] = (uintptr_t)s.metadata;
    assert(!ready_now(&s));                                     /* generic */
    make_value(&s, 17, 1); s.cache[0] = (uintptr_t)s.metadata;
    *(int32_t *)((uintptr_t)s.descriptor + 32) += 8;            /* incomplete metadata names another object */
    assert(!ready_now(&s));
    make_class(&s, 0); s.cache[0] = (uintptr_t)s.metadata;
    assert(ready_now(&s));                                      /* class */
    s.cache[0] = 0;
    assert(!ready_now(&s));
    make_class(&s, 1u << 29); s.cache[0] = (uintptr_t)s.metadata;
    assert(!ready_now(&s));                                     /* resilient superclass: unsupported */
    s.metadata[4] = 0x1000;
    make_class(&s, 0); s.metadata[4] = 0x1000; s.cache[0] = (uintptr_t)s.metadata;
    assert(!ready_now(&s));                                     /* not a Swift class */
    assert(!hao_swmd_singleton_complete(0, everything_readable, NULL));
}

/* A record whose arguments are not all ready: refused, then admitted once
 * the last one completes, through the same admission. */
static singleton arg1, arg2;
static unsigned prepare_ready(void *ctx, unsigned i, uintptr_t *candidate)
{
    (void)ctx;
    if (!ready_now(&arg1) || !ready_now(&arg2)) return GR_GUEST_TYPE;
    *candidate = (uintptr_t)&storage[pass][i];
    return GR_OK;
}
static void transitive_readiness(void)
{
    make_value(&arg1, 17, 1); make_value(&arg2, 18, 1);
    arg1.cache[0] = (uintptr_t)arg1.metadata;                  /* one complete, one not */
    cache_reset(); pass = 0;
    graph two = one_generic;
    g = &two;
    unsigned registered;
    /* admit() uses prepare(); swap in the readiness check for this graph. */
    two.refuse[0] = prepare_ready(NULL, 0, &(uintptr_t){0});
    admit(&two, true, &registered);
    assert(ready[0] == 2 && why[0] == GR_GUEST_TYPE && !answer(0));
    __atomic_store_n(&arg2.cache[0], (uintptr_t)arg2.metadata, __ATOMIC_RELEASE);
    two.refuse[0] = prepare_ready(NULL, 0, &(uintptr_t){0});
    pass = 1;
    admit(&two, true, &registered);
    assert(ready[0] == 1 && answer(0) == &storage[1][0] && swift_get(KEY0) == &storage[1][0]);
}

/* ---- 5: at first request ---- */

/* FG8B and FG12B: FG8's and FG12's constructor and type argument, another
 * conformance (records sharing the type index). */
enum { FW, FG1, FG2, FG3, FG4, FG5, FG6, FG7, FC1, FC2, FG8, FG8B, FG12, FG12B, FG9, FG10, FG11, FN };
static hao_swmd_graph_object fobjects[FN];
static hao_swmd_graph_ref fkeys[3 * FN];
static hao_swmd_graph_relocation freloc[FN];
static uintptr_t frequests[3 * FN], fvalues[FN];
static int fstorage[FN];
static uint8_t fready[FN], fwhy[FN], fguest[FN];
static bool fnot_ready[FN];
static gate *fhold[FN];
static unsigned fprepared[FN], fhook_calls;
static const uintptr_t wt_a[1] = {0x5000}, wt_b[1] = {0x5000}, wt_other[1] = {0x5001}, wt_third[1] = {0x5002};
static hao_swmd_admission fa;
static hao_swmd_graph_view fview;

static uintptr_t fconstructor(unsigned i) { return 0x1000 + 16 * i; }
static uintptr_t fresolve(const hao_swmd_graph_ref *r)
{
    if (r->kind == HAO_SWMD_REF_OBJECT) return __atomic_load_n(&fready[r->index], __ATOMIC_ACQUIRE) == HAO_SWMD_ACCEPTED ?
                                                   fvalues[r->index] : 0;
    return r->offset;
}
static unsigned fprepare(void *ctx, unsigned i, uintptr_t *candidate)
{
    (void)ctx;
    gate_pass(fhold[i]);
    fprepared[i]++;
    if (fnot_ready[i]) return GR_GUEST_TYPE;
    for (unsigned j = 1; j < fobjects[i].key_count; j++)
        if (!(frequests[fobjects[i].key_start + j] = fresolve(&fkeys[fobjects[i].key_start + j]))) return GR_KEY;
    for (unsigned j = 0; j < fobjects[i].relocation_count; j++)
        if (!fresolve(&freloc[fobjects[i].relocation_start + j].reference)) return GR_RELOCATION;
    *candidate = (uintptr_t)&fstorage[i];
    return GR_OK;
}
static bool frequest(void *ctx, unsigned i, uintptr_t *key)
{
    (void)ctx;
    for (unsigned j = 0; j < fobjects[i].key_count; j++)
        if (!(key[j] = fresolve(&fkeys[fobjects[i].key_start + j]))) return false;
    return true;
}
static bool fnormalize(void *ctx, uintptr_t address, hao_swmd_graph_ref *out)
{
    (void)ctx;
    *out = (hao_swmd_graph_ref){0};
    if (address >= (uintptr_t)fstorage && address < (uintptr_t)(fstorage + FN)) {
        unsigned i = (unsigned)((int *)address - fstorage);
        if (__atomic_load_n(&fready[i], __ATOMIC_ACQUIRE) != HAO_SWMD_ACCEPTED || fvalues[i] != address) return false;
        out->kind = HAO_SWMD_REF_OBJECT; out->index = i; return true;
    }
    if (address >= 0x1000 && address < 0x4000) { out->kind = HAO_SWMD_REF_GUEST; out->offset = address; return true; }
    return false;
}
static const void *fenroll(void *ctx, unsigned i, uintptr_t c, const uintptr_t *request, uintptr_t *state)
{
    (void)ctx; (void)i;
    *state = 0;
    return swift_get(c, request[0]);
}
static const void *fhook(const void *descriptor, const void *const *arguments)
{
    __atomic_fetch_add(&fhook_calls, 1, __ATOMIC_RELAXED);
    bool decided;
    return hao_swmd_admit_request(&fa, (uintptr_t)descriptor, arguments, &decided);
}
/* Object I: key (constructor, ARG) where ARG is a type (0x3000 + I) or the
 * object NAMED; RELOCATES: another object it names by relocation. */
static void fobject(unsigned i, unsigned family, int named, int relocates)
{
    fobjects[i] = (hao_swmd_graph_object){.family = family, .key_start = 3 * i, .key_count = 2,
                                          .types = family == HAO_SWMD_GENERIC ? 1 : 0, .relocation_start = i};
    fkeys[3 * i] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST, .offset = fconstructor(i)};
    fkeys[3 * i + 1] = named >= 0 ? (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_OBJECT, .index = (uint32_t)named}
                                  : (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST, .offset = 0x3000 + i};
    if (relocates >= 0) {
        fobjects[i].relocation_count = 1;
        freloc[i] = (hao_swmd_graph_relocation){0, {.kind = HAO_SWMD_REF_OBJECT, .index = (uint32_t)relocates}};
    }
}
static const void *first_get(unsigned i) { return swift_get(fconstructor(i), fresolve(&fkeys[3 * i + 1])); }
static void *first_get_thread(void *i) { return (void *)first_get((unsigned)(uintptr_t)i); }
static gate start_line;
static void *admit_same12(void *arguments)
{
    bool decided;
    return (void *)hao_swmd_admit_request(&fa, fconstructor(FG12), arguments, &decided);
}
static void *first_get_together(void *i) { gate_pass(&start_line); return (void *)first_get((unsigned)(uintptr_t)i); }

static void first_requests(void)
{
    cache_reset();
    memset(fready, 0, sizeof fready); memset(fwhy, 0, sizeof fwhy); memset(fvalues, 0, sizeof fvalues);
    for (unsigned i = 0; i < FN; i++) fobject(i, HAO_SWMD_GENERIC, -1, -1);
    fobject(FW, HAO_SWMD_WITNESS, FG1, -1);
    fobject(FG3, HAO_SWMD_GENERIC, FG2, -1);
    fobject(FG4, HAO_SWMD_GENERIC, -1, FG5);
    fobject(FG7, HAO_SWMD_GENERIC, -1, FG6);
    fobject(FC1, HAO_SWMD_GENERIC, -1, FC2);
    fobject(FC2, HAO_SWMD_GENERIC, -1, FC1);
    fobject(FG11, HAO_SWMD_GENERIC, -1, FG10);
    /* (type, witness table): FG8 and FG12 conformance 0x5000, FG8B and FG12B 0x5001. */
    static const unsigned witnessed[4][2] = {{FG8, FG8}, {FG8B, FG8}, {FG12, FG12}, {FG12B, FG12}};
    for (unsigned k = 0; k < 4; k++) {
        unsigned i = witnessed[k][0], like = witnessed[k][1];
        fobjects[i].key_count = 3;
        fkeys[3 * i] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST, .offset = fconstructor(like)};
        fkeys[3 * i + 1] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST, .offset = 0x3000 + like};
        fkeys[3 * i + 2] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST, .offset = (uintptr_t)(i == like ? wt_a : wt_other)};
    }
    fview = (hao_swmd_graph_view){.objects = fobjects, .keys = fkeys, .relocations = freloc};
    hao_swmd_provider_entry *entries = calloc(FN, sizeof *entries);
    static hao_swmd_provider_entry *by_object[FN];
    static unsigned object_of[FN];
    static uintptr_t words[3 * FN];
    for (unsigned i = 0; i < FN; i++) {               /* constructors never descend with the index: already sorted */
        words[3 * i + 1] = fresolve(&fkeys[3 * i + 1]);
        entries[i] = (hao_swmd_provider_entry){fkeys[3 * i].offset, &words[3 * i + 1], NULL, fobjects[i].family, 1,
                                               fobjects[i].types, 0};
        by_object[i] = &entries[i]; object_of[i] = i;
    }
    fa = (hao_swmd_admission){.view = &fview, .n = FN, .provider = &provider, .map = calloc(1, sizeof(hao_swmd_provider_map)),
                              .entries = entries, .by_object = by_object, .object_of = object_of, .values = fvalues,
                              .requests = frequests, .ready = fready, .why = fwhy, .guest_keys = fguest,
                              .prepare = fprepare, .shape = shape, .enroll = fenroll,
                              .request = frequest, .normalize = fnormalize};
    /* Launch: only the witness and what it names; every other generic object deferred. */
    assert(hao_swmd_admit_defer(&fa) == FN - 2);
    unsigned registered, adopted;
    bool published;
    assert(hao_swmd_admit(&fa, &registered, &adopted, &published) && published && registered == 2);
    assert(fready[FW] == HAO_SWMD_ACCEPTED && fready[FG1] == HAO_SWMD_ACCEPTED && fprepared[FG2] == 0);
    for (unsigned i = FG2; i < FN; i++) assert(fready[i] == HAO_SWMD_DEFERRED && fwhy[i] == GR_DEFERRED);
    fa.late = true;
    __atomic_store_n(&provider.miss, fhook, __ATOMIC_RELEASE);
    for (unsigned i = 0; i < FN; i++) fprepared[i] = 0;

    /* A first request: its owner's hook admits the object; later requests hit. */
    const void *g2 = first_get(FG2);
    assert(g2 == &fstorage[FG2] && fready[FG2] == HAO_SWMD_ACCEPTED && first_get(FG2) == g2 && fprepared[FG2] == 1);
    /* An argument that is another record's object. */
    assert(first_get(FG3) == &fstorage[FG3]);
    /* A dependency by relocation: registered through the cache first, on this thread. */
    assert(first_get(FG4) == &fstorage[FG4] && fready[FG5] == HAO_SWMD_ACCEPTED && first_get(FG5) == &fstorage[FG5]);
    /* Not ready at its first request: refused for good (Swift's own object),
     * and so is what names it, even once the argument is ready. */
    fnot_ready[FG6] = true;
    const void *own6 = first_get(FG6);
    assert(own6 != &fstorage[FG6] && fready[FG6] == HAO_SWMD_REFUSED && fwhy[FG6] == GR_GUEST_TYPE);
    fnot_ready[FG6] = false;
    bool decided;
    const void *const again[1] = {(const void *)(0x3000 + FG6)};
    assert(!hao_swmd_admit_request(&fa, fconstructor(FG6), again, &decided) && !decided && first_get(FG6) == own6);
    const void *own7 = first_get(FG7);
    assert(own7 != &fstorage[FG7] && fready[FG7] == HAO_SWMD_REFUSED && fwhy[FG7] == GR_DEPENDENCY);
    /* A cycle: refused, nothing waits. */
    assert(first_get(FC1) != &fstorage[FC1] && fready[FC1] == HAO_SWMD_REFUSED && fready[FC2] == HAO_SWMD_REFUSED);
    /* Witness arguments: another conformance is another key. Before FG8 is
     * decided, a request with FG8B's conformance leaves FG8 undecided and gets
     * FG8B; another table of FG8's conformance is FG8's key. */
    const void *const other[2] = {(const void *)(0x3000 + FG8), wt_other}, *const same[2] = {(const void *)(0x3000 + FG8), wt_b},
                      *const third[2] = {(const void *)(0x3000 + FG8), wt_third};
    assert(hao_swmd_admit_request(&fa, fconstructor(FG8), other, &decided) == &fstorage[FG8B] && decided);
    assert(fready[FG8] == HAO_SWMD_DEFERRED && fready[FG8B] == HAO_SWMD_ACCEPTED);
    assert(hao_swmd_admit_request(&fa, fconstructor(FG8), same, &decided) == &fstorage[FG8] && decided);
    /* Accepted records answer only their complete key: a third conformance
     * gets nothing (Swift builds it), and each accepted key keeps its record. */
    assert(!hao_swmd_admit_request(&fa, fconstructor(FG8), third, &decided) && !decided);
    assert(fready[FG8] == HAO_SWMD_ACCEPTED && fready[FG8B] == HAO_SWMD_ACCEPTED);
    assert(hao_swmd_admit_request(&fa, fconstructor(FG8), same, &decided) == &fstorage[FG8] && !decided);
    assert(hao_swmd_admit_request(&fa, fconstructor(FG8), other, &decided) == &fstorage[FG8B] && !decided);
    /* Distinct conformances while one key's owner is deciding (held in
     * prepare): another conformance's request neither waits for it nor gets
     * its object; the other record answers its own key. */
    const void *const same12[2] = {(const void *)(0x3000 + FG12), wt_b},
                      *const other12[2] = {(const void *)(0x3000 + FG12), wt_other},
                      *const third12[2] = {(const void *)(0x3000 + FG12), wt_third};
    gate held12; gate_init(&held12); fhold[FG12] = &held12;
    pthread_t owner12;
    pthread_create(&owner12, NULL, admit_same12, (void *)same12);
    gate_wait_arrived(&held12);
    assert(fready[FG12] == HAO_SWMD_DECIDING);
    assert(!hao_swmd_admit_request(&fa, fconstructor(FG12), third12, &decided) && !decided);
    assert(fready[FG12] == HAO_SWMD_DECIDING && fready[FG12B] == HAO_SWMD_DEFERRED);
    assert(hao_swmd_admit_request(&fa, fconstructor(FG12), other12, &decided) == &fstorage[FG12B] && decided);
    gate_open(&held12);
    void *got12;
    pthread_join(owner12, &got12);
    fhold[FG12] = NULL;
    assert(got12 == &fstorage[FG12] && fready[FG12] == HAO_SWMD_ACCEPTED && fprepared[FG12] == 1);
    assert(!hao_swmd_admit_request(&fa, fconstructor(FG12), third12, &decided) && !decided);
    /* Many first requesters at once: one decision, one object. */
    pthread_t t[8];
    gate_init(&start_line);
    unsigned calls = fhook_calls;
    for (unsigned k = 0; k < 8; k++) pthread_create(&t[k], NULL, first_get_together, (void *)(uintptr_t)FG9);
    gate_open(&start_line);
    for (unsigned k = 0; k < 8; k++) { void *got; pthread_join(t[k], &got); assert(got == &fstorage[FG9]); }
    assert(fhook_calls == calls + 1 && fprepared[FG9] == 1);
    /* An owner held inside its decision (prepare): requesters of the key wait
     * for it; a request whose record needs that object by relocation waits
     * in registration and gets the same decision. */
    gate held; gate_init(&held); fhold[FG10] = &held;
    pthread_t owner, waiter, dependent;
    pthread_create(&owner, NULL, first_get_thread, (void *)(uintptr_t)FG10);
    gate_wait_arrived(&held);
    assert(fready[FG10] == HAO_SWMD_DECIDING);
    pthread_create(&waiter, NULL, first_get_thread, (void *)(uintptr_t)FG10);
    pthread_create(&dependent, NULL, first_get_thread, (void *)(uintptr_t)FG11);
    wait_for_waiter();
    gate_open(&held);
    void *a10, *b10, *g11;
    pthread_join(owner, &a10); pthread_join(waiter, &b10); pthread_join(dependent, &g11);
    assert(a10 == &fstorage[FG10] && b10 == a10 && g11 == &fstorage[FG11] && fprepared[FG10] == 1);
    __atomic_store_n(&provider.miss, NULL, __ATOMIC_RELEASE);
    provider.head = NULL;
}

/* Foreign copies (src/swmd_ready.h): structure, and the observed answers of
 * the app's own uniquing. */
static void foreign_readiness(void)
{
    static uint32_t descriptor[4];
    static uintptr_t mine[4], theirs[4], late[4], wrong[4];
    descriptor[0] = 17 | (2u << 16);
    mine[0] = theirs[0] = late[0] = 0x200; mine[1] = theirs[1] = late[1] = (uintptr_t)descriptor;
    wrong[0] = 0x200; wrong[1] = (uintptr_t)(descriptor + 2);  /* a descriptor without foreign initialization */
    descriptor[2] = 17 | (1u << 16);
    assert(hao_swmd_foreign_type((uintptr_t)mine, everything_readable, NULL));
    assert(!hao_swmd_foreign_type((uintptr_t)wrong, everything_readable, NULL));
    uintptr_t lo = (uintptr_t)mine < (uintptr_t)late ? (uintptr_t)mine : (uintptr_t)late;
    hao_swmd_foreign_track(lo < (uintptr_t)theirs ? lo : (uintptr_t)theirs, UINTPTR_MAX);
    assert(!hao_swmd_foreign_canonical((uintptr_t)mine));        /* not yet uniqued */
    hao_swmd_foreign_note((uintptr_t)mine, (uintptr_t)mine, 1);  /* this copy, incomplete: not final */
    assert(!hao_swmd_foreign_canonical((uintptr_t)mine));
    hao_swmd_foreign_note((uintptr_t)mine, (uintptr_t)mine, 0);
    assert(hao_swmd_foreign_canonical((uintptr_t)mine));
    hao_swmd_foreign_note((uintptr_t)late, (uintptr_t)theirs, 0); /* another copy won */
    assert(!hao_swmd_foreign_canonical((uintptr_t)late));
    hao_swmd_foreign_note((uintptr_t)late, (uintptr_t)late, 0);   /* the first final answer stays */
    assert(!hao_swmd_foreign_canonical((uintptr_t)late) && hao_swmd_foreign_canonical((uintptr_t)mine));
}

int main(void)
{
    generic_identity();
    witness_and_auxiliary();
    repeated_passes();
    singleton_readiness();
    transitive_readiness();
    first_requests();
    foreign_readiness();
    printf("swmd_late: generic keeps one object (app first, admission first, owner held before and after its lookup, "
           "other/incomplete/no answer); late witness/auxiliary refused with dependents, launch ones reused; "
           "repeated passes reuse, add, refuse and change no answer; singleton readiness cases; first requests: "
           "deferred at launch, one hook decision per key (object arguments, relocation dependency on the same "
           "thread, not ready refused for good with what names it, cycle, witness conformance, 8 requesters at once, "
           "owner held in its decision); foreign uniquing observed\n");
    return 0;
}
