/* Admission order (src/swmd_admit.h): validation refusals, Swift registration
 * refusals (another object, incomplete, none), dependents of a refused object,
 * duplicate keys, and what the live provider answers at every registration. */
#include "../../src/swmd_admit.h"
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

enum { A, B, C, D, E, F, G, H, I, J, K, N };
enum { SAME, OTHER, INCOMPLETE, NONE };
static const char *const name = "ABCDEFGHIJK";
static const unsigned family[N] = {
    [A] = HAO_SWMD_GENERIC, [B] = HAO_SWMD_GENERIC, [C] = HAO_SWMD_GENERIC, [D] = HAO_SWMD_GENERIC,
    [E] = HAO_SWMD_GENERIC, [F] = HAO_SWMD_GENERIC, [G] = HAO_SWMD_WITNESS, [H] = HAO_SWMD_GENERIC,
    [I] = HAO_SWMD_GENERIC, [J] = HAO_SWMD_GENERIC, [K] = HAO_SWMD_WITNESS};
static const int depends[N] = {   /* the one object each names, or -1 */
    [A] = -1, [B] = -1, [C] = B, [D] = C, [E] = -1, [F] = -1, [G] = A, [H] = -1, [I] = -1, [J] = I, [K] = -1};
static const unsigned enroll_as[N] = {[B] = OTHER, [E] = INCOMPLETE, [F] = NONE};
static const unsigned prepare_as[N] = {[I] = GR_RELOCATION};

static hao_swmd_provider provider = {HAO_SWMD_PROVIDER_MAGIC, HAO_SWMD_PROVIDER_VERSION, sizeof(hao_swmd_provider), 0};
static hao_swmd_graph_object objects[N];
static hao_swmd_graph_ref keys[2 * N];
static uintptr_t words[2 * N], requests[2 * N], constructor[N], values[N];
static int storage[N], elsewhere;
static uint8_t ready[N], why[N], guest_keys[N];
static unsigned enrolled[N], prepared[N], registered_now[N];
static hao_swmd_admission admission;

static const void *live(unsigned i)
{
    return hao_swmd_provider_find(&provider, family[i], constructor[i], 1, &words[2 * i + 1]);
}
static unsigned prepare(void *ctx, unsigned i, uintptr_t *candidate)
{
    (void)ctx;
    prepared[i]++;
    if (prepare_as[i]) return prepare_as[i];
    *candidate = (uintptr_t)&storage[i];
    return GR_OK;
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
    enrolled[i]++;
    /* During a registration the provider answers this object and those
     * already registered, nothing else: no later or refused object. */
    for (unsigned j = 0; j < N; j++) {
        unsigned k = j == H ? A : j;   /* H's key is A's */
        const void *want = k == i || registered_now[k] ? (const void *)&storage[k] : NULL;
        if (live(j) != want) fprintf(stderr, "registering %c: %c answers %p, want %p\n", name[i], name[j], live(j), want);
        assert(live(j) == want);
    }
    *state = enroll_as[i] == INCOMPLETE;
    const void *answer = enroll_as[i] == OTHER ? (const void *)&elsewhere : enroll_as[i] == NONE ? NULL : &storage[i];
    if (enroll_as[i] == SAME) registered_now[i] = 1;
    return answer;
}
static void adopted_note(void *ctx, uintptr_t value)
{
    (void)ctx;
    for (unsigned i = 0; i < N; i++) if (value == (uintptr_t)&storage[i]) registered_now[i] = 1;
}
static unsigned refuse_all(void *ctx, unsigned i, uintptr_t *candidate)
{
    (void)ctx; (void)i; (void)candidate;
    return GR_KEY;
}
static int by_constructor(const void *l, const void *r)
{
    const hao_swmd_provider_entry *a = l, *b = r;
    return a->constructor < b->constructor ? -1 : a->constructor > b->constructor;
}

int main(void)
{
    hao_swmd_graph_view view = {0};
    for (unsigned i = 0; i < N; i++) {
        constructor[i] = 0x1000 + 16 * (i == H ? A : i);   /* H repeats A's key */
        objects[i] = (hao_swmd_graph_object){.family = family[i], .key_start = 2 * i, .key_count = 2,
                                             .types = family[i] == HAO_SWMD_GENERIC ? 1 : 0};
        keys[2 * i] = (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_GUEST};
        keys[2 * i + 1] = depends[i] < 0 ? (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_SCALAR, .offset = 7}
                                         : (hao_swmd_graph_ref){.kind = HAO_SWMD_REF_OBJECT, .index = (uint32_t)depends[i]};
        words[2 * i + 1] = depends[i] < 0 ? 7 + (i == H ? A : i) : (uintptr_t)&storage[depends[i]];
        requests[2 * i + 1] = words[2 * i + 1];
    }
    view.objects = objects; view.keys = keys;
    hao_swmd_provider_entry *entries = calloc(N, sizeof *entries);
    for (unsigned i = 0; i < N; i++)
        entries[i] = (hao_swmd_provider_entry){constructor[i], &words[2 * i + 1], NULL, family[i], 1, objects[i].types, i + 1};
    qsort(entries, N, sizeof *entries, by_constructor);
    hao_swmd_provider_entry *by_object[N];
    unsigned object_of[N];
    for (unsigned k = 0; k < N; k++) {
        object_of[k] = entries[k].reserved - 1;
        by_object[object_of[k]] = &entries[k];
        entries[k].reserved = 0;
    }
    hao_swmd_provider_map *map = calloc(1, sizeof *map);
    admission = (hao_swmd_admission){.view = &view, .n = N, .provider = &provider, .map = map, .entries = entries,
                                     .by_object = by_object, .object_of = object_of, .values = values, .requests = requests,
                                     .ready = ready, .why = why, .guest_keys = guest_keys, .prepare = prepare,
                                     .shape = shape, .enroll = enroll, .adopted = adopted_note};
    unsigned registered, adopted;
    bool published;
    assert(hao_swmd_admit(&admission, &registered, &adopted, &published) && published);

    static const unsigned expect_why[N] = {[B] = GR_SWIFT, [C] = GR_DEPENDENCY, [D] = GR_DEPENDENCY, [E] = GR_SWIFT,
                                           [F] = GR_SWIFT, [H] = GR_DUPLICATE, [I] = GR_RELOCATION};
    static const unsigned expect_ok[N] = {[A] = 1, [G] = 1, [K] = 1};
    for (unsigned i = 0; i < N; i++) {
        if (expect_ok[i]) assert(ready[i] == 1 && live(i) == &storage[i]);
        else assert(ready[i] != 1 && live(i) == (i == H ? (const void *)&storage[A] : NULL));
        if (expect_why[i]) assert(why[i] == expect_why[i]);
        if (!expect_ok[i] && !expect_why[i]) assert(ready[i] == 0 && !why[i]);   /* J: never tried */
    }
    /* Only accepted generic objects not refused before their turn register. */
    static const unsigned expect_enrolled[N] = {[A] = 1, [B] = 1, [E] = 1, [F] = 1};
    for (unsigned i = 0; i < N; i++) assert(enrolled[i] == expect_enrolled[i]);
    assert(!prepared[J] && prepared[I] == 1 && prepared[C] == 1 && prepared[D] == 1);
    assert(registered == 3 && adopted == 3);
    unsigned first_registered = registered, first_adopted = adopted;
    /* The published map holds the accepted objects only (A B C D E F G K). */
    assert(map->count == 8 && provider.head == map);
    for (unsigned k = 0; k < map->count; k++) assert(map->entries[k].constructor != constructor[I]);

    /* Nothing accepted: nothing is published and the provider is untouched. */
    const hao_swmd_provider_map *before = provider.head;
    hao_swmd_provider_entry *one = calloc(1, sizeof *one);
    *one = (hao_swmd_provider_entry){constructor[I], &words[2 * I + 1], NULL, family[I], 1, 1, 0};
    hao_swmd_graph_object only = objects[I];
    hao_swmd_graph_view single = {.objects = &only, .keys = keys};
    hao_swmd_provider_entry *single_by[1] = {one};
    unsigned single_of[1] = {0};
    uint8_t r1[1] = {0}, w1[1] = {0}, g1[1] = {0};
    uintptr_t v1[1] = {0};
    hao_swmd_provider_map *map2 = calloc(1, sizeof *map2);
    hao_swmd_admission none = admission;
    none.view = &single; none.n = 1; none.map = map2; none.entries = one; none.by_object = single_by;
    none.object_of = single_of; none.values = v1; none.ready = r1; none.why = w1; none.guest_keys = g1;
    none.prepare = refuse_all;
    assert(hao_swmd_admit(&none, &registered, &adopted, &published));
    assert(!published && registered == 0 && adopted == 0 && provider.head == before && r1[0] == 2 && w1[0] == GR_KEY);
    free(map2);

    printf("swmd_admit: %u registered, %u adopted; refusals: B C D E F H I; J never tried; visibility held at %u registrations\n",
           first_registered, first_adopted, enrolled[A] + enrolled[B] + enrolled[E] + enrolled[F]);
    (void)name;
    return 0;
}
