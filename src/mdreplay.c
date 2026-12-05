/*
 * Swift metadata a program will ask for, built before it asks (hao_mdreplay_start).
 *
 * A guest program's first use of each generic type makes the Swift runtime
 * build that type's metadata, often in the middle of a user action: Control
 * Center builds about 1,000 the first time its panel opens and 2,000 across
 * every one of its views (laptop sweep 2026-12-03), 90% of them over its own,
 * often private, types. Most of them come from mangled names and generic
 * arguments in the program's own image, so they can be named by where those
 * live, not by their type names (a private or local type's name does not
 * resolve).
 *
 * Recording (HAO_METADATA_RECORD): each guest call of a metadata entry point
 * the counter knows (metacount.c) and of swift_getWitnessTable whose answer is
 * new run-time-built memory is written to hao's diagnostics as one line
 *   hao-mdr R ENTRY ARG...
 * and the images its arguments lie in as
 *   hao-mdr I INDEX g UUID PATH      a guest image, by its LC_UUID
 *   hao-mdr I INDEX n - PATH         a native image, by its path
 * An argument is v<hex> (a value), 0 (null), g<i>+<hex> or n<i>+<hex> (an
 * offset in image i), r<k> (the answer of the k-th R line), A<n>:a,b,...
 * (a pointer to n such words), or ? (none of these: the line is not replayed).
 * A separate converter turns the lines into a replay file.
 *
 * Replay (TEST_SWITCHES builds only): before main, a thread reads <UUID>.mdreplay, UUID the
 * main image's, from the system cache directories (hao_aot_open_trusted: root
 * owned, as the AOT caches; the file root:wheel), checks that every offset
 * lands inside the image it names, and makes the same calls in the same order,
 * each answer standing for its r<k>. Lines with an argument it cannot place
 * are skipped with those that refer to them. Its answers are noted, so the
 * counter (HAO_METADATA_COUNT) reports a later guest request of one as
 * "replayed", not "built". HAO_NO_MDREPLAY turns the replay off.
 */
#include "hao/runtime.h"
#include "hao/aot.h"
#include "hao/gmap.h"
#include "hao/macho.h"
#include "hao/opts.h"
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <mach-o/dyld.h>
#include <mach-o/getsect.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>

extern const void *_dyld_get_shared_cache_range(size_t *length);

enum {   /* the entry points recorded and replayed, by name (dlsym) */
    E_GENERIC, E_PRESPEC, E_MANGLED, E_MANGLED_STATE, E_OPAQUE, E_TUPLE, E_TUPLE2, E_TUPLE3,
    E_FN0, E_FN1, E_FN2, E_FN3, E_EXISTENTIAL, E_METATYPE, E_EXMETATYPE, E_SINGLETON, E_WITNESS, E_CONFORMS, E_ACCESS, E_N
};
static const char *const entry_names[E_N] = {
    "swift_getGenericMetadata", "swift_getCanonicalPrespecializedGenericMetadata",
    "swift_getTypeByMangledNameInContext2", "swift_getTypeByMangledNameInContextInMetadataState2",
    "swift_getOpaqueTypeMetadata2", "swift_getTupleTypeMetadata", "swift_getTupleTypeMetadata2",
    "swift_getTupleTypeMetadata3", "swift_getFunctionTypeMetadata0", "swift_getFunctionTypeMetadata1",
    "swift_getFunctionTypeMetadata2", "swift_getFunctionTypeMetadata3", "swift_getExistentialTypeMetadata",
    "swift_getMetatypeMetadata", "swift_getExistentialMetatypeMetadata", "swift_getSingletonMetadata",
    "swift_getWitnessTable", "swift_conformsToProtocol",
    "access",   /* not an entry point: a type descriptor's own metadata access function (its AccessFunction field) */
};
static uint64_t entries[E_N];
static pthread_once_t once = PTHREAD_ONCE_INIT;
static void init_entries(void)
{
    for (int k = 0; k < E_ACCESS; k++) entries[k] = (uint64_t)(uintptr_t)dlsym(RTLD_DEFAULT, entry_names[k]);
}

#define MAX_ARRAY 64
#define MAX_DEPTH 64   /* metadata described by its parts, nested */

/* ------------------------------------------------------------------ descriptors */
static uint32_t rd32(uint64_t a) { uint32_t v; memcpy(&v, (const void *)(uintptr_t)a, 4); return v; }
static uint16_t rd16(uint64_t a) { uint16_t v; memcpy(&v, (const void *)(uintptr_t)a, 2); return v; }

/* A context descriptor's generic header (GenericContextDescriptorHeader: NumParams, NumRequirements,
 * NumKeyArguments, Flags, after the kind's fixed fields), 0 when it is not generic, 1 when its kind is not one
 * of these. */
static uint64_t generic_header(uint64_t desc)
{
    uint32_t flags = rd32(desc);
    if (!(flags & 0x80)) return 0;                  /* not generic */
    switch (flags & 0x1f) {
    case 17: case 18: return desc + 28 + 8;            /* struct, enum: then InstantiationCache, DefaultInstantiationPattern */
    case 16: return desc + 44 + 8;                     /* class */
    case 1: return desc + 12;                          /* extension: Flags, Parent, ExtendedContext */
    case 2: case 4: return desc + 8;                   /* anonymous, opaque type: Flags, Parent */
    default: return 1;
    }
}
/* The key arguments a context descriptor's generic environment takes, 0 when it is not generic, -1 when its
 * kind is not one of these. */
static int key_arguments(uint64_t desc)
{
    if (!desc) return 0;
    uint64_t h = generic_header(desc);
    if (h <= 1) return h ? -1 : 0;
    unsigned n = rd16(h + 4);
    return n <= MAX_ARRAY ? (int)n : -1;
}
/* Its type packs (variadic generics: SwiftUI's TupleContent<Pack{...}>): the first NumShapeClasses key
 * arguments are counts, and each pack argument (GenericPackShapeDescriptor Index) points to that many
 * metadata or witness tables (GenericContextDescriptorFlags HasTypePacks; the shape header follows the
 * parameters, 4-aligned, and the 12-byte requirements). shape[k]: the shape class of key argument k for a
 * pack, -1 for an ordinary one. Number of shape classes, or -1. */
static int key_layout(uint64_t desc, int nkeys, int shape[MAX_ARRAY])
{
    for (int k = 0; k < nkeys; k++) shape[k] = -1;
    uint64_t h = generic_header(desc);
    if (h <= 1 || !(rd16(h + 6) & 1)) return 0;        /* no type packs */
    unsigned np = rd16(h), nr = rd16(h + 2);
    uint64_t ps = h + 8 + ((np + 3u) & ~3u) + 12ull * nr;
    unsigned npacks = rd16(ps), nshapes = rd16(ps + 2);
    if (nshapes > (unsigned)nkeys || npacks > MAX_ARRAY) return -1;
    for (unsigned k = 0; k < npacks; k++) {
        unsigned index = rd16(ps + 4 + 8 * k + 2), sc = rd16(ps + 4 + 8 * k + 4);
        if (index >= (unsigned)nkeys || sc >= nshapes) return -1;
        shape[index] = (int)sc;
    }
    return (int)nshapes;
}

/* A metadata's nominal type descriptor and where its generic arguments lie: a struct, enum or Optional's at
 * word 1 and word 2 on; a Swift class's at its Description field (ClassMetadata: isa, superclass, cache,
 * vtable, data, flags, instance address point, size, alignment mask, class size, class address point, then
 * Description at byte 64) and at its descriptor's generic argument offset (MetadataPositiveSizeInWords minus
 * NumImmediateMembers; a class with a resilient superclass, whose bounds only the runtime knows, has none here). */
/* a descriptor address in a loaded image (guest or native), whose first 40 bytes read: before any plain read */
static bool descriptor_at(uint64_t d)
{
    uint64_t w;
    if (!d || (d & 3) || !hao_probe_read8(d, &w) || !hao_probe_read8(d + 32, &w)) return false;
    if (hao_image_for_addr(d)) return true;
    Dl_info di;
    return dladdr((const void *)(uintptr_t)d, &di) && di.dli_fbase;
}
/* MD is metadata, checked against its own descriptor (a pointer among generic arguments may be a witness table,
 * a label string, anything): a struct's descriptor is a struct's (kind 17), an enum's or Optional's an enum's
 * (18); a Swift class's (16) sizes its metadata as the class does (classSize = 8 * (negative + positive size
 * in words), classAddressPoint = 8 * negative size: ClassMetadata words 7 and 7.5). */
static bool nominal_of(uint64_t md, uint64_t *desc, uint64_t *args)
{
    uint64_t kind, d;
    if (!hao_probe_read8(md, &kind)) return false;
    if (kind >= 0x200 && kind <= 0x202) {
        if (!hao_probe_read8(md + 8, &d) || !descriptor_at(d)) return false;
        if ((rd32(d) & 0x1f) != (kind == 0x200 ? 17u : 18u)) return false;
        *desc = d; *args = md + 16;
        return true;
    }
    if (kind <= 0x7ff) return false;   /* another non-class kind */
    uint64_t sizes;
    if (!hao_probe_read8(md + 64, &d) || !descriptor_at(d) || (rd32(d) & 0x1f) != 16) return false;
    if ((rd32(d) >> 16) & 0x2000) return false;   /* Class_HasResilientSuperclass */
    uint32_t neg = rd32(d + 24), pos = rd32(d + 28), imm = rd32(d + 32);
    if (!hao_probe_read8(md + 56, &sizes) || (uint32_t)sizes != 8u * (neg + pos) || (uint32_t)(sizes >> 32) != 8u * neg) return false;
    if (pos <= imm || pos - imm > 4096) return false;
    *desc = d; *args = md + 8ull * (pos - imm);
    return true;
}

static uint64_t relative(uint64_t at, bool indirectable);
/* For each key argument that is a witness table, the key argument holding its conforming type: DESC's generic
 * requirements (GenericRequirementDescriptor, 12 bytes: Flags, Param, Protocol; kind Protocol = 0, a key
 * argument when Flags has 0x80), in order after the key parameters, each naming its subject parameter by a
 * mangled name (x the first, q_ the second, q<n>_ the (n+2)th). wt_type[k]: that index, -1 for a key argument
 * that is not such a table, -2 for a table whose subject is not a parameter (an associated type: its type is
 * not among the arguments). False when the layout does not read. */
static bool witness_subjects(uint64_t desc, int nkeys, int wt_type[MAX_ARRAY])
{
    for (int k = 0; k < nkeys; k++) wt_type[k] = -1;
    uint64_t h = generic_header(desc);
    if (h <= 1) return h == 0;
    unsigned np = rd16(h), nr = rd16(h + 2);
    unsigned keyparams = 0;
    for (unsigned i = 0; i < np; i++) if (((const uint8_t *)(uintptr_t)(h + 8))[i] & 0x80) keyparams++;
    uint64_t req = h + 8 + ((np + 3u) & ~3u);
    int next = (int)keyparams;
    for (unsigned j = 0; j < nr; j++, req += 12) {
        uint32_t flags = rd32(req);
        if (!(flags & 0x80)) continue;                 /* no key argument */
        if (next >= nkeys) return false;
        if ((flags & 0x1f) != 0) { next++; continue; }   /* a key argument, not a protocol's table */
        uint64_t name = relative(req + 4, false);
        int subject = -2;
        if (name) {
            const char *n = (const char *)(uintptr_t)name;
            char b[8] = {0};
            for (int i = 0; i < 7; i++) { uint64_t w; if (!hao_probe_read8(name + (uint64_t)i, &w)) return false; b[i] = (char)(w & 0xff); if (!b[i]) break; }
            (void)n;
            if (!strcmp(b, "x")) subject = 0;
            else if (!strcmp(b, "q_")) subject = 1;
            else if (b[0] == 'q' && b[1] >= '0' && b[1] <= '9' && b[2] == '_' && !b[3]) subject = b[1] - '0' + 2;
            if (subject >= (int)keyparams) subject = -2;
        }
        wt_type[next++] = subject;
    }
    return true;
}

/* ------------------------------------------------------------------ recording */
static pthread_mutex_t rec_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_mutex_t replay_lock;
void hao_mdreplay_fork_child(void)
{
    rec_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER;
    replay_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER;
}
static hao_gmap results = HAO_GMAP_INIT(2, 1, 10, 22);   /* recorded answer -> record index + 1 */
static uint64_t nrecords;
static struct { uint64_t base; char kind; } images[256];
static unsigned nimages;
static uint64_t cache_lo, cache_hi;
static bool cache_named;   /* the C line written */
extern bool _dyld_get_shared_cache_uuid(unsigned char uuid[16]);

int hao_mdreplay_entry(uint64_t pc)
{
    pthread_once(&once, init_entries);
    for (int k = 0; k < E_N; k++) if (entries[k] && entries[k] == pc) return k;
    return -1;
}

/* the image index of BASE, writing its I line the first time (under rec_lock) */
static int image_index(FILE *f, uint64_t base, char kind, const char *path, const uint8_t *uuid)
{
    for (unsigned i = 0; i < nimages; i++) if (images[i].base == base) return (int)i;
    if (nimages == sizeof images / sizeof *images) return -1;
    images[nimages] = (typeof(images[0])){base, kind};
    hao_diag_prefix(f);
    fprintf(f, "hao-mdr I %u %c ", nimages, kind);
    if (uuid) for (int k = 0; k < 16; k++) fprintf(f, "%02X", uuid[k]); else fputc('-', f);
    fprintf(f, " %s\n", path);
    return (int)nimages++;
}

static bool built(uint64_t r);
static uint64_t relative(uint64_t at, bool indirectable);
static bool descriptor_at(uint64_t d);
static bool token_depth(FILE *f, uint64_t p, char *buf, size_t n, int depth);
static bool array_depth(FILE *f, uint64_t a, int n, char *buf, size_t size, int depth);
static bool key_args_depth(FILE *f, uint64_t desc, uint64_t a, char *buf, size_t size, int depth);
static long synthesize_witness_of(FILE *f, uint64_t wt, uint64_t type, int depth);
/* Built metadata no recorded request answered (native code made it): described by itself, as the request that
 * makes it, written first as a line of its own: a generic struct, enum or Optional by its descriptor and
 * generic arguments (at word 2: Metadata.h, a value type's generic argument offset), a tuple by its elements
 * and labels. Its index, or -1. */
static long synthesize(FILE *f, uint64_t md, int depth)
{
    uint64_t kind, desc;
    if (depth > MAX_DEPTH || !hao_probe_read8(md, &kind)) return -1;
    /* SwiftUI view types nest dozens of levels: the buffers live on the heap, not on the (guest) thread's stack */
    struct { char line[2048], t[2][1600]; } *b = malloc(sizeof *b);
    if (!b) return -1;
    char *line = b->line, (*t)[1600] = b->t;
    long k = -1;
    uint64_t ga0;
    if (nominal_of(md, &desc, &ga0) && !(rd32(desc) & 0x80)) {
        /* a non-generic value type whose metadata the runtime made (a resilient layout, initialized once): its
         * descriptor's access function, as compiled code gets it */
        if (!relative(desc + 12, false) || !token_depth(f, desc, t[1], sizeof t[1], depth + 1)) goto out;
        snprintf(line, sizeof b->line, "access %s", t[1]);
    } else if (kind >= 0x200 && kind <= 0x202 ? true : kind > 0x7ff) {
        uint64_t gargs;
        if (!nominal_of(md, &desc, &gargs) || !(rd32(desc) & 0x80)) goto out;
        int nk = key_arguments(desc);
        if (nk <= 0 || !key_args_depth(f, desc, gargs, t[0], sizeof b->t[0], depth + 1) ||
            !token_depth(f, desc, t[1], sizeof b->t[1], depth + 1)) goto out;
        snprintf(line, sizeof b->line, "swift_getGenericMetadata v0 %s %s", t[0], t[1]);
    } else if (kind == 0x303) {
        /* ExistentialTypeMetadata: Flags (ExistentialTypeFlags: bit 31 the class constraint, bit 30 a superclass
         * constraint), NumProtocols, then the superclass if any, then the protocols (ProtocolDescriptorRef, bit 0
         * an ObjC protocol): swift_getExistentialTypeMetadata(constraint, superclass, count, protocols) */
        uint64_t fw;
        if (!hao_probe_read8(md + 8, &fw)) goto out;
        uint32_t eflags = (uint32_t)fw, count = (uint32_t)(fw >> 32);
        if (count > MAX_ARRAY) goto out;
        uint64_t at = md + 16, super = 0;
        if (eflags & 0x40000000u) { if (!hao_probe_read8(at, &super)) goto out; at += 8; }
        size_t pt = (size_t)snprintf(t[0], sizeof b->t[0], "P%u:", count);
        for (uint32_t i = 0; i < count; i++) {
            uint64_t w; char x[96];
            if (!hao_probe_read8(at + 8ull * i, &w) || !token_depth(f, w & ~1ull, x, sizeof x, depth + 1)) goto out;
            pt += (size_t)snprintf(t[0] + pt, sizeof b->t[0] - pt, "%s%s|%llu", i ? "," : "", x, (unsigned long long)(w & 1));
        }
        if (!token_depth(f, super, t[1], sizeof b->t[1], depth + 1)) goto out;
        snprintf(line, sizeof b->line, "swift_getExistentialTypeMetadata v%x %s v%x %s", (eflags >> 31) & 1, t[1], count, count ? t[0] : "0");
    } else if (kind == 0x301) {   /* TupleTypeMetadata: NumElements, Labels, then (Type, Offset) pairs */
        uint64_t count, labels;
        if (!hao_probe_read8(md + 8, &count) || count > MAX_ARRAY || !hao_probe_read8(md + 16, &labels)) goto out;
        size_t at = (size_t)snprintf(t[0], sizeof b->t[0], "A%llu:", (unsigned long long)count);
        for (uint64_t i = 0; i < count; i++) {
            uint64_t el; char x[96];
            if (!hao_probe_read8(md + 24 + 16 * i, &el) || !token_depth(f, el, x, sizeof x, depth + 1)) goto out;
            at += (size_t)snprintf(t[0] + at, sizeof b->t[0] - at, "%s%s", i ? "," : "", x);
        }
        if (!token_depth(f, labels, t[1], sizeof b->t[1], depth + 1)) goto out;
        snprintf(line, sizeof b->line, "swift_getTupleTypeMetadata v0 v%llx %s %s 0", (unsigned long long)count, count ? t[0] : "0", t[1]);
    } else goto out;
    k = (long)nrecords++;
    bool fresh = false;
    uint64_t *slot = hao_gmap_claim1(&results, md, &fresh);
    if (slot && fresh) { slot[1] = (uint64_t)k + 1; hao_gmap_publish1(&results, slot, md); }
    hao_diag_prefix(f);
    fprintf(f, "hao-mdr R %s\n", line);
out:
    free(b);
    return k;
}

/* Metadata at P that lies in an image but is made valid only by its type's access function: a type with
 * singleton or foreign metadata initialization (TypeContextDescriptorFlags kind-specific bits 0-1) keeps its
 * metadata in its image's data and fills it in on first access. Its address alone, replayed before that
 * access, is metadata not yet initialized (the runtime faults on it, laptop 2026-12-03): such metadata is
 * written as its access function's call. *DESC its descriptor. */
static bool needs_init(uint64_t p, uint64_t *desc)
{
    uint64_t d, ga;
    if (!nominal_of(p, &d, &ga)) return false;
    uint32_t flags = rd32(d);
    unsigned k = flags & 0x1f;
    if ((k != 16 && k != 17 && k != 18) || (flags & 0x80) || !((flags >> 16) & 3) || !relative(d + 12, false)) return false;
    *desc = d;
    return true;
}

/* A pointer's token into BUF; false when it has none (under rec_lock). */
static bool token(FILE *f, uint64_t p, char *buf, size_t n) { return token_depth(f, p, buf, n, 0); }
static bool token_depth(FILE *f, uint64_t p, char *buf, size_t n, int depth)
{
    if (!p) { snprintf(buf, n, "0"); return true; }
    const uint64_t *e = hao_gmap_get1(&results, p);
    if (e) { snprintf(buf, n, "r%llu", (unsigned long long)(e[1] - 1)); return true; }
    if (built(p)) {   /* run-time memory: its address means nothing in another run */
        long k = synthesize(f, p, depth);
        if (k < 0) return false;
        snprintf(buf, n, "r%ld", k);
        return true;
    }
    uint64_t idesc, iargs;
    if (nominal_of(p, &idesc, &iargs) && (rd32(idesc) & 0x80)) {
        /* an image's metadata of a generic type: a canonical prespecialization, which the runtime installs and
         * initializes on first use; its address alone, replayed before that, is not yet metadata (laptop
         * 2026-12-03, a tuple of one). The request that makes it answers it, initialized. */
        long k = synthesize(f, p, depth);
        if (k < 0) return false;
        snprintf(buf, n, "r%ld", k);
        return true;
    }
    if (needs_init(p, &idesc)) {   /* an image's metadata its access function initializes: that call */
        char dt[96];
        if (depth > MAX_DEPTH || !token_depth(f, idesc, dt, sizeof dt, depth + 1)) return false;
        long k = (long)nrecords++;
        bool fresh = false;
        uint64_t *slot = hao_gmap_claim1(&results, p, &fresh);
        if (slot && fresh) { slot[1] = (uint64_t)k + 1; hao_gmap_publish1(&results, slot, p); }
        hao_diag_prefix(f);
        fprintf(f, "hao-mdr R access %s\n", dt);
        snprintf(buf, n, "r%ld", k);
        return true;
    }
    hao_image *im = hao_image_for_addr(p);
    if (im) {
        /* a guest image by its LC_UUID; one from the arm64 shared cache (a private framework the program
         * links) without one by its path, which names it in that cache (the cache is fixed per system build) */
        int i = image_index(f, im->base, 'g', im->path, im->has_uuid ? im->uuid : NULL);
        if (i < 0 || (!im->has_uuid && !im->dsc)) return false;
        snprintf(buf, n, "g%d+%llx", i, (unsigned long long)(p - im->base));
        return true;
    }
    Dl_info di;
    if (dladdr((const void *)(uintptr_t)p, &di) && di.dli_fbase && di.dli_fname) {
        int i = image_index(f, (uint64_t)(uintptr_t)di.dli_fbase, 'n', di.dli_fname, NULL);
        if (i < 0) return false;
        snprintf(buf, n, "n%d+%llx", i, (unsigned long long)(p - (uint64_t)(uintptr_t)di.dli_fbase));
        return true;
    }
    if (p >= cache_lo && p < cache_hi) {
        /* in the shared cache but in no image: data the cache build added (hao-patcher's prespecialization
         * catalog: metadata and witness tables). Its offset holds for that cache build only: the file names it. */
        if (!cache_named) {
            unsigned char u[16];
            if (!_dyld_get_shared_cache_uuid(u)) return false;
            hao_diag_prefix(f);
            fprintf(f, "hao-mdr C ");
            for (int k = 0; k < 16; k++) fprintf(f, "%02X", u[k]);
            fprintf(f, "\n");
            cache_named = true;
        }
        snprintf(buf, n, "c+%llx", (unsigned long long)(p - cache_lo));
        return true;
    }
    return false;
}

/* A relative pointer's target (RelativeDirectPointer), or with INDIRECTABLE and bit 0 set the pointer it
 * points to (RelativeIndirectablePointer) */
static uint64_t relative(uint64_t at, bool indirectable)
{
    int32_t off;
    memcpy(&off, (const void *)(uintptr_t)at, 4);
    if (!off) return 0;
    uint64_t t = at + (uint64_t)(int64_t)(off & (indirectable ? ~1 : ~0));
    if (indirectable && (off & 1)) { uint64_t v = 0; return hao_probe_read8(t, &v) ? v : 0; }
    return t;
}
/* A witness table built at run time (WT, in an array of generic arguments SIB): its conformance descriptor
 * (word 0: Metadata.h WitnessTable::Description) names the protocol and the conforming type's descriptor; the
 * argument whose metadata has that descriptor is the type. Written as the conformance query that answers it
 * (the runtime keeps one table per conformance and type). Its index, or -1. */
static long synthesize_witness_of(FILE *f, uint64_t wt, uint64_t type, int depth);
/* WT, a witness table built at run time for TYPE's conformance (its descriptor, word 0, names the protocol):
 * written as the conformance query that answers it. Its index, or -1. */
static long synthesize_witness_of(FILE *f, uint64_t wt, uint64_t type, int depth)
{
    uint64_t conf;
    if (depth > MAX_DEPTH || !hao_probe_read8(wt, &conf) || built(conf) || !descriptor_at(conf)) return -1;
    uint32_t flags = rd32(conf + 12);
    unsigned tkind = (flags >> 3) & 7;              /* ConformanceFlags TypeReferenceKind */
    uint64_t proto = relative(conf, true), tdesc = 0;
    if (tkind == 0) tdesc = relative(conf + 4, false);
    else if (tkind == 1) { uint64_t at = relative(conf + 4, false), v = 0; tdesc = at && hao_probe_read8(at, &v) ? v : 0; }
    if (!proto || !tdesc) return -1;
    uint64_t d, ga;   /* the conformance is TYPE's own: its descriptor is the one the conformance names */
    if (!type || !nominal_of(type, &d, &ga) || d != tdesc) return -1;
    char tt[96], pt[96];
    if (!token_depth(f, type, tt, sizeof tt, depth + 1) || !token_depth(f, proto, pt, sizeof pt, depth + 1)) return -1;
    long k = (long)nrecords++;
    bool fresh = false;
    uint64_t *slot = hao_gmap_claim1(&results, wt, &fresh);
    if (slot && fresh) { slot[1] = (uint64_t)k + 1; hao_gmap_publish1(&results, slot, wt); }
    hao_diag_prefix(f);
    fprintf(f, "hao-mdr R swift_conformsToProtocol %s %s\n", tt, pt);
    return k;
}

/* an array of N pointers at A: "A<n>:t,t,..." */
static bool array_token(FILE *f, uint64_t a, int n, char *buf, size_t size) { return array_depth(f, a, n, buf, size, 0); }
static bool array_depth(FILE *f, uint64_t a, int n, char *buf, size_t size, int depth)
{
    if (!a || n <= 0) { snprintf(buf, size, "0"); return true; }
    uint64_t w[MAX_ARRAY];
    if (n > MAX_ARRAY) return false;
    for (int k = 0; k < n; k++) if (!hao_probe_read8(a + 8ull * (unsigned)k, &w[k])) return false;
    size_t at = (size_t)snprintf(buf, size, "A%d:", n);
    for (int k = 0; k < n && at < size; k++) {
        char t[64];
        if (!token_depth(f, w[k], t, sizeof t, depth)) {
            /* a witness table among generic arguments, built at run time */
            long r = -1;   /* a table whose type is not known exactly: not guessed (synthesize_witness) */
            if (r < 0) {
                {   /* why an argument cannot be placed (record mode is a diagnostic run) */
                    uint64_t k0 = 0, k1 = 0;
                    hao_probe_read8(w[k], &k0); hao_probe_read8(w[k] + 8, &k1);
                    hao_diag_prefix(f);
                    Dl_info di;
                    bool named = k1 && dladdr((const void *)(uintptr_t)k1, &di) && di.dli_sname;
                    fprintf(f, "hao-mdr # argument %d of %d: %#llx (built %d) words %#llx %#llx; descriptor flags %#x keys %d access %#llx %s\n",
                            k, n, (unsigned long long)w[k], built(w[k]), (unsigned long long)k0, (unsigned long long)k1,
                            k0 >= 0x200 && k0 <= 0x202 ? rd32(k1) : 0, k0 >= 0x200 && k0 <= 0x202 ? key_arguments(k1) : 0,
                            k0 >= 0x200 && k0 <= 0x202 ? (unsigned long long)relative(k1 + 12, false) : 0ull, named ? di.dli_sname : "");
                }
                return false;
            }
            snprintf(t, sizeof t, "r%ld", r);
        }
        at += (size_t)snprintf(buf + at, size - at, "%s%s", k ? "," : "", t);
    }
    return at < size;
}

/* DESC's key arguments at A: "A<n>:t,..." where a shape count is v<n> and a pack K<n>:t;t;... */
static bool key_args_depth(FILE *f, uint64_t desc, uint64_t a, char *buf, size_t size, int depth)
{
    int n = key_arguments(desc);
    if (n < 0) return false;
    int shape[MAX_ARRAY], wt_type[MAX_ARRAY];
    int nshapes = n ? key_layout(desc, n, shape) : 0;
    if (nshapes < 0 || (n && !witness_subjects(desc, n, wt_type))) return false;
    uint64_t w[MAX_ARRAY];
    for (int k = 0; k < n; k++) if (!hao_probe_read8(a + 8ull * (unsigned)k, &w[k])) return false;
    size_t at = (size_t)snprintf(buf, size, "A%d:", n);
    for (int k = 0; k < n && at < size; k++) {
        char t[1600];
        if (k < nshapes) snprintf(t, sizeof t, "v%llx", (unsigned long long)w[k]);   /* a shape class's count */
        else if (shape[k] >= 0) {   /* a pack: count metadata (bit 0 of its address: allocated on the heap) */
            uint64_t count = w[shape[k]], pack = w[k] & ~1ull;
            if (count > MAX_ARRAY) return false;
            size_t pt = (size_t)snprintf(t, sizeof t, "K%llu:", (unsigned long long)count);
            for (uint64_t i = 0; i < count; i++) {
                uint64_t el; char x[96];
                if (!hao_probe_read8(pack + 8 * i, &el) || !token_depth(f, el, x, sizeof x, depth)) return false;
                pt += (size_t)snprintf(t + pt, sizeof t - pt, "%s%s", i ? ";" : "", x);
            }
        } else if (wt_type[k] != -1) {   /* a witness table: its exact conforming type, or nothing */
            if (!token_depth(f, w[k], t, sizeof t, depth)) {
                long r = built(w[k]) && wt_type[k] >= 0 && wt_type[k] < n ? synthesize_witness_of(f, w[k], w[wt_type[k]], depth) : -1;
                if (r < 0) {   /* why (record mode is a diagnostic run): the table's conformance against the subject's type */
                    uint64_t conf = 0, td = 0, sd = 0, sa = 0;
                    hao_probe_read8(w[k], &conf);
                    unsigned tk = conf && descriptor_at(conf) ? (rd32(conf + 12) >> 3) & 7 : 9;
                    if (tk == 0) td = relative(conf + 4, false);
                    bool nom = wt_type[k] >= 0 && wt_type[k] < n && nominal_of(w[wt_type[k]], &sd, &sa);
                    uint64_t kw = 0; if (wt_type[k] >= 0 && wt_type[k] < n) hao_probe_read8(w[wt_type[k]], &kw);
                    Dl_info a1, a2;
                    const char *n1 = td && dladdr((const void *)(uintptr_t)td, &a1) && a1.dli_sname ? a1.dli_sname : "?";
                    const char *n2 = sd && dladdr((const void *)(uintptr_t)sd, &a2) && a2.dli_sname ? a2.dli_sname : "?";
                    hao_image *gi = hao_image_for_addr(w[k]);
                    Dl_info a3;
                    const char *where = gi ? gi->path : dladdr((const void *)(uintptr_t)w[k], &a3) && a3.dli_fname ? a3.dli_fname : "no image";
                    hao_diag_prefix(f);
                    fprintf(f, "hao-mdr # key %d of %d: a table %#llx in %s (built %d), subject %d (kind word %#llx, nominal %d); conformance type ref %u %s, subject %s\n",
                            k, n, (unsigned long long)w[k], where, built(w[k]), wt_type[k], (unsigned long long)kw, nom, tk, n1, n2);
                    return false;
                }
                snprintf(t, sizeof t, "r%ld", r);
            }
        } else if (!token_depth(f, w[k], t, sizeof t, depth)) {
            {
                uint64_t w0 = 0; hao_probe_read8(w[k], &w0);
                hao_diag_prefix(f); fprintf(f, "hao-mdr # key %d of %d: %#llx (word %#llx, built %d)\n", k, n, (unsigned long long)w[k], (unsigned long long)w0, built(w[k]));
            }
            return false;
        }
        at += (size_t)snprintf(buf + at, size - at, "%s%s", k ? "," : "", t);
    }
    return at < size;
}
static bool key_args_token(FILE *f, uint64_t desc, uint64_t a, char *buf, size_t size) { return key_args_depth(f, desc, a, buf, size, 0); }

/* memory the runtime built at run time: libswiftCore's initial metadata pool (its zero-fill sections, which lie
 * inside the shared cache's range) or outside every image; not static metadata nor a catalog's answer (as
 * metacount.c classifies them) */
static uint64_t pool[4][2];
static void init_pool(void)
{
    size_t len = 0;
    cache_lo = (uint64_t)(uintptr_t)_dyld_get_shared_cache_range(&len);
    cache_hi = cache_lo + len;
    Dl_info d;
    void *core = dlsym(RTLD_DEFAULT, "swift_getTypeName");
    if (!core || !dladdr(core, &d) || !d.dli_fbase) return;
    static const char *const segsect[4][2] = {{"__DATA", "__bss"}, {"__DATA", "__common"}, {"__DATA_DIRTY", "__bss"}, {"__DATA_DIRTY", "__common"}};
    for (int k = 0; k < 4; k++) {
        unsigned long size = 0;
        uint8_t *at = getsectiondata((const struct mach_header_64 *)d.dli_fbase, segsect[k][0], segsect[k][1], &size);
        if (at && size) { pool[k][0] = (uint64_t)(uintptr_t)at; pool[k][1] = (uint64_t)(uintptr_t)at + size; }
    }
}
static pthread_once_t pool_once = PTHREAD_ONCE_INIT;
static bool built(uint64_t r)
{
    pthread_once(&pool_once, init_pool);
    if (!r) return false;
    for (int k = 0; k < 4; k++) if (r >= pool[k][0] && r < pool[k][1]) return true;
    if ((r >= cache_lo && r < cache_hi) || hao_image_for_addr(r)) return false;
    Dl_info di;
    return !(dladdr((const void *)(uintptr_t)r, &di) && di.dli_fbase);
}

/* After a guest call of entry E (A: x0-x7 before it) answered R: its line, when R is new built memory. */
void hao_mdreplay_record(int e, const uint64_t a[8], uint64_t r)
{
    if (e < 0 || e >= E_N || !built(r) || hao_gmap_get1(&results, r)) return;
    char line[4096], t[3][1600];
    bool ok = true;
    hao_diag_blk blk;
    hao_crit_enter(); pthread_mutex_lock(&rec_lock);
    FILE *f = hao_diag_block(&blk);
    if (hao_gmap_get1(&results, r)) goto out;   /* another thread recorded it */
#define TOK(i, v) (ok &= token(f, (v), t[i], sizeof t[i]))
#define VAL(i, v) snprintf(t[i], sizeof t[i], "v%llx", (unsigned long long)(v))
    switch (e) {
    case E_GENERIC: case E_PRESPEC:   /* (request, arguments, descriptor[, token]) */
        VAL(0, a[0]);
        ok &= key_args_token(f, a[2], a[1], t[1], sizeof t[1]);
        TOK(2, a[2]);
        snprintf(line, sizeof line, "%s %s %s", t[0], t[1], t[2]);
        if (e == E_PRESPEC) { char k[64]; ok &= token(f, a[3], k, sizeof k); strlcat(line, " ", sizeof line); strlcat(line, k, sizeof line); }
        break;
    case E_MANGLED: case E_MANGLED_STATE: {   /* ([state,] name, length, context, arguments) */
        int o = e == E_MANGLED_STATE;
        TOK(0, a[o]);
        TOK(1, a[o + 2]);
        ok &= key_args_token(f, a[o + 2], a[o + 3], t[2], sizeof t[2]);
        if (o) snprintf(line, sizeof line, "v%llx %s v%llx %s %s", (unsigned long long)a[0], t[0], (unsigned long long)a[2], t[1], t[2]);
        else snprintf(line, sizeof line, "%s v%llx %s %s", t[0], (unsigned long long)a[1], t[1], t[2]);
        break;
    }
    case E_OPAQUE: {   /* (request, arguments, descriptor, index) */
        ok &= key_args_token(f, a[2], a[1], t[1], sizeof t[1]);
        TOK(2, a[2]);
        snprintf(line, sizeof line, "v%llx %s %s v%llx", (unsigned long long)a[0], t[1], t[2], (unsigned long long)a[3]);
        break;
    }
    case E_TUPLE:   /* (request, flags, elements, labels, proposed witnesses) */
        ok &= array_token(f, a[2], (int)(a[1] & 0xffff), t[0], sizeof t[0]) && (a[1] & 0xffff) <= MAX_ARRAY;
        TOK(1, a[3]);
        ok &= !a[4];
        snprintf(line, sizeof line, "v%llx v%llx %s %s 0", (unsigned long long)a[0], (unsigned long long)a[1], t[0], t[1]);
        break;
    case E_TUPLE2: case E_TUPLE3: {   /* (request, e0, e1[, e2], labels, proposed witnesses) */
        int n = e == E_TUPLE2 ? 2 : 3;
        char el[3][64];
        for (int k = 0; k < n; k++) ok &= token(f, a[1 + k], el[k], sizeof el[k]);
        TOK(0, a[1 + n]);
        ok &= !a[2 + n];
        if (n == 2) snprintf(line, sizeof line, "v%llx %s %s %s 0", (unsigned long long)a[0], el[0], el[1], t[0]);
        else snprintf(line, sizeof line, "v%llx %s %s %s %s 0", (unsigned long long)a[0], el[0], el[1], el[2], t[0]);
        break;
    }
    case E_FN0: case E_FN1: case E_FN2: case E_FN3: {   /* (flags, parameters..., result) */
        int n = e - E_FN0;
        size_t at = (size_t)snprintf(line, sizeof line, "v%llx", (unsigned long long)a[0]);
        for (int k = 1; k <= n + 1 && ok; k++) { char x[64]; ok &= token(f, a[k], x, sizeof x); at += (size_t)snprintf(line + at, sizeof line - at, " %s", x); }
        break;
    }
    case E_EXISTENTIAL: {   /* (class constraint, superclass, protocol count, protocols): a protocol word's bit 0 is its ObjC flag */
        int n = (int)a[2];
        ok &= n >= 0 && n <= MAX_ARRAY;
        TOK(0, a[1]);
        size_t at = (size_t)snprintf(line, sizeof line, "v%llx %s v%llx ", (unsigned long long)a[0], t[0], (unsigned long long)a[2]);
        at += (size_t)snprintf(line + at, sizeof line - at, "P%d:", n);
        for (int k = 0; k < n && ok; k++) {
            uint64_t w; char x[64];
            ok &= hao_probe_read8(a[3] + 8ull * (unsigned)k, &w) && token(f, w & ~1ull, x, sizeof x);
            at += (size_t)snprintf(line + at, sizeof line - at, "%s%s|%llu", k ? "," : "", x, (unsigned long long)(w & 1));
        }
        break;
    }
    case E_METATYPE: case E_EXMETATYPE: TOK(0, a[0]); snprintf(line, sizeof line, "%s", t[0]); break;
    case E_SINGLETON: TOK(0, a[1]); snprintf(line, sizeof line, "v%llx %s", (unsigned long long)a[0], t[0]); break;
    case E_WITNESS: {   /* (conformance, type, instantiation arguments: the conditional requirements' tables) */
        int n = a[2] && descriptor_at(a[0]) ? (int)((rd32(a[0] + 12) >> 8) & 0xff) : 0;
        if (!n) {
            TOK(0, a[0]);
            TOK(1, a[1]);
            snprintf(line, sizeof line, "%s %s 0", t[0], t[1]);
            break;
        }
        /* With conditional requirements the arguments are tables the runtime made, whose own types the call does
         * not name. The type does name the table: a type conforms to a protocol at most once, and the runtime's
         * conformance query finds that conformance, makes its conditional arguments and answers the same table
         * (one per conformance and type). */
        uint64_t proto = descriptor_at(a[0]) ? relative(a[0], true) : 0;
        TOK(1, a[1]);
        ok &= proto && token(f, proto, t[0], sizeof t[0]);
        e = E_CONFORMS;
        snprintf(line, sizeof line, "%s %s", t[1], t[0]);
        break;
    }
    }
    if (!ok) snprintf(line, sizeof line, "? %llx %llx %llx %llx %llx", (unsigned long long)a[0], (unsigned long long)a[1],
                      (unsigned long long)a[2], (unsigned long long)a[3], (unsigned long long)a[4]);   /* not replayed; for diagnosis */
    bool fresh = false;
    uint64_t *slot = hao_gmap_claim1(&results, r, &fresh);
    if (slot && fresh) { slot[1] = nrecords + 1; hao_gmap_publish1(&results, slot, r); }
    hao_diag_prefix(f);
    fprintf(f, "hao-mdr R %s %s\n", entry_names[e], line);
    nrecords++;
out:
    hao_diag_block_end(&blk);
    pthread_mutex_unlock(&rec_lock); hao_crit_leave();
#undef TOK
#undef VAL
}

/* ------------------------------------------------------------------ replay */
static hao_gmap replayed = HAO_GMAP_INIT(2, 1, 10, 22);   /* answers the replay made */
static pthread_mutex_t replay_lock = PTHREAD_MUTEX_INITIALIZER;
bool hao_mdreplay_contains(uint64_t a) { return a && hao_gmap_get1(&replayed, a) != NULL; }

#define MAX_FILE (8u << 20)
#define MAX_RECORDS 65536
typedef struct { uint64_t base; char kind; bool ok; } rimage;
typedef struct { rimage im[256]; unsigned nim; uint64_t *answer; size_t n; uint64_t done, skipped, failed; uint64_t cache_base, cache_len;
                 uint64_t why_image, why_ref, why_zero, why_unplaced; } replay_state;   /* skips by cause */

/* the native image loaded from PATH, or 0 */
static uint64_t native_base(const char *path)
{
    for (uint32_t i = 0, n = _dyld_image_count(); i < n; i++) {
        const char *name = _dyld_get_image_name(i);
        if (name && !strcmp(name, path)) return (uint64_t)(uintptr_t)_dyld_get_image_header(i);
    }
    return 0;
}

/* a token's value; false when it cannot be placed */
static bool value_of(replay_state *s, const char *t, uint64_t *out)
{
    char *end;
    if (!strcmp(t, "0")) { *out = 0; return true; }
    if (t[0] == 'v') { *out = strtoull(t + 1, &end, 16); return *end == 0; }
    if (t[0] == 'r') {
        unsigned long long k = strtoull(t + 1, &end, 10);
        if (*end || k >= s->n || !s->answer[k]) { s->why_ref++; return false; }
        *out = s->answer[k];
        return true;
    }
    if (t[0] == 'c' && t[1] == '+') {   /* in the shared cache the file named (its C line matched the running one) */
        uint64_t off = strtoull(t + 2, &end, 16);
        if (*end || !s->cache_base || off >= s->cache_len) return false;
        *out = s->cache_base + off;
        return true;
    }
    if (t[0] == 'g' || t[0] == 'n') {
        unsigned long i = strtoul(t + 1, &end, 10);
        if (*end != '+' || i >= s->nim || !s->im[i].ok || s->im[i].kind != t[0]) { s->why_image++; return false; }
        uint64_t off = strtoull(end + 1, &end, 16), a = s->im[i].base + off;
        if (*end || off >= (1ull << 32)) return false;
        /* the offset must land inside the image it names */
        if (t[0] == 'g') {
            hao_image *im = hao_image_for_addr(a);
            if (!im || im->base != s->im[i].base) {
                static int logged;
                if (logged++ < 4) HAO_LOG(1, "mdreplay: %s: %#llx is in %s, not the image named (base %#llx)\n", t, (unsigned long long)a,
                                          im ? im->path : "no guest image", (unsigned long long)s->im[i].base);
                s->why_image++;
                return false;
            }
        }
        else { Dl_info di; if (!dladdr((const void *)(uintptr_t)a, &di) || (uint64_t)(uintptr_t)di.dli_fbase != s->im[i].base) return false; }
        *out = a;
        return true;
    }
    return false;
}

/* "A<n>:t,..." (or "P<n>:t|bit,...") into WORDS; *n its count */
static bool array_of(replay_state *s, const char *t, uint64_t *words, int *n)
{
    if (!strcmp(t, "0")) { *n = 0; return true; }
    if (t[0] != 'A' && t[0] != 'P') return false;
    char *end;
    long c = strtol(t + 1, &end, 10);
    if (*end != ':' || c < 0 || c > MAX_ARRAY) return false;
    const char *p = end + 1;
    for (long k = 0; k < c; k++) {
        char item[1600];
        size_t l = strcspn(p, ",");
        if (!l || l >= sizeof item) return false;
        memcpy(item, p, l); item[l] = 0;
        uint64_t bit = 0;
        if (t[0] == 'P') { char *bar = strchr(item, '|'); if (!bar) return false; bit = strtoull(bar + 1, NULL, 10) & 1; *bar = 0; }
        if (item[0] == 'K') {   /* a pack: an array the replay keeps (the runtime copies a pack it keeps) */
            char *e2;
            long c2 = strtol(item + 1, &e2, 10);
            if (*e2 != ':' || c2 < 0 || c2 > MAX_ARRAY) return false;
            uint64_t *pk = calloc((size_t)c2 + 1, sizeof *pk);
            if (!pk) return false;
            char *q = e2 + 1;
            for (long i = 0; i < c2; i++) {
                char el[96]; size_t l2 = strcspn(q, ";");
                if (!l2 || l2 >= sizeof el || !(memcpy(el, q, l2), el[l2] = 0, value_of(s, el, &pk[i]))) { free(pk); return false; }
                q += l2 + (q[l2] == ';');
            }
            words[k] = (uint64_t)(uintptr_t)pk;
        } else if (!value_of(s, item, &words[k])) return false;
        words[k] |= bit;
        p += l + (p[l] == ',');
    }
    *n = (int)c;
    return true;
}

typedef struct { uint64_t a, b; } pair;
typedef pair __attribute__((swiftcall)) fn6(uint64_t, uint64_t, uint64_t, uint64_t, uint64_t, uint64_t);

/* one R line: its call, its answer (0: not made) */
static uint64_t replay_line(replay_state *s, int e, char **tok, int ntok)
{
    uint64_t v[8] = {0}, arr[MAX_ARRAY + 1], arr2[MAX_ARRAY + 1];
    int n = 0;
#define V(i, k) do { if ((k) >= ntok || !value_of(s, tok[k], &v[i])) return 0; } while (0)
#define ARR(i, k, buf) do { if ((k) >= ntok || !array_of(s, tok[k], buf, &n)) return 0; v[i] = n ? (uint64_t)(uintptr_t)buf : 0; } while (0)
    switch (e) {
    case E_GENERIC: V(0, 0); ARR(1, 1, arr); V(2, 2); break;
    case E_PRESPEC: V(0, 0); ARR(1, 1, arr); V(2, 2); V(3, 3); break;
    case E_MANGLED: V(0, 0); V(1, 1); V(2, 2); ARR(3, 3, arr); break;
    case E_MANGLED_STATE: V(0, 0); V(1, 1); V(2, 2); V(3, 3); ARR(4, 4, arr); break;
    case E_OPAQUE: V(0, 0); ARR(1, 1, arr); V(2, 2); V(3, 3); break;
    case E_TUPLE: V(0, 0); V(1, 1); ARR(2, 2, arr); V(3, 3); break;
    case E_TUPLE2: V(0, 0); V(1, 1); V(2, 2); V(3, 3); break;
    case E_TUPLE3: V(0, 0); V(1, 1); V(2, 2); V(3, 3); V(4, 4); break;
    case E_FN0: case E_FN1: case E_FN2: case E_FN3: for (int k = 0; k <= e - E_FN0 + 1; k++) V(k, k); break;
    case E_EXISTENTIAL: V(0, 0); V(1, 1); V(2, 2); ARR(3, 3, arr2); break;
    case E_METATYPE: case E_EXMETATYPE: V(0, 0); break;
    case E_SINGLETON: V(0, 0); V(1, 1); break;
    case E_WITNESS: V(0, 0); V(1, 1); ARR(2, 2, arr); break;
    case E_CONFORMS: V(0, 0); V(1, 1); break;
    case E_ACCESS: {   /* a non-generic type's descriptor: its access function, called with a complete request */
        V(0, 0);
        unsigned kind = v[0] ? rd32(v[0]) & 0x1f : 0;
        uint64_t fn = (kind == 16 || kind == 17 || kind == 18) && !(rd32(v[0]) & 0x80) ? relative(v[0] + 12, false) : 0;
        static int logged;
        if (!fn) { if (logged++ < 4) HAO_LOG(1, "mdreplay: access %#llx: kind %u flags %#x, no access function\n", (unsigned long long)v[0], kind, v[0] ? rd32(v[0]) : 0); return 0; }
        if (hao_image_for_code(fn) || hao_image_for_addr(fn)) {   /* a guest accessor (Swift calling convention): through its Swift thunk */
            uint64_t th = hao_swift_thunk_for(fn);
            pair r = {0, 0};
            if (th && th != fn) r = ((fn6 *)(uintptr_t)th)(0, 0, 0, 0, 0, 0);
            if (!r.a && logged++ < 4) HAO_LOG(1, "mdreplay: access %#llx: guest accessor %#llx thunk %#llx answered %#llx %#llx\n",
                                         (unsigned long long)v[0], (unsigned long long)fn, (unsigned long long)th, (unsigned long long)r.a, (unsigned long long)r.b);
            return r.a;
        }
        Dl_info di;
        /* a guest descriptor's accessor field hao pointed at its native entry (swiftmeta.c's islands): native
         * code, a guest function's entry */
        bool island = hao_swiftmeta_island_target(fn) != 0;
        if (!island && !(dladdr((const void *)(uintptr_t)fn, &di) && di.dli_fbase)) {
            if (logged++ < 4) HAO_LOG(1, "mdreplay: access %#llx: access function %#llx in no image\n", (unsigned long long)v[0], (unsigned long long)fn);
            return 0;
        }
        pair r = ((fn6 *)(uintptr_t)fn)(0, 0, 0, 0, 0, 0);
        return r.a;
    }
    default: return 0;
    }
#undef V
#undef ARR
    if (!entries[e]) return 0;
    pair r = ((fn6 *)(uintptr_t)entries[e])(v[0], v[1], v[2], v[3], v[4], v[5]);
    return r.a;
}

static int entry_of(const char *name)
{
    for (int k = 0; k < E_N; k++) if (!strcmp(name, entry_names[k])) return k;
    return -1;
}

/* The crash-loop guard: a marker in the user's temporary directory names the replay file (its size and
 * modification time) while it is replayed. A launch that finds the marker of the same file finds a replay
 * that never finished (it took the process down): that file is not replayed again. */
static bool marker_path(const char *name, char *out, size_t n)
{
    char tmp[1024];
    size_t l = confstr(_CS_DARWIN_USER_TEMP_DIR, tmp, sizeof tmp);
    if (!l || l > sizeof tmp) return false;
    return (size_t)snprintf(out, n, "%shao-mdreplay-%s.running", tmp, name) < n;
}

static void replay(char *text, size_t size, const hao_image *main_image)
{
    replay_state *s = calloc(1, sizeof *s);
    if (!s) return;
    s->answer = calloc(MAX_RECORDS, sizeof *s->answer);
    if (!s->answer) { free(s); return; }
    uint64_t t0 = clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
    char *save = NULL;
    for (char *line = strtok_r(text, "\n", &save); line; line = strtok_r(NULL, "\n", &save)) {
        char *tok[16];
        int ntok = 0;
        char *ts = NULL;
        for (char *w = strtok_r(line, " ", &ts); w && ntok < 16; w = strtok_r(NULL, " ", &ts)) tok[ntok++] = w;
        if (ntok >= 5 && !strcmp(tok[0], "I")) {   /* I INDEX KIND UUID PATH (the path may hold spaces: joined back) */
            unsigned long i = strtoul(tok[1], NULL, 10);
            if (i >= sizeof s->im / sizeof *s->im) continue;
            char path[1024] = "";
            for (int k = 4; k < ntok; k++) { if (k > 4) strlcat(path, " ", sizeof path); strlcat(path, tok[k], sizeof path); }
            rimage *im = &s->im[i];
            im->kind = tok[2][0];
            if (im->kind == 'g') {
                for (hao_image *g = hao_images_first(); g; g = hao_images_next(g)) {
                    char u[33];
                    for (int k = 0; k < 16; k++) snprintf(u + 2 * k, 3, "%02X", g->uuid[k]);
                    if ((g->has_uuid && !strcmp(u, tok[3])) || (!g->has_uuid && g->dsc && !strcmp(tok[3], "-") && !strcmp(g->path, path))) {
                        im->base = g->base; im->ok = true; break;
                    }
                }
            } else if (im->kind == 'n') { im->base = native_base(path); im->ok = im->base != 0; }
            if (i >= s->nim) s->nim = (unsigned)i + 1;
            continue;
        }
        if (ntok == 2 && !strcmp(tok[0], "C")) {   /* the shared cache its c+ offsets lie in: this one, or none of them */
            unsigned char u[16];
            char hex[33] = "";
            if (_dyld_get_shared_cache_uuid(u)) for (int k = 0; k < 16; k++) snprintf(hex + 2 * k, 3, "%02X", u[k]);
            if (!strcmp(hex, tok[1])) { size_t len = 0; s->cache_base = (uint64_t)(uintptr_t)_dyld_get_shared_cache_range(&len); s->cache_len = len; }
            else HAO_LOG(1, "mdreplay: recorded with another shared cache (%s): its records in the cache are skipped\n", tok[1]);
            continue;
        }
        if (ntok < 2 || strcmp(tok[0], "R") || s->n >= MAX_RECORDS) continue;
        size_t k = s->n++;
        int e = entry_of(tok[1]);
        if (hao_verbose >= 2) HAO_LOG(2, "mdreplay: record %zu %s\n", k, tok[1]);   /* a crash names its record */
        bool placed = e >= 0 && ntok > 2 && strcmp(tok[2], "?");
        uint64_t before = s->why_image + s->why_ref;
        uint64_t r = placed ? replay_line(s, e, tok + 2, ntok - 2) : 0;
        s->answer[k] = r;
        if (!r) {
            s->skipped++;
            if (!placed) s->why_unplaced++;
            else if (s->why_image + s->why_ref == before) {   /* made, answered nothing */
                if (s->why_zero++ < 60) HAO_LOG(1, "mdreplay: record %zu %s answered nothing\n", k, tok[1]);
            }
            continue;
        }
        s->done++;
        hao_crit_enter(); pthread_mutex_lock(&replay_lock);
        bool fresh = false;
        uint64_t *slot = hao_gmap_claim1(&replayed, r, &fresh);
        if (slot && fresh) { slot[1] = 1; hao_gmap_publish1(&replayed, slot, r); }
        pthread_mutex_unlock(&replay_lock); hao_crit_leave();
    }
    HAO_LOG(1, "mdreplay: %s: %llu made, %llu skipped (not placed %llu, image not loaded %llu, an earlier record skipped %llu, "
               "no answer %llu), %llu ms\n", main_image->path, (unsigned long long)s->done, (unsigned long long)s->skipped,
            (unsigned long long)s->why_unplaced, (unsigned long long)s->why_image, (unsigned long long)s->why_ref,
            (unsigned long long)s->why_zero, (unsigned long long)((clock_gettime_nsec_np(CLOCK_UPTIME_RAW) - t0) / 1000000));
    if (hao_verbose >= 1)   /* the images not loaded at the replay: their records wait for nothing (yet) */
        for (unsigned i = 0; i < s->nim; i++) if (!s->im[i].ok && s->im[i].kind) HAO_LOG(1, "mdreplay: image %u not loaded\n", i);
    free(s->answer);
    free(s);
}

typedef struct { char *text; size_t size; const hao_image *main; char name[64], stamp[64]; } replay_job;
static void *replay_thread(void *arg)
{
    replay_job *j = arg;
    pthread_setname_np("hao.mdreplay");
    char marker[1200];
    bool guard = marker_path(j->name, marker, sizeof marker);
    if (guard) {
        char was[64] = "";
        int fd = open(marker, O_RDONLY | O_NOFOLLOW | O_CLOEXEC);
        if (fd >= 0) { ssize_t r = read(fd, was, sizeof was - 1); was[r > 0 ? r : 0] = 0; close(fd); }
        if (!strcmp(was, j->stamp)) {
            HAO_LOG(0, "mdreplay: %s not replayed: its last replay did not finish (%s)\n", j->name, marker);
            free(j->text); free(j);
            return NULL;
        }
        fd = open(marker, O_WRONLY | O_CREAT | O_TRUNC | O_NOFOLLOW | O_CLOEXEC, 0600);
        if (fd >= 0) { (void)!write(fd, j->stamp, strlen(j->stamp)); close(fd); }
    }
    replay(j->text, j->size, j->main);
    if (guard) unlink(marker);
    free(j->text);
    free(j);
    return NULL;
}

/* MAIN's replay file from the system cache directories, replayed on a thread of its own. Before main. */
void hao_mdreplay_start(const hao_image *main_image)
{
    /* Captured calls are a test experiment, not persistent prespecialized
     * metadata. Normal builds never start speculative metadata callbacks. */
    if (!hao_test_switches || hao_opt.no_mdreplay || !main_image || !main_image->has_uuid) return;
    pthread_once(&once, init_entries);
    char name[64];
    for (int k = 0; k < 16; k++) snprintf(name + 2 * k, 3, "%02X", main_image->uuid[k]);
    strlcat(name, ".mdreplay", sizeof name);
    struct { const char *path; int kind; } dirs[3] = {{HAO_AOT_SYS_RO_DIR, HAO_AOT_SYS_RO}, {HAO_AOT_SYS_DIR, HAO_AOT_SYS}, {NULL, 0}};
    size_t ndirs = 2;
    /* tests: HAO_MDREPLAY_DIR, an explicit directory held to the same ownership rules (TEST_SWITCHES builds only) */
    const char *test_dir = hao_test_switches && hao_opt.mdreplay_dir[0] ? hao_opt.mdreplay_dir : NULL;
    if (test_dir && test_dir[0] == '/') { dirs[0] = (typeof(dirs[0])){test_dir, HAO_AOT_EXPLICIT}; ndirs = 1; }
    for (size_t d = 0; d < ndirs; d++) {
        hao_aot_dir dir = {.kind = dirs[d].kind};
        strlcpy(dir.path, dirs[d].path, sizeof dir.path);
        struct stat st;
        char why[300];
        int fd = hao_aot_open_trusted(&dir, name, &st, why, sizeof why);
        if (fd < 0) {
            if (why[0]) HAO_LOG(0, "mdreplay: %s/%s not used: %s\n", dir.path, name, why);
            continue;
        }
        if ((dir.kind != HAO_AOT_EXPLICIT && st.st_gid != 0) || st.st_size < 1 || (uint64_t)st.st_size > MAX_FILE) {
            close(fd);
            HAO_LOG(0, "mdreplay: %s/%s not used: not root:wheel or not 1 byte to 8 MB\n", dir.path, name);
            continue;
        }
        replay_job *j = calloc(1, sizeof *j);
        char *text = malloc((size_t)st.st_size + 1);
        size_t got = 0;
        while (text && got < (size_t)st.st_size) {
            ssize_t r = pread(fd, text + got, (size_t)st.st_size - got, (off_t)got);
            if (r < 0 && errno == EINTR) continue;
            if (r <= 0) break;
            got += (size_t)r;
        }
        close(fd);
        if (!j || !text || got != (size_t)st.st_size) { free(j); free(text); return; }
        text[got] = 0;
        *j = (replay_job){text, got, main_image, "", ""};
        strlcpy(j->name, name, sizeof j->name);
        snprintf(j->stamp, sizeof j->stamp, "%lld %ld", (long long)st.st_size, (long)st.st_mtimespec.tv_sec);
        /* tests: HAO_MDREPLAY_WAIT, the replay done before main (TEST_SWITCHES builds only) */
        bool wait = hao_test_switches && hao_opt.mdreplay_wait;
        pthread_attr_t attr;
        pthread_attr_init(&attr);
        pthread_attr_setstacksize(&attr, 8u << 20);   /* metadata instantiation nests deeply */
        pthread_attr_setdetachstate(&attr, wait ? PTHREAD_CREATE_JOINABLE : PTHREAD_CREATE_DETACHED);
        pthread_t th;
        if (pthread_create(&th, &attr, replay_thread, j)) { free(j->text); free(j); }
        else if (wait) pthread_join(th, NULL);
        pthread_attr_destroy(&attr);
        return;
    }
}
