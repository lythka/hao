// Registration of hao-added generic class records before Swift receives them (the metadata contract, section 4.3,
// CLASSES.md). Swift's GenericCacheEntry::allocate treats a prespecialization hit as Complete and runs no completion,
// so it never calls objc_readClassPair for it. The cache's metadata redirect (swift-witness-runtime.c) therefore
// passes every hit through hao_class_ready: a listed record is returned only after it was registered with
// Objective-C in this process, once, its superclass ready first; a record whose registration fails is never returned
// (0: Swift constructs the key itself), now or later in the process.
//
// Superclass readiness: a listed superclass record is registered first (the same steps); any other superclass must be
// a class in an image this process loaded (dyld_image_header_containing_address: Objective-C registered it when the
// image was mapped, or it is one of Apple's prespecialized classes in libswiftPrespecialized, which Objective-C
// realizes lazily exactly as Swift returns them); anything else refuses the record.
//
// Waiting and reentry: a record being registered by another thread is waited for (yield); the registering thread
// holds no lock of its own across objc_readClassPair. A lookup on the registering thread for a record that thread is
// registering (a callback from inside objc_readClassPair, or a superclass edge back into its own chain) is refused,
// never waited for: owners[] records the claimant (pthread_self), so a reentry through another hao_class_ready call
// on the same thread is recognized too.
//
// Field offset globals: a generic class's completion also stores each field offset that does not depend on generic
// arguments into the field's global offset variable when it differs (Swift Metadata.cpp initGenericObjCClass), and code
// reaches such a field through that global. A record runs no completion, so after its Objective-C registration the
// listed globals of record INDEX (globals[2*g] = address, globals[2*g+1] = the record's offset, for g from
// global_starts[INDEX] to global_starts[INDEX+1]) are written where they differ, before the record is marked
// registered: no thread is handed the record before they hold its offsets, as with Swift's own completion.
//
// The table lives in the witness runtime's writable data page, so its state and owner words are per process (copy
// on write). Plain C with no library calls of its own: the cache runtime links it freestanding, and the host fixture
// (tests/swift-class-registration.c) builds the same code for arm64 and x86_64.
#ifndef SWIFT_CLASS_REGISTRATION_H
#define SWIFT_CLASS_REGISTRATION_H
#include <stddef.h>
#include <stdint.h>

enum { HAO_CLASS_NEW = 0, HAO_CLASS_REGISTERING = 1, HAO_CLASS_REGISTERED = 2, HAO_CLASS_REFUSED = 3 };
enum { HAO_CLASS_CHAIN = 64 };      // superclass records followed at most

typedef const void *HaoClassRegister(const void *cls, const void *image_info);    // objc_readClassPair
typedef int HaoClassYield(void);                                                    // sched_yield
typedef const void *HaoClassSelf(void);                                             // pthread_self
typedef const void *HaoClassContaining(const void *address);   // dyld_image_header_containing_address

struct HaoClassRegistration {
    const uintptr_t *classes;       // the records' address points, sorted ascending, unique
    size_t count;
    uint32_t *states;               // one per record, HAO_CLASS_NEW in the cache file
    uintptr_t *owners;              // one per record: the registering thread (0 in the cache file)
    HaoClassRegister *register_class;
    HaoClassYield *yield;
    HaoClassSelf *self;
    HaoClassContaining *containing;
    const void *image_info;         // objc_image_info {0, 0}, as swift_instantiateObjCClass passes (Swift caab90f7)
    const uint32_t *global_starts;  // count + 1 indices into globals (pairs), or null: no record has a global to set
    const uintptr_t *globals;       // pairs: a field offset global's address, the record's offset for that field
};

static inline size_t hao_class_index(const struct HaoClassRegistration *r, uintptr_t value) {
    size_t low = 0, high = r->count;
    while (low < high) {
        size_t mid = low + (high - low) / 2;
        if (r->classes[mid] < value) low = mid + 1;
        else high = mid;
    }
    return low < r->count && r->classes[low] == value ? low : r->count;
}

static inline void hao_class_wait(const struct HaoClassRegistration *r) {
    if (r->yield) { r->yield(); return; }
#if defined(__x86_64__)
    __builtin_ia32_pause();
#elif defined(__arm64__) || defined(__aarch64__)
    __asm__ volatile("yield");
#endif
}

// 1 when record INDEX is registered in this process (registering it now if no thread has), else 0.
static inline int hao_class_register_index(const struct HaoClassRegistration *r, size_t index, unsigned depth) {
    uint32_t *state = &r->states[index];
    uintptr_t me = r->self ? (uintptr_t)r->self() : 0;
    for (;;) {
        uint32_t now = __atomic_load_n(state, __ATOMIC_ACQUIRE);
        if (now == HAO_CLASS_REGISTERED) return 1;
        if (now == HAO_CLASS_REFUSED) return 0;
        if (now == HAO_CLASS_NEW) {
            uint32_t expected = HAO_CLASS_NEW;
            if (__atomic_compare_exchange_n(state, &expected, HAO_CLASS_REGISTERING, 0, __ATOMIC_ACQ_REL,
                                            __ATOMIC_ACQUIRE))
                break;
            continue;
        }
        if (!me || __atomic_load_n(&r->owners[index], __ATOMIC_ACQUIRE) == me)
            return 0;                                   // this thread is registering it: reentry, never wait on itself
        hao_class_wait(r);                              // another thread is registering it
    }
    __atomic_store_n(&r->owners[index], me, __ATOMIC_RELEASE);
    const uintptr_t *metadata = (const uintptr_t *)r->classes[index];
    int ok = depth < HAO_CLASS_CHAIN && r->register_class != 0 && me != 0 && metadata[1] != 0;
    if (ok) {
        size_t super = hao_class_index(r, metadata[1]);
        if (super < r->count) ok = hao_class_register_index(r, super, depth + 1);
        else ok = r->containing && r->containing((const void *)metadata[1]) != 0;
    }
    if (ok) ok = r->register_class(metadata, r->image_info) == (const void *)metadata;
    if (ok && r->global_starts)
        for (uint32_t g = r->global_starts[index]; g < r->global_starts[index + 1]; g++) {
            uintptr_t *global = (uintptr_t *)r->globals[2 * g], value = r->globals[2 * g + 1];
            if (__atomic_load_n(global, __ATOMIC_RELAXED) != value) __atomic_store_n(global, value, __ATOMIC_RELAXED);
        }
    __atomic_store_n(state, ok ? HAO_CLASS_REGISTERED : HAO_CLASS_REFUSED, __ATOMIC_RELEASE);
    return ok;
}

// VALUE (a metadata lookup hit) when it is not a listed record or the record is registered in this process; 0 when
// the record's registration failed (the caller returns 0: Swift constructs the key).
static inline const void *hao_class_ready(const struct HaoClassRegistration *r, const void *value) {
    if (!r->count || !value) return value;
    size_t index = hao_class_index(r, (uintptr_t)value);
    if (index == r->count) return value;
    return hao_class_register_index(r, index, 0) ? value : 0;
}
#endif
