/* Publisher for tests/host/swmd_class.c: loaded with DYLD_INSERT_LIBRARIES and
 * named by SWIFT_DEBUG_LIB_PRESPECIALIZED_PATH, it rebuilds the snapshot's class
 * instantiations in fresh writable memory (every pointer relocated), requires
 * src/bridge/swift/swmd_class.c to accept each one, and publishes them in Swift's
 * prespecializations map: the first request for each type then returns the
 * prebuilt record as complete, through the same GenericCacheEntry path a
 * provider-served record takes. Each is registered with the Objective-C
 * runtime first (hao_swmd_class_register), as admission does before it sets a
 * value. SWMD_CLASS_EXPECT tells the test the addresses. */
#include "../../src/bridge/swift/swmd_class.h"
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>

struct element { const char *key; const void *value; };
struct map { uint64_t size; struct element e[61]; };
static struct map the_map = {61, {{0, 0}}};
struct data { uint32_t major, minor; const void *map; };
__attribute__((used, visibility("default"))) struct data _swift_prespecializationsData = {1, 1, &the_map};

static uint64_t hash(const void *data, size_t len)
{
    uint64_t magic = 0xc6a4a7935bd1e995ULL, salt = 47, h = len * magic;
    const uint8_t *c = data, *bulk = c + (len & ~7ul);
    size_t rem = len;
    while (c < bulk) { uint64_t v; memcpy(&v, c, 8); c += 8; rem -= 8; v *= magic; v ^= v >> salt; v *= magic; h ^= v; h *= magic; }
    switch (rem) {
    case 7: h ^= (uint64_t)c[6] << 48; /* fallthrough */ case 6: h ^= (uint64_t)c[5] << 40; /* fallthrough */
    case 5: h ^= (uint64_t)c[4] << 32; /* fallthrough */ case 4: h ^= (uint64_t)c[3] << 24; /* fallthrough */
    case 3: h ^= (uint64_t)c[2] << 16; /* fallthrough */ case 2: h ^= (uint64_t)c[1] << 8; /* fallthrough */
    case 1: h ^= (uint64_t)c[0];
    }
    h *= magic; h ^= h >> salt; h *= magic; h ^= h >> salt;
    return h;
}
static uintptr_t image_base(const char *path)
{
    for (uint32_t i = 0; i < _dyld_image_count(); i++)
        if (!strcmp(_dyld_get_image_name(i), path)) return (uintptr_t)_dyld_get_image_header(i);
    return 0;
}
static bool allows(uintptr_t address, size_t length, vm_prot_t protection)
{
    mach_vm_address_t start; mach_vm_size_t size = 0; natural_t depth = 0;
    vm_region_submap_short_info_data_64_t info; kern_return_t kr;
    for (;;) {
        mach_msg_type_number_t count = VM_REGION_SUBMAP_SHORT_INFO_COUNT_64;
        start = address;
        kr = mach_vm_region_recurse(mach_task_self(), &start, &size, &depth, (vm_region_recurse_info_t)&info, &count);
        if (kr != KERN_SUCCESS || !info.is_submap) break;
        depth++;
    }
    return kr == KERN_SUCCESS && start <= address && length <= size - (address - start) && (info.protection & protection) == protection;
}
static bool readable(void *ctx, uintptr_t address, size_t length) { (void)ctx; return allows(address, length, VM_PROT_READ); }
static bool writable(void *ctx, uintptr_t address, size_t length)
{
    (void)ctx;
    return allows(address, length, VM_PROT_READ | VM_PROT_WRITE);
}
extern const void *swmd_class_point(void), *swmd_class_mode(void), *swmd_class_item(void);
extern const void *swift_conformsToProtocol(const void *, const void *);
/* The key arguments of snapshot record INDEX in this process: metadata, and
 * witness tables the runtime may instantiate per process (as admission binds a
 * record's witness keys to the process's tables, never to captured addresses). */
static unsigned key_arguments(int index, uintptr_t *out)
{
    const void *hashable = dlsym(RTLD_DEFAULT, "$sSHMp");
    const void *point = swmd_class_point(), *mode = swmd_class_mode(), *item = swmd_class_item();
    if (index == 0 || index >= 3) { out[0] = (uintptr_t)point; return 1; }
    if (index == 1) { out[0] = (uintptr_t)mode; out[1] = (uintptr_t)swift_conformsToProtocol(mode, hashable); return 2; }
    out[0] = (uintptr_t)item; out[1] = (uintptr_t)point; out[2] = (uintptr_t)swift_conformsToProtocol(item, hashable);
    return 3;
}
static bool static_class(void *ctx, uintptr_t metadata)
{
    (void)ctx;
    Dl_info info;
    return dladdr((const void *)metadata, &info) && info.dli_fbase;
}

__attribute__((constructor)) static void publish(void)
{
    const char *path = getenv("SWMD_CLASS_SNAPSHOT");
    if (!path) return;
    FILE *f = fopen(path, "r");
    if (!f) { perror(path); exit(3); }
    hao_swmd_class_env env = {readable, static_class, NULL, (uintptr_t)dlsym(RTLD_DEFAULT, "_objc_empty_cache"),
                              (uintptr_t)dlsym(RTLD_DEFAULT, "$sBoWV"), (uintptr_t)dlsym(RTLD_DEFAULT, "$sBOWV"),
                              (uintptr_t)dlsym(RTLD_DEFAULT, "OBJC_CLASS_$__TtCs12_SwiftObject"), writable};
    char line[4096], expect[256] = "";
    uint8_t *block = NULL; size_t size = 0, before = 0; unsigned keys = 0; char name[1024] = "";
    while (fgets(line, sizeof line, f)) {
        int index; char kind[16], image[2048]; size_t at; unsigned long long value;
        if (sscanf(line, "R %d %zu %zu %u %1023s", &index, &size, &before, &keys, name) == 5) {
            block = mmap(NULL, (size + 4095) & ~(size_t)4095, PROT_READ | PROT_WRITE, MAP_ANON | MAP_PRIVATE, -1, 0);
        } else if (sscanf(line, "W %zu %15s", &at, kind) == 2 && block) {
            uintptr_t v = 0;
            if (!strcmp(kind, "own") && sscanf(line, "W %*u own %llu", &value) == 1) v = (uintptr_t)block + value;
            else if (!strcmp(kind, "literal") && sscanf(line, "W %*u literal %llu", &value) == 1) v = value;
            else if (sscanf(line, "W %*u image %2047s %llu", image, &value) == 2) {
                uintptr_t base = image_base(image);
                if (!base) { fprintf(stderr, "publish: %s not loaded\n", image); exit(3); }
                v = base + value;
            }
            memcpy(block + at, &v, 8);
        } else if (sscanf(line, "D %d %2047s %llu", &index, image, &value) == 3 && block) {
            uintptr_t descriptor = image_base(image) + value, metadata = (uintptr_t)block + before;
            const uint32_t *d = (const void *)descriptor;
            uintptr_t arguments[4];
            if (key_arguments(index, arguments) != keys) { fprintf(stderr, "publish: %s: key count\n", name); exit(3); }
            /* Bind the record's key words to this process's arguments; the
             * checker then requires every other word to agree with them. */
            memcpy((void *)(metadata + 8u * (d[7] - d[8])), arguments, 8u * keys);
            const char *why = hao_swmd_class_check(metadata, before, size - before, descriptor, arguments, keys, &env);
            if (why) { fprintf(stderr, "publish: %s refused: %s\n", name, why); exit(3); }
            /* As admission does before setting a value: registered with the
             * Objective-C runtime in place, still unrealized. */
            uintptr_t data = ((const uintptr_t *)metadata)[4];
            if ((why = hao_swmd_class_register(metadata))) { fprintf(stderr, "publish: %s: %s\n", name, why); exit(3); }
            if (((const uintptr_t *)metadata)[4] != data) { fprintf(stderr, "publish: %s realized by registration\n", name); exit(3); }
            size_t slot = hash(name, strlen(name)) % the_map.size;
            if (the_map.e[slot].key) { fprintf(stderr, "publish: %s: map slot collision\n", name); exit(3); }
            the_map.e[slot] = (struct element){strdup(name), (const void *)metadata};
            snprintf(expect + strlen(expect), sizeof expect - strlen(expect), "%s%p", *expect ? "," : "", (void *)metadata);
            fprintf(stderr, "publish: %s checked, registered and published at %p\n", name, (void *)metadata);
            block = NULL;
        }
    }
    fclose(f);
    setenv("SWMD_CLASS_EXPECT", expect, 1);
}
