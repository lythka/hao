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

#endif
