/* Whether a guest type with singleton (in-place) metadata initialization has
 * completed, read from its descriptor's SingletonMetadataCache the way the
 * Swift ABI lets clients read it (include/swift/ABI/Metadata.h): the runtime
 * release-stores the metadata pointer there only once the type, and every
 * type it depends on, is complete. A zero word means not yet (or in progress).
 *
 * Supported: non-generic structs and enums (the trailing
 * SingletonMetadataInitialization at descriptor+28) and non-generic classes
 * without a resilient superclass (descriptor+44). Its IncompleteMetadata
 * pointer must name this very object, which proves the layout and that the
 * metadata is initialized in place. A class with a resilient superclass has a
 * ResilientPattern there instead and its metadata is relocated: unsupported.
 *
 * Nothing here calls the Swift or Objective-C runtime: no guest code runs.
 * `readable(ctx, address, length)` says whether the bytes may be read. */
#ifndef HAO_SWMD_READY_H
#define HAO_SWMD_READY_H
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

bool hao_swmd_singleton_complete(uintptr_t metadata, bool (*readable)(void *ctx, uintptr_t address, size_t length),
                                 void *ctx);
/* METADATA is such a type, complete or not: its address is canonical from the
 * start. Enough for an object that holds the address and nothing of the type's
 * layout (a witness table, a metatype, a function type), which Swift too makes
 * from incomplete metadata. */
bool hao_swmd_singleton_in_place(uintptr_t metadata, bool (*readable)(void *ctx, uintptr_t address, size_t length),
                                 void *ctx);
/* METADATA is a non-generic Swift class without metadata initialization that
 * the Objective-C runtime has realized, as Swift's accessor has it do
 * (swift_getInitializedObjCClass) before the class counts as complete. Its data
 * word names the image's RO data, in [LO, HI), until realization replaces it
 * with the runtime's own (low bits kept). */
bool hao_swmd_class_realized(uintptr_t metadata, uintptr_t lo, uintptr_t hi,
                             bool (*readable)(void *ctx, uintptr_t address, size_t length), void *ctx);

/* Foreign (imported C) metadata: the guest image carries its own copy of each
 * imported type it uses, and Swift makes one copy canonical per process, the
 * first one passed to swift_getForeignTypeMetadata (MetadataInitialization
 * "foreign"). A guest copy is accepted as a record's argument only when that
 * function, called by the app itself, answered exactly this copy, complete:
 * the runtime observes the answer at the guest's call (src/objc.c) and never
 * calls the function itself, so it never changes which copy wins.
 *
 * hao_swmd_foreign_type: METADATA is a non-generic foreign struct (0x200),
 * enum (0x201) or foreign class (0x203) whose descriptor (word 1) says
 * foreign initialization. */
bool hao_swmd_foreign_type(uintptr_t metadata, bool (*readable)(void *ctx, uintptr_t address, size_t length),
                           void *ctx);
/* Observation starts for copies in [lo, hi) (the main guest image's range). */
void hao_swmd_foreign_track(uintptr_t lo, uintptr_t hi);
/* The guest's call of swift_getForeignTypeMetadata(request, CANDIDATE)
 * answered ANSWER with STATE (0: complete). Only the first final answer for
 * a candidate is kept: the copy itself complete, or another copy. Lock-free;
 * a full table keeps nothing more (those copies then stay unaccepted). */
void hao_swmd_foreign_note(uintptr_t candidate, uintptr_t answer, uintptr_t state);
/* The app's own uniquing answered METADATA itself, complete. */
bool hao_swmd_foreign_canonical(uintptr_t metadata);

#endif
