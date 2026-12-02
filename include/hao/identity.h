#ifndef HAO_IDENTITY_H
#define HAO_IDENTITY_H
#include <stdbool.h>
#include <stdint.h>
/* Addresses refer to mapped guest segments, not a reserved span or code alias.
 * The loader retains image metadata/path storage after release; readers may
 * retain these pointers as they can retain a native dladdr result. */
typedef struct {
    const char *path;
    const void *header;
    intptr_t slide;
} hao_identity_info;
typedef bool (*hao_identity_lookup_fn)(const void *, hao_identity_info *);
void hao_identity_set_image_lookup(hao_identity_lookup_fn lookup);
bool hao_identity_guest_image(const void *address, hao_identity_info *info);
/* dladdr's dli_sname/dli_saddr for a guest address (published separately, so either library may be
 * older than the other: an identity library without the setter keeps answering without symbols) */
typedef bool (*hao_identity_symbol_fn)(const void *, const char **, const void **);
void hao_identity_set_symbol_lookup(hao_identity_symbol_fn lookup);
bool hao_identity_guest_symbol(const void *address, const char **name, const void **addr);
/* The guest images in load order, for native code outside the OS and hao (process_identity.c, the dyld
 * index functions): with info NULL the count, else image `index` (false past the end). */
typedef uint32_t (*hao_identity_list_fn)(uint32_t index, hao_identity_info *info);
void hao_identity_set_image_list(hao_identity_list_fn list);
uint32_t hao_identity_guest_list(uint32_t index, hao_identity_info *info);
/* A counter that changes after an Objective-C method is added or replaced through class_addMethod or
 * class_replaceMethod (outside the shared cache) or an image is loaded: message records (objc.c) recheck
 * a method's types only after it moved. hao_identity_methods_changed moves it for changes libhao makes. */
const uint64_t *hao_identity_method_epoch(void);
void hao_identity_methods_changed(void);
#endif
