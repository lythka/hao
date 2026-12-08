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
 *    map answers nothing yet. Pack objects answer no lookup and are not in
 *    it: a pass that accepts only packs (a later pass that finds every
 *    record in an earlier map) publishes nothing and retains nothing.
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
 * Their keys are in the published map by then and change while it is
 * published; that is safe only because every lookup of a map
 * (hao_swmd_provider_find, which the cache's lookup shares) loads an entry's
 * value with acquire and skips an empty one before it reads the entry's key
 * words, and step 3 rewrites them before the release store of the dependent's
 * value. A pack's guest-key bit is its elements' (prepare), so a record over
 * packs of cache objects only, or over an empty pack, still needs its own
 * guest reference: packs do not lend provenance.
 *
 * At first request (provider version 3, hao/swmd_provider.h `miss`). At launch
 * only the witness and auxiliary objects and the generic objects they name
 * are admitted as above; every other generic object is deferred
 * (hao_swmd_admit_defer): no work for it at launch. The cache's generic lookup
 * calls the hook on the allocating owner of a key Swift is about to build,
 * after every map missed; hao_swmd_admit_request finds the key's object
 * through a key index (built at the first request, not at launch) and decides
 * it once: admitted, it is returned to that owner, which makes it canonical
 * exactly as it does a catalog object (no other thread can hold an object for
 * the key: Swift reserved it, and other requesters wait for the owner); refused,
 * 0 is returned and Swift constructs the type, for good. Before admitting it:
 * every object it names is canonical (a witness or auxiliary one published at
 * launch; a generic one asked of Swift, without blocking, and answered as
 * exactly that object, complete: its own owner's hook decided it), the object
 * passes the same checks (prepare, shape: arguments ready now) and the
 * request's witness arguments have the record's conformances. No lock is held
 * across a Swift call; an object is prepared only by the thread deciding it.
 *
 * Companions. A witness or auxiliary object launch could not try, because an
 * object its key names was not ready, is decided with that object, its host:
 * the deferred generic object in its key (or the host of a companion there).
 * Nobody can ask for a key holding the host's address before the host is
 * returned, so its owner sets the companions' values first and no answer is
 * ever replaced. Their entries are in a map published at launch, empty; a
 * companion refused leaves its entry empty and Swift builds that one, the host
 * is admitted all the same. Companions may name further objects, which the
 * owner then asks Swift for while it holds the host's key, so those waits need
 * an order too: hosts are ordered with everything their companions name, and a
 * companion that would close a cycle is refused (order_hosts).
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
    GR_CONSTRUCTOR, GR_CLASS_EXISTENTIAL, GR_LAYOUT, GR_SWIFT, GR_DUPLICATE, GR_LATE, GR_PACK,
    GR_DEFERRED, GR_WITNESS_ARGUMENTS, GR_CLASS_LAYOUT, GR_CLASS_REGISTER, GR_COUNT
};
/* An object's state (hao_swmd_admission.ready). Read and written atomically
 * once a first-request hook is installed. */
enum { HAO_SWMD_UNTRIED, HAO_SWMD_ACCEPTED, HAO_SWMD_REFUSED, HAO_SWMD_DEFERRED, HAO_SWMD_DECIDING,
       HAO_SWMD_PUBLISHING };   /* value final, for its host's companions only (below) */

/* The key index for first requests: generic objects by their constructor and
 * type arguments, each as a normalized reference (kind and offset: guest,
 * cache, scalar; kind object and index: another record's object). */
typedef struct {
    uint32_t *slots, mask;          /* object + 1 by key hash (open addressing); 0 empty */
    uint64_t *constructors;         /* normalized constructors (kind << 56 | offset), 0 empty */
    uint32_t *types, cmask;         /* the type-argument count of each constructor's objects */
} hao_swmd_key_index;

typedef struct {
    const hao_swmd_graph_view *view; /* objects, keys and relocations: the dependencies */
    unsigned n;                      /* objects */
    hao_swmd_provider *provider;     /* the live provider */
    hao_swmd_provider_map *map;      /* this graph's map, private until published */
    hao_swmd_provider_entry *entries;/* entries sorted by constructor (value NULL); replaced by the published array */
    unsigned entry_count;            /* entries' length: every object (0: n), or every object not deferred */
    hao_swmd_provider_entry **by_object; /* object -> its entry; NULL afterwards for an object not in the published map */
    const unsigned *object_of;       /* sorted entry -> object */
    uintptr_t *values;               /* object -> its value once accepted */
    const uintptr_t *requests;       /* per key word: the request's form (witness arguments by table) */
    uint8_t *ready;                  /* object: 0 untried, 1 accepted then registered, 2 refused */
    uint8_t *why;                    /* object: GR_* when refused */
    uint8_t *guest_keys;             /* object: its key depends on the guest image (prepare's bit) */
    uint8_t *settled;                /* optional, object: its value is final (an earlier map's, or registered) */
    bool late;                       /* a pass after launch: publish generic (and pack) objects only */
    void *ctx;
    /* References, relocations and argument normalization of one object; on
     * GR_OK *candidate is its storage and its request words are filled, and
     * *guest_key says whether its key names the guest image: directly, or
     * through an accepted object whose own bit says so. Admission stores that
     * bit as the object's guest_keys entry, never more: a pack object needs
     * none to be accepted (it answers nothing) and keeps its elements' bit;
     * every other object without one is refused (GR_NO_GUEST_KEY). */
    unsigned (*prepare)(void *ctx, unsigned object, uintptr_t *candidate, bool *guest_key);
    unsigned (*shape)(void *ctx, unsigned object, const uintptr_t *request);
    /* Swift's registration of a generic object: the value Swift answers. */
    const void *(*enroll)(void *ctx, unsigned object, uintptr_t constructor, const uintptr_t *request,
                          uintptr_t *state);
    void (*adopted)(void *ctx, uintptr_t value);
    /* A pack object's final value, from its CANDIDATE (swmd_pack.h); false
     * refuses it (GR_PACK) and what names it. Required when a graph has packs. */
    bool (*settle)(void *ctx, unsigned object, uintptr_t candidate, uintptr_t *value);
    /* Optional: called once per accepted object right before its value is
     * set (nothing can return it yet), at launch, in a later pass or at its first
     * request before it is returned; GR_OK, or why it is refused. */
    unsigned (*publish)(void *ctx, unsigned object, uintptr_t candidate);
    /* First requests only. A generic object's key as Swift is asked for it:
     * KEY[0] its constructor, then its request words as prepare fills them,
     * computed without writing anything else (for an object named by the one
     * being decided, which another thread may be deciding). */
    bool (*request)(void *ctx, unsigned object, uintptr_t *key);
    /* An address as a normalized reference (kind HAO_SWMD_REF_GUEST, _CACHE,
     * or _OBJECT for an accepted object's value); false: no record names it. */
    bool (*normalize)(void *ctx, uintptr_t address, hao_swmd_graph_ref *out);
    /* Optional, per object: the request is compared word for word (a record
     * with parameter packs: no witness normalization, swmd_pack.h). */
    const uint8_t *exact;
    hao_swmd_key_index index;       /* built by the first request */
    /* Companions (above), built with the index: per object, its host + 1 (0:
     * none); per host, its first companion + 1; per companion, the next + 1.
     * by_object then holds each companion's entry in the launch-published map;
     * without by_object no object is a companion. */
    uint32_t *host, *companions, *next;
    int index_state;                /* atomic: 0 none, 1 building, 2 built, 3 failed */
} hao_swmd_admission;

/* Runs 1-3. false: no memory before anything was published (nothing is). On
 * true, *published says whether a map was published (none when no object
 * was accepted); its entries array replaces a->entries and is owned by it. */
bool hao_swmd_admit(hao_swmd_admission *a, unsigned *registered, unsigned *adopted, bool *published);

/* Before hao_swmd_admit at launch with a first-request hook: every generic
 * object no witness or auxiliary object names, directly or through other
 * objects, becomes DEFERRED (why GR_DEFERRED). Returns how many. */
unsigned hao_swmd_admit_defer(hao_swmd_admission *a);

/* The hook's decision for a request (Swift's descriptor and argument words):
 * the record's object, or 0. *decided says whether this call decided an
 * object (true) or found no record for the key / an object decided before. */
const void *hao_swmd_admit_request(hao_swmd_admission *a, uintptr_t descriptor, const void *const *arguments,
                                   bool *decided);

#endif
