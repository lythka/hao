// Fixture for tools/swift-class-registration.h (test_class_registration.py builds it for arm64 and x86_64, and with
// -DHAO_REDIRECT linked to the witness runtime object, where every lookup goes through hao_metadata_lookup).
//
//     swift-class-registration order|hold|fail
//
// Records: copies of Swift's own KeyPath<URL, Int> and its superclass PartialKeyPath<URL> (a generic superclass
// record), laid out the way the producer lays a record out (pointers into the allocation moved with it, the ivar
// list copied, the subclass's superclass and metaclass superclass pointing at the superclass record). The
// registration call is objc_readClassPair behind a hook that records the order and can hold or refuse a call.
// order: the lookup returns the subclass only after superclass then subclass were registered; a second lookup
//        registers nothing; the record then behaves as Swift's own object (self, superclass, instance size).
// hold:  while the superclass registration is held, neither of two concurrent lookups has returned; after release
//        both return the record and each record was registered once.
// fail:  a refused superclass registration: the lookup returns 0 (Swift constructs the key) for both records, now
//        and later, and nothing is registered again.
// Exit 0 only when every assertion holds; one JSON line on stdout.
#include <dlfcn.h>
#include <pthread.h>
#include <sched.h>
#include <time.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#ifdef HAO_REDIRECT
#include "swift-witness-runtime.h"
#else
#include "swift-class-registration.h"
#endif

#define CHECK(c) do { if (!(c)) { printf("{\"failed\":\"%s\",\"line\":%d}\n", #c, __LINE__); exit(1); } } while (0)

typedef const void *__attribute__((swiftcall)) Resolve(const char *, size_t, const void *, const void *const *);

static uintptr_t *copy_class(const uintptr_t *made) {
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
    for (size_t i = 0; i < words; i++)
        copy[i] = ((start[i] & ~(uintptr_t)7) - low < 8 * words) ? start[i] + delta : start[i];
    if (list) {
        memcpy(copy + words, list, 8 * list_words);
        copy[ivars] = (uintptr_t)(copy + words);
        for (size_t i = 0; i < list[1]; i++) copy[words + 1 + 4 * i] += delta;
    }
    return copy + negative;
}

static uintptr_t *sub, *super;
static const void *(*read_class_pair)(const void *, const void *);
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t changed = PTHREAD_COND_INITIALIZER;
static int holding, entered, refuse_super;
static const void *calls[8];
static int ncalls;

static const void *registration(const void *cls, const void *info) {
    pthread_mutex_lock(&lock);
    calls[ncalls++] = cls;
    entered = 1;
    pthread_cond_broadcast(&changed);
    while (holding && cls == super) pthread_cond_wait(&changed, &lock);
    pthread_mutex_unlock(&lock);
    if (refuse_super && cls == super) return 0;
    return read_class_pair(cls, info);
}

static uint32_t states[2];
static uintptr_t table[2];
static const uint32_t image_info[2] = {0, 2};
#ifdef HAO_REDIRECT
static const void *sub_descriptor, *sub_arguments[2];
static uint32_t mode = 2;
static const void *original(const void *descriptor, const void *const *arguments) {
    return descriptor == sub_descriptor && arguments[0] == sub_arguments[0] ? sub : 0;   // the table's exact-key hit
}
static const void *lookup(void) { return hao_metadata_lookup(sub_descriptor, sub_arguments); }
#else
static struct HaoClassRegistration r;
static const void *lookup(void) { return hao_class_ready(&r, sub); }
#endif

static int returned[2];
static void *requester(void *slot) {
    const void *value = lookup();
    pthread_mutex_lock(&lock);
    returned[(intptr_t)slot] = value == sub ? 1 : -1;
    pthread_cond_broadcast(&changed);
    pthread_mutex_unlock(&lock);
    return 0;
}

int main(int argc, char **argv) {
    if (argc != 2) return 2;
    alarm(30);
    void *core = dlopen("/usr/lib/swift/libswiftCore.dylib", RTLD_NOW);
    dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", RTLD_NOW);
    Resolve *resolve = (Resolve *)dlsym(core, "swift_getTypeByMangledNameInContext");
    read_class_pair = (const void *(*)(const void *, const void *))dlsym(RTLD_DEFAULT, "objc_readClassPair");
    CHECK(resolve && read_class_pair);
    const char *sub_name = "s7KeyPathCy10Foundation3URLVSiG", *super_name = "s14PartialKeyPathCy10Foundation3URLVG";
    const uintptr_t *swift_sub = resolve(sub_name, strlen(sub_name), 0, 0);
    const uintptr_t *swift_super = resolve(super_name, strlen(super_name), 0, 0);
    CHECK(swift_sub && swift_super && swift_sub[1] == (uintptr_t)swift_super);
    super = copy_class(swift_super);
    sub = copy_class(swift_sub);
    sub[1] = (uintptr_t)super;                                           // the superclass record
    ((uintptr_t *)sub[0])[1] = super[0];                                 // its metaclass superclass
    int up = (uintptr_t)super < (uintptr_t)sub;
    table[0] = (uintptr_t)(up ? super : sub); table[1] = (uintptr_t)(up ? sub : super);
#ifdef HAO_REDIRECT
    const uint32_t *d = (const uint32_t *)swift_sub[8];
    sub_descriptor = d;
    sub_arguments[0] = (const void *)swift_sub[d[7] - d[8]];
    sub_arguments[1] = (const void *)swift_sub[d[7] - d[8] + 1];
    hao_metadata_runtime = (struct MetadataRuntime){&mode, 0, 0, original, 0, 0,
        {table, 2, states, (HaoClassRegister *)registration, sched_yield, image_info}};
#else
    r = (struct HaoClassRegistration){table, 2, states, (HaoClassRegister *)registration, sched_yield, image_info};
#endif
    uint32_t *sub_state = &states[up ? 1 : 0], *super_state = &states[up ? 0 : 1];
    if (!strcmp(argv[1], "order")) {
        CHECK(lookup() == sub);
        CHECK(ncalls == 2 && calls[0] == super && calls[1] == sub);
        CHECK(*super_state == HAO_CLASS_REGISTERED && *sub_state == HAO_CLASS_REGISTERED);
        CHECK(lookup() == sub && ncalls == 2);
        typedef const void *(*Send)(const void *, const void *);
        Send send = (Send)dlsym(RTLD_DEFAULT, "objc_msgSend");
        const void *(*sel)(const char *) = (const void *(*)(const char *))dlsym(RTLD_DEFAULT, "sel_registerName");
        const void *(*superclass)(const void *) = (const void *(*)(const void *))dlsym(RTLD_DEFAULT, "class_getSuperclass");
        size_t (*size)(const void *) = (size_t (*)(const void *))dlsym(RTLD_DEFAULT, "class_getInstanceSize");
        CHECK(send(sub, sel("self")) == sub);
        CHECK(superclass(sub) == super && size(sub) == size(swift_sub));
        printf("{\"mode\":\"order\",\"registered\":[\"superclass\",\"subclass\"],\"self\":true,\"superclass\":true,"
               "\"instance_size\":%zu}\n", size(sub));
    } else if (!strcmp(argv[1], "hold")) {
        holding = 1;
        pthread_t a, b;
        pthread_create(&a, 0, requester, (void *)0);
        pthread_mutex_lock(&lock);
        for (int i = 0; !entered && !returned[0] && i < 50; i++) {       // at most 5 s
            struct timespec until = {time(0) + 1, 0};
            pthread_cond_timedwait(&changed, &lock, &until);
        }
        int registering = entered, early = returned[0];
        pthread_mutex_unlock(&lock);
        CHECK(registering && !early);                  // the lookup reached the registration and did not return
        pthread_create(&b, 0, requester, (void *)1);
        usleep(200000);
        pthread_mutex_lock(&lock);
        int before = returned[0] || returned[1];
        holding = 0;
        pthread_cond_broadcast(&changed);
        pthread_mutex_unlock(&lock);
        CHECK(!before);                                // nothing returned while registration was held
        CHECK(*sub_state == HAO_CLASS_REGISTERING);   // the subclass waited for its superclass record
        pthread_join(a, 0); pthread_join(b, 0);
        CHECK(returned[0] == 1 && returned[1] == 1);
        CHECK(ncalls == 2 && calls[0] == super && calls[1] == sub);
        printf("{\"mode\":\"hold\",\"returned_while_held\":false,\"requesters\":2,\"registrations\":%d}\n", ncalls);
    } else if (!strcmp(argv[1], "fail")) {
        refuse_super = 1;
        CHECK(lookup() == 0);
        CHECK(*super_state == HAO_CLASS_REFUSED && *sub_state == HAO_CLASS_REFUSED);
        CHECK(ncalls == 1 && calls[0] == super);       // the subclass was never registered
        CHECK(lookup() == 0 && ncalls == 1);
#ifndef HAO_REDIRECT
        CHECK(hao_class_ready(&r, super) == 0 && ncalls == 1);
#endif
        // what Swift does with the miss: its own construction of the key, not the record
        CHECK(resolve(sub_name, strlen(sub_name), 0, 0) == swift_sub);
        printf("{\"mode\":\"fail\",\"returned\":null,\"refused\":2,\"registrations\":1}\n");
    } else {
        return 2;
    }
    return 0;
}
