/*
 * hao — HAO_DLSYM("name"): dlsym(RTLD_DEFAULT, "name") looked up once per
 * call site. RTLD_DEFAULT walks every loaded image's export trie (through
 * libhao_identity's dlsym interposer), and the Swift value code names the
 * same libswiftCore, Foundation and CoreGraphics symbols on every value it
 * converts: per call, that walk was most of Dock's and ControlCenter's CPU
 * time in their layout passes. A found address is kept (the libraries that
 * define these symbols are never unloaded). The name must be a string
 * literal: the cache belongs to the call site, not the name. No
 * thread-local storage: static words per site, written atomically (two
 * threads racing store the same answer).
 *
 * A miss is kept only while it cannot change: hao_dlsym_miss (runtime.c)
 * remembers it with dyld's image-add count when no loaded image's export
 * trie has the name at all. Only a new image can then make it visible, and
 * every image add moves the count. When some loaded image does export it
 * (a library opened RTLD_LOCAL, which dlopen RTLD_GLOBAL may promote
 * without a new image), the miss is asked again on every call.
 */
#ifndef HAO_DLSYM_ONCE_H
#define HAO_DLSYM_ONCE_H

#include <dlfcn.h>
#include <stdint.h>

/* the address, or NULL; *none holds 1 + the image-add count at which no loaded image exported name */
void *hao_dlsym_miss(void **site, uint64_t *none, const char *name);

void *hao_dlsym(const char *name);   /* NULL for a lookup nested in one on this thread (runtime.c) */

#define HAO_DLSYM(name) (__extension__({                                          \
    static void *hao_dlsym_site_;                                                 \
    static uint64_t hao_dlsym_none_;                                              \
    void *hao_dlsym_v_ = __atomic_load_n(&hao_dlsym_site_, __ATOMIC_RELAXED);     \
    if (__builtin_expect(!hao_dlsym_v_, 0))                                       \
        hao_dlsym_v_ = hao_dlsym_miss(&hao_dlsym_site_, &hao_dlsym_none_, "" name); \
    hao_dlsym_v_; }))

#endif
