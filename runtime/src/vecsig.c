/*
 * hao — Objective-C methods whose type encodings lose their vector types.
 *
 * clang's @encode has no spelling for a vector type (ext_vector_type,
 * vector_size): a bare vector encodes as nothing and an array of them as
 * "[N]", so -[SCNNode simdTransform] (simd_float4x4) is "{?=[4]}16@0:8" and
 * -simdOrientation (simd_quatf) "{?=}16@0:8". The two ABIs place these
 * types differently (AAPCS64: a homogeneous vector aggregate in v0-v3;
 * SysV: a 64-byte aggregate in memory, the result through a hidden
 * pointer), and the encoding cannot say how: abi.c refuses it, or, where
 * the vector vanished outright, sees fewer arguments than there are.
 *
 * src/vecmeth_gen.inc (generated from the SDK's declarations) gives the
 * full encoding of every such method, keyed by selector and by the lossy
 * encoding as the runtime holds it, normalized: frame offsets, method
 * qualifiers and pointees dropped, every pointer-like type one '^', BOOL
 * and char alike (x86_64 encodes BOOL 'c', arm64 'B'). A selector and
 * lossy encoding that SDK declarations give different full encodings come
 * with the declaring class or protocol, which the receiver's class must
 * be, inherit from or conform to. The full encoding has no frame offsets
 * (abi.c reads it without them) and spells a vector "!" COUNT ELEMENT.
 */
#include "hao/runtime.h"
#include "hao/bridge.h"
#include "hao/gen_stamp.h"
#include <objc/runtime.h>
#include <string.h>

typedef struct { const char *sel, *skel, *enc, *owner; } vecmeth_row;
static const vecmeth_row vecmeth[] = {
#include "vecmeth_gen.inc"
};
#define NVECMETH (sizeof vecmeth / sizeof *vecmeth)

/* One type of the encoding at e, normalized into out (at most n bytes, NUL kept); returns the end, or
 * NULL when the encoding is malformed or out is too small. */
static const char *norm_type(const char *e, char *out, size_t *at, size_t n, int depth)
{
#define PUT(ch) do { if (*at + 1 >= n) return NULL; out[(*at)++] = (ch); out[*at] = 0; } while (0)
    while (*e && strchr("rnNoORVA", *e)) e++;
    if (!*e || depth > 16) return NULL;
    char c = *e++;
    switch (c) {
    case '^': {
        char tmp[256];
        size_t t = 0;
        tmp[0] = 0;
        e = norm_type(e, tmp, &t, sizeof tmp, depth + 1);    /* the pointee, not kept */
        if (!e) return NULL;
        PUT('^');
        return e;
    }
    case '@':
        if (*e == '?') {
            e++;
            if (*e == '<')
                for (int d = 0; *e; e++) { if (*e == '<') d++; else if (*e == '>' && --d == 0) { e++; break; } }
        } else if (*e == '"') {
            e = strchr(e + 1, '"');
            if (!e) return NULL;
            e++;
        }
        PUT('^');
        return e;
    case '*': case '#': case ':':
        PUT('^');
        return e;
    case '{': case '(': {
        char close = c == '{' ? '}' : ')';
        while (*e && *e != '=' && *e != close) e++;
        if (*e == '=') e++;
        PUT(c);
        while (*e && *e != close) {
            if (*e == '"') { e = strchr(e + 1, '"'); if (!e) return NULL; e++; continue; }   /* a field name */
            e = norm_type(e, out, at, n, depth + 1);
            if (!e) return NULL;
        }
        if (*e != close) return NULL;
        PUT(close);
        return e + 1;
    }
    case '[':
        PUT('[');
        while (*e >= '0' && *e <= '9') PUT(*e++);
        if (*e != ']') { e = norm_type(e, out, at, n, depth + 1); if (!e) return NULL; }
        if (*e != ']') return NULL;
        PUT(']');
        return e + 1;
    case 'j':
        PUT('j');
        return norm_type(e, out, at, n, depth + 1);
    case 'b':
        PUT('b');
        while (*e >= '0' && *e <= '9') PUT(*e++);
        return e;
    case 'c':
        PUT('B');
        return e;
    default:
        PUT(c);
        return e;
    }
#undef PUT
}

/* the whole method encoding, its frame offsets skipped */
static bool norm_method(const char *e, char *out, size_t n)
{
    size_t at = 0;
    out[0] = 0;
    while (*e) {
        if ((*e >= '0' && *e <= '9') || *e == '-') { e++; continue; }
        e = norm_type(e, out, &at, n, 0);
        if (!e) return false;
    }
    return true;
}

static bool owner_matches(Class cls, const char *owner)
{
    Protocol *p = objc_getProtocol(owner);
    for (Class k = cls; k; k = class_getSuperclass(k)) {
        if (!strcmp(class_getName(k), owner)) return true;
        if (p && class_conformsToProtocol(k, p)) return true;
    }
    return false;
}

const char *hao_vecmeth_enc(void *cls, uint64_t sel, const char *enc)
{
    if (!enc || !sel) return enc;
    /* A method can carry a selector that is not one: a class the native
     * runtime realized from unconverted class data (objc.c
     * prepare_foreign_super now prevents the case that was seen, a Mac
     * Catalyst cache class with 0x1400000214000003). Reading its name would
     * fault while the class is registered; such a method keeps its encoding. */
    char first;
    if (sel >> 47 || !hao_read_guarded(sel, &first, 1)) return enc;
    const char *name = sel_getName((SEL)(uintptr_t)sel);
    size_t lo = 0, hi = NVECMETH;
    while (lo < hi) {                                     /* the first row of this selector */
        size_t mid = (lo + hi) / 2;
        if (strcmp(vecmeth[mid].sel, name) < 0) lo = mid + 1; else hi = mid;
    }
    if (lo == NVECMETH || strcmp(vecmeth[lo].sel, name)) return enc;
    char skel[512];
    if (!norm_method(enc, skel, sizeof skel)) return enc;
    for (size_t k = lo; k < NVECMETH && !strcmp(vecmeth[k].sel, name); k++) {
        const vecmeth_row *r = &vecmeth[k];
        if (strcmp(r->skel, skel)) continue;
        if (!r->owner[0] || (cls && owner_matches((Class)cls, r->owner))) {
            HAO_LOG(2, "vector method %s: %s for %s\n", name, r->enc, enc);
            return r->enc;
        }
    }
    return enc;
}

/* tests/host/bridge.c: the table is sorted by selector, then lossy encoding */
int hao_vecmeth_selfcheck(char *why, size_t n)
{
    for (size_t k = 1; k < NVECMETH; k++) {
        int c = strcmp(vecmeth[k - 1].sel, vecmeth[k].sel);
        if (c > 0 || (!c && strcmp(vecmeth[k - 1].skel, vecmeth[k].skel) > 0)) {
            snprintf(why, n, "vecmeth not sorted at %s", vecmeth[k].sel);
            return 1;
        }
    }
    return 0;
}
