/* Per-type facts of the Swift value walk (Facts.h): src/swiftwalk_gen.inc,
 * included once per section. Under the test switch HAO_SWIFT_WALK_FACTS=FILE
 * (a HAO_TEST_SWITCHES build, an open process) a fixture file's rows are
 * looked up first, in any process, with no layout check: one row a line,
 *   type KEY VERDICT [XI-CLASS XI-OFFSET [UNCHECKED]]   (SAME, DYNAMIC, CONVERT or REFUSE; NONE, SAME, POINTER,
 *        OTHER; UNCHECKED: a SAME row on a type with guest parts, which no generated row names)
 *   require KEY INSTALL-NAME UUID  (optional single loaded-image requirement for a fixture row)
 *   image KEY CASE ARM64-IMAGE ARM64-MASK X86_64-IMAGE X86_64-MASK   (hex, as SWIFTWALK_IMAGES)
 * ("#" starts a comment; tests/guest/svfacts.facts). Its call and value
 * lines are the Swift call map's (swiftcall.c).
 * A definitions file (hao/defs.h) holds rows in this grammar in every build and
 * process, each with a require and a layout line: unlike a fixture's, a
 * definitions file's row is used only while its native image is loaded with its UUID
 * and the type's live layout is the row's ("definitions files" below). */
#include "Facts.h"
#include "hao/aot.h"
#include "hao/defs.h"
#include "hao/gen_stamp.h"
#include "hao/gmap.h"
#include "hao/opts.h"
#include "hao/macho.h"
#include "hao/runtime.h"
#include "hao/dlsym_once.h"
#include <dlfcn.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <mach-o/loader.h>
#include <mach-o/dyld.h>
#include <pthread.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define SWIFT __attribute__((swiftcall))
#define SWIFTWALK_SAME WALK_FACT_SAME
#define SWIFTWALK_DYNAMIC WALK_FACT_DYNAMIC
#define SWIFTWALK_CONVERT WALK_FACT_CONVERT
#define SWIFTWALK_REFUSE WALK_FACT_REFUSE
#define SWIFTWALK_XI_NONE WALK_XI_NONE
#define SWIFTWALK_XI_SAME WALK_XI_SAME
#define SWIFTWALK_XI_POINTER WALK_XI_POINTER
#define SWIFTWALK_XI_OTHER WALK_XI_OTHER
static const struct {
    const char *key;
    char verdict;
    uint64_t size, stride, align;
    uint32_t flags, arm_xi, x86_xi;
    char xi_class;
    int32_t xi_offset;
    uint32_t payload, empty;
    int32_t first_child, children, first_image, images;
} types[] = {
#define SWIFTWALK_TYPES
#include "swiftwalk_gen.inc"
#undef SWIFTWALK_TYPES
    {NULL, 0, 0, 0, 0, 0, 0, 0, 0, -1, 0, 0, 0, 0, 0, 0},   /* the end; never matched */
};
/* A case image and its mask are SIZE bytes (the type's), NULs included. */
static const struct { int32_t type, which; const char *arm, *arm_mask, *x86, *x86_mask; } images[] = {
#define SWIFTWALK_IMAGES
#include "swiftwalk_gen.inc"
#undef SWIFTWALK_IMAGES
    {-1, 0, "", "", "", ""},
};
#define NTYPES (sizeof types / sizeof *types - 1)
#define NIMAGES (sizeof images / sizeof *images - 1)
/* Requirements are per row; their bit positions name loaded native images. */
static const struct { const char *path, *uuid; } libraries[] = {
#define SWIFTWALK_LIBRARIES
#include "swiftwalk_gen.inc"
#undef SWIFTWALK_LIBRARIES
    {NULL, NULL},
};
static const uint64_t requirements[] = {
#define SWIFTWALK_REQUIREMENTS
#include "swiftwalk_gen.inc"
#undef SWIFTWALK_REQUIREMENTS
    0,
};
#define NLIBRARIES (sizeof libraries / sizeof *libraries - 1)
_Static_assert(NLIBRARIES < 64, "walk image mask overflow");
_Static_assert(sizeof requirements / sizeof *requirements == NTYPES + 1, "walk row requirements");

typedef struct { char verdict; char *key; unsigned first_image, nimages; char xi_class; int xi_offset; bool unchecked; char *path, *uuid; } fixture_type;
typedef struct { unsigned which; unsigned char *arm, *arm_mask, *x86, *x86_mask; size_t n; } fixture_image;
static fixture_type *ftypes;
static fixture_image *fimages;
static unsigned nftypes, nfimages;
static bool fixture_loaded;

static hao_gmap by_type = HAO_GMAP_INIT(2, 1, 6, 14);   /* metadata -> row + 1 (fixture rows from 1 << 32), or 1 << 63: none */
/* The answers by_type does not keep (none, a guest row, an Optional of one, a row whose image is
 * not loaded): metadata -> answer | generation << FACTS_GEN_SHIFT, valid while facts_generation()
 * is that generation. One word, rewritten in place under `lock` when the generation moved: a
 * lock-free reader loads it whole, old or new. */
static hao_gmap by_type_gen = HAO_GMAP_INIT(2, 1, 6, 16);
#define FACTS_GEN_SHIFT 41
#define FACTS_GEN_MASK ((UINT64_C(1) << 22) - 1)
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
void walk_facts_fork_child(void) { lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER; }

/* dyld serializes these callbacks and owns the header for their duration.
 * Readers use copied UUID words, never pointers into unloadable images. An
 * odd sequence means an update is in progress: conservatively use no row.
 * Registration replays already loaded images before guest execution starts. */
typedef struct { uint64_t sequence, uuid[2]; bool loaded; } image_slot;
static image_slot native_images[NLIBRARIES];
/* Images a definitions file's rows require that the generated table does not name
 * (defs_install): fixed once published (defs_ready), their slots kept by
 * defs_image_added/removed. */
typedef struct { char *path; image_slot slot; } defs_lib;
static defs_lib *plibs;
static unsigned nplibs;
static bool defs_ready;   /* release: the definitions file's rows and plibs are complete */
static uint64_t image_epoch = 2;
uint64_t walk_facts_epoch(void) { return __atomic_load_n(&image_epoch, __ATOMIC_SEQ_CST); }
/* What an answer by_type_gen keeps depends on: the listed native images (image_epoch, by 2 per
 * change), the guest images (hao_image_generation) and the definitions file (defs_ready, set once).
 * Their sum grows with every change; 0 while a native image is changing (nothing is kept). */
static uint64_t facts_generation(void)
{
    uint64_t epoch = walk_facts_epoch();
    if (epoch & 1) return 0;
    uint64_t g = (epoch / 2 + hao_image_generation() + __atomic_load_n(&defs_ready, __ATOMIC_ACQUIRE)) & FACTS_GEN_MASK;
    return g ? g : 1;
}
uint64_t walk_memo_generation(void) { return facts_generation(); }
/* An image's install name (LC_ID_DYLIB) and LC_UUID; NULL for one without both. */
static const char *header_identity(const struct mach_header *header, uint64_t uuid[2])
{
    const struct mach_header_64 *h = (const void *)header;
    if (h->magic != MH_MAGIC_64 || h->sizeofcmds > (1u << 24)) return NULL;
    const unsigned char *p = (const void *)(h + 1), *end = p + h->sizeofcmds;
    const char *name = NULL;
    bool has_uuid = false;
    for (uint32_t n = 0; n < h->ncmds && (size_t)(end - p) >= sizeof(struct load_command); ++n) {
        const struct load_command *lc = (const void *)p;
        if (lc->cmdsize < sizeof *lc || lc->cmdsize > (size_t)(end - p)) return NULL;
        if (lc->cmd == LC_UUID && lc->cmdsize >= sizeof(struct uuid_command)) {
            memcpy(uuid, ((const struct uuid_command *)(const void *)lc)->uuid, 16);
            has_uuid = true;
        }
        if (lc->cmd == LC_ID_DYLIB && lc->cmdsize >= sizeof(struct dylib_command)) {
            uint32_t off = ((const struct dylib_command *)(const void *)lc)->dylib.name.offset;
            if (off >= sizeof(struct dylib_command) && off < lc->cmdsize && memchr(p + off, 0, lc->cmdsize - off))
                name = (const char *)p + off;
        }
        p += lc->cmdsize;
    }
    return has_uuid ? name : NULL;
}
static void slot_set(image_slot *s, bool loaded, const uint64_t uuid[2])
{
    __atomic_add_fetch(&image_epoch, 1, __ATOMIC_SEQ_CST);
    __atomic_add_fetch(&s->sequence, 1, __ATOMIC_SEQ_CST);
    __atomic_store_n(&s->loaded, loaded, __ATOMIC_SEQ_CST);
    __atomic_store_n(&s->uuid[0], uuid[0], __ATOMIC_SEQ_CST);
    __atomic_store_n(&s->uuid[1], uuid[1], __ATOMIC_SEQ_CST);
    __atomic_add_fetch(&s->sequence, 1, __ATOMIC_SEQ_CST);
    __atomic_add_fetch(&image_epoch, 1, __ATOMIC_SEQ_CST);
}
static void image_changed(const struct mach_header *header, bool loaded)
{
    uint64_t uuid[2] = {0};
    const char *name = header_identity(header, uuid);
    if (!name) return;
    for (unsigned i = 0; i < NLIBRARIES; ++i) if (!strcmp(name, libraries[i].path)) slot_set(&native_images[i], loaded, uuid);
}
static void image_added(const struct mach_header *h, intptr_t slide) { image_changed(h, true); }
static void image_removed(const struct mach_header *h, intptr_t slide) { image_changed(h, false); }
__attribute__((constructor)) static void facts_images_init(void)
{
    _dyld_register_func_for_remove_image(image_removed);
    _dyld_register_func_for_add_image(image_added);
}
/* Registered by defs_install, after plibs is published: the add callback
 * replays the images already loaded, as the constructor's did. */
static void defs_image_changed(const struct mach_header *header, bool loaded)
{
    uint64_t uuid[2] = {0};
    const char *name = header_identity(header, uuid);
    if (!name) return;
    for (unsigned i = 0; i < nplibs; ++i) if (!strcmp(name, plibs[i].path)) slot_set(&plibs[i].slot, loaded, uuid);
}
static void defs_image_added(const struct mach_header *h, intptr_t slide) { defs_image_changed(h, true); }
static void defs_image_removed(const struct mach_header *h, intptr_t slide) { defs_image_changed(h, false); }
static bool uuid_is(const uint64_t words[2], const char *uuid)
{
    const unsigned char *u = (const void *)words;
    char text[33];
    static const char digits[] = "0123456789ABCDEF";
    for (unsigned k = 0; k < 16; ++k) { text[2*k] = digits[u[k] >> 4]; text[2*k+1] = digits[u[k] & 15]; }
    text[32] = 0;
    return uuid && strlen(uuid) == 32 && !strcasecmp(text, uuid);
}
/* Image slot S in the snapshot: IMAGE_ABSENT never loaded or unloaded, IMAGE_MATCH loaded with UUID, IMAGE_OTHER
 * loaded with another one, or the snapshot changing. */
enum { IMAGE_ABSENT, IMAGE_MATCH, IMAGE_OTHER };
static int slot_state(image_slot *s, const char *uuid)
{
    uint64_t before = __atomic_load_n(&s->sequence, __ATOMIC_SEQ_CST), words[2];
    if (before & 1) return IMAGE_OTHER;
    if (!before || !__atomic_load_n(&s->loaded, __ATOMIC_SEQ_CST)) return IMAGE_ABSENT;
    words[0] = __atomic_load_n(&s->uuid[0], __ATOMIC_SEQ_CST);
    words[1] = __atomic_load_n(&s->uuid[1], __ATOMIC_SEQ_CST);
    if (before != __atomic_load_n(&s->sequence, __ATOMIC_SEQ_CST)) return IMAGE_OTHER;
    return uuid_is(words, uuid) ? IMAGE_MATCH : IMAGE_OTHER;
}
static int image_state(unsigned i, const char *uuid) { return slot_state(&native_images[i], uuid); }
static bool image_applies(const char *path, const char *uuid)
{
    if (!path || !uuid || strlen(uuid) != 32) return false;
    for (unsigned i = 0; i < NLIBRARIES; ++i)
        if (!strcmp(path, libraries[i].path)) return image_state(i, uuid) == IMAGE_MATCH;
    if (__atomic_load_n(&defs_ready, __ATOMIC_ACQUIRE))
        for (unsigned i = 0; i < nplibs; ++i) if (!strcmp(path, plibs[i].path)) return slot_state(&plibs[i].slot, uuid) == IMAGE_MATCH;
    return false;
}
/* The listed libraries loaded with their listed LC_UUIDs, as a mask, per epoch: epoch -> mask. A row's
 * use asks for its libraries at every node of every value; finding one compares paths and formats and
 * compares UUID text. Epochs change only when a listed library loads or unloads. */
static hao_gmap libraries_matched = HAO_GMAP_INIT(2, 1, 4, 12);
static bool table_applies(uint64_t mask)
{
    uint64_t epoch = walk_facts_epoch();
    if ((epoch & 1) || !mask || mask >> NLIBRARIES) return false;
    const uint64_t *e = hao_gmap_get1(&libraries_matched, epoch);
    if (e) return !(mask & ~e[1]);
    uint64_t matched = 0;
    for (unsigned i = 0; i < NLIBRARIES; ++i)
        if (image_applies(libraries[i].path, libraries[i].uuid)) matched |= UINT64_C(1) << i;
    if (epoch != walk_facts_epoch()) return false;
    hao_crit_enter(); pthread_mutex_lock(&lock);
    bool fresh;
    uint64_t *slot = epoch == walk_facts_epoch() ? hao_gmap_claim1(&libraries_matched, epoch, &fresh) : NULL;
    if (slot && fresh) { slot[1] = matched; hao_gmap_publish1(&libraries_matched, slot, epoch); }
    pthread_mutex_unlock(&lock); hao_crit_leave();
    return !(mask & ~matched);
}
static bool fixture_applies(unsigned i)
{
    return !ftypes[i].path || (!(walk_facts_epoch() & 1) && image_applies(ftypes[i].path, ftypes[i].uuid));
}

static unsigned char *unhex(const char *t, size_t *n)
{
    size_t len = strlen(t);
    if (len % 2 || len / 2 > WALK_FACT_IMAGE_BYTES) return NULL;
    unsigned char *out = malloc(len / 2 + 1);
    for (size_t i = 0; out && i < len / 2; ++i) {
        unsigned b;
        if (sscanf(t + 2 * i, "%2x", &b) != 1) { free(out); return NULL; }
        out[i] = (unsigned char)b;
    }
    *n = len / 2;
    return out;
}

static __attribute__((noinline, cold)) void load_fixture_from(const char *path);
static void load_fixture(void)
{
    if (__atomic_load_n(&fixture_loaded, __ATOMIC_ACQUIRE)) return;
    load_fixture_from(hao_opt.swift_walk_facts);
}
/* Tests that load libhao into a native program (tests/host/swiftlayout):
 * the fixture at PATH, before the first lookup. A test build only. */
int walk_facts_load(const char *path)
{
    if (!hao_test_switches || !path || __atomic_load_n(&fixture_loaded, __ATOMIC_ACQUIRE)) return 0;
    load_fixture_from(path);
    return nftypes > 0;
}
static void load_fixture_from(const char *path)
{
    hao_crit_enter(); pthread_mutex_lock(&lock);
    if (!fixture_loaded && hao_test_switches && path && path[0]) {
        FILE *f = fopen(path, "r");
        if (!f) HAO_LOG(0, "HAO_SWIFT_WALK_FACTS: cannot open %s\n", path);
        char line[4096], key[2048], a[300], b[300], c[300], d[300], verdict[16];
        unsigned which;
        while (f && fgets(line, sizeof line, f) && nftypes < 1024 && nfimages < 1024) {
            char xi[16] = "NONE", mark[16] = "";
            int xi_offset = -1;
            if (sscanf(line, "type %2047s %15s %15s %d %15s", key, verdict, xi, &xi_offset, mark) >= 2) {
                fixture_type *g = realloc(ftypes, (nftypes + 1) * sizeof *ftypes);
                if (!g) break;
                ftypes = g;
                char v = !strcmp(verdict, "SAME") ? WALK_FACT_SAME : !strcmp(verdict, "DYNAMIC") ? WALK_FACT_DYNAMIC :
                         !strcmp(verdict, "CONVERT") ? WALK_FACT_CONVERT : WALK_FACT_REFUSE;
                char c = !strcmp(xi, "SAME") ? WALK_XI_SAME : !strcmp(xi, "POINTER") ? WALK_XI_POINTER :
                         !strcmp(xi, "OTHER") ? WALK_XI_OTHER : WALK_XI_NONE;
                ftypes[nftypes++] = (fixture_type){v, strdup(key), 0, 0, c, xi_offset, !strcmp(mark, "UNCHECKED"), NULL, NULL};
            } else if (sscanf(line, "require %2047s %299s %299s", key, a, b) == 3) {
                for (unsigned i = 0; i < nftypes; ++i) if (!strcmp(ftypes[i].key, key)) {
                    free(ftypes[i].path); free(ftypes[i].uuid);
                    ftypes[i].path = strdup(a); ftypes[i].uuid = strdup(b);
                }
            } else if (sscanf(line, "image %2047s %u %299s %299s %299s %299s", key, &which, a, c, b, d) == 6) {
                size_t na = 0, nb = 0, nc = 0, nd = 0;
                unsigned char *arm = unhex(a, &na), *x86 = unhex(b, &nb), *am = unhex(c, &nc), *xm = unhex(d, &nd);
                fixture_image *g = realloc(fimages, (nfimages + 1) * sizeof *fimages);
                if (!g || !arm || !x86 || !am || !xm || na != nb || nc != na || nd != na) {
                    free(arm); free(x86); free(am); free(xm); if (g) fimages = g; continue;
                }
                fimages = g;
                for (unsigned i = 0; i < nftypes; ++i)
                    if (!strcmp(ftypes[i].key, key)) {
                        if (!ftypes[i].nimages) ftypes[i].first_image = nfimages;
                        if (ftypes[i].first_image + ftypes[i].nimages == nfimages) ftypes[i].nimages++;
                    }
                fimages[nfimages++] = (fixture_image){which, arm, am, x86, xm, na};
            }
        }
        if (f) fclose(f);
    }
    __atomic_store_n(&fixture_loaded, true, __ATOMIC_RELEASE);
    pthread_mutex_unlock(&lock); hao_crit_leave();
}

/* ------------------------------------------------------------ definitions files
 * A definitions file's walk rows (hao/defs.h), each bound to one native image by its
 * install name and LC_UUID and to the live layout of the type, as the
 * generated rows are. One "type" line per key; its require, layout,
 * override and image lines follow it. A row applies where the generated
 * table has no row for its key; with "override" it replaces that row, and
 * where its image or layout is not the live one the generated row is
 * looked up as before. Sorted by key, published once (defs_ready). */
typedef struct {
    char *key, *path, *uuid;
    char verdict, xi_class;
    int xi_offset;
    bool override, required, laid_out;
    uint64_t size, stride;
    uint32_t flags, xi;
    unsigned first_image, nimages;
} defs_type;
static defs_type *ptypes;
static fixture_image *pimages;
static unsigned nptypes, npimages;

static long generated_row(const char *key)
{
    for (long lo = 0, hi = (long)NTYPES - 1; lo <= hi;) {   /* sorted by key */
        long mid = (lo + hi) / 2;
        int c = strcmp(key, types[mid].key);
        if (!c) return mid;
        if (c < 0) hi = mid - 1; else lo = mid + 1;
    }
    return -1;
}
static long defs_row(const char *key)
{
    if (!__atomic_load_n(&defs_ready, __ATOMIC_ACQUIRE)) return -1;
    for (long lo = 0, hi = (long)nptypes - 1; lo <= hi;) {
        long mid = (lo + hi) / 2;
        int c = strcmp(key, ptypes[mid].key);
        if (!c) return mid;
        if (c < 0) hi = mid - 1; else lo = mid + 1;
    }
    return -1;
}
typedef struct { uint64_t size, stride; uint32_t flags, extra; } live_layout;
/* 1 the row applies; 0 its image is not loaded with its UUID; -1 the live layout is not the row's. */
static int defs_applies(long i, const live_layout *v)
{
    const defs_type *p = &ptypes[i];
    if ((walk_facts_epoch() & 1) || !image_applies(p->path, p->uuid)) return 0;
    if (v && (v->size != p->size || v->stride != p->stride || v->flags != p->flags || v->extra != p->xi)) return -1;
    return 1;
}
static int key_cmp(const void *a, const void *b) { return strcmp(((const defs_type *)a)->key, ((const defs_type *)b)->key); }

static bool verdict_word(const hao_defs_tok *t, char *v)
{
    *v = hao_defs_is(t, "SAME") ? WALK_FACT_SAME : hao_defs_is(t, "DYNAMIC") ? WALK_FACT_DYNAMIC :
         hao_defs_is(t, "CONVERT") ? WALK_FACT_CONVERT : hao_defs_is(t, "REFUSE") ? WALK_FACT_REFUSE : 0;
    return *v != 0;
}
static bool xi_word(const hao_defs_tok *t, char *c)
{
    *c = hao_defs_is(t, "NONE") ? WALK_XI_NONE : hao_defs_is(t, "SAME") ? WALK_XI_SAME :
         hao_defs_is(t, "POINTER") ? WALK_XI_POINTER : hao_defs_is(t, "OTHER") ? WALK_XI_OTHER : 0;
    return *c != 0;
}
static unsigned char *defs_hex(const hao_defs_tok *t, size_t *n)
{
    if (t->n % 2 || t->n / 2 > WALK_FACT_IMAGE_BYTES) return NULL;
    unsigned char *out = malloc(t->n / 2 + 1);
    for (size_t i = 0; out && i < t->n / 2; ++i) {
        int hi = -1, lo = -1;
        char a = t->s[2 * i], b = t->s[2 * i + 1];
        hi = a >= '0' && a <= '9' ? a - '0' : a >= 'a' && a <= 'f' ? a - 'a' + 10 : a >= 'A' && a <= 'F' ? a - 'A' + 10 : -1;
        lo = b >= '0' && b <= '9' ? b - '0' : b >= 'a' && b <= 'f' ? b - 'a' + 10 : b >= 'A' && b <= 'F' ? b - 'A' + 10 : -1;
        if (hi < 0 || lo < 0) { free(out); return NULL; }
        out[i] = (unsigned char)(hi << 4 | lo);
    }
    *n = t->n / 2;
    return out;
}
/* The last type row is complete: required, laid out, its images of its size. */
static bool defs_type_done(const defs_type *p, const fixture_image *im, char *why, size_t n)
{
    if (!p) return true;
    if (!p->required) { snprintf(why, n, "type %s has no require line", p->key); return false; }
    if (!p->laid_out) { snprintf(why, n, "type %s has no layout line", p->key); return false; }
    for (unsigned k = 0; k < p->nimages; ++k)
        if (im[p->first_image + k].n != p->size) { snprintf(why, n, "type %s: an image is not the layout's %llu bytes", p->key, (unsigned long long)p->size); return false; }
    return true;
}
static void defs_free(defs_type *t, unsigned nt, fixture_image *im, unsigned ni)
{
    for (unsigned i = 0; i < nt; ++i) { free(t[i].key); free(t[i].path); free(t[i].uuid); }
    for (unsigned i = 0; i < ni; ++i) { free(im[i].arm); free(im[i].arm_mask); free(im[i].x86); free(im[i].x86_mask); }
    free(t); free(im);
}
static void defs_install(defs_type *t, unsigned nt, fixture_image *im, unsigned ni)
{
    static bool done;
    if (done) { defs_free(t, nt, im, ni); return; }
    done = true;
    defs_lib *libs = calloc(nt ? nt : 1, sizeof *libs);
    unsigned nl = 0;
    for (unsigned i = 0; libs && i < nt; ++i) {
        bool known = false;
        for (unsigned k = 0; k < NLIBRARIES && !known; ++k) known = !strcmp(t[i].path, libraries[k].path);
        for (unsigned k = 0; k < nl && !known; ++k) known = !strcmp(t[i].path, libs[k].path);
        if (!known) libs[nl++].path = t[i].path;
    }
    if (!libs) { defs_free(t, nt, im, ni); hao_oom("definitions file images"); }
    ptypes = t; nptypes = nt; pimages = im; npimages = ni; plibs = libs; nplibs = nl;
    __atomic_store_n(&defs_ready, true, __ATOMIC_RELEASE);
    if (nl) {
        _dyld_register_func_for_remove_image(defs_image_removed);
        _dyld_register_func_for_add_image(defs_image_added);
    }
}
int hao_walk_defs_parse(const hao_defs_src *s, bool install, unsigned *rows, unsigned *shadowed, char *why, size_t n)
{
    hao_defs_lines it = hao_defs_lines_of(s);
    hao_defs_tok tok[HAO_DEFS_MAX_TOKS];
    int nt;
    defs_type *t = NULL, *cur = NULL;
    fixture_image *im = NULL;
    unsigned ntypes = 0, nimages = 0, line = 0;
    char w[300] = "";
#define BAD(...) do { snprintf(w, sizeof w, __VA_ARGS__); goto bad; } while (0)
    while (hao_defs_next(&it, tok, &nt)) {
        line = it.line;
        bool is_type = hao_defs_is(&tok[0], "type");
        if (!is_type && !hao_defs_is(&tok[0], "require") && !hao_defs_is(&tok[0], "layout") &&
            !hao_defs_is(&tok[0], "override") && !hao_defs_is(&tok[0], "image")) continue;
        if (nt < 2) BAD("%.*s: no key", (int)tok[0].n, tok[0].s);
        if (tok[1].n == 0 || tok[1].n >= 2048) BAD("a key of %zu bytes", tok[1].n);
        if (is_type) {
            if (!defs_type_done(cur, im, w, sizeof w)) goto bad;
            if (nt != 3 && nt != 5) BAD("type: KEY VERDICT [XI-CLASS XI-OFFSET]");
            defs_type *g = realloc(t, (ntypes + 1) * sizeof *t);
            if (!g) BAD("no memory");
            t = g;
            cur = &t[ntypes++];
            memset(cur, 0, sizeof *cur);
            cur->xi_class = WALK_XI_NONE;
            cur->xi_offset = -1;
            if (!(cur->key = hao_defs_dup(&tok[1]))) BAD("no memory");
            if (!verdict_word(&tok[2], &cur->verdict)) BAD("type %s: verdict %.*s", cur->key, (int)tok[2].n, tok[2].s);
            if (nt == 5) {
                uint64_t o;
                if (!xi_word(&tok[3], &cur->xi_class)) BAD("type %s: XI class %.*s", cur->key, (int)tok[3].n, tok[3].s);
                if (hao_defs_is(&tok[4], "-1")) cur->xi_offset = -1;
                else if (hao_defs_u64(&tok[4], WALK_FACT_IMAGE_BYTES, &o)) cur->xi_offset = (int)o;
                else BAD("type %s: XI offset %.*s", cur->key, (int)tok[4].n, tok[4].s);
            }
            continue;
        }
        if (!cur || tok[1].n != strlen(cur->key) || memcmp(tok[1].s, cur->key, tok[1].n))
            BAD("%.*s does not follow its type line", (int)tok[0].n, tok[0].s);
        if (hao_defs_is(&tok[0], "require")) {
            uint8_t u[16];
            if (nt != 4) BAD("require: KEY INSTALL-NAME UUID");
            if (cur->required) BAD("type %s: a second require", cur->key);
            if (tok[2].n < 2 || tok[2].n >= 1024 || tok[2].s[0] != '/') BAD("type %s: install name %.*s", cur->key, (int)tok[2].n, tok[2].s);
            if (!hao_defs_uuid(&tok[3], u)) BAD("type %s: UUID %.*s", cur->key, (int)tok[3].n, tok[3].s);
            if (!(cur->path = hao_defs_dup(&tok[2])) || !(cur->uuid = hao_defs_dup(&tok[3]))) BAD("no memory");
            cur->required = true;
        } else if (hao_defs_is(&tok[0], "layout")) {
            uint64_t f, x;
            if (nt != 6) BAD("layout: KEY SIZE STRIDE FLAGS XI");
            if (cur->laid_out) BAD("type %s: a second layout", cur->key);
            if (!hao_defs_u64(&tok[2], UINT32_MAX, &cur->size) || !hao_defs_u64(&tok[3], UINT32_MAX, &cur->stride) ||
                !hao_defs_u64(&tok[4], UINT32_MAX, &f) || !hao_defs_u64(&tok[5], UINT32_MAX, &x))
                BAD("type %s: layout fields", cur->key);
            cur->flags = (uint32_t)f; cur->xi = (uint32_t)x;
            cur->laid_out = true;
        } else if (hao_defs_is(&tok[0], "override")) {
            if (nt != 2) BAD("override: KEY");
            cur->override = true;
        } else {
            uint64_t which;
            size_t na = 0, nb = 0, nc = 0, nd = 0;
            if (nt != 7) BAD("image: KEY CASE ARM64 ARM64-MASK X86_64 X86_64-MASK");
            if (!hao_defs_u64(&tok[2], INT32_MAX, &which)) BAD("type %s: image case", cur->key);
            fixture_image *g = realloc(im, (nimages + 1) * sizeof *im);
            if (!g) BAD("no memory");
            im = g;
            unsigned char *arm = defs_hex(&tok[3], &na), *am = defs_hex(&tok[4], &nc), *x86 = defs_hex(&tok[5], &nb), *xm = defs_hex(&tok[6], &nd);
            if (!arm || !x86 || !am || !xm || na != nb || nc != na || nd != na) {
                free(arm); free(x86); free(am); free(xm);
                BAD("type %s: an image's fields are not hex of one length of at most %d bytes", cur->key, WALK_FACT_IMAGE_BYTES);
            }
            if (!cur->nimages) cur->first_image = nimages;
            cur->nimages++;
            im[nimages++] = (fixture_image){(unsigned)which, arm, am, x86, xm, na};
        }
    }
    line = 0;
    if (!defs_type_done(cur, im, w, sizeof w)) goto bad;
    if (ntypes) qsort(t, ntypes, sizeof *t, key_cmp);
    unsigned shadow = 0;
    for (unsigned i = 0; i < ntypes; ++i) {
        if (i && !strcmp(t[i - 1].key, t[i].key)) BAD("type %s: listed twice", t[i].key);
        if (!t[i].override && generated_row(t[i].key) >= 0) shadow++;
    }
    *rows = ntypes;
    if (shadowed) *shadowed = shadow;
    if (install && ntypes) defs_install(t, ntypes, im, nimages);
    else defs_free(t, ntypes, im, nimages);
    return 0;
bad:
    if (line) snprintf(why, n, "line %u: %s", line, w);
    else snprintf(why, n, "%s", w);
    defs_free(t, ntypes, im, nimages);
    return -1;
#undef BAD
}

const char *walk_fact_mangled(const void *type, uint64_t *length)
{
    typedef struct { const char *text; uintptr_t length; } pair;
    typedef pair SWIFT mangled_fn(const void *);
    mangled_fn *mangled = HAO_DLSYM("swift_getMangledTypeName");
    if (!type || !mangled) return NULL;
    pair p = mangled(type);
    if (!p.text || !p.length || p.length > 4096) return NULL;
    *length = p.length;
    return p.text;
}

static bool hexdigit(char c) { return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'); }
int walk_fact_key(const char *s, uint64_t n, char *out, uint64_t cap)
{
    uint64_t o = 0;
    for (uint64_t i = 0; i < n;) {
        if (s[i] >= '0' && s[i] <= '9') {   /* a run of digits: "<digits>$<hex>yXZ" is a private context */
            uint64_t j = i;
            while (j < n && s[j] >= '0' && s[j] <= '9') ++j;
            if (j < n && s[j] == '$') {
                uint64_t k = j + 1;
                while (k < n && hexdigit(s[k])) ++k;
                if (k > j + 1 && k + 3 <= n && !memcmp(s + k, "yXZ", 3)) {
                    if (o + 4 >= cap) return 0;
                    memcpy(out + o, "$yXZ", 4); o += 4;
                    i = k + 3;
                    continue;
                }
                /* "<digits>$<hex>LL": a private discriminator naming a context by its address */
                if (k > j + 1 && k + 2 <= n && !memcmp(s + k, "LL", 2)) {
                    if (o + 3 >= cap) return 0;
                    memcpy(out + o, "$LL", 3); o += 3;
                    i = k + 2;
                    continue;
                }
            }
            if (o + (j - i) >= cap) return 0;
            memcpy(out + o, s + i, j - i); o += j - i;
            i = j;
            continue;
        }
        if (o + 1 >= cap) return 0;
        out[o++] = s[i++];
    }
    out[o] = 0;
    return 1;
}

static bool peek(uint64_t address, void *out, size_t size)
{
    mach_vm_size_t got = 0;
    return address >= 4096 && address <= UINT64_MAX - size &&
        mach_vm_read_overwrite(mach_task_self(), address, size, (mach_vm_address_t)(uintptr_t)out, &got) == KERN_SUCCESS &&
        got == size;
}
static bool guest_addr(uint64_t a) { return hao_image_for_addr(a) != NULL; }
/* An address in a native image dyld loaded: not the heap, not a guest image. */
static bool native_addr(uint64_t a)
{
    Dl_info i = {0};
    return a >= 4096 && !guest_addr(a) && dladdr((const void *)(uintptr_t)a, &i) && i.dli_fbase;
}
static bool native_code(uint64_t f) { return native_addr(f) && !hao_image_for_code(f) && !hao_guest_of_entry(f) && !hao_is_trap(f); }
typedef struct { const void *metadata; uintptr_t state; } facts_response;
typedef facts_response SWIFT generic_metadata_fn(uintptr_t, const void *const *, const void *);
typedef const void *conforms_fn(const void *, const void *);
typedef const void *SWIFT metatype_fn(const void *);
typedef facts_response SWIFT tuple_fn(uintptr_t, uintptr_t, const void *const *, const char *, const void *);
typedef const void *SWIFT existential_fn(uintptr_t, const void *, uintptr_t, const void *const *);
/* The generic parameter a requirement's mangled subject names, at depth 0
 * ("x", "q_", "q<n>_"); -1 for anything else. */
static int subject_param(uint64_t name)
{
    char t[8] = {0};
    if (!peek(name, t, 1)) return -1;
    if (t[0] == 'x') return peek(name + 1, t + 1, 1) && !t[1] ? 0 : -1;
    if (t[0] != 'q' || !peek(name, t, sizeof t - 1)) return -1;
    int n = 0, k = 1;
    if (t[k] == '_') return t[k + 1] ? -1 : 1;                           /* "x" is 0, "q_" 1, "q<n>_" n + 2 */
    while (t[k] >= '0' && t[k] <= '9' && k < 5) n = n * 10 + (t[k++] - '0');
    return k > 1 && t[k] == '_' && !t[k + 1] ? n + 2 : -1;
}
static bool rel32(uint64_t field, uint64_t *out)
{
    int32_t r;
    if (!peek(field, &r, 4) || !r) return false;
    *out = field + (int64_t)r;
    return true;
}
static bool native_identity(const void *type, unsigned depth, uint64_t *seen);
static void reached(uint64_t *seen, uint64_t a);
/* A generic nominal TYPE of native descriptor DESC (generic header at
 * DESC + HEAD, key arguments at ARGS): the runtime's own metadata for its
 * arguments, each type argument native and each conformance the runtime's. */
static bool native_generic(const void *type, uint64_t desc, uint64_t head_at, uint64_t args_at, unsigned depth,
                           uint64_t *seen)
{
    uint16_t head[4];   /* GenericContextDescriptorHeader */
    if (!peek(desc + head_at, head, sizeof head) || head[0] > 16 || head[1] > 16 || head[2] > 32 || (head[3] & 1))
        return false;   /* no packs */
    unsigned char params[16];
    if (head[0] && !peek(desc + head_at + 8, params, head[0])) return false;
    uint64_t args[32];
    if (head[2] && !peek(args_at, args, 8ull * head[2])) return false;
    int slot_of[16];
    unsigned arg = 0;
    for (unsigned i = 0; i < head[0]; ++i) {
        slot_of[i] = -1;
        if (!(params[i] & 0x80)) continue;
        if (arg >= head[2]) return false;
        slot_of[i] = (int)arg;
        unsigned k = params[i] & 0x3f;
        if (k == 2) { ++arg; continue; }                               /* a value */
        if (k || !native_identity((const void *)(uintptr_t)args[arg++], depth + 1, seen)) return false;
    }
    conforms_fn *conforms = HAO_DLSYM("swift_conformsToProtocol");
    uint64_t req = desc + head_at + 8 + ((head[0] + 3u) & ~3u);
    for (unsigned i = 0; i < head[1]; ++i, req += 12) {
        uint32_t rf;
        int32_t pr;
        uint64_t name, proto;
        if (!peek(req, &rf, 4)) return false;
        if (!(rf & 0x80)) continue;                                    /* no key argument */
        if ((rf & 0x1f) || arg >= head[2] || !rel32(req + 4, &name) || !peek(req + 8, &pr, 4) || !pr || (pr & 2))
            return false;                                              /* a Swift protocol conformance only */
        proto = req + 8 + (int64_t)(pr & ~3);
        if ((pr & 1) && !peek(proto, &proto, 8)) return false;
        int p = subject_param(name);
        if (p < 0 || p >= head[0] || slot_of[p] < 0 || (params[p] & 0x3f) || !native_addr(proto) || !conforms ||
            conforms((const void *)(uintptr_t)args[slot_of[p]], (const void *)(uintptr_t)proto) !=
                (const void *)(uintptr_t)args[arg])
            return false;
        reached(seen, proto);
        if (native_addr(args[arg])) reached(seen, args[arg]);   /* a conformance's table in an image */
        ++arg;
    }
    if (arg != head[2]) return false;
    generic_metadata_fn *get = HAO_DLSYM("swift_getGenericMetadata");
    return get && get(0, (const void *const *)(uintptr_t)args_at, (const void *)(uintptr_t)desc).metadata == type;
}
/* A non-generic nominal TYPE of native descriptor DESC: in its image, or
 * what the descriptor's native access function returns. */
static bool native_plain(const void *type, uint64_t desc)
{
    uint64_t access;
    if (native_addr((uint64_t)(uintptr_t)type)) return true;
    if (!rel32(desc + 12, &access) || !native_code(access)) return false;
    return ((facts_response SWIFT (*)(uintptr_t))(uintptr_t)access)(0).metadata == type;
}
/* Whether TYPE is the native type its name says, proven positively: a SAME
 * row skips the walk, so a guest type spelled like a listed one (its own
 * module, a guest generic argument, metadata forged on the heap) must not
 * get it. A non-generic type's metadata lies in a native image; a generic
 * one's is what the native runtime returns for its native descriptor and its
 * key arguments, each generic argument native in turn and each conformance
 * the one the runtime finds. Its destroy witness is native code. With SEEN, each image the proof
 * reached (descriptors, metadata, value witness tables, protocols and
 * conformance tables that lie in an image) is noted (row_applies). */
static bool native_identity(const void *type, unsigned depth, uint64_t *seen)
{
    uint64_t t = (uint64_t)(uintptr_t)type, m[2], vwt, destroy;
    if (depth > 8 || !peek(t - 8, &vwt, 8) || !peek(t, m, sizeof m) || guest_addr(t) || guest_addr(vwt) ||
        !peek(vwt + 8, &destroy, 8) || !native_code(destroy))
        return false;
    if (native_addr(vwt)) reached(seen, vwt);
    uint64_t kind = m[0];
    if (kind > 0x7ff) {   /* a class: an ObjC class in its image, or a Swift class by its descriptor */
        uint64_t data, desc;
        uint32_t flags, bounds[3];
        if (native_addr(t)) { reached(seen, t); return true; }
        if (!peek(t + 32, &data, 8) || !(data & 3) || !peek(t + 64, &desc, 8) || !native_addr(desc) ||
            !peek(desc, &flags, 4) || (flags & 31) != 16) return false;
        reached(seen, desc);
        if (!(flags & 0x80)) return native_plain(type, desc);
        /* no resilient superclass, no negative members: arguments at positive size - immediate members */
        if ((flags & (3u << 28)) || !peek(desc + 24, bounds, sizeof bounds) || bounds[1] <= bounds[2] || bounds[1] > 4096)
            return false;
        return native_generic(type, desc, 52, t + 8ull * (bounds[1] - bounds[2]), depth, seen);
    }
    switch (kind) {
    case 0x200: case 0x201: case 0x202: {
        uint64_t desc = m[1];
        uint32_t flags;
        if (!native_addr(desc) || !peek(desc, &flags, 4) || ((flags & 31) != 17 && (flags & 31) != 18)) return false;
        reached(seen, desc);
        /* after the type's 28 bytes and the two rel32 of TypeGenericContextDescriptorHeader; arguments at word 2 */
        return flags & 0x80 ? native_generic(type, desc, 36, t + 16, depth, seen) : native_plain(type, desc);
    }
    case 0x300: case 0x203: case 0x204:   /* builtin and foreign: in their image */
        if (!native_addr(t)) return false;
        /* An imported C type's record is emitted by every image that uses it, and the runtime keeps the first
         * one registered: its layout is the C declaration's, not its image's (its value witnesses: above). */
        if (kind != 0x203) reached(seen, t);
        return true;
    case 0x301: {   /* the runtime's tuple of these elements and labels */
        uint64_t labels, e[16];
        char text[512] = {0};
        if (m[1] > 16 || !peek(t + 16, &labels, 8)) return false;
        if (labels) {
            unsigned n = 0;
            while (n < sizeof text - 1 && peek(labels + n, text + n, 1) && text[n]) ++n;
            if (n == sizeof text - 1 || text[n]) return false;
        }
        for (uint64_t i = 0; i < m[1]; ++i)
            if (!peek(t + 24 + 16 * i, &e[i], 8) || !native_identity((const void *)(uintptr_t)e[i], depth + 1, seen)) return false;
        tuple_fn *get = HAO_DLSYM("swift_getTupleTypeMetadata");
        return get && get(0, m[1], (const void *const *)e, labels ? text : NULL, NULL).metadata == type;
    }
    case 0x302: return native_addr(vwt);   /* a function value: a code pointer and a context, whatever its signature */
    case 0x303: {   /* the runtime's existential of these native protocols */
        uint32_t flags = (uint32_t)m[1], n = (uint32_t)(m[1] >> 32);
        uint64_t at = t + 16, super = 0, p[16];
        if (n > 16) return false;
        if (flags & 0x40000000) {
            if (!peek(at, &super, 8) || !native_identity((const void *)(uintptr_t)super, depth + 1, seen)) return false;
            at += 8;
        }
        if (n && !peek(at, p, 8ull * n)) return false;
        for (uint32_t i = 0; i < n; ++i) {
            if (!native_addr(p[i] & ~UINT64_C(1))) return false;
            reached(seen, p[i] & ~UINT64_C(1));
        }
        existential_fn *get = HAO_DLSYM("swift_getExistentialTypeMetadata");
        return get && get((flags & 0x80000000u) ? 1 : 0, (const void *)(uintptr_t)super, n, (const void *const *)p) == type;
    }
    case 0x304: case 0x306: {
        metatype_fn *get = kind == 0x304 ? HAO_DLSYM("swift_getMetatypeMetadata") : HAO_DLSYM("swift_getExistentialMetatypeMetadata");
        return get && native_identity((const void *)(uintptr_t)m[1], depth + 1, seen) && get((const void *)(uintptr_t)m[1]) == type;
    }
    case 0x305: {
        metatype_fn *get = HAO_DLSYM("swift_getObjCClassMetadata");
        if (!get || !native_addr(m[1]) || get((const void *)(uintptr_t)m[1]) != type) return false;
        reached(seen, m[1]);
        return true;
    }
    default: return false;
    }
}

/* Note the listed library whose image holds A in *SEEN (bit I: libraries[I]
 * at its listed LC_UUID, read from the image's own header), bit 63 when A
 * lies in any other image or in none. */
static void reached(uint64_t *seen, uint64_t a)
{
    Dl_info info = {0};
    uint64_t uuid[2] = {0};
    if (!seen) return;
    const char *name = dladdr((const void *)(uintptr_t)a, &info) && info.dli_fbase ? header_identity(info.dli_fbase, uuid) : NULL;
    for (unsigned i = 0; name && i < NLIBRARIES; ++i)
        if (!strcmp(name, libraries[i].path) && uuid_is(uuid, libraries[i].uuid)) { *seen |= UINT64_C(1) << i; return; }
    *seen |= UINT64_C(1) << 63;
}
/* Whether table row ROW applies to TYPE in this process. Its requirement
 * mask names the listed libraries it was derived from, each loaded with its
 * listed LC_UUID (table_applies). A row of generic or incomplete provenance
 * requires every listed library (SWIFTWALK_REQUIREMENTS), and a process
 * need not load them all: a Mac Catalyst process loads its own SwiftUI, not
 * the macOS one the table lists; few processes load SwiftData. Such a row
 * also applies when TYPE proves its own provenance: its native identity
 * (native_identity) reaches only images of listed libraries, each at its
 * listed LC_UUID, and no listed library is loaded with another LC_UUID. A
 * type's layout is made by the images that hold its descriptors and value
 * witnesses, its generic arguments' and their dependencies; a library not
 * loaded made no part of it. The answer is kept per metadata and image
 * generation. */
static hao_gmap provenance = HAO_GMAP_INIT(3, 2, 6, 14);   /* (metadata, epoch) -> 1 applies, 2 does not */
static bool row_applies(long row, const void *type)
{
    const uint64_t all = (UINT64_C(1) << NLIBRARIES) - 1;
    if (table_applies(requirements[row])) return true;
    uint64_t epoch = walk_facts_epoch(), key[2] = {(uint64_t)(uintptr_t)type, epoch};
    if (requirements[row] != all || (epoch & 1) || !type) return false;
    const uint64_t *e = hao_gmap_get(&provenance, key);
    if (e) return e[2] == 1;
    uint64_t seen = 0;
    bool ok = native_identity(type, 0, &seen) && seen && !(seen >> 63) && table_applies(seen);
    for (unsigned i = 0; ok && i < NLIBRARIES; ++i) ok = image_state(i, libraries[i].uuid) != IMAGE_OTHER;
    if (epoch != walk_facts_epoch()) return false;   /* images changed meanwhile: decided again next time */
    hao_crit_enter(); pthread_mutex_lock(&lock);
    bool fresh = false;
    uint64_t *slot = hao_gmap_claim(&provenance, key, &fresh);
    if (slot && fresh) { slot[2] = ok ? 1 : 2; hao_gmap_publish(&provenance, slot, key); }
    pthread_mutex_unlock(&lock); hao_crit_leave();
    return ok;
}

static int fact_lookup(const void *type, walk_fact *out, bool guests);
typedef struct guest_proof guest_proof;
static bool same_xi_optional(const void *type, guest_proof *p);

/* Guest-defined types' rows (src/swiftguest_gen.inc; Facts.h walk_fact_of).
 * Under the test switch HAO_SWIFT_GUEST_FACTS=FILE (a HAO_TEST_SWITCHES
 * build, an open process) a fixture's rows follow the table's, in any
 * process, one a line ("#" a comment; tests/guest/svguest.sh writes one):
 *   guest UUID CDHASH INIT METADATA OFFSET ARGS VERDICT SIZE STRIDE FLAGS XI [XI-CLASS XI-OFFSET]
 *        (INIT NONE or SINGLETON; METADATA the static metadata's offset, hex, or "-")
 *        (hex OFFSET and FLAGS; ARGS "-" or the generic arguments' keys, comma-separated; XI-CLASS as in "type")
 *   field INDEX KEY GUEST VERDICT [INDIRECT]              (of the last guest row; KEY or GUEST "-" for none)
 *   image CASE ARM64-IMAGE ARM64-MASK X86_64-IMAGE X86_64-MASK   (of the last guest row; hex)
 * A guest key ("@N", in ARGS and GUEST) names the table's row N, or in a
 * fixture its Nth guest line. */
#define SWIFTGUEST_SAME WALK_FACT_SAME
#define SWIFTGUEST_INIT_NONE 0
#define SWIFTGUEST_INIT_SINGLETON 1
#define SWIFTGUEST_DYNAMIC WALK_FACT_DYNAMIC
#define SWIFTGUEST_CONVERT WALK_FACT_CONVERT
#define SWIFTGUEST_REFUSE WALK_FACT_REFUSE
#define SWIFTGUEST_XI_NONE WALK_XI_NONE
#define SWIFTGUEST_XI_SAME WALK_XI_SAME
#define SWIFTGUEST_XI_POINTER WALK_XI_POINTER
#define SWIFTGUEST_XI_OTHER WALK_XI_OTHER
typedef struct {
    const char *uuid;
    uint64_t offset;
    const char *args, *name;
    char verdict;
    uint64_t size, stride, align;
    uint32_t flags, arm_xi, x86_xi;
    char xi_class;
    int32_t xi_offset;
    uint32_t payload, empty;
    int32_t first_field, fields, first_image, images;
    const char *cdhash;   /* the slice's CodeDirectory hash, as hao verified its pages (hex) */
    int init;             /* the descriptor's metadata initialization: SWIFTGUEST_INIT_NONE or _SINGLETON */
    uint64_t metadata;    /* INIT_NONE, not generic: the static metadata's offset from the mach header */
} guest_type;
typedef struct { int32_t type, index; const char *key; int32_t guest; char verdict; int32_t indirect; } guest_field;
static const guest_type gtypes[] = {
#define SWIFTGUEST_TYPES
#include "swiftguest_gen.inc"
#undef SWIFTGUEST_TYPES
    {NULL, 0, NULL, NULL, 0, 0, 0, 0, 0, 0, 0, 0, -1, 0, 0, 0, 0, 0, 0, NULL, -1, 0},
};
static const guest_field gfields[] = {
#define SWIFTGUEST_FIELDS
#include "swiftguest_gen.inc"
#undef SWIFTGUEST_FIELDS
    {-1, 0, NULL, -1, 0, 0},
};
static const struct { int32_t type, which; const char *arm, *arm_mask, *x86, *x86_mask; } gimages[] = {
#define SWIFTGUEST_IMAGES
#include "swiftguest_gen.inc"
#undef SWIFTGUEST_IMAGES
    {-1, 0, "", "", "", ""},
};
#define NGTYPES (sizeof gtypes / sizeof *gtypes - 1)
#define NGFIELDS (sizeof gfields / sizeof *gfields - 1)
#define NGIMAGES (sizeof gimages / sizeof *gimages - 1)
/* Fixture rows: types after the table's (index NGTYPES + k), their fields and images. */
static guest_type *fgtypes;
static guest_field *fgfields;
static fixture_image *fgimages;
static unsigned nfgtypes, nfgfields, nfgimages;
static bool guest_fixture_loaded;

static const guest_type *grow(long i)
{
    if (i >= 0 && (unsigned long)i < NGTYPES) return &gtypes[i];
    if (i >= (long)NGTYPES && (unsigned long)i - NGTYPES < nfgtypes) return &fgtypes[i - (long)NGTYPES];
    return NULL;
}
static const guest_field *gfield_of(long type, unsigned index)
{
    const guest_type *g = grow(type);
    if (!g || g->first_field < 0 || g->fields < 0) return NULL;
    bool fixture = type >= (long)NGTYPES;
    const guest_field *all = fixture ? fgfields : gfields;
    uint64_t n = fixture ? nfgfields : NGFIELDS, first = (uint64_t)g->first_field;
    for (uint64_t k = first; k < first + (uint64_t)g->fields && k < n; ++k)
        if (all[k].type == (fixture ? type - (long)NGTYPES : type) && all[k].index == (int32_t)index) return &all[k];
    return NULL;
}

static char verdict_of(const char *t)
{
    return !strcmp(t, "SAME") ? WALK_FACT_SAME : !strcmp(t, "DYNAMIC") ? WALK_FACT_DYNAMIC :
           !strcmp(t, "CONVERT") ? WALK_FACT_CONVERT : WALK_FACT_REFUSE;
}
/* Out of line, as fact_find below: fact_lookup runs for every node of every value walk, and their
 * line and key buffers inlined made its frame ~10 KB, a stack probe (___chkstk_darwin) per call. */
static __attribute__((noinline, cold)) void load_guest_fixture_slow(void);
static inline void load_guest_fixture(void)
{
    if (__atomic_load_n(&guest_fixture_loaded, __ATOMIC_ACQUIRE)) return;
    load_guest_fixture_slow();
}
static void load_guest_fixture_slow(void)
{
    hao_crit_enter(); pthread_mutex_lock(&lock);
    const char *path = hao_opt.swift_guest_facts;
    if (!guest_fixture_loaded && hao_test_switches && path[0]) {
        FILE *f = fopen(path, "r");
        if (!f) HAO_LOG(0, "HAO_SWIFT_GUEST_FACTS: cannot open %s\n", path);
        char line[4096], uuid[64], cdhash[64], init[16], meta[32], args[2048], key[2048], guest[32], verdict[16], a[300], b[300], c[300], d[300];
        unsigned long long offset, size, stride;
        unsigned flags, xi, index, indirect;
        char xc[16];
        int xo;
        while (f && fgets(line, sizeof line, f) && nfgtypes < 256 && nfgfields < 4096 && nfgimages < 1024) {
            if (sscanf(line, "guest %63s %63s %15s %31s %llx %2047s %15s %llu %llu %x %u", uuid, cdhash, init, meta, &offset, args,
                       verdict, &size, &stride, &flags, &xi) == 11) {
                guest_type *g = realloc(fgtypes, (nfgtypes + 1) * sizeof *fgtypes);
                if (!g) break;
                fgtypes = g;
                if (sscanf(line, "guest %*s %*s %*s %*s %*s %*s %*s %*s %*s %*s %*s %15s %d", xc, &xo) != 2) { strcpy(xc, "OTHER"); xo = -1; }
                char c = !strcmp(xc, "SAME") ? WALK_XI_SAME : !strcmp(xc, "POINTER") ? WALK_XI_POINTER :
                         !strcmp(xc, "NONE") ? WALK_XI_NONE : WALK_XI_OTHER;
                fgtypes[nfgtypes++] = (guest_type){strdup(uuid), offset, strdup(strcmp(args, "-") ? args : ""), "",
                    verdict_of(verdict), size, stride, 0, flags, xi, xi, c, xo, 0, 0,
                    (int32_t)nfgfields, 0, (int32_t)nfgimages, 0, strdup(cdhash),
                    !strcmp(init, "NONE") ? 0 : !strcmp(init, "SINGLETON") ? 1 : -1, strtoull(meta, NULL, 16)};
            } else if (nfgtypes && sscanf(line, "field %u %2047s %31s %15s %u", &index, key, guest, verdict, &indirect) >= 4) {
                guest_field *g = realloc(fgfields, (nfgfields + 1) * sizeof *fgfields);
                if (!g) break;
                fgfields = g;
                if (sscanf(line, "field %*u %*s %*s %*s %u", &indirect) != 1) indirect = 0;
                long other = guest[0] == '@' ? strtol(guest + 1, NULL, 10) + (long)NGTYPES : -1;
                fgfields[nfgfields++] = (guest_field){(int32_t)nfgtypes - 1, (int32_t)index,
                    strcmp(key, "-") ? strdup(key) : NULL, (int32_t)other, verdict_of(verdict), (int32_t)indirect};
                fgtypes[nfgtypes - 1].fields++;
            } else if (nfgtypes && sscanf(line, "image %u %299s %299s %299s %299s", &index, a, c, b, d) == 5) {
                size_t na = 0, nb = 0, nc = 0, nd = 0;
                unsigned char *arm = unhex(a, &na), *x86 = unhex(b, &nb), *am = unhex(c, &nc), *xm = unhex(d, &nd);
                fixture_image *g = realloc(fgimages, (nfgimages + 1) * sizeof *fgimages);
                if (g) fgimages = g;
                if (!g || !arm || !x86 || !am || !xm || na != nb || nc != na || nd != na) {
                    free(arm); free(x86); free(am); free(xm); continue;
                }
                fgimages[nfgimages++] = (fixture_image){index, arm, am, x86, xm, na};
                fgtypes[nfgtypes - 1].images++;
            }
        }
        if (f) fclose(f);
    }
    __atomic_store_n(&guest_fixture_loaded, true, __ATOMIC_RELEASE);
    pthread_mutex_unlock(&lock); hao_crit_leave();
}

typedef const void *SWIFT resolve_fn(const char *, uintptr_t, const void *, const void *const *);
typedef intptr_t SWIFT count_fn(const void *);
typedef struct { const char *name; void (*free_name)(const char *); bool strong, var; } field_info;
typedef const void *SWIFT field_fn(const void *, intptr_t, field_info *);
static bool guest_key(const void *type, char *key, uint64_t cap)
{
    uint64_t n;
    const char *name = walk_fact_mangled(type, &n);
    return name && walk_fact_key(name, n, key, cap);
}
/* Bounds of one identity proof: nesting and the nodes visited. */
struct guest_proof { const void *stack[9]; unsigned depth, nodes, nesting; };
static long guest_row(const void *type, guest_proof *p);

/* Whether TYPE is what key KEY (N bytes) of a row names: "@K" a guest type
 * of guest row K (from BASE: 0 the table's, NGTYPES a fixture's), else a
 * native type of that walk key with a native row. */
static bool guest_arg_is(const void *type, const char *key, size_t n, long base, guest_proof *p)
{
    char want[512], have[4096];
    if (!type || !n || n >= sizeof want) return false;
    memcpy(want, key, n); want[n] = 0;
    if (want[0] == '@') {
        char *end;
        long row = strtol(want + 1, &end, 10);
        return !*end && row >= 0 && want[1] && guest_row(type, p) == base + row;
    }
    walk_fact f;
    return guest_key(type, have, sizeof have) && !strcmp(have, want) && fact_lookup(type, &f, false);
}

/* The generic arguments of TYPE (descriptor DESC: a generic struct or enum,
 * arguments at word 2) are the row's ARGS, each a type parameter with no
 * key conformance, and TYPE the runtime's metadata for them. */
static bool guest_args_are(const void *type, uint64_t desc, const char *args, long base, guest_proof *p)
{
    uint16_t head[4];   /* GenericContextDescriptorHeader, after the type's 28 bytes and two rel32 */
    unsigned char params[16];
    uint64_t arg[16], t = (uint64_t)(uintptr_t)type;
    if (!args[0] || !peek(desc + 36, head, sizeof head) || !head[0] || head[0] > 16 || head[2] != head[0] ||
        (head[3] & 1) || !peek(desc + 44, params, head[0]) || !peek(t + 16, arg, 8ull * head[2]))
        return false;
    const char *k = args;
    for (unsigned i = 0; i < head[0]; ++i) {
        const char *end = strchr(k, ',');
        size_t n = end ? (size_t)(end - k) : strlen(k);
        if (params[i] != 0x80 || !guest_arg_is((const void *)(uintptr_t)arg[i], k, n, base, p)) return false;
        if (!end) { if (i + 1 != head[0]) return false; k = NULL; break; }
        k = end + 1;
    }
    if (k) return false;   /* more keys than arguments */
    generic_metadata_fn *get = HAO_DLSYM("swift_getGenericMetadata");
    return get && get(0, (const void *const *)(uintptr_t)(t + 16), (const void *)(uintptr_t)desc).metadata == type;
}

/* The guest row whose identity TYPE has (Facts.h walk_fact_of), -1 none. */
static long guest_identity(const void *type, guest_proof *p)
{
    uint64_t t = (uint64_t)(uintptr_t)type, m[2], vwt;
    struct { uint64_t size, stride; uint32_t flags, extra; } v;
    uint32_t dflags;
    if (!type || !peek(t, m, sizeof m) || (m[0] != 0x200 && m[0] != 0x201) || !peek(t - 8, &vwt, 8) ||
        !peek(vwt + 64, &v, sizeof v) || !peek(m[1], &dflags, 4) || (dflags & 31) != (m[0] == 0x200 ? 17u : 18u))
        return -1;
    const hao_image *img = hao_image_for_addr(m[1]);
    if (!img || !img->has_uuid || !img->cdhash_type || m[1] < img->base) return -1;
    char uuid[37], cdhash[41];
    for (unsigned k = 0; k < 20; ++k) { cdhash[2 * k] = "0123456789ABCDEF"[img->cdhash[k] >> 4]; cdhash[2 * k + 1] = "0123456789ABCDEF"[img->cdhash[k] & 15]; }
    cdhash[40] = 0;
    static const char digits[] = "0123456789ABCDEF";
    for (unsigned k = 0, o = 0; k < 16; ++k) {
        if (k == 4 || k == 6 || k == 8 || k == 10) uuid[o++] = '-';
        uuid[o++] = digits[img->uuid[k] >> 4]; uuid[o++] = digits[img->uuid[k] & 15];
        uuid[o] = 0;
    }
    uint64_t offset = m[1] - img->base;
    for (long i = 0; i < (long)(NGTYPES + nfgtypes); ++i) {
        const guest_type *g = grow(i);
        if (i < (long)NGTYPES && !table_applies((UINT64_C(1) << NLIBRARIES) - 1)) { i = (long)NGTYPES - 1; continue; }
        if (!g || g->offset != offset || strcasecmp(g->uuid, uuid) || !g->cdhash || strcasecmp(g->cdhash, cdhash) ||
            v.size != g->size || v.stride != g->stride || v.flags != g->flags || v.extra != g->arm_xi ||
            g->init != (int)(dflags >> 16 & 3)) continue;
        long base = i < (long)NGTYPES ? 0 : (long)NGTYPES;
        /* A generic type is the runtime's for the row's arguments. A plain one's metadata is its descriptor's
         * singleton metadata, the one the runtime completed in its cache; or, a type with no metadata
         * initialization, its static metadata: at the row's offset in the slice, its words and its value
         * witness table in the slice's sealed constant data (SG_READ_ONLY, read-only since its fixups, which
         * no guest call or system call makes writable again: hao_image_seal), so no copy and no later write. */
        uint64_t cache, canonical;
        if (dflags & 0x80 ? guest_args_are(type, m[1], g->args, base, p) :
            !g->args[0] && hao_image_for_addr(t) == img &&
            (((dflags >> 16 & 3) == 1 && rel32(m[1] + 28, &cache) && peek(cache, &canonical, 8) && canonical == t) ||
             ((dflags >> 16 & 3) == 0 && g->metadata && t == img->base + g->metadata &&
              hao_image_sealed_at(t - 8, 24) == img && hao_image_sealed_at(vwt, 88) == img)))
            return i;
    }
    return -1;
}

static uint32_t u32_at(uint64_t a) { uint32_t v = 0; return peek(a, &v, 4) ? v : 0; }
int walk_fact_payload(const void *type, unsigned index, const void **payload, int *indirect)
{
    uint64_t t = (uint64_t)(uintptr_t)type, m[2], fields, name;
    resolve_fn *resolve = HAO_DLSYM("swift_getTypeByMangledNameInContext2");
    if (!resolve || !peek(t, m, sizeof m) || m[0] != 0x201 || (u32_at(m[1]) & 31) != 18) return 0;
    unsigned count = u32_at(m[1] + 20) & 0xffffff;
    if (index >= count || count > 4096 || !rel32(m[1] + 16, &fields) || (u32_at(fields + 8) >> 16) != 12 ||
        u32_at(fields + 12) < count)
        return 0;
    uint64_t record = fields + 16 + 12ull * index;
    *indirect = u32_at(record) & 1;
    *payload = NULL;
    if (*indirect) return 1;
    if (!rel32(record + 4, &name)) return 0;
    char text[4096];
    size_t n = 0;
    while (n < sizeof text && peek(name + n, &text[n], 1) && text[n]) {   /* a symbolic reference's bytes count too */
        unsigned char c = (unsigned char)text[n];
        size_t skip = c >= 1 && c <= 0x17 ? 4 : c >= 0x18 && c <= 0x1f ? 8 : 0;
        if (n + 1 + skip >= sizeof text || (skip && !peek(name + n + 1, &text[n + 1], skip))) return 0;
        n += 1 + skip;
    }
    if (!n || n >= sizeof text || text[n]) return 0;
    *payload = resolve((const char *)(uintptr_t)name, n, (const void *)(uintptr_t)m[1],
                       (u32_at(m[1]) & 0x80) ? (const void *const *)(uintptr_t)(t + 16) : NULL);
    return *payload != NULL;
}

/* Whether field F of row ROW holds CHILD (NULL: an enum's empty case): its
 * native walk key with a native row whose verdict admits the field's, its
 * guest row (proven complete in turn), or a native generic of that key over
 * a guest type of that row ("Sa" with K: [K]). */
static bool guest_complete(const void *type, long row, guest_proof *p);
/* Whether guest row ROW's own verdict admits field F's: a SAME field needs a SAME row, any other a row that
 * does not refuse (a REFUSE field is refused when it is reached). */
static bool guest_admits(const guest_field *f, long row)
{
    const guest_type *g = grow(row);
    return g && (f->verdict == WALK_FACT_REFUSE ||
                 (g->verdict != WALK_FACT_REFUSE && (f->verdict != WALK_FACT_SAME || g->verdict == WALK_FACT_SAME)));
}
static bool guest_field_is(const guest_field *f, long base, const void *child, guest_proof *p)
{
    if (!child) return !f->key && f->guest < 0 && f->verdict == WALK_FACT_SAME;
    if (!f->key) return f->guest >= 0 && guest_row(child, p) == base + f->guest && guest_admits(f, base + f->guest);
    char have[4096];
    if (f->guest < 0) {
        walk_fact n;
        if (!guest_key(child, have, sizeof have) || strcmp(have, f->key) || !fact_lookup(child, &n, false))
            return false;
        return f->verdict == WALK_FACT_REFUSE || (n.verdict != WALK_FACT_REFUSE &&
               (f->verdict != WALK_FACT_SAME || n.verdict == WALK_FACT_SAME));
    }
    uint64_t c = (uint64_t)(uintptr_t)child, m[3], desc;
    if (!peek(c, m, sizeof m) || (m[0] != 0x200 && m[0] != 0x201 && m[0] != 0x202) || !native_addr(m[1]) ||
        !(u32_at(m[1]) & 0x80) || !peek(m[1] + 36, &desc, 8) || (desc & 0xffff) != 1 || ((desc >> 32) & 0xffff) != 1 ||
        guest_row((const void *)(uintptr_t)m[2], p) != base + f->guest)
        return false;   /* one generic argument, no key conformance */
    char arg[4096], want[4096];
    if (!guest_key(child, have, sizeof have) || !guest_key((const void *)(uintptr_t)m[2], arg, sizeof arg)) return false;
    snprintf(want, sizeof want, !strcmp(f->key, "Sq") ? "%2$sSg" : "%1$sy%2$sG", f->key, arg);
    generic_metadata_fn *get = HAO_DLSYM("swift_getGenericMetadata");
    /* A SAME field of a native generic: one whose value is a reference to native storage (Array, Dictionary,
     * Set: their elements are certified where the storage is made), or the argument's row SAME. */
    bool reference = !strcmp(f->key, "Sa") || !strcmp(f->key, "SD") || !strcmp(f->key, "Sh");
    /* A SAME Optional field: the Optional itself proven SAME (its nil one of the argument's same XIs), last. */
    return !strcmp(have, want) && get &&
           get(0, (const void *const *)(uintptr_t)(c + 16), (const void *)(uintptr_t)m[1]).metadata == child &&
           (reference || (guest_admits(f, base + f->guest) &&
                          (strcmp(f->key, "Sq") || f->verdict != WALK_FACT_SAME || same_xi_optional(child, p))));
}

/* Every field of row ROW is the live type's, through its nested guest rows. */
static bool guest_complete(const void *type, long row, guest_proof *p)
{
    const guest_type *g = grow(row);
    uint64_t t = (uint64_t)(uintptr_t)type, kind;
    long base = row < (long)NGTYPES ? 0 : (long)NGTYPES;
    if (!g || !peek(t, &kind, 8)) return false;
    for (unsigned i = 0; i < p->depth; ++i) if (p->stack[i] == type) return true;   /* a cycle: its other fields decide */
    if (p->depth == sizeof p->stack / sizeof *p->stack || ++p->nodes > 256) return false;
    p->stack[p->depth++] = type;
    bool ok = true;
    unsigned n = 0, payload = 0;
    if (kind == 0x200) {
        count_fn *count = HAO_DLSYM("swift_reflectionMirror_recursiveCount");
        intptr_t c = count ? count(type) : -1;
        ok = c >= 0 && c <= 4096;
        n = ok ? (unsigned)c : 0;
    } else {
        uint64_t desc = ((const uint64_t *)type)[1];
        payload = u32_at(desc + 20) & 0xffffff;
        n = payload + u32_at(desc + 24);
        ok = n <= 4096;
    }
    if ((unsigned)g->fields != n) ok = false;
    field_fn *field = HAO_DLSYM("swift_reflectionMirror_recursiveChildMetadata");
    for (unsigned i = 0; ok && i < n; ++i) {
        const guest_field *f = gfield_of(row, i);
        const void *child = NULL;
        int indirect = 0;
        if (!f || (g->verdict == WALK_FACT_SAME && f->verdict != WALK_FACT_SAME)) { ok = false; break; }
        if (kind == 0x200) {
            field_info info = {0};
            child = field ? field(type, (intptr_t)i, &info) : NULL;
            if (info.free_name) info.free_name(info.name);
            if (!child) { ok = false; break; }
        } else if (i < payload && !walk_fact_payload(type, i, &child, &indirect)) { ok = false; break; }
        if (indirect != !!f->indirect || (indirect && f->verdict != WALK_FACT_SAME)) { ok = false; break; }
        if (indirect) continue;   /* a box of the case's payload, which only the enum's witnesses reach */
        ok = guest_field_is(f, base, child, p) && (f->key || f->guest < 0 || guest_complete(child, base + f->guest, p));
        if (ok && f->key && f->guest >= 0) ok = guest_complete(((const void *const *)child)[2], base + f->guest, p);
    }
    p->depth--;
    return ok;
}
static long guest_row(const void *type, guest_proof *p)
{
    if (p->depth == sizeof p->stack / sizeof *p->stack || p->nesting == 9 || ++p->nodes > 256) return -1;
    p->nesting++;   /* generic arguments' identities, nested */
    long row = guest_identity(type, p);
    p->nesting--;
    return row;
}

int walk_fact_of(const void *type, walk_fact *out) { return fact_lookup(type, out, true); }
/* The runtime's Optional of a type T whose row (a guest row, or such an
 * Optional in turn) is SAME with XI class SAME, its nil one of T's extra
 * inhabitants (the same size, one XI fewer): the same bytes on both, nil or
 * not, and its own XIs T's next ones, the same too. */
static bool same_xi_optional(const void *type, guest_proof *p)
{
    const void *optional = HAO_DLSYM("$sSqMn");
    generic_metadata_fn *get = HAO_DLSYM("swift_getGenericMetadata");
    if (!optional || !get) return false;
    for (unsigned depth = 0; depth < 16; ++depth) {   /* each Optional level down to the guest type */
        uint64_t t = (uint64_t)(uintptr_t)type, m[3], ov, pv;
        struct { uint64_t size, stride; uint32_t flags, extra; } o, v;
        if (!peek(t, m, sizeof m) || m[0] != 0x202 || m[1] != (uint64_t)(uintptr_t)optional ||
            !peek(t - 8, &ov, 8) || !peek(ov + 64, &o, sizeof o) || !peek(m[2] - 8, &pv, 8) || !peek(pv + 64, &v, sizeof v) ||
            v.size != o.size || !v.extra || o.extra + 1 != v.extra ||
            get(0, (const void *const *)(uintptr_t)(t + 16), optional).metadata != type)
            return false;
        type = (const void *)(uintptr_t)m[2];
        uint64_t kind;
        if (!peek(m[2], &kind, 8)) return false;
        if (kind != 0x202) {   /* a guest row SAME with the same XIs, proven within P's bounds */
            long row = guest_row(type, p);
            const guest_type *g = grow(row);
            return g && g->verdict == WALK_FACT_SAME && g->xi_class == WALK_XI_SAME && guest_complete(type, row, p);
        }
    }
    return false;
}
/* The keys the walk meets (Facts.h walk_keys_counts): each metadata the
 * lookup sees is counted once per process by how the table answered and
 * where the metadata lies, and under HAO_SWIFT_KEYS (boot argument
 * hao_swift_keys=1) written once as one line
 *   hao-swift-key {"v":1,"process":P,"key":K,"row":R,"where":W,"kind":N,"size":N,"stride":N,"flags":N,"xi":N,"x86_cache":U}
 * K the table key (walk_fact_key: no address), R one of walk_key_rows, W
 * "cache" (laid down in a cache image: static or prespecialized metadata,
 * in_cache_data), "guest" (in a guest image) or "heap" (made at run time), U this
 * process's x86_64 cache UUID. No address and no path. The line goes where
 * hao's diagnostics go, as hao-swift-audit's do (swiftvalue.c). */
static const char *const walk_key_rows[WALK_KEY_NROWS] = {
    [WALK_KEY_SAME] = "same", [WALK_KEY_DYNAMIC] = "dynamic", [WALK_KEY_CONVERT] = "convert", [WALK_KEY_REFUSE] = "refuse",
    [WALK_KEY_GUEST] = "guest", [WALK_KEY_GUEST_INCOMPLETE] = "guest-incomplete", [WALK_KEY_GUEST_OPTIONAL] = "guest-optional",
    [WALK_KEY_NONE] = "none", [WALK_KEY_LAYOUT] = "layout", [WALK_KEY_IDENTITY] = "identity",
    [WALK_KEY_OTHER_IMAGE] = "other-image",
};
static hao_gmap keys_seen = HAO_GMAP_INIT(1, 1, 6, 18);   /* the metadata already met */
static uint64_t key_rows[WALK_KEY_NROWS], key_where[3], keys_dropped;
static int verdict_row(char v)
{
    return v == WALK_FACT_SAME ? WALK_KEY_SAME : v == WALK_FACT_DYNAMIC ? WALK_KEY_DYNAMIC :
           v == WALK_FACT_CONVERT ? WALK_KEY_CONVERT : WALK_KEY_REFUSE;
}
/* Whether metadata at T was laid down in a cache image's file: inside the
 * shared cache region (which is reserved far past the cache's mappings, so
 * run-time allocations can land in it), inside an image's section (dladdr),
 * and not a zero-fill one, where libswiftCore's first metadata allocations
 * are made (its initial allocation pool). */
static bool in_cache_data(uint64_t t)
{
    static uint64_t cache_lo, cache_hi;
    if (!__atomic_load_n(&cache_hi, __ATOMIC_ACQUIRE)) {
        extern const void *_dyld_get_shared_cache_range(size_t *length);
        size_t size = 0;
        uint64_t lo = (uint64_t)(uintptr_t)_dyld_get_shared_cache_range(&size);
        __atomic_store_n(&cache_lo, lo, __ATOMIC_RELAXED);
        __atomic_store_n(&cache_hi, lo && size ? lo + size : 1, __ATOMIC_RELEASE);
    }
    Dl_info info;
    if (t < __atomic_load_n(&cache_lo, __ATOMIC_RELAXED) || t >= cache_hi || !dladdr((const void *)(uintptr_t)t, &info) ||
        !info.dli_fbase)
        return false;
    const struct mach_header_64 *h = info.dli_fbase;
    if (h->magic != MH_MAGIC_64 || h->sizeofcmds > (1u << 24)) return false;
    const uint8_t *p = (const uint8_t *)(h + 1), *end = p + h->sizeofcmds;
    uint64_t slide = 0;
    bool text = false;
    for (int pass = 0; pass < 2; ++pass) {   /* the slide from __TEXT first, then the sections */
        p = (const uint8_t *)(h + 1);
        for (uint32_t k = 0; k < h->ncmds && p + sizeof(struct load_command) <= end; ++k) {
            const struct load_command *lc = (const void *)p;
            if (lc->cmdsize < sizeof *lc || lc->cmdsize > (uint64_t)(end - p)) return false;
            if (lc->cmd == LC_SEGMENT_64 && lc->cmdsize >= sizeof(struct segment_command_64)) {
                const struct segment_command_64 *sg = (const void *)lc;
                if (!pass && !strcmp(sg->segname, "__TEXT")) { slide = (uint64_t)(uintptr_t)h - sg->vmaddr; text = true; }
                const struct section_64 *sc = (const void *)(sg + 1);
                for (uint32_t i = 0; pass && i < sg->nsects && (const uint8_t *)(sc + i + 1) <= p + lc->cmdsize; ++i) {
                    uint64_t a = sc[i].addr + slide;
                    if (t < a || t - a >= sc[i].size) continue;
                    uint32_t type = sc[i].flags & SECTION_TYPE;
                    return type != S_ZEROFILL && type != S_GB_ZEROFILL && type != S_THREAD_LOCAL_ZEROFILL;
                }
            }
            p += lc->cmdsize;
        }
        if (!text) return false;
    }
    return false;
}
/* TYPE met with answer ROW; KEY its table key when the caller has it. Once
 * per metadata: a lock-free check, then the claim under the table's lock. */
static __attribute__((noinline)) void key_met(const void *type, const char *key, int row)
{
    uint64_t t = (uint64_t)(uintptr_t)type;
    if (!t || hao_gmap_get1(&keys_seen, t)) return;
    hao_crit_enter(); pthread_mutex_lock(&lock);
    bool fresh = false;
    uint64_t *slot = hao_gmap_claim1(&keys_seen, t, &fresh);
    if (slot && fresh) hao_gmap_publish1(&keys_seen, slot, t);
    pthread_mutex_unlock(&lock); hao_crit_leave();
    if (!slot) { __atomic_add_fetch(&keys_dropped, 1, __ATOMIC_RELAXED); return; }   /* the map is full */
    if (!fresh) return;
    int where = hao_image_for_addr(t) ? 1 : in_cache_data(t) ? 0 : 2;
    __atomic_add_fetch(&key_rows[row], 1, __ATOMIC_RELAXED);
    __atomic_add_fetch(&key_where[where], 1, __ATOMIC_RELAXED);
    if (!hao_opt.swift_keys) return;
    uint64_t n = 0, vwt = 0;
    struct { uint64_t size, stride; uint32_t flags, extra; } v = {0};
    char own[4096];
    if (peek(t - 8, &vwt, 8) && peek(vwt + 64, &v, sizeof v) && !key) {
        const char *name = walk_fact_mangled(type, &n);
        if (name && walk_fact_key(name, n, own, sizeof own)) key = own;
    }
    typedef uintptr_t SWIFT kind_fn(const void *);
    kind_fn *kind = HAO_DLSYM("swift_getMetadataKind");
    extern bool _dyld_get_shared_cache_uuid(unsigned char uuid[16]);
    unsigned char cache[16] = {0};
    (void)_dyld_get_shared_cache_uuid(cache);
    static const char *const places[3] = {"cache", "guest", "heap"};
    hao_crit_enter();   /* no guest signal handler runs inside the record */
    FILE *f = HAO_DIAG;
    flockfile(f);
    fputs("hao-swift-key {\"v\":1,\"process\":\"", f);
    for (const char *p = getprogname(); *p; ++p) if (*p != '"' && *p != '\\' && *p >= 0x20 && *p < 0x7f) fputc(*p, f);
    fputs("\",\"key\":\"", f);
    for (const char *p = key ? key : ""; *p; ++p) {   /* mangled names are ASCII; anything else is escaped */
        unsigned char c = (unsigned char)*p;
        if (c == '"' || c == '\\') fprintf(f, "\\%c", c);
        else if (c < 0x20 || c >= 0x7f) fprintf(f, "\\u%04x", c);
        else fputc(c, f);
    }
    fprintf(f, "\",\"row\":\"%s\",\"where\":\"%s\",\"kind\":%lu,\"size\":%llu,\"stride\":%llu,\"flags\":%u,\"xi\":%u,\"x86_cache\":\"",
            walk_key_rows[row], places[where], kind ? (unsigned long)kind(type) : 0ul, (unsigned long long)v.size,
            (unsigned long long)v.stride, v.flags, v.extra);
    for (unsigned k = 0; k < 16; ++k) fprintf(f, "%02X", cache[k]);
    fputs("\"}\n", f);
    funlockfile(f);
    hao_crit_leave();
}
/* Keep the disabled path outside key_met's diagnostic scratch frame. These
 * counters describe the walk; they never decide its answer. */
static void key_note(const void *type, const char *key, int row)
{
    if (hao_opt.stats || hao_opt.swift_keys) key_met(type, key, row);
}

void walk_keys_counts(uint64_t rows[WALK_KEY_NROWS], uint64_t where[3], uint64_t *dropped)
{
    for (unsigned k = 0; k < WALK_KEY_NROWS; ++k) rows[k] = __atomic_load_n(&key_rows[k], __ATOMIC_RELAXED);
    for (unsigned k = 0; k < 3; ++k) where[k] = __atomic_load_n(&key_where[k], __ATOMIC_RELAXED);
    *dropped = __atomic_load_n(&keys_dropped, __ATOMIC_RELAXED);
}
const char *walk_key_row_name(int row) { return row >= 0 && row < WALK_KEY_NROWS ? walk_key_rows[row] : "?"; }

#define FACT_NONE (UINT64_C(1) << 63)
/* TYPE's answer (fact_lookup's found word); *KEEP whether by_type_gen may keep it for the current
 * generation: not when GUESTS false left a guest row unlooked for. */
static __attribute__((noinline)) uint64_t fact_find(const void *type, bool guests, bool *keep)
{
    *keep = false;
    uint64_t n, vwt = 0;
    live_layout v = {0};
    /* The value witness table's layout words first: a type whose table cannot be read has no row. */
    bool readable = peek((uint64_t)(uintptr_t)type - 8, &vwt, 8) && peek(vwt + 64, &v, sizeof v);
    const char *name = readable ? walk_fact_mangled(type, &n) : NULL;
    char key[4096];
    uint64_t found = FACT_NONE;
    int met = WALK_KEY_NONE;   /* the answer key_met records */
    bool named = name && walk_fact_key(name, n, key, sizeof key);
    if (named) {
        for (unsigned i = 0; i < nftypes; ++i)
            if (!strcmp(ftypes[i].key, key) && !fixture_applies(i)) {
                key_note(type, key, WALK_KEY_OTHER_IMAGE); *keep = true; return FACT_NONE;
            }
        for (unsigned i = 0; i < nftypes; ++i)
            if (!strcmp(ftypes[i].key, key) && fixture_applies(i)) { found = (UINT64_C(1) << 32) + i + 1; break; }
        long mid = found >> 63 ? generated_row(key) : -1, pk = found >> 63 ? defs_row(key) : -1;
        /* A definitions file's row where no generated row is, or one that overrides it while its image and layout are live. */
        if (pk >= 0 && (mid < 0 || ptypes[pk].override)) {
            int a = defs_applies(pk, &v);
            if (a == 1) found = (UINT64_C(4) << 32) + (uint64_t)pk + 1;
            else if (mid < 0 && a == 0) { key_note(type, key, WALK_KEY_OTHER_IMAGE); *keep = true; return FACT_NONE; }
            else if (mid < 0) met = WALK_KEY_LAYOUT;
        }
        if (found >> 63 && mid >= 0) {
            /* The row describes this type only while its live layout is the row's. */
            if (!row_applies(mid, type)) { key_note(type, key, WALK_KEY_OTHER_IMAGE); *keep = true; return FACT_NONE; }
            if (v.size == types[mid].size && v.stride == types[mid].stride && v.flags == types[mid].flags &&
                v.extra == types[mid].x86_xi) found = (uint64_t)mid + 1;
            else met = WALK_KEY_LAYOUT;
        }
    }
    bool fixture = !(found >> 63) && (found >> 32) == 1, from_defs = !(found >> 63) && (found >> 32) == 4;
    char verdict = found >> 63 ? 0 : fixture ? ftypes[(found & 0xffffffffu) - 1].verdict :
                   from_defs ? ptypes[(found & 0xffffffffu) - 1].verdict : types[found - 1].verdict;
    if (verdict) met = verdict_row(verdict);
    if (verdict == WALK_FACT_SAME && !(fixture && ftypes[(found & 0xffffffffu) - 1].unchecked) && !native_identity(type, 0, NULL)) {
        found = UINT64_C(1) << 63;
        met = WALK_KEY_IDENTITY;
    }
    if (found >> 63 && !guests) { key_note(type, named ? key : NULL, met); return FACT_NONE; }
    if (found >> 63 && readable) {   /* a guest type's row, by identity; one whose fields are not the row's refuses */
        guest_proof proof = {{0}, 0, 0, 0};
        long row = guest_identity(type, &proof);
        if (row >= 0) {
            bool complete = guest_complete(type, row, &proof);
            found = (UINT64_C(2) << 32) + (uint64_t)row + 1 + (complete ? 0 : UINT64_C(1) << 40);
            met = complete ? WALK_KEY_GUEST : WALK_KEY_GUEST_INCOMPLETE;
        } else if (same_xi_optional(type, &proof)) {
            found = UINT64_C(3) << 32;
            met = WALK_KEY_GUEST_OPTIONAL;
        }
    }
    key_note(type, named ? key : NULL, met);
    /* Rows of the generated table, a fixture or a definitions file: kept for good (rechecked against
     * their images at each use). Missing and guest-dependent answers: kept per generation (by_type_gen). */
    *keep = readable;
    if ((found >> 32) <= 1 || (found >> 32) == 4) {
        *keep = false;
        hao_crit_enter(); pthread_mutex_lock(&lock);
        bool fresh;
        uint64_t *slot = hao_gmap_claim1(&by_type, (uint64_t)(uintptr_t)type, &fresh);
        if (slot && fresh) { slot[1] = found; hao_gmap_publish1(&by_type, slot, (uint64_t)(uintptr_t)type); }
        pthread_mutex_unlock(&lock); hao_crit_leave();
    }
    return found;
}
/* With GUESTS false a guest type's row is not looked for (and a type with
 * none is not remembered): a field's native row, inside a guest row's proof.
 * Every answer is remembered (by_type, by_type_gen): a walk asks for each
 * node of every value at every guest call of a native witness, and finding
 * one reads the type's metadata with Mach calls (peek), its mangled name and,
 * for guest types, their identity and every field's. */
/* fact_lookup's answers, kept per (metadata, facts generation, guests): a walk asks for every node it
 * visits, often several times, and each ask was two or three map lookups and an applicability check. Only
 * an answer whose parts are themselves kept is kept (fact_lookup_find's KEEP). */
static hao_gmap fact_answers = HAO_GMAP_INIT(6, 2, 8, 18);   /* (metadata, gen << 1 | guests) -> {ok, walk_fact} */
_Static_assert(sizeof(walk_fact) <= 24, "a walk_fact fits three words");
static int fact_lookup_find(const void *type, walk_fact *out, bool guests, bool *keep);
static int fact_lookup(const void *type, walk_fact *out, bool guests)
{
    if (!type) return 0;
    uint64_t gen = facts_generation(), key[2] = {(uint64_t)(uintptr_t)type, gen << 1 | (guests ? 1 : 0)};
    const uint64_t *m = gen ? hao_gmap_get(&fact_answers, key) : NULL;
    if (m) {
        if (!__atomic_load_n(&m[2], __ATOMIC_ACQUIRE)) return 0;
        memcpy(out, &m[3], sizeof *out);
        return 1;
    }
    bool keep = true;
    walk_fact f;
    int ok = fact_lookup_find(type, &f, guests, &keep);
    if (ok) *out = f;
    if (keep && gen && gen == facts_generation()) {
        hao_crit_enter(); pthread_mutex_lock(&lock);
        bool fresh = false;
        uint64_t *slot = hao_gmap_claim(&fact_answers, key, &fresh);
        if (slot && fresh) {
            memset(&slot[3], 0, 24);
            if (ok) memcpy(&slot[3], &f, sizeof f);
            __atomic_store_n(&slot[2], ok ? 1 : 0, __ATOMIC_RELEASE);
            hao_gmap_publish(&fact_answers, slot, key);
        }
        pthread_mutex_unlock(&lock); hao_crit_leave();
    }
    return ok;
}
static int fact_lookup_find(const void *type, walk_fact *out, bool guests, bool *keep_answer)
{
    load_fixture();
    load_guest_fixture();
    const uint64_t *e = hao_gmap_get1(&by_type, (uint64_t)(uintptr_t)type);
    uint64_t found = e ? e[1] : 0;
    /* The metadata cache holds facts, not permission to use unloaded images. */
    if (e && !(found >> 32) && found && !row_applies((long)found - 1, type)) return 0;
    if (e && (found >> 32) == 1 && !fixture_applies((unsigned)(found & 0xffffffffu) - 1)) return 0;
    if (e && (found >> 32) == 4 && defs_applies((long)(found & 0xffffffffu) - 1, NULL) != 1) return 0;
    if (!e) {
        uint64_t t = (uint64_t)(uintptr_t)type, gen = facts_generation();
        const uint64_t *d = gen ? hao_gmap_get1(&by_type_gen, t) : NULL;
        uint64_t w = d ? __atomic_load_n(&d[1], __ATOMIC_ACQUIRE) : 0;
        if (w && (w >> FACTS_GEN_SHIFT & FACTS_GEN_MASK) == gen) found = w & ~(FACTS_GEN_MASK << FACTS_GEN_SHIFT);
        else {
            bool keep;
            found = fact_find(type, guests, &keep);
            if (!keep) *keep_answer = false;
            if (keep && gen) {
                hao_crit_enter(); pthread_mutex_lock(&lock);
                if (gen == facts_generation()) {   /* nothing changed meanwhile */
                    bool fresh;
                    uint64_t *slot = hao_gmap_claim1(&by_type_gen, t, &fresh);
                    if (slot) {
                        __atomic_store_n(&slot[1], found | gen << FACTS_GEN_SHIFT, __ATOMIC_RELEASE);
                        if (fresh) hao_gmap_publish1(&by_type_gen, slot, t);
                    }
                }
                pthread_mutex_unlock(&lock); hao_crit_leave();
            }
        }
    }
    if (found >> 63) return 0;
    if ((found >> 32 & 0xff) == 3) {   /* an Optional of a guest row's type whose XIs are the same */
        if (!guests) return 0;
        *out = (walk_fact){WALK_FACT_SAME, WALK_XI_SAME, -1, 0, 0, 0, 0};
        return 1;
    }
    if ((found >> 32 & 0xff) == 2) {
        if (!guests) return 0;
        long row = (long)(found & 0xffffffffu) - 1;
        const guest_type *g = grow(row);
        if (!g) return 0;
        bool fixture = row >= (long)NGTYPES;
        int count = g->images, first = g->first_image;
        if (count < 0 || first < 0 || (uint64_t)first + (uint64_t)count > (fixture ? nfgimages : NGIMAGES)) count = 0;
        if (found >> 40 & 1)   /* incomplete: nothing of the row is used */
            *out = (walk_fact){WALK_FACT_REFUSE, WALK_XI_OTHER, -1, 0, 0, fixture, (int)row + 1};
        else *out = (walk_fact){g->verdict, g->xi_class, g->xi_offset, (unsigned)count, first, fixture, (int)row + 1};
    } else if ((found >> 32) == 4) {
        const defs_type *p = &ptypes[(found & 0xffffffffu) - 1];
        *out = (walk_fact){p->verdict, p->xi_class, p->xi_offset, p->nimages, (int)p->first_image, 2, 0};
    } else if (found >> 32) {
        const fixture_type *f = &ftypes[(found & 0xffffffffu) - 1];
        *out = (walk_fact){f->verdict, f->xi_class, f->xi_offset, f->nimages, (int)f->first_image, 1, 0};
    } else {
        long at = (long)found - 1;
        int first = types[at].first_image, count = types[at].images;
        if (count < 0 || first < 0 || (uint64_t)first + (uint64_t)count > NIMAGES) count = 0;
        *out = (walk_fact){types[at].verdict, types[at].xi_class, types[at].xi_offset, (unsigned)count, first, 0, 0};
    }
    return 1;
}

int walk_fact_field(const walk_fact *f, unsigned index, char *verdict)
{
    const guest_field *g = f->guest ? gfield_of(f->guest - 1, index) : NULL;
    if (!g) return 0;
    *verdict = g->verdict;
    return 1;
}

int walk_fact_image(const walk_fact *f, unsigned i, unsigned *which, unsigned char *arm, unsigned char *arm_mask,
                    unsigned char *x86, unsigned char *x86_mask, uint64_t size)
{
    if (i >= f->nimages || size > WALK_FACT_IMAGE_BYTES) return 0;
    if (f->guest && !f->fixture) {
        const guest_type *t = grow(f->guest - 1);
        int at = f->first_image + (int)i;
        if (!t || gimages[at].type != f->guest - 1 || t->size != size) return 0;
        memcpy(arm, gimages[at].arm, (size_t)size); memcpy(arm_mask, gimages[at].arm_mask, (size_t)size);
        memcpy(x86, gimages[at].x86, (size_t)size); memcpy(x86_mask, gimages[at].x86_mask, (size_t)size);
        *which = (unsigned)gimages[at].which;
        return 1;
    }
    if (f->fixture == 2) {   /* a definitions file's row */
        if ((unsigned)f->first_image + i >= npimages) return 0;
        const fixture_image *g = &pimages[f->first_image + (int)i];
        if (g->n != size) return 0;
        *which = g->which;
        memcpy(arm, g->arm, size); memcpy(arm_mask, g->arm_mask, size);
        memcpy(x86, g->x86, size); memcpy(x86_mask, g->x86_mask, size);
        return 1;
    }
    if (f->fixture) {
        const fixture_image *g = f->guest ? &fgimages[f->first_image + (int)i] : &fimages[f->first_image + (int)i];
        if (g->n != size) return 0;
        *which = g->which;
        memcpy(arm, g->arm, size); memcpy(arm_mask, g->arm_mask, size);
        memcpy(x86, g->x86, size); memcpy(x86_mask, g->x86_mask, size);
        return 1;
    }
    int at = f->first_image + (int)i, t = images[at].type;
    if (t < 0 || (size_t)t >= NTYPES || types[t].size != size) return 0;
    memcpy(arm, images[at].arm, (size_t)size); memcpy(arm_mask, images[at].arm_mask, (size_t)size);
    memcpy(x86, images[at].x86, (size_t)size); memcpy(x86_mask, images[at].x86_mask, (size_t)size);
    *which = (unsigned)images[at].which;
    return 1;
}
