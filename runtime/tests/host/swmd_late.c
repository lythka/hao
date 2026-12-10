/* Admission while the app runs (src/bridge/swift/swmd_admit.h, "late"): one canonical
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
 * 4. Singleton readiness (src/bridge/swift/swmd_ready.h): cache zero (not yet, or in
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
 *    key that needs it. Companions: a host held while its tables are checked;
 *    one refused; hosts whose companions name each other's host, asked for at
 *    once. Foreign readiness observation (src/bridge/swift/swmd_ready.h).
 * 6. Parameter packs: a pass held between the map's publication and each
 *    pack's settling (the record over two provisional packs answers nothing;
 *    its key words become Swift's packs one by one; both are Swift's when its
 *    value appears); an element that loses registration never reaches the
 *    interner; the app's owner held before and after its provider lookup;
 *    witness tables of one conformance at distinct addresses (Swift's key
 *    relation, not the interner's: the provider misses, one object). */
#include "../../src/bridge/swift/swmd_admit.h"
#include "../../src/bridge/swift/swmd_ready.h"
#include "../../src/bridge/swift/swmd_pack.h"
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

#define SLOTS 64
#define WORDS 4
/* A key: descriptor and argument words. Swift compares a pack argument by its
 * elements (metadata by identity, witness tables by conformance: the first
 * word here), every other word by identity (MetadataCache.h); LAYOUTS says
 * which words of a descriptor's keys are packs. A model pack word points at
 * its elements, the count in the word before; tagged 1 when interned. */
typedef struct { uintptr_t descriptor; unsigned n; uintptr_t w[WORDS]; } mkey;
enum { W_PLAIN, W_METADATA_PACK, W_WITNESS_PACK };
static struct { uintptr_t descriptor; uint8_t kind[WORDS]; } layouts[4];
static unsigned nlayouts;
static unsigned word_kind(uintptr_t descriptor, unsigned j)
{
    for (unsigned i = 0; i < nlayouts; i++) if (layouts[i].descriptor == descriptor) return layouts[i].kind[j];
    return W_PLAIN;
}
static bool same_key(const mkey *a, const mkey *b)
{
    if (a->descriptor != b->descriptor || a->n != b->n) return false;
    for (unsigned j = 0; j < a->n; j++) {
        unsigned kind = word_kind(a->descriptor, j);
        if (kind == W_PLAIN || a->w[j] == b->w[j]) { if (a->w[j] != b->w[j]) return false; continue; }
        const uintptr_t *x = (const void *)(a->w[j] & ~(uintptr_t)1), *y = (const void *)(b->w[j] & ~(uintptr_t)1);
        if (x[-1] != y[-1]) return false;
        for (uintptr_t e = 0; e < x[-1]; e++)
            if (kind == W_WITNESS_PACK ? *(const uintptr_t *)x[e] != *(const uintptr_t *)y[e] : x[e] != y[e]) return false;
    }
    return true;
}
static struct { mkey key; const void *value; int state; } slots[SLOTS];
static unsigned nslots, waiters;
static pthread_mutex_t cache_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t cache_changed = PTHREAD_COND_INITIALIZER;
static gate *hold_before_lookup, *hold_after_lookup;   /* the next owner stops here */
static int ordinary[SLOTS];                            /* objects the app's own construction makes */

/* Every answer any requester got, per key. */
static struct { mkey key; const void *value; } seen[256];
static unsigned nseen;
static void note(const mkey *k, const void *v)
{
    pthread_mutex_lock(&cache_lock);
    for (unsigned i = 0; i < nseen; i++)
        if (same_key(&seen[i].key, k)) assert(seen[i].value == v);
    seen[nseen++] = (typeof(seen[0])){*k, v};
    pthread_mutex_unlock(&cache_lock);
}

static void cache_reset(void)
{
    memset(slots, 0, sizeof slots); nslots = waiters = nseen = 0;
    hold_before_lookup = hold_after_lookup = NULL;
    __atomic_store_n(&provider.head, NULL, __ATOMIC_RELEASE);
}

/* swift_getGenericMetadata over the model. */
static const void *swift_get_key(const mkey *key)
{
    pthread_mutex_lock(&cache_lock);
    unsigned i = 0;
    for (; i < nslots && !same_key(&slots[i].key, key); i++) {}
    if (i < nslots) {
        while (slots[i].state == 1) {
            waiters++; pthread_cond_broadcast(&cache_changed);
            pthread_cond_wait(&cache_changed, &cache_lock);
            waiters--;
        }
        const void *v = slots[i].value;
        pthread_mutex_unlock(&cache_lock);
        note(key, v);
        return v;
    }
    assert(nslots < SLOTS);
    slots[i] = (typeof(slots[0])){*key, NULL, 1}; nslots++;
    gate *before = hold_before_lookup, *after = hold_after_lookup;
    hold_before_lookup = hold_after_lookup = NULL;
    pthread_mutex_unlock(&cache_lock);
    gate_pass(before);
    /* The owner: the original answer (none here), then the guest map. */
    const void *found = hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, key->descriptor, 0, key->w);
    if (!found) {
        const void *words[WORDS];
        for (unsigned j = 0; j < key->n; j++) words[j] = (const void *)key->w[j];
        found = hao_swmd_provider_miss(&provider, (const void *)key->descriptor, words);
    }
    gate_pass(after);
    const void *v = found ? found : &ordinary[i];
    pthread_mutex_lock(&cache_lock);
    slots[i].value = v; slots[i].state = 2;
    pthread_cond_broadcast(&cache_changed);
    pthread_mutex_unlock(&cache_lock);
    note(key, v);
    return v;
}
static const void *swift_get(uintptr_t descriptor, uintptr_t argument)
{
    return swift_get_key(&(mkey){descriptor, 1, {argument}});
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
static unsigned prepare(void *ctx, unsigned i, uintptr_t *candidate, bool *guest_key)
{
    (void)ctx;
    *guest_key = true;                                 /* every key names the guest's constructor */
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
static unsigned prepare_ready(void *ctx, unsigned i, uintptr_t *candidate, bool *guest_key)
{
    (void)ctx;
    *guest_key = true;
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
    two.refuse[0] = prepare_ready(NULL, 0, &(uintptr_t){0}, &(bool){0});
    admit(&two, true, &registered);
    assert(ready[0] == 2 && why[0] == GR_GUEST_TYPE && !answer(0));
    __atomic_store_n(&arg2.cache[0], (uintptr_t)arg2.metadata, __ATOMIC_RELEASE);
    two.refuse[0] = prepare_ready(NULL, 0, &(uintptr_t){0}, &(bool){0});
    pass = 1;
    admit(&two, true, &registered);
    assert(ready[0] == 1 && answer(0) == &storage[1][0] && swift_get(KEY0) == &storage[1][0]);
}

/* ---- 5: at first request ---- */

/* FG8B and FG12B: FG8's and FG12's constructor and type argument, another
 * conformance (records sharing the type index). */
enum { FW, FG1, FG2, FG3, FG4, FG5, FG6, FG7, FC1, FC2, FG8, FG8B, FG12, FG12B, FG9, FG10, FG11,
       FH1, FP1, FP2, FP3, FH2, FP4, FH3, FP5, FP6, FN };   /* hosts and their companions (last: admitted by name below) */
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
    if (r->kind == HAO_SWMD_REF_OBJECT) {              /* as graph_reference */
        uint8_t state = __atomic_load_n(&fready[r->index], __ATOMIC_ACQUIRE);
        return state == HAO_SWMD_ACCEPTED || state == HAO_SWMD_PUBLISHING ? fvalues[r->index] : 0;
    }
    return r->offset;
}
static unsigned fprepare(void *ctx, unsigned i, uintptr_t *candidate, bool *guest_key)
{
    (void)ctx;
    *guest_key = true;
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

/* Companions (src/bridge/swift/swmd_admit.h): the host's owner sets their values before
 * anyone has the host. FH1 hosts FP1 (key), FP2 (key; names FP1) and
 * FP3 (key; names a type refused at its request). FP4 hosts with FH2 and names
 * FH3; FP5 hosts with FH3 and names FH2: one of the two must give way, or two
 * owners wait for each other. FP6: a companion over companion FP5's key. */
static const void *companion(unsigned i)
{
    uintptr_t type = (uintptr_t)&fstorage[fkeys[3 * i + 1].index];
    return hao_swmd_provider_find(&provider, HAO_SWMD_WITNESS, fconstructor(i), 1, &type);
}
static void *companion_after_host(void *i)
{
    const void *host = first_get((unsigned)(uintptr_t)i);   /* as an app thread does: the type, then its table */
    if (host != &fstorage[(uintptr_t)i]) return NULL;
    return (void *)companion((unsigned)(uintptr_t)i + 1);
}
static void companions(void)
{
    cache_reset();
    memset(fready, 0, sizeof fready); memset(fwhy, 0, sizeof fwhy); memset(fvalues, 0, sizeof fvalues);
    memset(fprepared, 0, sizeof fprepared); memset(fnot_ready, 0, sizeof fnot_ready);
    for (unsigned i = 0; i < FN; i++) fobject(i, HAO_SWMD_GENERIC, -1, -1);
    fobject(FP1, HAO_SWMD_WITNESS, FH1, -1);
    fobject(FP2, HAO_SWMD_WITNESS, FH1, FP1);
    fobject(FP3, HAO_SWMD_WITNESS, FH1, FG6);
    fobject(FP4, HAO_SWMD_WITNESS, FH2, FH3);
    fobject(FP5, HAO_SWMD_WITNESS, FH3, FH2);
    fobject(FP6, HAO_SWMD_WITNESS, FP5, -1);
    fobject(FG7, HAO_SWMD_GENERIC, -1, FP2);           /* names a companion: its host is asked for first */
    fview = (hao_swmd_graph_view){.objects = fobjects, .keys = fkeys, .relocations = freloc};
    /* As after launch: everything deferred, the companions' entries published empty. */
    static hao_swmd_provider_entry entries[FN], *by_object[FN];
    static hao_swmd_provider_map map;
    unsigned used = 0;
    memset(by_object, 0, sizeof by_object); memset(entries, 0, sizeof entries);
    for (unsigned i = 0; i < FN; i++) {
        fready[i] = HAO_SWMD_DEFERRED; fwhy[i] = GR_DEFERRED;
        if (fobjects[i].family == HAO_SWMD_GENERIC) continue;
        entries[used] = (hao_swmd_provider_entry){fconstructor(i), &frequests[3 * i + 1], NULL, fobjects[i].family, 1, 0, 0};
        by_object[i] = &entries[used++];
    }
    map = (hao_swmd_provider_map){NULL, entries, used};
    __atomic_store_n(&provider.head, &map, __ATOMIC_RELEASE);
    fa = (hao_swmd_admission){.view = &fview, .n = FN, .provider = &provider, .by_object = by_object, .values = fvalues,
                              .requests = frequests, .ready = fready, .why = fwhy, .guest_keys = fguest, .late = true,
                              .prepare = fprepare, .shape = shape, .enroll = fenroll,
                              .request = frequest, .normalize = fnormalize};
    __atomic_store_n(&provider.miss, fhook, __ATOMIC_RELEASE);
    fnot_ready[FG6] = true;
    /* The host held before a companion is checked: no table answers yet, the
     * host is not accepted, and a requester of the host waits. */
    gate held; gate_init(&held); fhold[FP1] = &held;
    pthread_t owner, other;
    pthread_create(&owner, NULL, companion_after_host, (void *)(uintptr_t)FH1);
    gate_wait_arrived(&held);
    assert(fready[FH1] == HAO_SWMD_PUBLISHING && !companion(FP1) && !companion(FP2));
    pthread_create(&other, NULL, companion_after_host, (void *)(uintptr_t)FH1);
    wait_for_waiter();
    gate_open(&held);
    void *a, *b;
    pthread_join(owner, &a); pthread_join(other, &b);
    fhold[FP1] = NULL;
    assert(a == &fstorage[FP1] && b == a && fprepared[FP1] == 1);
    assert(fready[FH1] == HAO_SWMD_ACCEPTED && fready[FP2] == HAO_SWMD_ACCEPTED && companion(FP2) == &fstorage[FP2]);
    /* A refused companion leaves its host and the others admitted. */
    assert(fready[FP3] == HAO_SWMD_REFUSED && fwhy[FP3] == GR_DEPENDENCY && !companion(FP3));
    assert(first_get(FG7) == &fstorage[FG7]);
    /* Hosts whose companions name each other's host, asked for at once. */
    gate_init(&start_line);
    pthread_create(&owner, NULL, first_get_together, (void *)(uintptr_t)FH2);
    pthread_create(&other, NULL, first_get_together, (void *)(uintptr_t)FH3);
    gate_open(&start_line);
    pthread_join(owner, &a); pthread_join(other, &b);
    assert(a == &fstorage[FH2] && b == &fstorage[FH3]);
    assert((fready[FP4] == HAO_SWMD_ACCEPTED) != (fready[FP5] == HAO_SWMD_ACCEPTED));
    assert((companion(FP4) != NULL) == (fready[FP4] == HAO_SWMD_ACCEPTED) &&
           (companion(FP5) != NULL) == (fready[FP5] == HAO_SWMD_ACCEPTED));
    assert(fready[FP6] == fready[FP5] && (companion(FP6) != NULL) == (companion(FP5) != NULL));
    __atomic_store_n(&provider.miss, NULL, __ATOMIC_RELEASE);
    provider.head = NULL;
}

/* Foreign copies (src/bridge/swift/swmd_ready.h): structure, and the observed answers of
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

/* ---- 6: parameter packs (src/bridge/swift/swmd_pack.h) ---- */

/* PE1, PE2: generic records, new in the pass. PP1 = {PE1, Int} and PP2 =
 * {PE2}: metadata packs over them, provisional at check time. PD: a record
 * over two packs (PP1, PP2), naming them in its key and in its storage. PS =
 * {Int} and PW = {W2}: a metadata and a witness pack of cache objects, final
 * at check time. PQ: a record over PS and PW. The pack interner is a model of
 * Swift's (one tagged pointer per kind and element sequence; every call
 * logged); keys hold the words Swift's layout gives (shape lengths, then the
 * packs). */
enum { PE1, PE2, PP1, PP2, PD, PS, PW, PQ, PN };
#define PALLOC_M 0x7F00
#define PALLOC_W 0x7F10
static hao_swmd_graph_object pobjects[PN];
static hao_swmd_graph_ref pkeys[24];
static hao_swmd_graph_relocation preloc[8];
static hao_swmd_graph_header pheader;
static hao_swmd_graph_view pview;
static uintptr_t pwords[24], preqs[24], pvalues[PN], pbytes[32];
static uint8_t pready[PN], pwhy[PN], pguest[PN], psettled[PN], pprov[PN];
static gate *psettle_hold[PN];
static unsigned psettle_calls[PN], pd_visible_checked;
static const uintptr_t int_md[2] = {0x200, 0};
static const uintptr_t w1[1] = {0x9000}, w2[1] = {0x9000};     /* two tables of one conformance */
static uintptr_t pool[256], npool;
static struct { unsigned kind, n; uintptr_t e[4]; } interned[64];
static unsigned ninterned;
static uintptr_t intern_find(unsigned kind, const uintptr_t *e, unsigned n)
{
    for (uintptr_t at = 0; at < npool; at += pool[at + 1] + 2)
        if (pool[at] == kind && pool[at + 1] == n && !memcmp(&pool[at + 2], e, n * sizeof *e))
            return (uintptr_t)&pool[at + 2] | 1;
    return 0;
}
/* The model of swift_allocateMetadataPack / swift_allocateWitnessTablePack:
 * uniqued by exact element identity, per kind. */
static uintptr_t model_intern(unsigned kind, const uintptr_t *e, unsigned n)
{
    pthread_mutex_lock(&cache_lock);
    assert(ninterned < 64 && n <= 4);
    interned[ninterned].kind = kind; interned[ninterned].n = n; memcpy(interned[ninterned++].e, e, n * sizeof *e);
    uintptr_t found = intern_find(kind, e, n);
    if (!found) {
        assert(npool + n + 2 <= 256);
        pool[npool] = kind; pool[npool + 1] = n; memcpy(&pool[npool + 2], e, n * sizeof *e);
        found = (uintptr_t)&pool[npool + 2] | 1;
        npool += n + 2;
    }
    pthread_mutex_unlock(&cache_lock);
    return found;
}
static bool interner_saw(uintptr_t element)
{
    for (unsigned i = 0; i < ninterned; i++)
        for (unsigned j = 0; j < interned[i].n; j++) if (interned[i].e[j] == element) return true;
    return false;
}
static uintptr_t pcandidate(unsigned i) { return (uintptr_t)((uint8_t *)pbytes + pobjects[i].data_offset); }
static uintptr_t pprovisional(unsigned i) { return (pcandidate(i) + 8) | 1; }
static uintptr_t presolve(const hao_swmd_graph_ref *r)
{
    if (r->kind == HAO_SWMD_REF_OBJECT)
        return __atomic_load_n(&pready[r->index], __ATOMIC_ACQUIRE) == HAO_SWMD_ACCEPTED ? pvalues[r->index] : 0;
    return r->offset;
}
static unsigned pk;
static void pobject(unsigned i, unsigned family, uint64_t data_offset, unsigned types)
{
    pobjects[i] = (hao_swmd_graph_object){.family = family, .key_start = pk, .types = types,
                                          .relocation_start = pheader.relocations, .data_offset = data_offset};
}
static void pkey(unsigned i, unsigned kind, unsigned index, uint64_t offset)
{
    pkeys[pk++] = (hao_swmd_graph_ref){.kind = kind, .index = index, .offset = offset};
    pobjects[i].key_count++;
}
static void preloc_add(unsigned i, uint64_t offset, unsigned object)
{
    preloc[pheader.relocations++] = (hao_swmd_graph_relocation){offset, {.kind = HAO_SWMD_REF_OBJECT, .index = object}};
    pobjects[i].relocation_count++;
}
static void pbuild(void)
{
    memset(pobjects, 0, sizeof pobjects); memset(pkeys, 0, sizeof pkeys); memset(preloc, 0, sizeof preloc);
    memset(&pheader, 0, sizeof pheader); pk = 0;
    pobject(PE1, HAO_SWMD_GENERIC, 0, 1);
    pkey(PE1, HAO_SWMD_REF_GUEST, 0, 0x6000); pkey(PE1, HAO_SWMD_REF_GUEST, 0, 0x3100);
    pobject(PE2, HAO_SWMD_GENERIC, 16, 1);
    pkey(PE2, HAO_SWMD_REF_GUEST, 0, 0x6010); pkey(PE2, HAO_SWMD_REF_GUEST, 0, 0x3101);
    pobject(PP1, HAO_SWMD_PACK, 32, 0);
    pkey(PP1, HAO_SWMD_REF_CACHE, 0, PALLOC_M); pkey(PP1, HAO_SWMD_REF_OBJECT, PE1, 0);
    pkey(PP1, HAO_SWMD_REF_CACHE, 0, (uintptr_t)int_md);
    pobject(PP2, HAO_SWMD_PACK, 56, 0);
    pkey(PP2, HAO_SWMD_REF_CACHE, 0, PALLOC_M); pkey(PP2, HAO_SWMD_REF_OBJECT, PE2, 0);
    pobject(PD, HAO_SWMD_GENERIC, 72, 4);
    pkey(PD, HAO_SWMD_REF_GUEST, 0, 0x6020); pkey(PD, HAO_SWMD_REF_COUNT, 0, 2); pkey(PD, HAO_SWMD_REF_COUNT, 0, 1);
    pkey(PD, HAO_SWMD_REF_OBJECT, PP1, 0); pkey(PD, HAO_SWMD_REF_OBJECT, PP2, 0);
    preloc_add(PD, 24, PP1); preloc_add(PD, 32, PP2);
    pobject(PS, HAO_SWMD_PACK, 120, 0);
    pkey(PS, HAO_SWMD_REF_CACHE, 0, PALLOC_M); pkey(PS, HAO_SWMD_REF_CACHE, 0, (uintptr_t)int_md);
    pobject(PW, HAO_SWMD_PACK, 136, 0);
    pkey(PW, HAO_SWMD_REF_CACHE, 0, PALLOC_W); pkey(PW, HAO_SWMD_REF_CACHE, 0, (uintptr_t)w2);
    pobject(PQ, HAO_SWMD_GENERIC, 152, 3);
    pkey(PQ, HAO_SWMD_REF_GUEST, 0, 0x6030); pkey(PQ, HAO_SWMD_REF_COUNT, 0, 1);
    pkey(PQ, HAO_SWMD_REF_OBJECT, PS, 0); pkey(PQ, HAO_SWMD_REF_OBJECT, PW, 0);
    preloc_add(PQ, 16, PS); preloc_add(PQ, 24, PW);
    pheader.base.records = PN; pheader.keys = pk;
    pview = (hao_swmd_graph_view){.header = &pheader, .objects = pobjects, .keys = pkeys, .relocations = preloc,
                                  .data = (const uint8_t *)pbytes, .data_size = sizeof pbytes};
    nlayouts = 0;
    layouts[nlayouts++] = (typeof(layouts[0])){0x6020, {W_PLAIN, W_PLAIN, W_METADATA_PACK, W_METADATA_PACK}};
    layouts[nlayouts++] = (typeof(layouts[0])){0x6030, {W_PLAIN, W_METADATA_PACK, W_WITNESS_PACK}};
}
/* As the runtime's graph_prepare and graph_prepare_pack: key words resolved,
 * storage relocated, the guest-key bit; a pack interned now only when every
 * element is final, else a provisional private word. */
static unsigned pprepare(void *ctx, unsigned i, uintptr_t *candidate, bool *guest_key)
{
    (void)ctx;
    const hao_swmd_graph_object *o = &pobjects[i];
    *guest_key = false;
    for (unsigned j = 0; j < o->key_count; j++) {
        const hao_swmd_graph_ref *r = &pkeys[o->key_start + j];
        uintptr_t w = presolve(r);
        if (!w) return GR_KEY;
        pwords[o->key_start + j] = preqs[o->key_start + j] = w;
        if (r->kind == HAO_SWMD_REF_GUEST || (r->kind == HAO_SWMD_REF_OBJECT && pguest[r->index])) *guest_key = true;
    }
    for (unsigned j = 0; j < o->relocation_count; j++) {
        const hao_swmd_graph_relocation *r = &preloc[o->relocation_start + j];
        uintptr_t w = presolve(&r->reference);
        memcpy((uint8_t *)pbytes + o->data_offset + r->offset, &w, 8);
    }
    if (o->family != HAO_SWMD_PACK) { *candidate = pcandidate(i); return GR_OK; }
    unsigned n = o->key_count - 1;
    bool final = true;
    pbytes[o->data_offset / 8] = n;
    for (unsigned j = 0; j < n; j++) {
        const hao_swmd_graph_ref *r = &pkeys[o->key_start + 1 + j];
        pbytes[o->data_offset / 8 + 1 + j] = pwords[o->key_start + 1 + j];
        if (r->kind == HAO_SWMD_REF_OBJECT && !psettled[r->index]) final = false;
    }
    unsigned kind = pwords[o->key_start] == PALLOC_W;
    pprov[i] = !final;
    *candidate = final ? model_intern(kind, &pwords[o->key_start + 1], n) : pprovisional(i);
    return GR_OK;
}
/* As graph_settle: the elements registered; Swift's pack, then every word
 * naming the provisional one. */
static bool psettle(void *ctx, unsigned i, uintptr_t candidate, uintptr_t *value)
{
    (void)ctx;
    gate_pass(psettle_hold[i]);
    psettle_calls[i]++;
    if (!pprov[i]) { *value = candidate; return true; }
    const hao_swmd_graph_object *o = &pobjects[i];
    uintptr_t pack = model_intern(pwords[o->key_start] == PALLOC_W, &pwords[o->key_start + 1], o->key_count - 1);
    hao_swmd_pack_substitute(&pview, i, candidate, pack, pwords, preqs, (uint8_t *)pbytes);
    pprov[i] = 0;
    *value = pack;
    return true;
}
static unsigned pshape(void *ctx, unsigned i, const uintptr_t *request) { (void)ctx; (void)i; (void)request; return GR_OK; }
static const hao_swmd_provider_entry *published_entry(uintptr_t constructor)
{
    for (const hao_swmd_provider_map *m = __atomic_load_n(&provider.head, __ATOMIC_ACQUIRE); m; m = m->next)
        for (unsigned k = 0; k < m->count; k++) if (m->entries[k].constructor == constructor) return &m->entries[k];
    return NULL;
}
static uintptr_t canonical(unsigned pack)
{
    const hao_swmd_graph_object *o = &pobjects[pack];
    uintptr_t e[4];
    for (unsigned j = 1; j < o->key_count; j++) e[j - 1] = presolve(&pkeys[o->key_start + j]);
    return intern_find(pwords[o->key_start] == PALLOC_W, e, o->key_count - 1);
}
/* PD becomes visible (its value was just stored, release): both its pack
 * words are Swift's, in the published key, the request and the storage. */
static void pd_visible(void)
{
    const hao_swmd_provider_entry *e = published_entry(0x6020);
    uintptr_t c1 = canonical(PP1), c2 = canonical(PP2);
    assert(e && __atomic_load_n(&e->value, __ATOMIC_ACQUIRE) == (const void *)pcandidate(PD));
    assert(c1 && c2 && (c1 & 1) && (c2 & 1) && c1 != pprovisional(PP1) && c2 != pprovisional(PP2));
    assert(e->arguments[2] == c1 && e->arguments[3] == c2);
    assert(preqs[pobjects[PD].key_start + 3] == c1 && preqs[pobjects[PD].key_start + 4] == c2);
    uintptr_t s1, s2;
    memcpy(&s1, (uint8_t *)pbytes + pobjects[PD].data_offset + 24, 8);
    memcpy(&s2, (uint8_t *)pbytes + pobjects[PD].data_offset + 32, 8);
    assert(s1 == c1 && s2 == c2);
    pd_visible_checked++;
}
static const void *penroll(void *ctx, unsigned i, uintptr_t c, const uintptr_t *request, uintptr_t *state)
{
    (void)ctx;
    *state = 0;
    if (i == PD) pd_visible();
    mkey k = {c, pobjects[i].key_count - 1, {0}};
    memcpy(k.w, request, k.n * sizeof *request);
    return swift_get_key(&k);
}
static int pby_constructor(const void *l, const void *r)
{
    const hao_swmd_provider_entry *a = l, *b = r;
    return a->constructor < b->constructor ? -1 : a->constructor > b->constructor;
}
/* One later pass over the pack graph. */
static void pack_pass(void)
{
    pbuild();
    memset(pwords, 0, sizeof pwords); memset(preqs, 0, sizeof preqs); memset(pvalues, 0, sizeof pvalues);
    memset(pbytes, 0, sizeof pbytes); memset(pready, 0, sizeof pready); memset(pwhy, 0, sizeof pwhy);
    memset(pguest, 0, sizeof pguest); memset(psettled, 0, sizeof psettled); memset(pprov, 0, sizeof pprov);
    memset(psettle_calls, 0, sizeof psettle_calls); pd_visible_checked = 0;
    hao_swmd_provider_entry *entries = calloc(PN, sizeof *entries);
    for (unsigned i = 0; i < PN; i++)
        entries[i] = (hao_swmd_provider_entry){pkeys[pobjects[i].key_start].offset, &pwords[pobjects[i].key_start + 1], NULL,
                                               pobjects[i].family, pobjects[i].key_count - 1, pobjects[i].types, i + 1};
    qsort(entries, PN, sizeof *entries, pby_constructor);
    static hao_swmd_provider_entry *by_object[PN];
    static unsigned object_of[PN];
    for (unsigned k = 0; k < PN; k++) {
        object_of[k] = entries[k].reserved - 1;
        by_object[object_of[k]] = &entries[k];
        entries[k].reserved = 0;
    }
    hao_swmd_admission a = {.view = &pview, .n = PN, .provider = &provider, .map = calloc(1, sizeof(hao_swmd_provider_map)),
                            .entries = entries, .by_object = by_object, .object_of = object_of, .values = pvalues,
                            .requests = preqs, .ready = pready, .why = pwhy, .guest_keys = pguest, .settled = psettled,
                            .late = true, .prepare = pprepare, .shape = pshape, .enroll = penroll, .settle = psettle};
    unsigned registered, adopted;
    bool published;
    assert(hao_swmd_admit(&a, &registered, &adopted, &published));
}
static void *pack_pass_thread(void *unused) { (void)unused; pack_pass(); return NULL; }
static void pack_reset(void)
{
    cache_reset();
    npool = ninterned = 0;
    memset(psettle_hold, 0, sizeof psettle_hold);
}
static mkey pq_key(uintptr_t metadata_pack, uintptr_t witness_pack) { return (mkey){0x6030, 3, {1, metadata_pack, witness_pack}}; }
static const void *pq_get(mkey k) { return swift_get_key(&k); }
static mkey app_key;
static void *app_request_key(void *unused) { (void)unused; return (void *)swift_get_key(&app_key); }

static void packs(void)
{
    /* Stopped between the map's publication and each pack's settling: the
     * record over two provisional packs is in the published map with no
     * value, and answers neither its provisional nor its canonical words;
     * after the first pack settles its word is Swift's and the other still
     * provisional, the value still empty; when the record becomes visible
     * both words are Swift's (pd_visible, at its registration). */
    pack_reset();
    gate g1, g2; gate_init(&g1); gate_init(&g2);
    psettle_hold[PP1] = &g1; psettle_hold[PP2] = &g2;
    pthread_t admission;
    pthread_create(&admission, NULL, pack_pass_thread, NULL);
    gate_wait_arrived(&g1);
    const hao_swmd_provider_entry *pd = published_entry(0x6020);
    assert(pd && !__atomic_load_n(&pd->value, __ATOMIC_ACQUIRE));
    assert(!published_entry(PALLOC_M) && !published_entry(PALLOC_W));          /* packs are not in the map */
    assert(pd->arguments[2] == pprovisional(PP1) && pd->arguments[3] == pprovisional(PP2));
    assert(pready[PE1] == HAO_SWMD_ACCEPTED && psettled[PE1] && psettled[PE2]);   /* elements registered first */
    assert(!interner_saw(pcandidate(PE1)) && !interner_saw(pcandidate(PE2)));
    uintptr_t provisional_words[4] = {2, 1, pprovisional(PP1), pprovisional(PP2)};
    assert(!hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, 0x6020, 0, provisional_words));
    gate_open(&g1);
    gate_wait_arrived(&g2);
    uintptr_t c1 = canonical(PP1);
    assert(c1 && pd->arguments[2] == c1 && pd->arguments[3] == pprovisional(PP2));
    assert(!__atomic_load_n(&pd->value, __ATOMIC_ACQUIRE) && interner_saw(pcandidate(PE1)) && !interner_saw(pcandidate(PE2)));
    uintptr_t half_words[4] = {2, 1, c1, pprovisional(PP2)};
    assert(!hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, 0x6020, 0, half_words));
    gate_open(&g2);
    pthread_join(admission, NULL);
    assert(pd_visible_checked == 1 && pready[PD] == HAO_SWMD_ACCEPTED && pready[PQ] == HAO_SWMD_ACCEPTED);
    mkey pdk = {0x6020, 4, {2, 1, canonical(PP1), canonical(PP2)}};
    assert(hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, 0x6020, 0, pdk.w) == (const void *)pcandidate(PD));
    assert(swift_get_key(&pdk) == (const void *)pcandidate(PD));
    /* An on-stack pack (untagged, same elements) is Swift's same key. */
    uintptr_t stack_pack[3] = {2, pcandidate(PE1), (uintptr_t)int_md};
    mkey on_stack = pdk; on_stack.w[2] = (uintptr_t)&stack_pack[1];
    assert(!hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, 0x6020, 0, on_stack.w));
    assert(swift_get_key(&on_stack) == (const void *)pcandidate(PD));

    /* An element loses its registration (the app built PE1 first): the pack
     * naming it is refused before it is settled, its candidate never reaches
     * the interner, and the record over it is refused and never answers. The
     * other pack is still Swift's own for its element. */
    pack_reset();
    const void *app_e1 = swift_get(0x6000, 0x3100);
    pack_pass();
    assert(pready[PE1] == HAO_SWMD_REFUSED && pwhy[PE1] == GR_SWIFT && swift_get(0x6000, 0x3100) == app_e1);
    assert(pready[PP1] == HAO_SWMD_REFUSED && pwhy[PP1] == GR_DEPENDENCY && !psettle_calls[PP1]);
    assert(pready[PD] == HAO_SWMD_REFUSED && pwhy[PD] == GR_DEPENDENCY && !pd_visible_checked);
    assert(!interner_saw(pcandidate(PE1)) && pready[PP2] == HAO_SWMD_ACCEPTED && psettle_calls[PP2] == 1);
    for (unsigned i = 0; i < nseen; i++) assert(seen[i].value != (const void *)pcandidate(PD));
    assert(!published_entry(0x6020) || !__atomic_load_n(&published_entry(0x6020)->value, __ATOMIC_ACQUIRE));

    /* The app's owner of PQ's key, holding Swift's canonical packs (a
     * mangled-name lookup), held before its provider lookup while the pass
     * publishes and registers: it finds the record, one object for all. */
    uintptr_t int_e[1] = {(uintptr_t)int_md}, w1_e[1] = {(uintptr_t)w1}, w2_e[1] = {(uintptr_t)w2};
    pack_reset();
    app_key = pq_key(model_intern(0, int_e, 1), model_intern(1, w2_e, 1));
    gate before; gate_init(&before); hold_before_lookup = &before;
    pthread_t app_thread;
    pthread_create(&app_thread, NULL, app_request_key, NULL);
    gate_wait_arrived(&before);
    pthread_create(&admission, NULL, pack_pass_thread, NULL);
    wait_for_waiter();                         /* PQ's registration waits on the app's entry */
    assert(hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, 0x6030, 0, app_key.w) == (const void *)pcandidate(PQ));
    gate_open(&before);
    void *got;
    pthread_join(app_thread, &got); pthread_join(admission, NULL);
    assert(got == (void *)pcandidate(PQ) && pready[PQ] == HAO_SWMD_ACCEPTED && pq_get(app_key) == got);

    /* Held after a miss: the app's object wins; the record is withdrawn and
     * no requester ever got it. */
    pack_reset();
    app_key = pq_key(model_intern(0, int_e, 1), model_intern(1, w2_e, 1));
    gate after; gate_init(&after); hold_after_lookup = &after;
    pthread_create(&app_thread, NULL, app_request_key, NULL);
    gate_wait_arrived(&after);
    pthread_create(&admission, NULL, pack_pass_thread, NULL);
    wait_for_waiter();
    gate_open(&after);
    pthread_join(app_thread, &got); pthread_join(admission, NULL);
    assert(got != (void *)pcandidate(PQ) && pready[PQ] == HAO_SWMD_REFUSED && pwhy[PQ] == GR_SWIFT);
    assert(!hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, 0x6030, 0, app_key.w) && pq_get(app_key) == got);
    for (unsigned i = 0; i < nseen; i++) assert(seen[i].value != (const void *)pcandidate(PQ));

    /* Witness tables W1 and W2 of one conformance: Swift's key relation
     * calls the keys equal, the interner does not (distinct pack pointers).
     * The provider compares a pack word by identity, never as a table: a
     * requester with W1's pack misses it. Record first: Swift's cache answers
     * that requester the record (equal key). App first: its object wins and
     * the record, registered with W2's pack, is withdrawn. */
    pack_reset();
    uintptr_t p1 = model_intern(1, w1_e, 1), p2 = model_intern(1, w2_e, 1), pi = model_intern(0, int_e, 1);
    assert(p1 != p2 && *(const uintptr_t *)w1 == *(const uintptr_t *)w2 && w1 != w2);
    pack_pass();
    assert(pready[PQ] == HAO_SWMD_ACCEPTED && pvalues[PW] == p2 && pvalues[PS] == pi);
    mkey with_w1 = pq_key(pi, p1);
    assert(!hao_swmd_provider_find(&provider, HAO_SWMD_GENERIC, 0x6030, 0, with_w1.w));
    assert(pq_get(with_w1) == (const void *)pcandidate(PQ) && pq_get(pq_key(pi, p2)) == (const void *)pcandidate(PQ));
    pack_reset();
    p1 = model_intern(1, w1_e, 1);
    const void *own = pq_get(pq_key(model_intern(0, int_e, 1), p1));
    pack_pass();
    assert(own != (const void *)pcandidate(PQ) && pready[PQ] == HAO_SWMD_REFUSED && pwhy[PQ] == GR_SWIFT);
    assert(pq_get(pq_key(pvalues[PS], pvalues[PW])) == own);
    for (unsigned i = 0; i < nseen; i++) assert(seen[i].value != (const void *)pcandidate(PQ));
    nlayouts = 0;
}

int main(void)
{
    generic_identity();
    witness_and_auxiliary();
    repeated_passes();
    singleton_readiness();
    transitive_readiness();
    first_requests();
    companions();
    foreign_readiness();
    packs();
    printf("swmd_late: generic keeps one object (app first, admission first, owner held before and after its lookup, "
           "other/incomplete/no answer); late witness/auxiliary refused with dependents, launch ones reused; "
           "repeated passes reuse, add, refuse and change no answer; singleton readiness cases; first requests: "
           "deferred at launch, one hook decision per key (object arguments, relocation dependency on the same "
           "thread, not ready refused for good with what names it, cycle, witness conformance, 8 requesters at once, "
           "owner held in its decision); companions set before their host is returned, refused alone, crossed hosts without a deadlock; foreign uniquing observed; packs: held between publication and "
           "settling (no answer, one then two words Swift's before the record is visible), an element losing "
           "registration never reaches the interner, owner before/after its lookup, witness-equivalent tables "
           "with distinct pack pointers (provider misses, Swift's key relation keeps one object)\n");
    return 0;
}
