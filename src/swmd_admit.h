/* Admission order for a guest metadata graph: which objects become visible
 * through the cache provider, and when (docs/swift-metadata.md, "Admission").
 *
 * The checks of one object (references, relocations, shape) and Swift's
 * registration are callbacks, so the order, publication and withdrawal rules
 * below are the same code in the runtime and in tests/host/swmd_admit.c.
 *
 * 1. Every object is checked against a private map nothing else can reach.
 *    An object is tried only after every object it names was accepted; one
 *    naming a refused object is never tried (reason: dependency).
 * 2. One map of the accepted objects is published, every value empty: the
 *    map answers nothing yet.
 * 3. In dependency order, each object's value is set only when every object
 *    it names is registered. Just before, `publish` (when given) prepares it
 *    for use by others (a class record is registered with the Objective-C
 *    runtime, as Swift's own completion does before it hands a class out); a
 *    refusal there refuses the object before any value is set. A generic
 *    object is then registered through Swift's cache, which must answer
 *    exactly this object, complete. If it does not, the value is cleared and
 *    every object depending on it is refused; those were never set, so no
 *    lookup ever returned them.
 *
 * The one object whose registration fails was answerable only during its own
 * registration call. Its storage is never freed.
 *
 * Launch admission runs on the main image's loading thread before that image
 * is registered with Swift or the Objective-C runtime and before any of its
 * initializers or code: every key names that image, and nothing outside this
 * call can yet form one, so every family may be published.
 *
 * A later pass (`late`) runs while the app's threads construct types. Only a
 * generic object may then be published: Swift reserves a cache entry per key
 * and only that entry's allocating owner consults the provider, so either an
 * object the app already has wins registration (and the candidate, never
 * returned to anyone, is withdrawn) or the candidate becomes the one canonical
 * object. Witness tables and auxiliary objects are answered by the provider
 * directly, outside any Swift cache: publishing one late could replace an
 * object the app already holds, so a late pass refuses them (GR_LATE) and
 * never tries what names them. Objects published by an earlier map are reused.
 *
 * A pack object (graph version 3, swmd_pack.h) answers no lookup: its value is
 * Swift's own uniqued pack for its elements, obtained by `settle` only when
 * every element is final, so it may be admitted late too. At check time its
 * value may be provisional (an element is not registered yet); `settle` then
 * runs in step 3, after the elements registered and before any object naming
 * the pack has a value, and replaces the provisional word in those objects.
 */
#ifndef HAO_SWMD_ADMIT_H
#define HAO_SWMD_ADMIT_H
#include "hao/swmd_graph.h"
#include "hao/swmd_provider.h"
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

/* Why a record stayed unregistered (printed with the load summary). */
enum {
    GR_OK, GR_DEPENDENCY, GR_KEY, GR_NO_GUEST_KEY, GR_RELOCATION, GR_ARGUMENTS,
    GR_GUEST_TYPE, GR_VALUE_WITNESSES, GR_KEY_MISMATCH, GR_GENERIC_LAYOUT,
    GR_CONSTRUCTOR, GR_CLASS_EXISTENTIAL, GR_LAYOUT, GR_SWIFT, GR_DUPLICATE, GR_LATE, GR_PACK, GR_CLASS_LAYOUT,
    GR_CLASS_REGISTER, GR_COUNT
};

typedef struct {
    const hao_swmd_graph_view *view; /* objects, keys and relocations: the dependencies */
    unsigned n;                      /* objects */
    hao_swmd_provider *provider;     /* the live provider */
    hao_swmd_provider_map *map;      /* this graph's map, private until published */
    hao_swmd_provider_entry *entries;/* n entries sorted by constructor (value NULL); replaced by the published array */
    hao_swmd_provider_entry **by_object; /* object -> its entry; NULL afterwards for an object not in the published map */
    const unsigned *object_of;       /* sorted entry -> object */
    uintptr_t *values;               /* object -> its value once accepted */
    const uintptr_t *requests;       /* per key word: the request's form (witness arguments by table) */
    uint8_t *ready;                  /* object: 0 untried, 1 accepted then registered, 2 refused */
    uint8_t *why;                    /* object: GR_* when refused */
    uint8_t *guest_keys;             /* object: its value's key depends on the guest image */
    uint8_t *settled;                /* optional, object: its value is final (an earlier map's, or registered) */
    bool late;                       /* a pass after launch: publish generic (and pack) objects only */
    void *ctx;
    /* References, relocations and argument normalization of one object; on
     * GR_OK *candidate is its storage and its request words are filled. */
    unsigned (*prepare)(void *ctx, unsigned object, uintptr_t *candidate);
    unsigned (*shape)(void *ctx, unsigned object, const uintptr_t *request);
    /* Swift's registration of a generic object: the value Swift answers. */
    const void *(*enroll)(void *ctx, unsigned object, uintptr_t constructor, const uintptr_t *request,
                          uintptr_t *state);
    void (*adopted)(void *ctx, uintptr_t value);
    /* A pack object's final value, from its CANDIDATE (swmd_pack.h); false
     * refuses it (GR_PACK) and what names it. Required when a graph has packs. */
    bool (*settle)(void *ctx, unsigned object, uintptr_t candidate, uintptr_t *value);
    /* Optional: called once per accepted object right before its value is
     * set (nothing can return it yet); GR_OK, or why it is refused. */
    unsigned (*publish)(void *ctx, unsigned object, uintptr_t candidate);
} hao_swmd_admission;

/* Runs 1-3. false: no memory before anything was published (nothing is). On
 * true, *published says whether a map was published (none when no object
 * was accepted); its entries array replaces a->entries and is owned by it. */
bool hao_swmd_admit(hao_swmd_admission *a, unsigned *registered, unsigned *adopted, bool *published);

#endif
