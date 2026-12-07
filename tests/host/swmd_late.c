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
 *    resilient superclass, and a record whose arguments are not all ready. */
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

int main(void)
{
    generic_identity();
    witness_and_auxiliary();
    repeated_passes();
    singleton_readiness();
    transitive_readiness();
    printf("swmd_late: generic keeps one object (app first, admission first, owner held before and after its lookup, "
           "other/incomplete/no answer); late witness/auxiliary refused with dependents, launch ones reused; "
           "repeated passes reuse, add, refuse and change no answer; singleton readiness cases\n");
    return 0;
}
