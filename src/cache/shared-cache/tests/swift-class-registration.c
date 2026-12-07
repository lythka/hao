// Fixture for tools/swift-class-registration.h (test_class_registration.py).
//
//     swift-class-registration MODE [OFFSET]
//
// Records: KeyPath<UUID, Int> and its generic superclass PartialKeyPath<UUID>, keys Swift has not built in this
// process. They are laid out the way the producer lays a record out, from Swift's own KeyPath<URL, Double> and
// PartialKeyPath<URL> (pointers into the allocation and the ivar list moved with it, the argument metadata replaced,
// the subclass's superclass and metaclass superclass pointing at the superclass record). Registration is
// objc_readClassPair behind a hook that records the order and can hold a call, refuse it or return another pointer.
//
// Three builds: the header alone (arm64 and x86_64: hao_class_ready called directly); -DHAO_REDIRECT, linked to the
// witness runtime object (x86_64: every lookup through hao_metadata_lookup, exact and normalized tables); and
// -DHAO_SWIFT, also linked to it, where Swift's own getLibPrespecializedMetadata (OFFSET from swift_getGenericMetadata,
// read from the cache's symbols) jumps to hao_metadata_lookup, so every request is a real Swift allocating owner.
//
// Modes: order, normalized (runtime builds), hold, concurrent, fail-super, fail-sub, mismatch, reentry,
// unloaded-super, globals. One JSON line on stdout; exit 0 only when every assertion holds.
#include <dlfcn.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <pthread.h>
#include <sched.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>
#if defined(HAO_REDIRECT) || defined(HAO_SWIFT)
#include "swift-witness-runtime.h"
#define VIA_RUNTIME 1
#else
#include "swift-class-registration.h"
#endif

#define CHECK(c) do { if (!(c)) { printf("{\"failed\":\"%s\",\"line\":%d}\n", #c, __LINE__); exit(1); } } while (0)

typedef const void *__attribute__((swiftcall)) Resolve(const char *, size_t, const void *, const void *const *);
static Resolve *resolve;
static const uintptr_t *by_name(const char *name) { return resolve(name, strlen(name), 0, 0); }

// A record of the instantiation MADE, every word equal to FROM[i] replaced with TO[i] (argument metadata).
static uintptr_t *record_of(const uintptr_t *made, const uintptr_t *from, const uintptr_t *to, int n) {
    const uint32_t *d = (const uint32_t *)made[8];
    uint32_t negative = d[6], positive = d[7];
    const char *pattern = (const char *)d + 48 + *(const int32_t *)((const char *)d + 48);
    uint16_t ro = *(const uint16_t *)(pattern + 24);
    uint16_t extra = *(const uint16_t *)(pattern + 36) + *(const uint16_t *)(pattern + 38);
    size_t words = negative + positive + extra, ivars = negative + positive + ro + 6;
    const uintptr_t *start = made - negative;
    const uint32_t *list = (const uint32_t *)start[ivars];
    size_t list_words = list ? 1 + 4 * (size_t)list[1] : 0;
    uintptr_t *copy = calloc(words + list_words, 8), low = (uintptr_t)start, delta = (uintptr_t)copy - low;
    for (size_t i = 0; i < words; i++) {
        uintptr_t w = start[i];
        copy[i] = ((w & ~(uintptr_t)7) - low < 8 * words) ? w + delta : w;
        for (int j = 0; j < n; j++) if (w == from[j]) copy[i] = to[j];
    }
    copy[0] = 0;                                                         // the layout-string slot Swift leaves unset
    if (list) {
        memcpy(copy + words, list, 8 * list_words);
        copy[ivars] = (uintptr_t)(copy + words);
        for (size_t i = 0; i < list[1]; i++) copy[words + 1 + 4 * i] += delta;
    }
    return copy + negative;
}

static uintptr_t *sub, *super;
static const void *sub_descriptor, *super_descriptor, *sub_args[2], *super_args[1];
static const void *(*read_class_pair)(const void *, const void *);
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t changed = PTHREAD_COND_INITIALIZER;
static int holding, entered, refuse, mismatch, reentries, nested_entered, yields, unloaded;
static const void *refused_class, *nested_result = (const void *)1;
static const void *calls[8];
static int ncalls;
static pthread_t registering;
static const void *lookup_sub(void);

static const void *registration(const void *cls, const void *info) {
    pthread_mutex_lock(&lock);
    calls[ncalls++] = cls;
    entered = 1;
    registering = pthread_self();
    pthread_cond_broadcast(&changed);
    while (holding && cls == super) pthread_cond_wait(&changed, &lock);
    pthread_mutex_unlock(&lock);
    const void *made;
    if (refuse && cls == refused_class) made = 0;
    else if (mismatch && cls == refused_class) made = cls == sub ? (const void *)super : (const void *)sub;
    else {
        if (nested_entered < 0 && cls == sub) { nested_entered = 1; nested_result = lookup_sub(); }  // a callback
        made = read_class_pair(cls, info);
    }
    registering = 0;
    return made;
}
static int counting_yield(void) {
    pthread_mutex_lock(&lock); yields++; pthread_cond_broadcast(&changed); pthread_mutex_unlock(&lock);
    return sched_yield();
}
static const void *self_thread(void) { return (const void *)pthread_self(); }
static const void *containing(const void *address) {
    Dl_info info;
    return !unloaded && dladdr(address, &info) ? info.dli_fbase : 0;
}

static uintptr_t table[2], owners[2];
static uint32_t states[2];
// Field offset globals (swift-class-registration.h): one per record, set by its registration where it differs.
static uintptr_t global_super, global_sub = 7, pairs[4];
static uint32_t global_starts[3] = {0, 1, 2};
static const uint32_t image_info[2] = {0, 0};

#ifdef VIA_RUNTIME
static uint32_t mode = 2;
static int normalized;
static const void *original(const void *descriptor, const void *const *arguments) {
    if (normalized) return 0;
    if (descriptor == sub_descriptor && arguments[0] == sub_args[0] && arguments[1] == sub_args[1]) return sub;
    if (descriptor == super_descriptor && arguments[0] == super_args[0]) return super;
    return 0;
}
static const void *normalized_lookup(const void *table_, const void *key, size_t count, const void **rest) {
    (void)table_;
    if (key == sub_descriptor && count == 2 && rest[0] == sub_args[0] && rest[1] == sub_args[1]) return sub;
    if (key == super_descriptor && count == 1 && rest[0] == super_args[0]) return super;
    return 0;
}
static struct MetadataShape shapes[2];
static const void *lookup_sub(void) { return hao_metadata_lookup(sub_descriptor, sub_args); }
static __attribute__((unused)) const void *lookup_super(void) { return hao_metadata_lookup(super_descriptor, super_args); }
#else
static struct HaoClassRegistration r;
static const void *lookup_sub(void) { return hao_class_ready(&r, sub); }
static const void *lookup_super(void) { return hao_class_ready(&r, super); }
#endif

#ifdef HAO_SWIFT
// Swift's own allocating owners: requests by name reach getLibPrespecializedMetadata, patched to jump here.
static const void *swift_redirect(const void *descriptor, const void *const *arguments) {
    if (registering && pthread_equal(registering, pthread_self())) reentries++;  // from inside objc_readClassPair
    return hao_metadata_lookup(descriptor, arguments);
}
static void patch(void *target, const void *to) {
    unsigned char code[12] = {0x48, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xe0};      // movabs rax, TO; jmp rax
    memcpy(code + 2, &to, 8);
    mach_vm_address_t page = (uintptr_t)target & ~(uintptr_t)4095;
    CHECK(mach_vm_protect(mach_task_self(), page, 8192, 0, VM_PROT_READ | VM_PROT_WRITE | VM_PROT_COPY) == KERN_SUCCESS);
    memcpy(target, code, sizeof code);
    CHECK(mach_vm_protect(mach_task_self(), page, 8192, 0, VM_PROT_READ | VM_PROT_EXECUTE) == KERN_SUCCESS);
}
static const void *request_sub(void) { return by_name("s7KeyPathCy10Foundation4UUIDVSiG"); }
static const void *request_super(void) { return by_name("s14PartialKeyPathCy10Foundation4UUIDVG"); }
#else
static const void *request_sub(void) { return lookup_sub(); }
static const void *request_super(void) { return lookup_super(); }
#endif

static const void *results[2];
static int done, requesting;
static void *requester(void *slot) {
    intptr_t i = (intptr_t)slot;
    pthread_mutex_lock(&lock); requesting++; pthread_cond_broadcast(&changed); pthread_mutex_unlock(&lock);
    const void *value = i ? request_super() : request_sub();
    pthread_mutex_lock(&lock);
    if (i || !results[0]) results[i] = value; else results[i] = results[i] == value ? value : (const void *)-1;
    done++;
    pthread_cond_broadcast(&changed);
    pthread_mutex_unlock(&lock);
    return 0;
}
static int wait_until(int *flag, int seconds, int above) {           // under LOCK: *flag > above
    for (int i = 0; *flag <= above && i < seconds; i++) {
        struct timespec until = {time(0) + 1, 0};
        pthread_cond_timedwait(&changed, &lock, &until);
    }
    return *flag > above;
}

int main(int argc, char **argv) {
    if (argc < 2) return 2;
    alarm(15);
    void *core = dlopen("/usr/lib/swift/libswiftCore.dylib", RTLD_NOW);
    dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", RTLD_NOW);
    resolve = (Resolve *)dlsym(core, "swift_getTypeByMangledNameInContext");
    read_class_pair = (const void *(*)(const void *, const void *))dlsym(RTLD_DEFAULT, "objc_readClassPair");
    CHECK(resolve && read_class_pair);
    const uintptr_t *made_sub = by_name("s7KeyPathCy10Foundation3URLVSdG");
    const uintptr_t *made_super = by_name("s14PartialKeyPathCy10Foundation3URLVG");
    CHECK(made_sub && made_super && made_sub[1] == (uintptr_t)made_super);
    uintptr_t from[2] = {(uintptr_t)by_name("10Foundation3URLV"), (uintptr_t)by_name("Sd")};
    uintptr_t to[2] = {(uintptr_t)by_name("10Foundation4UUIDV"), (uintptr_t)by_name("Si")};
    super = record_of(made_super, from, to, 2);
    sub = record_of(made_sub, from, to, 2);
    sub[1] = (uintptr_t)super;                                           // the superclass record
    ((uintptr_t *)sub[0])[1] = super[0];                                 // its metaclass superclass
    sub_descriptor = (const void *)made_sub[8]; sub_args[0] = (const void *)to[0]; sub_args[1] = (const void *)to[1];
    super_descriptor = (const void *)made_super[8]; super_args[0] = (const void *)to[0];
    const char *m = argv[1];
    int up = (uintptr_t)super < (uintptr_t)sub, count = 2;
    table[0] = (uintptr_t)(up ? super : sub); table[1] = (uintptr_t)(up ? sub : super);
    uint32_t *sub_state = &states[up ? 1 : 0], *super_state = &states[up ? 0 : 1];
    if (!strcmp(m, "unloaded-super")) {                 // only the subclass listed; its superclass in no loaded image
        table[0] = (uintptr_t)sub; count = 1; unloaded = 1; sub_state = &states[0];
    }
    struct HaoClassRegistration config = {table, count, states, owners, (HaoClassRegister *)registration,
                                          counting_yield, self_thread, containing, image_info, 0, 0};
    if (!strcmp(m, "globals")) {                        // table order: each record's pair at its own index
        uintptr_t *first = up ? &global_super : &global_sub, *second = up ? &global_sub : &global_super;
        pairs[0] = (uintptr_t)first; pairs[1] = first == &global_super ? 0x10 : 0x18;
        pairs[2] = (uintptr_t)second; pairs[3] = second == &global_super ? 0x10 : 0x18;
        config.global_starts = global_starts; config.globals = pairs;
    }
#ifdef VIA_RUNTIME
    int up_shape = (uintptr_t)super_descriptor < (uintptr_t)sub_descriptor;
    shapes[up_shape ? 0 : 1] = (struct MetadataShape){super_descriptor, 1, 1};
    shapes[up_shape ? 1 : 0] = (struct MetadataShape){sub_descriptor, 2, 2};
    hao_metadata_runtime = (struct MetadataRuntime){&mode, shapes, normalized_lookup, original, shapes, 2, config, 0, 0};
    normalized = !strcmp(m, "normalized");
#else
    CHECK(strcmp(m, "normalized"));
    r = config;
#endif
#ifdef HAO_SWIFT
    CHECK(argc == 3);
    patch((char *)dlsym(core, "swift_getGenericMetadata") + strtol(argv[2], 0, 0), (const void *)swift_redirect);
#endif
    if (!strcmp(m, "order") || !strcmp(m, "normalized")) {
        CHECK(request_sub() == sub);                     // the record became canonical for its key
        CHECK(ncalls == 2 && calls[0] == super && calls[1] == sub);
        CHECK(*super_state == HAO_CLASS_REGISTERED && *sub_state == HAO_CLASS_REGISTERED);
        CHECK(request_sub() == sub && request_super() == super && ncalls == 2);   // nothing registered again
        typedef const void *(*Send)(const void *, const void *);
        Send send = (Send)dlsym(RTLD_DEFAULT, "objc_msgSend");
        const void *(*sel)(const char *) = (const void *(*)(const char *))dlsym(RTLD_DEFAULT, "sel_registerName");
        const void *(*superclass)(const void *) = (const void *(*)(const void *))dlsym(RTLD_DEFAULT, "class_getSuperclass");
        size_t (*size)(const void *) = (size_t (*)(const void *))dlsym(RTLD_DEFAULT, "class_getInstanceSize");
        CHECK(send(sub, sel("self")) == sub);
        CHECK(superclass(sub) == super && size(sub) == size(made_sub));
        CHECK(reentries == 0);
        printf("{\"mode\":\"%s\",\"registered\":[\"superclass\",\"subclass\"],\"canonical\":true,\"self\":true,"
               "\"superclass\":true,\"instance_size_as_swift_sibling\":%zu}\n", m, size(sub));
    } else if (!strcmp(m, "hold") || !strcmp(m, "concurrent")) {
        // hold: two owners of the subclass; concurrent: one owner of the superclass, then one of the subclass.
        int both_sub = !strcmp(m, "hold");
        holding = 1;
        pthread_t a, b;
        pthread_create(&a, 0, requester, (void *)(intptr_t)(both_sub ? 0 : 1));
        pthread_mutex_lock(&lock);
        CHECK(wait_until(&entered, 5, 0));               // the first owner is inside the superclass registration
        int before = yields;
        pthread_mutex_unlock(&lock);
        pthread_create(&b, 0, requester, (void *)0);
        pthread_mutex_lock(&lock);
        const char *evidence = "yield";
#ifdef HAO_SWIFT
        if (both_sub) {
            // Two requests of one key: Swift reserves it for the first owner and the second waits in Swift's own
            // cache, never reaching the redirect, so there is no yield to observe. The evidence instead: the second
            // requester entered the request (it counts itself before calling Swift), and then its thread is seen
            // blocked (the kernel's TH_STATE_WAITING) while it has not returned and the registration is held.
            CHECK(wait_until(&requesting, 5, 1));
            pthread_mutex_unlock(&lock);
            mach_port_t thread = pthread_mach_thread_np(b);
            int blocked = 0;
            for (int i = 0; i < 500 && !blocked; i++) {
                thread_basic_info_data_t info;
                mach_msg_type_number_t count = THREAD_BASIC_INFO_COUNT;
                if (thread_info(thread, THREAD_BASIC_INFO, (thread_info_t)&info, &count) == KERN_SUCCESS)
                    blocked = info.run_state == TH_STATE_WAITING;
                if (!blocked) usleep(10000);
            }
            pthread_mutex_lock(&lock);
            CHECK(blocked && !done);
            evidence = "blocked in Swift's wait";
        } else
#endif
        CHECK(wait_until(&yields, 5, before));           // the second owner is waiting on the superclass record
        int returned = done;
        uint32_t sub_now = __atomic_load_n(sub_state, __ATOMIC_ACQUIRE), super_now = *super_state;
        holding = 0;
        pthread_cond_broadcast(&changed);
        pthread_mutex_unlock(&lock);
        CHECK(!returned);                                // nothing returned while the registration was held
        CHECK(super_now == HAO_CLASS_REGISTERING && sub_now == HAO_CLASS_REGISTERING);
        pthread_join(a, 0); pthread_join(b, 0);
        CHECK(results[0] == sub && (both_sub || results[1] == super));
        CHECK(ncalls == 2 && calls[0] == super && calls[1] == sub);
        CHECK(reentries == 0);
        printf("{\"mode\":\"%s\",\"returned_while_held\":false,\"waiter_evidence\":\"%s\",\"registrations\":2}\n",
               m, evidence);
    } else if (!strcmp(m, "fail-super") || !strcmp(m, "fail-sub") || !strcmp(m, "mismatch")) {
        int fail_super = !strcmp(m, "fail-super");
        refused_class = fail_super ? (const void *)super : (const void *)sub;
        if (!strcmp(m, "mismatch")) mismatch = 1; else refuse = 1;
        const void *first = request_sub();
        CHECK(first != sub && first != super);
        CHECK(*sub_state == HAO_CLASS_REFUSED);
        CHECK(*super_state == (fail_super ? HAO_CLASS_REFUSED : HAO_CLASS_REGISTERED));
        int calls_then = ncalls;
        CHECK(calls_then == (fail_super ? 1 : 2));       // a refused superclass: the subclass is never registered
        for (int i = 0; i < 3; i++) CHECK(request_sub() == first);           // the refused record never returns
        const void *super_now = request_super();
        CHECK(fail_super ? super_now != super : super_now == super);
        CHECK(ncalls == calls_then);                                         // nothing registered again
#ifdef HAO_SWIFT
        // Swift's ordinary construction ran for the key; its object is canonical; its superclass is the canonical one
        CHECK(first && ((const uintptr_t *)first)[1] == (uintptr_t)super_now && by_name("s7KeyPathCy10Foundation4UUIDVSiG") == first);
#else
        CHECK(first == 0 && (!fail_super || super_now == 0));
#endif
        CHECK(reentries == 0);
        printf("{\"mode\":\"%s\",\"record_returned\":false,\"ordinary_canonical\":%s,\"registrations\":%d}\n", m,
#ifdef HAO_SWIFT
               "true",
#else
               "null",
#endif
               calls_then);
    } else if (!strcmp(m, "globals")) {
        CHECK(global_super == 0 && global_sub == 7);
        CHECK(request_sub() == sub);                     // both registered: each record's global holds its offset
        CHECK(*super_state == HAO_CLASS_REGISTERED && *sub_state == HAO_CLASS_REGISTERED);
        CHECK(global_super == 0x10 && global_sub == 0x18);
        printf("{\"mode\":\"globals\",\"written\":[\"superclass\",\"subclass\"]}\n");
    } else if (!strcmp(m, "reentry")) {
        nested_entered = -1;                             // the subclass registration re-enters a lookup of itself
        const void *value = request_sub();
        CHECK(nested_entered == 1 && nested_result == 0);    // refused at once, no wait on its own registration
        CHECK(value == sub && *sub_state == HAO_CLASS_REGISTERED);
        printf("{\"mode\":\"reentry\",\"nested\":null,\"outer\":\"registered\"}\n");
    } else if (!strcmp(m, "unloaded-super")) {
        const void *value = lookup_sub();
        CHECK(value == 0 && ncalls == 0 && *sub_state == HAO_CLASS_REFUSED);
        printf("{\"mode\":\"unloaded-super\",\"returned\":null,\"registrations\":0}\n");
    } else {
        return 2;
    }
    return 0;
}
