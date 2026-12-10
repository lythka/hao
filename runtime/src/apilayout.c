/*
 * hao — C API data whose layout differs between arm64 and x86_64 macOS, converted around the call by a
 * declared table: each function's parameter kinds and result kind below name the type and its direction,
 * and one trap converts by kind (the same scheme as src/gss.c, whose table is generated; this one is
 * written from the SDK headers named at each type).
 *
 * MIDIPacketList (CoreMIDI/MIDIServices.h): the MIDIPacket and list header layouts are the same, but on
 * arm64 each packet of a list starts on a 4-byte boundary (the SDK's inline MIDIPacketNext rounds the
 * address up, and arm64 CoreMIDI builds and delivers lists so), while x86_64 packs them back to back.
 * Guest code walks lists with the arm64 rule, so it reads a native list from the wrong places and native
 * code misreads a guest list. Kinds:
 *   'l'  const MIDIPacketList * read by the callee: a packed copy for the call;
 *   'L'  MIDIPacketList * the callee adds to in place (MIDIPacketListAdd), its size in bytes the next
 *        parameter: converted to a packed copy, and the result laid out again with the arm64 rule
 *        (a packet that then does not fit in that size is refused, as arm64 refuses it, with the list
 *        unchanged);
 *   'p'  MIDIPacket * into the 'L' list, as a parameter or the result;
 *   'r'  MIDIReadProc whose refCon is the next parameter, 'b' MIDIReadBlock: a guest procedure or block
 *        is given to the callee as a native one that hands the guest an arm64 copy of each list.
 * The wrappers live as long as the process (natively a port or endpoint keeps its procedure until it is
 * disposed); a procedure or block that is native code is passed unchanged.
 *
 * SSLCipherSuite (Security/CipherSuite.h): uint16_t on arm64 macOS, uint32_t on x86_64, so native Secure
 * Transport reads a guest's array of suites as half as many 32-bit ones and writes 32-bit suites over a
 * guest's 16-bit array. Kinds:
 *   'w'  const SSLCipherSuite * read by the callee, its count the next parameter: a widened copy;
 *   'W'  SSLCipherSuite * the callee fills, the next parameter a size_t * holding the capacity in and the
 *        count out: filled in a 32-bit copy of that capacity, then narrowed into the guest's array;
 *   'v'  SSLCipherSuite * to one suite the callee writes: narrowed.
 *
 * Other kinds: '-' passed unchanged. Results: '-' unchanged, 'i' a 32-bit status.
 */
#include "hao/runtime.h"
#include "hao/bridge.h"
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>

static const struct { const char *name, *kinds; char ret; } funcs[] = {
    {"_MIDIDestinationCreate", "--r--", 'i'},
    {"_MIDIDestinationCreateWithBlock", "---b", 'i'},
    {"_MIDIInputPortCreate", "--r--", 'i'},
    {"_MIDIInputPortCreateWithBlock", "---b", 'i'},
    {"_MIDIPacketListAdd", "L-p---", 'p'},
    {"_MIDIReceived", "-l", 'i'},
    {"_MIDISend", "--l", 'i'},
    {"_SSLGetEnabledCiphers", "-W-", 'i'},
    {"_SSLGetNegotiatedCipher", "-v", 'i'},
    {"_SSLGetSupportedCiphers", "-W-", 'i'},
    {"_SSLSetEnabledCiphers", "-w-", 'i'},
};
static void *native_fn[sizeof funcs / sizeof *funcs];

/* ---- MIDIPacketList */

#define PKT_HDR 10u          /* MIDITimeStamp timeStamp; UInt16 length; then the data */
#define LIST_MAX 65536u      /* the largest list CoreMIDI handles */

static uint16_t pkt_len(const uint8_t *p) { uint16_t n; memcpy(&n, p + 8, 2); return n; }
static uint32_t list_n(const uint8_t *l) { uint32_t n; memcpy(&n, l, 4); return n; }
/* the next packet after p: packed, or arm64's MIDIPacketNext (the address rounded up to 4) */
static const uint8_t *next_packed(const uint8_t *p) { return p + PKT_HDR + pkt_len(p); }
static const uint8_t *next_aligned(const uint8_t *p) { return (const uint8_t *)(((uintptr_t)next_packed(p) + 3) & ~(uintptr_t)3); }

/* The end of a list's last packet, walking numPackets packets with the given rule within size bytes;
 * NULL when a packet does not fit. */
static const uint8_t *list_end(const uint8_t *l, size_t size, bool aligned)
{
    const uint8_t *p = l + 4, *lim = l + size;
    uint32_t n = list_n(l);
    for (uint32_t i = 0; i < n; i++) {
        if (p + PKT_HDR > lim || next_packed(p) > lim) return NULL;
        if (i + 1 < n) p = aligned ? next_aligned(p) : next_packed(p);
        else p = next_packed(p);
    }
    return n ? p : l + 4;
}

/* Copy list `from` (size bytes at most) into `to` (cap bytes) with the other packet rule; false when it
 * does not fit. at/at_to: a packet of `from` whose place in `to` is wanted (NULL: none). */
static bool list_copy(const uint8_t *from, size_t size, bool from_aligned, uint8_t *to, size_t cap, bool to_aligned,
                      const uint8_t *at, uint8_t **at_to)
{
    uint32_t n = list_n(from);
    const uint8_t *p = from + 4, *lim = from + size;
    uint8_t *q = to + 4, *qlim = to + cap;
    if (cap < 4) return false;
    memcpy(to, from, 4);
    if (at_to) *at_to = at == p ? q : NULL;
    for (uint32_t i = 0; i < n; i++) {
        size_t len = PKT_HDR + pkt_len(p);
        if (p + PKT_HDR > lim || p + len > lim || q + len > qlim) return false;
        if (at && at == p && at_to) *at_to = q;
        memcpy(q, p, len);
        if (i + 1 == n) break;
        p = from_aligned ? next_aligned(p) : next_packed(p);
        q = to_aligned ? (uint8_t *)next_aligned(q) : (uint8_t *)next_packed(q);
    }
    return true;
}

/* A packed copy of a guest list for a callee that reads it (malloc'd; NULL: unreadable or too long). */
static uint8_t *packed_copy(const uint8_t *g)
{
    if (!g) return NULL;
    const uint8_t *end = list_end(g, LIST_MAX, true);
    if (!end) return NULL;
    size_t size = (size_t)(end - g);
    hao_crit_enter();
    uint8_t *t = malloc(size);
    hao_crit_leave();
    if (t && !list_copy(g, size, true, t, size, false, NULL, NULL)) {
        hao_crit_enter();
        free(t);
        hao_crit_leave();
        t = NULL;
    }
    return t;
}

/* MIDIPacketListAdd on a guest list: on a packed copy, then laid out again. */
static uint64_t list_add(void *fn, uint64_t *a, const char *kinds)
{
    int li = (int)(strchr(kinds, 'L') - kinds), pi = (int)(strchr(kinds, 'p') - kinds);
    uint8_t *g = (uint8_t *)(uintptr_t)a[li], *gcur = (uint8_t *)(uintptr_t)a[pi];
    size_t size = (size_t)a[li + 1];
    if (!g || size < 4 || size > LIST_MAX) return ((uint64_t(*)(uint64_t, uint64_t, uint64_t, uint64_t, uint64_t, uint64_t))fn)(
                                                    a[0], a[1], a[2], a[3], a[4], a[5]);
    hao_crit_enter();
    uint8_t *t = malloc(size);
    hao_crit_leave();
    if (!t) return 0;
    uint8_t *tcur = NULL, *tres = NULL, *gres = NULL;
    uint64_t r = 0;
    /* the guest's current packet maps by position: the list start (an empty list) or one of its packets */
    if (list_copy(g, size, true, t, size, false, gcur, &tcur) && tcur) {
        a[li] = (uint64_t)(uintptr_t)t;
        a[pi] = (uint64_t)(uintptr_t)tcur;
        tres = (uint8_t *)(uintptr_t)((uint64_t(*)(uint64_t, uint64_t, uint64_t, uint64_t, uint64_t, uint64_t))fn)(
            a[0], a[1], a[2], a[3], a[4], a[5]);
        /* the arm64 layout of the result must fit the guest's size too; then it replaces the guest's list
         * (packet bytes only: the padding between packets stays as it was, as arm64 CoreMIDI leaves it) */
        const uint8_t *end = tres ? list_end(t, size, false) : NULL;
        if (end) {
            /* laid out in a scratch copy at the guest list's address modulo 4, so the rounding is the same */
            uint8_t *base, *scratch;
            hao_crit_enter();
            base = malloc(size + 4);
            hao_crit_leave();
            scratch = base ? base + ((uintptr_t)g & 3) : NULL;
            if (scratch) {
                memcpy(scratch, g, size);
                if (list_copy(t, (size_t)(end - t), false, scratch, size, true, tres, &gres) && gres &&
                    list_end(scratch, size, true)) {
                    uint32_t n = list_n(t);
                    memcpy(g, t, 4);
                    const uint8_t *p = scratch + 4;
                    for (uint32_t i = 0; i < n; i++, p = next_aligned(p)) memcpy(g + (p - scratch), p, PKT_HDR + pkt_len(p));
                    r = (uint64_t)(uintptr_t)(g + (gres - scratch));
                }
                hao_crit_enter();
                free(base);
                hao_crit_leave();
            }
        }
    }
    hao_crit_enter();
    free(t);
    hao_crit_leave();
    return r;
}

/* An arm64 copy of a native list for guest code: in buf when it fits, else malloc'd (*heap). */
static const uint8_t *aligned_copy(const uint8_t *n, uint8_t *buf, size_t cap, uint8_t **heap)
{
    *heap = NULL;
    const uint8_t *end = n ? list_end(n, LIST_MAX, false) : NULL;
    if (!end) return n;
    /* the arm64 size: at most 3 bytes of padding per packet */
    size_t size = (size_t)(end - n) + 3 * (size_t)list_n(n) + 4;
    uint8_t *to = buf;
    if (size > cap) {
        hao_crit_enter();
        to = *heap = malloc(size);
        hao_crit_leave();
        if (!to) return n;
    }
    memset(to, 0, size);
    return list_copy(n, (size_t)(end - n), false, to, size, true, NULL, NULL) ? to : n;
}

static void heap_free(uint8_t *p)
{
    if (!p) return;
    hao_crit_enter();
    free(p);
    hao_crit_leave();
}

/* guest function at a (plain or thunked entry), else 0 */
static uint64_t guest_fn(uint64_t a)
{
    if (!a) return 0;
    uint64_t g = hao_guest_of_entry(a);
    if (g) return g;
    return hao_image_for_code(a) ? a : 0;
}

/* MIDIReadProc: native CoreMIDI calls this with the wrapper as refCon */
typedef struct { uint64_t fn, ref; } read_rec;
static void read_proc(const void *list, void *ref, void *src)
{
    const read_rec *w = ref;
    uint8_t buf[2048] __attribute__((aligned(16))), *heap;
    uint64_t a[3] = {(uint64_t)(uintptr_t)aligned_copy(list, buf, sizeof buf, &heap), w->ref, (uint64_t)(uintptr_t)src};
    hao_call_guest(hao_current(), w->fn, a, 3);
    heap_free(heap);
}

/* MIDIReadBlock: a native block (global: copies and releases are no-ops) holding the guest's copy */
extern void *_NSConcreteGlobalBlock[32];
extern void *_Block_copy(const void *);
typedef struct read_blk {
    void *isa;
    int32_t flags, reserved;
    void (*invoke)(struct read_blk *, const void *, void *);
    const void *desc;
    uint64_t guest, fn;
} read_blk;
static const struct { unsigned long reserved, size; } read_blk_desc = {0, sizeof(read_blk)};
static void read_block(read_blk *b, const void *list, void *src)
{
    uint8_t buf[2048] __attribute__((aligned(16))), *heap;
    uint64_t a[3] = {b->guest, (uint64_t)(uintptr_t)aligned_copy(list, buf, sizeof buf, &heap), (uint64_t)(uintptr_t)src};
    hao_call_guest(hao_current(), b->fn, a, 3);
    heap_free(heap);
}

/* ---- SSLCipherSuite */

#define SUITES_MAX 65536u    /* more than any list of suites: a count past it is passed through unchanged */

/* a 32-bit array of n suites (malloc'd; NULL: none needed or no memory) */
static uint32_t *suites(size_t n)
{
    if (!n || n > SUITES_MAX) return NULL;
    hao_crit_enter();
    uint32_t *w = calloc(n, 4);
    hao_crit_leave();
    return w;
}

/* ---- the trap */
typedef uint64_t (*fn8)(uint64_t, uint64_t, uint64_t, uint64_t, uint64_t, uint64_t, uint64_t, uint64_t);

static void trap_apilayout(hao_thread *t, uint64_t idx)
{
    hao_cpu *c = &t->cpu;
    const char *kinds = funcs[idx].kinds;
    int n = (int)strlen(kinds);
    uint64_t a[8] = {0}, ga[8] = {0};   /* converted, and the guest's own */
    uint8_t *tmp[8] = {0};
    uint32_t one[8] = {0};
    size_t cap[8] = {0};
    for (int k = 0; k < n; k++) a[k] = ga[k] = c->x[k];   /* every row's parameters are in registers */
    void *fn = native_fn[idx];
    uint64_t r;
    if (strchr(kinds, 'L')) {
        r = list_add(fn, a, kinds);
    } else {
        for (int k = 0; k < n; k++) {
            switch (kinds[k]) {
            case 'l':
                if ((tmp[k] = packed_copy((const uint8_t *)(uintptr_t)a[k]))) a[k] = (uint64_t)(uintptr_t)tmp[k];
                break;
            case 'r': {
                uint64_t g = guest_fn(a[k]);
                if (!g) break;
                hao_crit_enter();
                read_rec *w = malloc(sizeof *w);
                hao_crit_leave();
                if (!w) break;
                *w = (read_rec){g, a[k + 1]};
                a[k] = (uint64_t)(uintptr_t)read_proc;
                a[k + 1] = (uint64_t)(uintptr_t)w;
                break;
            }
            case 'b': {
                uint64_t g = a[k] ? guest_fn(((const uint64_t *)(uintptr_t)a[k])[2]) : 0;
                if (!g) break;
                uint64_t copy = (uint64_t)(uintptr_t)_Block_copy((const void *)(uintptr_t)a[k]);   /* as the callee would */
                hao_crit_enter();
                read_blk *b = malloc(sizeof *b);
                hao_crit_leave();
                if (!b) break;
                *b = (read_blk){_NSConcreteGlobalBlock, 1 << 28 /* BLOCK_IS_GLOBAL */, 0, read_block, &read_blk_desc, copy, g};
                a[k] = (uint64_t)(uintptr_t)b;
                break;
            }
            case 'w': case 'W': {
                const uint16_t *g = (const uint16_t *)(uintptr_t)a[k];
                size_t cnt = kinds[k] == 'w' ? (size_t)a[k + 1] : a[k + 1] ? *(const size_t *)(uintptr_t)a[k + 1] : 0;
                uint32_t *w = g ? suites(cnt) : NULL;
                if (!w) break;
                if (kinds[k] == 'w')
                    for (size_t i = 0; i < cnt; i++) w[i] = g[i];
                cap[k] = cnt;
                tmp[k] = (uint8_t *)w;
                a[k] = (uint64_t)(uintptr_t)w;
                break;
            }
            case 'v':
                if (a[k]) a[k] = (uint64_t)(uintptr_t)&one[k];
                break;
            default: break;
            }
        }
        r = ((fn8)fn)(a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7]);
        for (int k = 0; k < n; k++) {
            if (kinds[k] == 'W' && tmp[k]) {
                /* the count the callee wrote, within the capacity the guest gave */
                size_t cnt = *(const size_t *)(uintptr_t)a[k + 1];
                for (size_t i = 0; i < cnt && i < cap[k]; i++) ((uint16_t *)(uintptr_t)ga[k])[i] = (uint16_t)((const uint32_t *)tmp[k])[i];
            } else if (kinds[k] == 'v' && ga[k])
                *(uint16_t *)(uintptr_t)ga[k] = (uint16_t)one[k];
            heap_free(tmp[k]);
        }
    }
    switch (funcs[idx].ret) {
    case 'i': r = (uint32_t)r; break;
    default: break;
    }
    c->x[0] = r;
}

/* ---- import binding */
static hao_name_index funcs_ix = HAO_NAME_INDEX(funcs, NULL);

void hao_apilayout_interpose_names(hao_name_fn cb, void *ctx) { hao_name_each(&funcs_ix, cb, ctx); }

bool hao_apilayout_interpose(const char *name, uint64_t *addr)
{
    long k = hao_name_find(&funcs_ix, name);
    if (k < 0) return false;
    void *nf = dlsym(RTLD_DEFAULT, name + 1);
    if (!nf) return false;
    native_fn[k] = nf;
    *addr = hao_trap_address(funcs[k].name, trap_apilayout, (uint64_t)k);
    return true;
}
