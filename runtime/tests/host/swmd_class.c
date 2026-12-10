/* Prebuilt generic class instantiations (src/bridge/swift/swmd_class.c) against the real
 * Swift runtime: _ContiguousArrayStorage<Point>, _SetStorage<Mode>,
 * _DictionaryStorage<Item, Point> this library's Fields<Point> (stored
 * properties) and Holder<Point> (a generic class with a non-generic Swift superclass, a subclass and a conformance),
 * instantiated by libswiftCore itself. Instantiations of the kinds the checker
 * refuses (generic superclass, Objective-C ancestor,
 * resilient superclass, actor, root class) are refused with their reason.
 *
 *   test_swmd_class                 the checker accepts each instantiation as
 *                                   Swift made it and as a relocated copy in new
 *                                   writable memory, and refuses every mutant
 *   test_swmd_class --snapshot FILE writes the copies' words (literal, own, image)
 *   test_swmd_class --exercise      runs the Swift uses (collections, then Holder<Point>
 *                                   and its subclass); with SWMD_CLASS_EXPECT set
 *                                   (by the publisher, tests/host/swmd_class_publish.c,
 *                                   loaded with SWIFT_DEBUG_LIB_PRESPECIALIZED_PATH)
 *                                   requires those uses to run on the published records
 *   test_swmd_class --race          8 threads request the three types at once: one
 *                                   object per type (the published record when
 *                                   SWMD_CLASS_EXPECT is set); then Objective-C sees
 *                                   each class (superclass, name, methods) and accepts
 *                                   a runtime subclass of it, as KVO makes
 */
#include "../../src/bridge/swift/swmd_class.h"
#include <dlfcn.h>
#include <objc/runtime.h>
#include <pthread.h>
#include <stdatomic.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>

typedef struct { const void *value; uintptr_t state; } response;
typedef response __attribute__((swiftcall)) generic_fn(uintptr_t, const void *const *, const void *);
extern const void *swmd_class_point(void), *swmd_class_mode(void), *swmd_class_item(void);
extern int swmd_class_exercise(const void *, const void *, const void *);
extern int swmd_class_holder(const void *), swmd_class_fields(const void *), swmd_class_root(const void *);
extern int swmd_class_refused(const void **);
extern char *swmd_class_mangled(const void *);
extern const void *swift_conformsToProtocol(const void *, const void *);

static int failures;
#define CHECK(c, ...) do { if (!(c)) { failures++; printf("FAIL %s:%d: ", __FILE__, __LINE__); printf(__VA_ARGS__); printf("\n"); } } while (0)

static bool readable(void *ctx, uintptr_t address, size_t length)
{
    (void)ctx;
    mach_vm_address_t start = address; mach_vm_size_t size = 0; natural_t depth = 0;
    vm_region_submap_short_info_data_64_t info; kern_return_t kr;
    for (;;) {
        mach_msg_type_number_t count = VM_REGION_SUBMAP_SHORT_INFO_COUNT_64;
        start = address;
        kr = mach_vm_region_recurse(mach_task_self(), &start, &size, &depth, (vm_region_recurse_info_t)&info, &count);
        if (kr != KERN_SUCCESS || !info.is_submap) break;
        depth++;
    }
    return kr == KERN_SUCCESS && start <= address && length <= size - (address - start) && (info.protection & VM_PROT_READ);
}
/* Metadata an image defines (not the heap): every process has it there. */
static bool static_class(void *ctx, uintptr_t metadata)
{
    (void)ctx;
    Dl_info info;
    return dladdr((const void *)metadata, &info) && info.dli_fbase;
}
static hao_swmd_class_env env(void)
{
    return (hao_swmd_class_env){readable, static_class, NULL, (uintptr_t)dlsym(RTLD_DEFAULT, "_objc_empty_cache"),
                                (uintptr_t)dlsym(RTLD_DEFAULT, "$sBoWV"), (uintptr_t)dlsym(RTLD_DEFAULT, "$sBOWV"),
                                (uintptr_t)dlsym(RTLD_DEFAULT, "OBJC_CLASS_$__TtCs12_SwiftObject"), NULL};
}

typedef struct {
    const char *name, *descriptor_symbol;
    uintptr_t descriptor, metadata;
    const void *arguments[4];
    unsigned keys;
    size_t before, after;            /* bytes of the allocation before and from the address point */
    unsigned ro, meta, meta_ro;      /* byte offsets from the address point */
} record;

static bool layout(record *r)
{
    uintptr_t d = r->descriptor;
    const uint32_t *w = (const void *)d;
    uintptr_t pattern = d + 48 + (intptr_t)(int32_t)w[12];
    const uint16_t *p = (const void *)pattern;
    unsigned negative = w[6], positive = w[7];
    unsigned extra_end = p[18] + p[19];
    r->before = 8u * negative; r->after = 8u * ((size_t)positive + extra_end);
    r->ro = 8u * (positive + p[12]); r->meta = 8u * (positive + p[13]); r->meta_ro = 8u * (positive + p[14]);
    return true;
}

static bool instantiate(record *r)
{
    generic_fn *generic = (generic_fn *)dlsym(RTLD_DEFAULT, "swift_getGenericMetadata");
    r->descriptor = (uintptr_t)dlsym(RTLD_DEFAULT, r->descriptor_symbol);
    if (!generic || !r->descriptor) { printf("FAIL: %s unavailable\n", r->descriptor_symbol); failures++; return false; }
    response m = generic(0, r->arguments, (const void *)r->descriptor);
    r->metadata = (uintptr_t)m.value;
    layout(r);
    const uintptr_t *c = (const void *)r->metadata;
    CHECK(!m.state && m.value, "%s: incomplete", r->name);
    /* Swift completed it and has not had the Objective-C runtime realize it:
     * its data word is still its own RO data with the Swift bit. */
    CHECK(c[4] == ((r->metadata + r->ro) | 2), "%s: already realized", r->name);
    return !m.state && m.value;
}

/* The record copied into new writable memory, its own pointers moved. The
 * ivar list Swift cloned (its own allocation) and its strings follow, as the
 * producer lays a record out (R's extent grows by them). */
static uintptr_t copy_of(record *r)
{
    size_t size = r->before + r->after;
    const uintptr_t *list = (const void *)((const uintptr_t *)(r->metadata + r->ro))[6];
    size_t ivars = list ? 8 + (size_t)(uint32_t)list[0] * (list[0] >> 32) : 0, text = 0;
    for (size_t i = 0; list && i < list[0] >> 32; i++)
        for (unsigned k = 2; k < 4; k++) if (list[4 * i + k]) text += strlen((const char *)list[4 * i + k]) + 1;
    size_t whole = size + ivars + ((text + 7) & ~(size_t)7);
    uint8_t *block = mmap(NULL, (whole + 4095) & ~(size_t)4095, PROT_READ | PROT_WRITE, MAP_ANON | MAP_PRIVATE, -1, 0);
    memcpy(block, (const void *)(r->metadata - r->before), size);
    if (list) {
        uintptr_t *own = (void *)(block + size);
        char *at = (char *)block + size + ivars;
        memcpy(own, list, ivars);
        for (size_t i = 0; i < list[0] >> 32; i++) {
            own[4 * i + 1] = (uintptr_t)block + (list[4 * i + 1] - (r->metadata - r->before));
            for (unsigned k = 2; k < 4; k++) if (list[4 * i + k]) {
                own[4 * i + k] = (uintptr_t)at;
                at = stpcpy(at, (const char *)list[4 * i + k]) + 1;
            }
        }
        *(uintptr_t *)(block + r->before + r->ro + 48) = (uintptr_t)own;
        r->after += whole - size;
    }
    uintptr_t from = r->metadata - r->before, to = (uintptr_t)block;
    for (size_t o = 0; o < size; o += 8) {
        uintptr_t v; memcpy(&v, block + o, 8);
        uintptr_t p = v & ~(uintptr_t)7;
        if (p >= from && p < from + size) { v = to + (p - from) + (v & 7); memcpy(block + o, &v, 8); }
    }
    return to + r->before;
}

static const char *check(const record *r, uintptr_t metadata, size_t before, size_t after)
{
    hao_swmd_class_env e = env();
    return hao_swmd_class_check(metadata, before, after, r->descriptor, (const uintptr_t *)r->arguments, r->keys, &e);
}

/* Each mutant changes one word the checker must decide on, then restores it. */
static void mutants(const record *r, uintptr_t copy)
{
    uintptr_t *m = (void *)copy;
    const uint32_t *d = (const void *)r->descriptor;
    unsigned positive = d[7], immediate = d[8];
    uintptr_t other_static = (uintptr_t)dlsym(RTLD_DEFAULT, "$ss12__EmptyArrayStorageCN");
    struct { const char *what; uintptr_t *at; uintptr_t value; } cases[] = {
        {"isa", &m[0], m[0] + 8}, {"superclass", &m[1], other_static ? other_static : m[1] + 8},
        {"cache", &m[2], 0}, {"cache mask", &m[3], 1}, {"data without Swift bit", &m[4], m[4] & ~(uintptr_t)2},
        {"data realized", &m[4], m[4] + 8}, {"class flags", &m[5], m[5] ^ 8}, {"instance size", &m[6], m[6] + 8},
        {"class size", &m[7], m[7] + 8}, {"description", &m[8], m[8] + 4}, {"ivar destroyer", &m[9], m[9] ^ 0x10},
        {"value witnesses", &m[-1], m[-1] + 8}, {"destroyer", &m[-2], m[-2] + 4}, {"layout string", &m[-3], 1},
        {"key argument", &m[positive - immediate], m[positive - immediate] + 8},
        {"vtable slot", &m[10], m[10] + 4}, {"last member", &m[positive - 1], m[positive - 1] + 8},
        {"metaclass isa", (uintptr_t *)(copy + r->meta), 0}, {"metaclass superclass", (uintptr_t *)(copy + r->meta + 8), 8},
        {"metaclass data", (uintptr_t *)(copy + r->meta + 32), 0},
        {"RO flags", (uintptr_t *)(copy + r->ro), *(uintptr_t *)(copy + r->ro) ^ 0x40},
        {"RO size", (uintptr_t *)(copy + r->ro + 8), *(uintptr_t *)(copy + r->ro + 8) + 8},
        {"RO name", (uintptr_t *)(copy + r->ro + 24), copy}, {"RO methods", (uintptr_t *)(copy + r->ro + 32), copy},
        {"RO ivars", (uintptr_t *)(copy + r->ro + 48), copy},
        {"metaclass RO class", (uintptr_t *)(copy + r->meta_ro + 16), copy + 8},
        {"metaclass RO flags", (uintptr_t *)(copy + r->meta_ro), *(uintptr_t *)(copy + r->meta_ro) ^ 1},
    };
    for (size_t i = 0; i < sizeof cases / sizeof *cases; i++) {
        uintptr_t saved = *cases[i].at;
        if (saved == cases[i].value) continue;
        *cases[i].at = cases[i].value;
        const char *why = check(r, copy, r->before, r->after);
        CHECK(why != NULL, "%s: mutant '%s' accepted", r->name, cases[i].what);
        *cases[i].at = saved;
    }
    /* The instance layout Swift's completion computes (RO instanceStart and
     * instance size, metadata instance size, alignment and address point):
     * each changed half-word alone is refused for that reason. instanceStart
     * zero and a smaller in-range value pass every other check. */
    uintptr_t *ro = (uintptr_t *)(copy + r->ro);
    uintptr_t start = ro[0] >> 32;
    CHECK(start >= 16 && (d[9] ? start < (uint32_t)ro[1] : start == (uint32_t)ro[1]), "%s: RO instanceStart %lu, size %u",
          r->name, (unsigned long)start, (uint32_t)ro[1]);
    struct { const char *what, *why; uintptr_t *at; uintptr_t value; } layout_cases[] = {
        {"RO instanceStart zero", "RO instance start", &ro[0], (uint32_t)ro[0]},
        {"RO instanceStart smaller", "RO instance start", &ro[0], (uint32_t)ro[0] | (start - 8) << 32},
        {"RO instanceStart 1", "RO instance start", &ro[0], (uint32_t)ro[0] | (uintptr_t)1 << 32},
        {"RO instance size smaller", "RO instance size", &ro[1], ro[1] - 8},
        {"RO reserved half", "RO instance size", &ro[1], ro[1] ^ (uintptr_t)1 << 32},
        {"instance address point", "Swift's completion", &m[5], m[5] + ((uintptr_t)8 << 32)},
        {"instance alignment mask", "Swift's completion", &m[6], m[6] ^ ((uintptr_t)8 << 32)},
        {"instance reserved half", "Swift's completion", &m[6], m[6] ^ ((uintptr_t)1 << 48)},
    };
    for (size_t i = 0; i < sizeof layout_cases / sizeof *layout_cases; i++) {
        uintptr_t saved = *layout_cases[i].at;
        if (saved == layout_cases[i].value) continue;
        *layout_cases[i].at = layout_cases[i].value;
        const char *why = check(r, copy, r->before, r->after);
        CHECK(why && strstr(why, layout_cases[i].why), "%s: mutant '%s' %s%s", r->name, layout_cases[i].what,
              why ? "refused for " : "accepted", why ? why : "");
        *layout_cases[i].at = saved;
    }
    /* Stored properties: the field offset vector and each ivar entry. */
    for (uint32_t i = 0; i < d[9]; i++) {
        uintptr_t *ivar = (uintptr_t *)ro[6] + 1 + 4 * i;
        char *name = (char *)ivar[1];
        struct { const char *what; uintptr_t *at; uintptr_t value; } fields[] = {
            {"field offset", &m[d[10] + i], m[d[10] + i] + 8}, {"ivar offset pointer", &ivar[0], ivar[0] + 8},
            {"ivar name", &ivar[1], (uintptr_t)"other"}, {"ivar type", &ivar[2], ivar[2] ? 0 : ivar[1]},
            {"ivar size", &ivar[3], ivar[3] + ((uintptr_t)8 << 32)}, {"ivar alignment", &ivar[3], ivar[3] ^ 1},
            {"ivar alignment too large", &ivar[3], ivar[3] | 16}};
        for (size_t k = 0; k < sizeof fields / sizeof *fields; k++) {
            /* A field whose size an argument decides has the capture's alignment (swmd_class.h). */
            if (!ivar[2] && !strcmp(fields[k].what, "ivar alignment")) continue;
            uintptr_t saved = *fields[k].at;
            *fields[k].at = fields[k].value;
            CHECK(check(r, copy, r->before, r->after) != NULL, "%s: mutant '%s' of field %u accepted", r->name, fields[k].what, i);
            *fields[k].at = saved;
        }
        CHECK(name && *name, "%s: field %u has no name", r->name, i);
    }
    if (d[9]) {
        uintptr_t list = ro[6], count = *(uintptr_t *)list;
        *(uintptr_t *)list = count - ((uintptr_t)1 << 32);
        CHECK(check(r, copy, r->before, r->after) != NULL, "%s: shorter ivar list accepted", r->name);
        *(uintptr_t *)list = count;
        ro[6] = *(uintptr_t *)(r->metadata + r->ro + 48);       /* Swift's own list: not the record's */
        CHECK(check(r, copy, r->before, r->after) != NULL, "%s: ivar list outside the record accepted", r->name);
        ro[6] = list;
    }
    CHECK(d[9] || check(r, copy, r->before, r->after - 8) != NULL, "%s: short extent accepted", r->name);
    CHECK(check(r, copy, r->before + 8, r->after) != NULL, "%s: wrong address point accepted", r->name);
    hao_swmd_class_env e = env();
    CHECK(hao_swmd_class_check(copy, r->before, r->after, r->descriptor, (const uintptr_t *)r->arguments, r->keys - 1, &e) != NULL,
          "%s: wrong key count accepted", r->name);
    CHECK(!check(r, copy, r->before, r->after), "%s: a mutant was not restored", r->name);
}

enum { RECORDS = 6, CHECKED = RECORDS + 3 };     /* the first RECORDS are also published and raced */
static void records(record *out)
{
    const void *hashable = dlsym(RTLD_DEFAULT, "$sSHMp");
    const void *point = swmd_class_point(), *mode = swmd_class_mode(), *item = swmd_class_item();
    out[0] = (record){.name = "_ContiguousArrayStorage<Point>", .descriptor_symbol = "$ss23_ContiguousArrayStorageCMn",
                      .arguments = {point}, .keys = 1};
    out[1] = (record){.name = "_SetStorage<Mode>", .descriptor_symbol = "$ss11_SetStorageCMn",
                      .arguments = {mode, swift_conformsToProtocol(mode, hashable)}, .keys = 2};
    out[2] = (record){.name = "_DictionaryStorage<Item, Point>", .descriptor_symbol = "$ss18_DictionaryStorageCMn",
                      .arguments = {item, point, swift_conformsToProtocol(item, hashable)}, .keys = 3};
    out[3] = (record){.name = "Holder<Point>", .descriptor_symbol = "$s9SwmdClass6HolderCMn", .arguments = {point}, .keys = 1};
    out[4] = (record){.name = "Fields<Point>", .descriptor_symbol = "$s9SwmdClass6FieldsCMn", .arguments = {point}, .keys = 1};
    out[5] = (record){.name = "RootGeneric<Point>", .descriptor_symbol = "$s9SwmdClass11RootGenericCMn", .arguments = {point}, .keys = 1};
}
/* More classes with stored properties. Fields: some before and after one whose
 * layout is the argument's, an empty one. */
static void stored(record *out)
{
    const void *point = swmd_class_point();
    out[0] = (record){.name = "Stored<Point>", .descriptor_symbol = "$s9SwmdClass6StoredCMn", .arguments = {point}, .keys = 1};
    out[1] = (record){.name = "Fields<Mode>", .descriptor_symbol = "$s9SwmdClass6FieldsCMn", .arguments = {swmd_class_mode()}, .keys = 1};
    out[2] = (record){.name = "GenericActor<Point>", .descriptor_symbol = "$s9SwmdClass12GenericActorCMn", .arguments = {point}, .keys = 1};
}

/* Instantiations of the kinds phase 1 refuses, as Swift built them: each must
 * be refused, for its own reason. */
static void refused(void)
{
    static const char *const expect[][2] = {
        {"DerivedGeneric<Point>", "superclass is not a plain symbolic reference"},
        {"ObjCAncestor<Point>", "superclass is not a plain symbolic reference"},
        {"ResilientAncestor<Point>", "class bounds depend on run time"},
    };
    const void *types[8];
    int n = swmd_class_refused(types);
    CHECK(n == 3, "refused kinds: %d", n);
    const void *point = swmd_class_point();
    for (int i = 0; i < n && i < 3; i++) {
        record r = {.name = expect[i][0], .arguments = {point}, .keys = 1};
        r.metadata = (uintptr_t)types[i];
        r.descriptor = ((const uintptr_t *)types[i])[8];
        layout(&r);
        hao_swmd_class_env e = env();
        const char *why = hao_swmd_class_check(r.metadata, r.before, r.after, r.descriptor, (const uintptr_t *)r.arguments, 1, &e);
        CHECK(why && strstr(why, expect[i][1]), "%s: refused for '%s', expected '%s'", r.name, why ? why : "(accepted)", expect[i][1]);
        printf("%s: refused: %s\n", r.name, why ? why : "(accepted)");
    }
}

static int snapshot(const char *path)
{
    record r[RECORDS]; records(r);
    FILE *f = fopen(path, "w");
    if (!f) { perror(path); return 1; }
    for (int i = 0; i < RECORDS; i++) {
        if (!instantiate(&r[i])) return 1;
        uintptr_t c = copy_of(&r[i]), from = c - r[i].before;
        size_t size = r[i].before + r[i].after;
        fprintf(f, "R %d %zu %zu %u %s\n", i, size, r[i].before, r[i].keys, swmd_class_mangled((const void *)r[i].metadata));
        for (size_t o = 0; o < size; o += 8) {
            uintptr_t v; memcpy(&v, (const void *)(from + o), 8);
            uintptr_t p = v & ~(uintptr_t)7;
            Dl_info info;
            if (p >= from && p < from + size) fprintf(f, "W %zu own %llu\n", o, (unsigned long long)(v - from));
            else if (v > 0x100000000ull && dladdr((const void *)v, &info) && info.dli_fbase)
                fprintf(f, "W %zu image %s %llu\n", o, info.dli_fname, (unsigned long long)(v - (uintptr_t)info.dli_fbase));
            else fprintf(f, "W %zu literal %llu\n", o, (unsigned long long)v);
        }
        Dl_info desc; dladdr((const void *)r[i].descriptor, &desc);
        fprintf(f, "D %d %s %llu\n", i, desc.dli_fname, (unsigned long long)(r[i].descriptor - (uintptr_t)desc.dli_fbase));
    }
    fclose(f);
    return failures != 0;
}

enum { RACERS = 8 };
static record racing[RECORDS];
static const void *raced[RACERS][RECORDS];
static atomic_int arrived;
static void *racer(void *arg)
{
    int n = (int)(intptr_t)arg;
    generic_fn *generic = (generic_fn *)dlsym(RTLD_DEFAULT, "swift_getGenericMetadata");
    atomic_fetch_add(&arrived, 1);
    while (atomic_load(&arrived) < RACERS) { }
    for (int k = 0; k < RECORDS; k++) {
        int i = (n + k) % RECORDS;         /* each thread starts on a different type */
        raced[n][i] = generic(0, racing[i].arguments, (const void *)racing[i].descriptor).value;
    }
    return NULL;
}
static void expected(const void **expect)
{
    const char *e = getenv("SWMD_CLASS_EXPECT");
    if (e) sscanf(e, "%p,%p,%p,%p,%p,%p", &expect[0], &expect[1], &expect[2], &expect[3], &expect[4], &expect[5]);
}
static int race(void)
{
    const void *expect[RECORDS] = {0};
    expected(expect);
    records(racing);
    for (int i = 0; i < RECORDS; i++) racing[i].descriptor = (uintptr_t)dlsym(RTLD_DEFAULT, racing[i].descriptor_symbol);
    pthread_t threads[RACERS];
    for (int n = 0; n < RACERS; n++) pthread_create(&threads[n], NULL, racer, (void *)(intptr_t)n);
    for (int n = 0; n < RACERS; n++) pthread_join(threads[n], NULL);
    SEL count = sel_registerName("count"), probe = sel_registerName("isKindOfClass:");
    for (int i = 0; i < RECORDS; i++) {
        const void *one = raced[0][i];
        for (int n = 1; n < RACERS; n++) CHECK(raced[n][i] == one, "%s: two objects for one key", racing[i].name);
        if (expect[0]) CHECK(one == expect[i], "%s: not the published record", racing[i].name);
        Class c = (Class)(void *)one;
        const uintptr_t *m = one;
        CHECK(class_getSuperclass(c) == (Class)(void *)m[1], "%s: Objective-C superclass", racing[i].name);
        const char *name = class_getName(c);
        static const char *const names[RECORDS] = {"ContiguousArrayStorage", "SetStorage", "DictionaryStorage", "Holder", "Fields", "RootGeneric"};
        CHECK(name && strstr(name, names[i]), "%s: Objective-C name %s", racing[i].name, name ? name : "(null)");
        SEL selector = i < 3 ? count : probe;
        CHECK(class_respondsToSelector(c, selector), "%s: no -%s", racing[i].name, sel_getName(selector));
        char sub[64]; snprintf(sub, sizeof sub, "SwmdClassObserved%d", i);
        Class s = objc_allocateClassPair(c, sub, 0);
        CHECK(s != Nil, "%s: no runtime subclass", racing[i].name);
        if (!s) continue;
        objc_registerClassPair(s);
        CHECK(class_getSuperclass(s) == c && class_respondsToSelector(s, selector) && objc_getClass(sub) == s,
              "%s: runtime subclass", racing[i].name);
        objc_disposeClassPair(s);
    }
    printf("race: %d threads, one object per key%s; Objective-C views agree\n", RACERS,
           expect[0] ? ", the published records" : "");
    return failures != 0;
}

int main(int argc, char **argv)
{
    if (argc == 2 && !strcmp(argv[1], "--race")) return race();
    if (argc == 3 && !strcmp(argv[1], "--snapshot")) return snapshot(argv[2]);
    if (argc == 2 && !strcmp(argv[1], "--exercise")) {
        const void *expect[RECORDS] = {0};
        expected(expect);
        int collections = swmd_class_exercise(expect[0], expect[1], expect[2]);
        return (collections | swmd_class_holder(expect[3]) | swmd_class_fields(expect[4]) | swmd_class_root(expect[5])) != 0;
    }
    record r[CHECKED]; records(r); stored(r + RECORDS);
    for (int i = 0; i < CHECKED; i++) {
        if (!instantiate(&r[i])) continue;
        const char *why = check(&r[i], r[i].metadata, r[i].before, r[i].after);
        /* Swift's own ivar list is a separate allocation: only a record's copy is one whole. */
        if (i >= 4) CHECK(why && strstr(why, "ivar list is not in its record"), "%s as Swift made it: %s", r[i].name, why ? why : "accepted");
        else CHECK(!why, "%s as Swift made it: %s", r[i].name, why);
        uintptr_t c = copy_of(&r[i]);
        why = check(&r[i], c, r[i].before, r[i].after);
        CHECK(!why, "%s copied: %s", r[i].name, why);
        mutants(&r[i], c);
        printf("%s: accepted as made and copied (%zu bytes); mutants refused\n", r[i].name, r[i].before + r[i].after);
    }
    refused();
    printf("%s: %d failures\n", failures ? "FAIL" : "PASS", failures);
    return failures != 0;
}
