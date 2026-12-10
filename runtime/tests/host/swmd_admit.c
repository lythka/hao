/* Admission order (src/bridge/swift/swmd_admit.h): validation refusals, Swift registration
 * refusals (another object, incomplete, none), dependents of a refused object
 * named through keys or relocations, records out of dependency order,
 * duplicate keys, and what the live provider answers at every registration.
 * Guest-key provenance: the bit prepare reports is the bit admission keeps
 * (a pack keeps its elements' bit, possibly none; nothing else is accepted
 * without one), and pack objects stay out of the published map. */
#include "../../src/bridge/swift/swmd_admit.h"
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define MAX 16
enum { SAME, OTHER, INCOMPLETE, NONE };
enum { BY_KEY, BY_RELOCATION };

/* One scenario: per object its family, the object it names (-1: none) and
 * how, Swift's answer at registration, a validation refusal, and which key
 * it shares (alias: another object's index, for a duplicate key). */
typedef struct {
    unsigned n;
    const char *names;
    unsigned family[MAX];
    int depends[MAX], how[MAX], alias[MAX];
    unsigned enroll_as[MAX], prepare_as[MAX];
    unsigned native[MAX];    /* its own key words name no guest type (a cache constructor and arguments) */
} scenario;

static const scenario *sc;
static hao_swmd_provider provider = {HAO_SWMD_PROVIDER_MAGIC, HAO_SWMD_PROVIDER_VERSION, sizeof(hao_swmd_provider), 0};
static hao_swmd_graph_object objects[MAX];
static hao_swmd_graph_ref keys[2 * MAX];
static hao_swmd_graph_relocation relocations[MAX];
static uintptr_t words[2 * MAX], requests[2 * MAX], constructor[MAX], values[MAX];
static int storage[MAX], elsewhere;
static uint8_t ready[MAX], why[MAX], guest_keys[MAX];
static unsigned enrolled[MAX], prepared[MAX], registered_now[MAX];

static unsigned key_of(unsigned i) { return sc->alias[i] >= 0 ? (unsigned)sc->alias[i] : i; }
static const void *live(unsigned i)
{
    return hao_swmd_provider_find(&provider, sc->family[i], constructor[i], 1, &words[2 * i + 1]);
}
/* As the runtime's graph_prepare: a guest word of its own key, or an object
 * its key names whose kept bit is set. */
static unsigned prepare(void *ctx, unsigned i, uintptr_t *candidate, bool *guest_key)
{
    (void)ctx;
    prepared[i]++;
    /* An object is checked only after every object it names was accepted. */
    if (sc->depends[i] >= 0) assert(ready[sc->depends[i]] == 1);
    *guest_key = !sc->native[i] || (sc->depends[i] >= 0 && sc->how[i] == BY_KEY && guest_keys[sc->depends[i]]);
    if (sc->prepare_as[i]) return sc->prepare_as[i];
    *candidate = (uintptr_t)&storage[i];
    return GR_OK;
}
static unsigned refuse_all(void *ctx, unsigned i, uintptr_t *candidate, bool *guest_key)
{
    (void)ctx; (void)i; (void)candidate; (void)guest_key;
    return GR_KEY;
}
static bool settle(void *ctx, unsigned i, uintptr_t candidate, uintptr_t *value)
{
    (void)ctx;
    *value = candidate;
    registered_now[i] = 1;
    return true;
}
static unsigned shape(void *ctx, unsigned i, const uintptr_t *request)
{
    (void)ctx;
    assert(request == &requests[2 * i + 1]);
    return GR_OK;
}
static const void *enroll(void *ctx, unsigned i, uintptr_t c, const uintptr_t *request, uintptr_t *state)
{
    (void)ctx;
    assert(c == constructor[i] && request[0] == words[2 * i + 1]);
    /* Everything this object names is registered before it is. */
    if (sc->depends[i] >= 0) assert(registered_now[sc->depends[i]]);
    enrolled[i]++;
    /* During a registration the provider answers this object and those
     * already registered, nothing else: no later or refused object. */
    for (unsigned j = 0; j < sc->n; j++) {
        unsigned k = key_of(j);
        const void *want = sc->family[j] != HAO_SWMD_PACK && (k == i || registered_now[k]) ? (const void *)&storage[k] : NULL;
        if (live(j) != want)
            fprintf(stderr, "registering %c: %c answers %p, want %p\n", sc->names[i], sc->names[j], live(j), want);
        assert(live(j) == want);
    }
    *state = sc->enroll_as[i] == INCOMPLETE;
    if (sc->enroll_as[i] == SAME) registered_now[i] = 1;
    return sc->enroll_as[i] == OTHER ? (const void *)&elsewhere : sc->enroll_as[i] == NONE ? NULL : &storage[i];
}
static void adopted_note(void *ctx, uintptr_t value)
{
    (void)ctx;
    for (unsigned i = 0; i < sc->n; i++) if (value == (uintptr_t)&storage[i]) registered_now[i] = 1;
}
static int by_constructor(const void *l, const void *r)
{
    const hao_swmd_provider_entry *a = l, *b = r;
    return a->constructor < b->constructor ? -1 : a->constructor > b->constructor;
}

/* Run one scenario on a fresh provider; returns the published map. */
static hao_swmd_provider_map *run(const scenario *s, unsigned (*prep)(void *, unsigned, uintptr_t *, bool *),
                                  unsigned *registered, unsigned *adopted, bool *published)
{
    sc = s;
    unsigned n = s->n;
    memset(objects, 0, sizeof objects); memset(keys, 0, sizeof keys); memset(relocations, 0, sizeof relocations);
    memset(words, 0, sizeof words); memset(requests, 0, sizeof requests); memset(values, 0, sizeof values);
    memset(ready, 0, sizeof ready); memset(why, 0, sizeof why); memset(guest_keys, 0, sizeof guest_keys);
    memset(enrolled, 0, sizeof enrolled); memset(prepared, 0, sizeof prepared);
    memset(registered_now, 0, sizeof registered_now);
    __atomic_store_n(&provider.head, NULL, __ATOMIC_RELEASE);
    unsigned rel = 0;
    for (unsigned i = 0; i < n; i++) {
        unsigned k = key_of(i);
        constructor[i] = 0x1000 + 16 * k;
        objects[i] = (hao_swmd_graph_object){.family = s->family[i], .key_start = 2 * i, .key_count = 2,
                                             .types = s->family[i] == HAO_SWMD_GENERIC ? 1 : 0,
                                             .relocation_start = rel};
        keys[2 * i] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST};
        keys[2 * i + 1] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_SCALAR, .offset = 7};
        words[2 * i + 1] = 7 + k;
        if (s->depends[i] >= 0 && s->how[i] == BY_KEY) {
            keys[2 * i + 1] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_OBJECT, .index = (uint32_t)s->depends[i]};
            words[2 * i + 1] = (uintptr_t)&storage[s->depends[i]];
        }
        if (s->depends[i] >= 0 && s->how[i] == BY_RELOCATION) {
            relocations[rel++] = (hao_swmd_graph_relocation){
                .offset = 0, .reference = {.kind = HAO_SWMD_REF_OBJECT, .index = (uint32_t)s->depends[i]}};
            objects[i].relocation_count = 1;
        }
        requests[2 * i + 1] = words[2 * i + 1];
    }
    static hao_swmd_graph_view view;
    view = (hao_swmd_graph_view){.objects = objects, .keys = keys, .relocations = relocations};
    hao_swmd_provider_entry *entries = calloc(n, sizeof *entries);
    for (unsigned i = 0; i < n; i++)
        entries[i] = (hao_swmd_provider_entry){constructor[i], &words[2 * i + 1], NULL, s->family[i], 1, objects[i].types, i + 1};
    qsort(entries, n, sizeof *entries, by_constructor);
    static hao_swmd_provider_entry *by_object[MAX];
    static unsigned object_of[MAX];
    for (unsigned k = 0; k < n; k++) {
        object_of[k] = entries[k].reserved - 1;
        by_object[object_of[k]] = &entries[k];
        entries[k].reserved = 0;
    }
    hao_swmd_provider_map *map = calloc(1, sizeof *map);
    hao_swmd_admission a = {.view = &view, .n = n, .provider = &provider, .map = map, .entries = entries,
                            .by_object = by_object, .object_of = object_of, .values = values, .requests = requests,
                            .ready = ready, .why = why, .guest_keys = guest_keys, .prepare = prep,
                            .shape = shape, .enroll = enroll, .adopted = adopted_note, .settle = settle};
    assert(hao_swmd_admit(&a, registered, adopted, published));
    return map;
}

/* Every object: admitted and answering, or refused for `want_why` and not
 * answering (a duplicate answers the object whose key it repeats). */
static void outcomes(const unsigned *want_ok, const unsigned *want_why)
{
    for (unsigned i = 0; i < sc->n; i++) {
        if (want_ok[i]) { assert(ready[i] == 1 && live(i) == &storage[i]); continue; }
        unsigned k = key_of(i);
        assert(ready[i] != 1 && live(i) == (k != i && want_ok[k] ? (const void *)&storage[k] : NULL));
        if (want_why[i]) assert(why[i] == want_why[i]);
        else assert(ready[i] == 0 && !why[i]);   /* never tried */
    }
}

enum { A, B, C, D, E, F, G, H, I, J, K };
static const scenario keyed = {
    .n = 11, .names = "ABCDEFGHIJK",
    .family = {[A] = HAO_SWMD_GENERIC, [B] = HAO_SWMD_GENERIC, [C] = HAO_SWMD_GENERIC, [D] = HAO_SWMD_GENERIC,
               [E] = HAO_SWMD_GENERIC, [F] = HAO_SWMD_GENERIC, [G] = HAO_SWMD_WITNESS, [H] = HAO_SWMD_GENERIC,
               [I] = HAO_SWMD_GENERIC, [J] = HAO_SWMD_GENERIC, [K] = HAO_SWMD_WITNESS},
    .depends = {[A] = -1, [B] = -1, [C] = B, [D] = C, [E] = -1, [F] = -1, [G] = A, [H] = -1, [I] = -1, [J] = I, [K] = -1},
    .how = {0},
    .alias = {[A] = -1, [B] = -1, [C] = -1, [D] = -1, [E] = -1, [F] = -1, [G] = -1, [H] = A, [I] = -1, [J] = -1, [K] = -1},
    .enroll_as = {[B] = OTHER, [E] = INCOMPLETE, [F] = NONE},
    .prepare_as = {[I] = GR_RELOCATION},
};

/* Records out of dependency order; dependencies through relocations. P and
 * S come before what they name; Swift refuses Q, so P (names Q by
 * relocation) and R (names P by key) are refused and never answer; S names
 * T by relocation and registers after it. */
enum { P, R, Q, S, T };
static const scenario reordered = {
    .n = 5, .names = "PRQST",
    .family = {[P] = HAO_SWMD_GENERIC, [R] = HAO_SWMD_WITNESS, [Q] = HAO_SWMD_GENERIC, [S] = HAO_SWMD_GENERIC,
               [T] = HAO_SWMD_GENERIC},
    .depends = {[P] = Q, [R] = P, [Q] = -1, [S] = T, [T] = -1},
    .how = {[P] = BY_RELOCATION, [R] = BY_KEY, [S] = BY_RELOCATION},
    .alias = {[P] = -1, [R] = -1, [Q] = -1, [S] = -1, [T] = -1},
    .enroll_as = {[Q] = OTHER},
};

/* Guest-key provenance through packs (src/bridge/swift/swmd_admit.h). PN: a pack of
 * cache objects; PE: an empty pack; GE: a guest generic; PG: a pack naming
 * GE; NN, NE, NG: native generics (cache constructor and arguments) over PN,
 * PE and PG; GN: a guest generic over PN; NNN: names NN. */
enum { PN, PE, GE, PG, NN, NE, NG, GN, NNN };
static const scenario packs = {
    .n = 9, .names = "pegqNEGnM",
    .family = {[PN] = HAO_SWMD_PACK, [PE] = HAO_SWMD_PACK, [GE] = HAO_SWMD_GENERIC, [PG] = HAO_SWMD_PACK,
               [NN] = HAO_SWMD_GENERIC, [NE] = HAO_SWMD_GENERIC, [NG] = HAO_SWMD_GENERIC, [GN] = HAO_SWMD_GENERIC,
               [NNN] = HAO_SWMD_GENERIC},
    .depends = {[PN] = -1, [PE] = -1, [GE] = -1, [PG] = GE, [NN] = PN, [NE] = PE, [NG] = PG, [GN] = PN, [NNN] = NN},
    .how = {[PG] = BY_KEY, [NN] = BY_KEY, [NE] = BY_KEY, [NG] = BY_KEY, [GN] = BY_KEY, [NNN] = BY_KEY},
    .alias = {-1, -1, -1, -1, -1, -1, -1, -1, -1},
    .native = {[PN] = 1, [PE] = 1, [PG] = 1, [NN] = 1, [NE] = 1, [NG] = 1, [NNN] = 1},
};
static const scenario packs_only = {
    .n = 2, .names = "pe",
    .family = {HAO_SWMD_PACK, HAO_SWMD_PACK},
    .depends = {-1, -1},
    .alias = {-1, -1},
    .native = {1, 1},
};

int main(void)
{
    unsigned registered, adopted;
    bool published;

    hao_swmd_provider_map *map = run(&keyed, prepare, &registered, &adopted, &published);
    assert(published && provider.head == map);
    static const unsigned keyed_ok[MAX] = {[A] = 1, [G] = 1, [K] = 1};
    static const unsigned keyed_why[MAX] = {[B] = GR_SWIFT, [C] = GR_DEPENDENCY, [D] = GR_DEPENDENCY, [E] = GR_SWIFT,
                                            [F] = GR_SWIFT, [H] = GR_DUPLICATE, [I] = GR_RELOCATION};
    outcomes(keyed_ok, keyed_why);
    /* Only accepted generic objects not refused before their turn register. */
    static const unsigned keyed_enrolled[MAX] = {[A] = 1, [B] = 1, [E] = 1, [F] = 1};
    for (unsigned i = 0; i < keyed.n; i++) assert(enrolled[i] == keyed_enrolled[i]);
    assert(!prepared[J] && prepared[I] == 1 && prepared[C] == 1 && prepared[D] == 1);
    assert(registered == 3 && adopted == 3);
    /* The published map holds the accepted objects only (A B C D E F G K). */
    assert(map->count == 8);
    for (unsigned k = 0; k < map->count; k++) assert(map->entries[k].constructor != constructor[I]);

    map = run(&reordered, prepare, &registered, &adopted, &published);
    assert(published && provider.head == map);
    static const unsigned reordered_ok[MAX] = {[S] = 1, [T] = 1};
    static const unsigned reordered_why[MAX] = {[P] = GR_DEPENDENCY, [R] = GR_DEPENDENCY, [Q] = GR_SWIFT};
    outcomes(reordered_ok, reordered_why);
    static const unsigned reordered_enrolled[MAX] = {[Q] = 1, [S] = 1, [T] = 1};
    for (unsigned i = 0; i < reordered.n; i++) assert(enrolled[i] == reordered_enrolled[i]);
    assert(registered == 2 && adopted == 2);

    /* Nothing accepted: nothing is published and the provider is untouched. */
    map = run(&reordered, refuse_all, &registered, &adopted, &published);
    assert(!published && registered == 0 && adopted == 0 && provider.head == NULL);
    for (unsigned i = 0; i < reordered.n; i++) assert(ready[i] == 2 || ready[i] == 0);
    free(map);

    /* Provenance through packs: a pack of cache objects (or an empty one)
     * is accepted without a guest key and keeps none; a native generic
     * naming it is refused for no guest key, one naming a pack over a guest
     * object is accepted, and a guest generic over the native pack too.
     * Packs answer nothing and are not in the published map. */
    map = run(&packs, prepare, &registered, &adopted, &published);
    assert(published && provider.head == map);
    assert(ready[PN] == 1 && !guest_keys[PN] && ready[PE] == 1 && !guest_keys[PE]);
    assert(ready[GE] == 1 && guest_keys[GE] && ready[PG] == 1 && guest_keys[PG]);
    assert(ready[NN] == 2 && why[NN] == GR_NO_GUEST_KEY && ready[NE] == 2 && why[NE] == GR_NO_GUEST_KEY);
    assert(ready[NG] == 1 && guest_keys[NG] && ready[GN] == 1 && guest_keys[GN]);
    assert(!prepared[NNN] && ready[NNN] == 0);           /* names a refused object: never tried */
    assert(registered == 6 && adopted == 3 && map->count == 3);
    for (unsigned k = 0; k < map->count; k++) assert(map->entries[k].family == HAO_SWMD_GENERIC);
    for (unsigned i = 0; i < packs.n; i++) if (packs.family[i] == HAO_SWMD_PACK) assert(!live(i));

    /* A pass whose only new objects are packs publishes nothing. */
    map = run(&packs_only, prepare, &registered, &adopted, &published);
    assert(!published && registered == 2 && adopted == 0 && provider.head == NULL);
    free(map);

    printf("swmd_admit: keyed graph 3 registered (A G K), refused B C D E F H I, J never tried; "
           "reordered graph by relocation: S T registered, P R refused under Q; nothing accepted publishes nothing; "
           "packs keep their elements' guest-key bit (native generics over cache-only and empty packs refused, "
           "over a guest element accepted), stay out of the map, and alone publish nothing\n");
    return 0;
}
