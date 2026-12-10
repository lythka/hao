/* Whether a prebuilt generic class instantiation has exactly the form Swift's
 * own instantiation hands to the Objective-C runtime (unrealized), checked
 * word by word against its class descriptor, its generic metadata pattern and
 * its superclass before admission publishes it.
 *
 * A record is the allocation swift_allocateGenericClassMetadata makes: the
 * prefix (layout string, heap destroyer, value witnesses), the class header,
 * its members, then the pattern's extra data (metaclass object, class and
 * metaclass RO data), copied into memory this process owns and can write
 * (the Objective-C runtime writes a class when it realizes it on first use).
 * Every word must be what Swift would have computed:
 *   - extent, address point, class size and flags from the descriptor and
 *     pattern; the destroyer, ivar destroyer and RO method, protocol and
 *     property lists the pattern names; value witnesses of a class;
 *   - isa the record's own metaclass, data word its own RO data with the
 *     Swift bit, empty method caches, RO names null (named lazily);
 *   - the superclass the descriptor names (a symbolic reference to a
 *     non-generic class descriptor), present as static metadata, or Swift's
 *     root object class when it names none, with the metaclass chained to its
 *     metaclass and root metaclass;
 *   - every member word: the superclass's words, then this class's own
 *     vtable entries and overrides, then the key arguments;
 *   - the instance layout Swift's completion computes
 *     (initClassFieldOffsetVector): the metadata's instance size, alignment
 *     and address point, and the RO data's instanceStart and instance size,
 *     every other RO half as the pattern has it;
 *   - its stored properties laid out after the superclass's: the field offset
 *     vector, recomputed from the sizes and alignments in the ivar list, which
 *     follows the extra data in the record (Swift clones it from the pattern),
 *     each entry's offset pointer its vector slot, names and types the
 *     pattern's. The field types' sizes themselves are the capture's, as in a
 *     value record (the entry is bound to the app and the cache).
 * Supported now: no async or coroutine vtable entries,
 * no run-time metadata initialization, no resilient superclass, no packs or
 * value parameters, no compiler static specialization.
 *
 * The check calls neither the Swift nor the Objective-C runtime: no guest or
 * foreign code runs. `readable(ctx, address, length)` says whether bytes outside the
 * record may be read; `static_class(ctx, metadata)` whether a superclass is
 * metadata that every process has at that address (registered by its image
 * at load). */
#ifndef HAO_SWMD_CLASS_H
#define HAO_SWMD_CLASS_H
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef struct {
    bool (*readable)(void *ctx, uintptr_t address, size_t length);
    bool (*static_class)(void *ctx, uintptr_t metadata);
    void *ctx;
    uintptr_t empty_cache;             /* &_objc_empty_cache */
    uintptr_t native_witnesses;        /* &$sBoWV: value witnesses of a native Swift class */
    uintptr_t unknown_witnesses;       /* &$sBOWV: of a class that may have Objective-C ancestry */
    uintptr_t root_class;              /* optional: Swift's object class, superclass of a class that names none */
    bool (*writable)(void *ctx, uintptr_t address, size_t length);   /* optional: data registration may store to */
} hao_swmd_class_env;

/* A class descriptor (kind 16, generic): its generic header's counts. */
const uint16_t *hao_swmd_class_generic_header(uintptr_t descriptor);

/* METADATA is the record's address point; BEFORE and AFTER the bytes of the
 * record before and from it. ARGUMENTS are the KEYS key arguments of the
 * request. Returns NULL when the record is Swift's instantiation, else why not. */
const char *hao_swmd_class_check(uintptr_t metadata, size_t before, size_t after, uintptr_t descriptor,
                                 const uintptr_t *arguments, unsigned keys, const hao_swmd_class_env *env);

/* Registers a checked record with the Objective-C runtime in place, as
 * Swift's own completion does for an instantiation it built before handing it
 * out (swift_instantiateObjCClass: objc_readClassPair). The class stays
 * unrealized and lazily named; the Objective-C runtime realizes it on first
 * use. Then stores each field offset that a global variable carries, where it
 * differs, as completion does. Its superclass must already be registered (static metadata of a loaded
 * image). Takes the Objective-C runtime lock; runs no Swift or guest code.
 * Returns NULL when registered in place, else why not. */
const char *hao_swmd_class_register(uintptr_t metadata);

#endif
