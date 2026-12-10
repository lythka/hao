/* Native Foundation/CFBundle must be able to open an ARM-only guest bundle.
 * dyld owns native handles; the runtime owns only explicitly recognized guest
 * handles. The hook is enabled after the guest main image has been verified. */
#include "hao/native_bundle.h"
#include "hao/identity.h"
#include <dlfcn.h>
#include <pthread.h>
#include <objc/runtime.h>
#include <objc/message.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static hao_bundle_open_fn guest_open;
static hao_bundle_sym_fn guest_sym;
static hao_bundle_close_fn guest_close;
static hao_bundle_class_fn guest_class;
static hao_bundle_sym2_fn guest_sym2;
static hao_bundle_expand_fn guest_expand;
static hao_bundle_open2_fn guest_open2;
static atomic_bool enabled;
static hao_bundle_principal_fn guest_principal;
static Class (*principal_original)(id, SEL);
static pthread_once_t principal_once = PTHREAD_ONCE_INIT;
static char principal_key;

static Class bundle_principalClass(id receiver, SEL selector)
{
    Class answer = principal_original(receiver, selector);
    if (answer) return answer;
    answer = (Class)objc_getAssociatedObject(receiver, &principal_key);
    if (answer) return answer;
    hao_bundle_principal_fn lookup = __atomic_load_n(&guest_principal, __ATOMIC_ACQUIRE);
    if (!lookup) return Nil;
    id path = ((id (*)(id, SEL))objc_msgSend)(receiver, sel_registerName("executablePath"));
    const char *file = ((const char *(*)(id, SEL))objc_msgSend)(path, sel_registerName("fileSystemRepresentation"));
    answer = (Class)lookup(file);
    /* Guest bundle code and its registered classes remain resident. Never
     * cache nil: a later successful load can make the answer available. */
    if (answer) objc_setAssociatedObject(receiver, &principal_key, (id)answer, OBJC_ASSOCIATION_ASSIGN);
    return answer;
}
static void principal_install(void)
{
    Class cls = objc_getClass("NSBundle");
    SEL selector = sel_registerName("principalClass");
    Method method = class_getInstanceMethod(cls, selector);
    principal_original = (Class (*)(id, SEL))method_getImplementation(method);
    class_replaceMethod(cls, selector, (IMP)bundle_principalClass, method_getTypeEncoding(method));
    hao_identity_methods_changed();
}
static void principal_install_if_available(void)
{
    if (__atomic_load_n(&guest_principal, __ATOMIC_ACQUIRE) && objc_getClass("NSBundle"))
        pthread_once(&principal_once, principal_install);
}
void hao_identity_set_bundle_principal(hao_bundle_principal_fn lookup)
{
    __atomic_store_n(&guest_principal, lookup, __ATOMIC_RELEASE);
    principal_install_if_available();
}
static pthread_key_t error_key;
static pthread_once_t error_once = PTHREAD_ONCE_INIT;
struct error_state { int pending; char text[1024]; };
static void error_init(void) { pthread_key_create(&error_key, free); }
static struct error_state *error_state(void)
{
    pthread_once(&error_once, error_init);
    struct error_state *s = pthread_getspecific(error_key);
    if (!s) { s = calloc(1, sizeof *s); if (s) pthread_setspecific(error_key, s); }
    return s;
}
static void set_error(const char *text)
{
    struct error_state *s = error_state();
    if (s) { s->pending = text != NULL; if (text) snprintf(s->text, sizeof s->text, "%s", text); }
}
hao_real_dlopen_fn hao_identity_bundle_hooks(hao_bundle_open_fn o, hao_bundle_sym_fn s, hao_bundle_close_fn c, hao_bundle_class_fn i)
{
    guest_open = o; guest_sym = s; guest_close = c; guest_class = i;
    atomic_store_explicit(&enabled, true, memory_order_release);
    return dlopen; /* references inside this interposing image are the original */
}
hao_real_dlopen_fn hao_identity_bundle_hooks2(hao_bundle_open2_fn o, hao_bundle_sym2_fn s, hao_bundle_close_fn c,
                                              hao_bundle_class_fn i, hao_bundle_expand_fn e)
{
    guest_open2 = o; guest_sym2 = s; guest_close = c; guest_class = i; guest_expand = e;
    atomic_store_explicit(&enabled, true, memory_order_release);
    return dlopen;
}
static void *bundle_dlopen(const char *path, int mode)
{
    if (!atomic_load_explicit(&enabled, memory_order_acquire)) return dlopen(path, mode);
    principal_install_if_available();
    /* dyld expands @rpath, @loader_path and @executable_path against its caller, which is this image: for a
     * guest caller the runtime expands them against the guest image that called (dyld's rules) */
    char expanded[1024];
    if (path && path[0] == '@' && guest_expand && guest_expand(path, __builtin_return_address(0), expanded, sizeof expanded) > 0)
        path = expanded;
    set_error(NULL);
    /* The runtime selects guest-owned ARM libraries before dyld can open their native slice.
     * An error from a selected guest image is final, including signature/library-validation failure. */
    char early[1024] = "";
    void *h = guest_open2 ? guest_open2(path, mode, __builtin_return_address(0), early, sizeof early) : NULL;
    if (h || early[0]) {
        if (!h) set_error(early);
        return h;
    }
    h = dlopen(path, mode);
    if (h || !path) return h;
    const char *native = dlerror();
    char original[1024], why[1024] = "";
    snprintf(original, sizeof original, "%s", native ? native : "dlopen failed");
    h = guest_open2 ? guest_open2(path, mode, NULL, why, sizeof why) : guest_open(path, mode, why, sizeof why);
    if (!h) set_error(why[0] ? why : original);
    else (void)dlerror();
    return h;
}
static void *bundle_dlsym(void *handle, const char *name)
{
    if (!atomic_load_explicit(&enabled, memory_order_acquire)) return dlsym(handle, name);
    set_error(NULL);
    (void)dlerror();
    void *address = NULL;
    if (handle == RTLD_DEFAULT) {
        address = dlsym(handle, name);
        if (address) return address;
        if ((guest_sym2 ? guest_sym2(handle, name, __builtin_return_address(0), &address)
                        : guest_sym(handle, name, &address)) > 0) { (void)dlerror(); return address; }
        return NULL; /* preserve native lookup error */
    }
    int owned = guest_sym2 ? guest_sym2(handle, name, __builtin_return_address(0), &address) : guest_sym(handle, name, &address);
    if (owned < 0) return dlsym(handle, name);
    set_error(owned ? NULL : "dlsym: guest bundle symbol missing or untyped function export unsupported");
    return address;
}
static int bundle_dlclose(void *handle)
{
    if (!atomic_load_explicit(&enabled, memory_order_acquire)) return dlclose(handle);
    set_error(NULL);
    (void)dlerror();
    int owned = guest_close(handle);
    return owned < 0 ? dlclose(handle) : owned;
}

static char *bundle_dlerror(void)
{
    if (atomic_load_explicit(&enabled, memory_order_acquire)) {
        struct error_state *s = error_state();
        if (s && s->pending) { s->pending = 0; return s->text; }
    }
    return dlerror();
}
static const char *bundle_class_getImageName(Class cls)
{
    if (atomic_load_explicit(&enabled, memory_order_acquire)) {
        const char *path = guest_class(cls);
        if (path) return path;
    }
    return class_getImageName(cls);
}
__attribute__((used, section("__DATA,__interpose")))
static const struct { const void *replacement, *original; } interposers[] = {
    {(void *)bundle_dlopen, (void *)dlopen}, {(void *)bundle_dlsym, (void *)dlsym},
    {(void *)bundle_class_getImageName, (void *)class_getImageName},
    {(void *)bundle_dlclose, (void *)dlclose}, {(void *)bundle_dlerror, (void *)dlerror},
};
const void *hao_bundle_original(const void *fn)
{
    for (size_t k = 0; k < sizeof interposers / sizeof *interposers; k++)
        if (interposers[k].replacement == fn) return interposers[k].original;
    return NULL;
}
