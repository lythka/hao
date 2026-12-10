/*
 * Guest leaf functions that native code calls: run without the callback
 * machinery (runtime.c hao_callback, jit.c hao_jit_leaf_run).
 *
 * Native code calls small guest functions very often: Control Center's
 * value witnesses alone (a plain type's destroy that is one `ret`, a copy
 * of 16 or 32 bytes, an enum tag read in a few instructions) arrive about
 * 70,000 times per panel open. A plain callback saves the guest state,
 * starts a segment and runs the run loop for each, ~0.5-2.5 us on the test
 * laptop where the function itself is a few nanoseconds natively.
 *
 * hao_leaf_ok(PC) says whether the guest code at PC is a leaf this path can
 * run: every instruction reachable from PC (forward only, at most
 * LEAF_MAX_INSNS, through B, B.cond, CBZ/CBNZ and TBZ/TBNZ, a B to another
 * address followed as a tail call) is one of
 *   - RET (x30), NOP or BTI;
 *   - a load or store of general or vector registers without writeback,
 *     addressed from a register other than SP (no stack frame), not
 *     exclusive and not an atomic;
 *   - an integer data-processing instruction (immediate or register) whose
 *     destination is not SP;
 *   - a branch above;
 * and it reads no general register before writing it except x0-x5 (the
 * native argument registers a plain callback maps; x30 only by RET) and no
 * vector register before loading it (so no floating-point argument). It
 * makes no call, uses no system register, no pointer authentication, no
 * stack, and cannot loop. Such code depends only on its arguments and the
 * memory they reach, which the fast path gives it as the callback would.
 * The answer is kept per address (the code does not change: guest text is
 * immutable once mapped and hao_jit's translations are never flushed).
 */
#include "hao/runtime.h"
#include "hao/gmap.h"
#include "hao/code.h"
#include <pthread.h>
#include <string.h>

#define LEAF_MAX_INSNS 64

static hao_gmap verdicts = HAO_GMAP_INIT(2, 1, 8, 18);   /* pc -> 1 leaf, 2 not */
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
void hao_leaf_fork_child(void) { lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER; }
static uint64_t st_leaf, st_not;

#define BITS(x, hi, lo) (((x) >> (lo)) & ((1u << ((hi) - (lo) + 1)) - 1))
#define BIT_S(i) (((i) >> 29) & 1)
static int64_t sext(uint64_t v, int bits) { return (int64_t)(v << (64 - bits)) >> (64 - bits); }

/* One path state: general registers defined (bit k: xk), vector registers defined. */
typedef struct { uint64_t pc; uint32_t gdef, vdef; } leaf_path;

static bool gread(uint32_t gdef, unsigned r) { return r == 31 || (gdef >> r & 1); }   /* 31 here is XZR */

/* Classify INSN at the current path: 0 refuse, 1 fall through, 2 return, 3 branch only
 * (to *T), 4 conditional (both *T and the next). Updates the defined sets. */
static int step(uint32_t i, uint64_t pc, uint32_t *gdef, uint32_t *vdef, uint64_t *t)
{
    if (i == 0xd65f03c0u) return 2;                                   /* RET x30 */
    if (i == 0xd503201fu || (i & 0xffffff3fu) == 0xd503241fu) return 1;   /* NOP, BTI */
    if ((i & 0xfc000000u) == 0x14000000u) { *t = pc + (uint64_t)(sext(BITS(i, 25, 0), 26) * 4); return 3; }   /* B */
    if ((i & 0xff000010u) == 0x54000000u) { *t = pc + (uint64_t)(sext(BITS(i, 23, 5), 19) * 4); return 4; }   /* B.cond */
    if ((i & 0x7e000000u) == 0x34000000u) {                           /* CBZ/CBNZ */
        if (!gread(*gdef, BITS(i, 4, 0))) return 0;
        *t = pc + (uint64_t)(sext(BITS(i, 23, 5), 19) * 4);
        return 4;
    }
    if ((i & 0x7e000000u) == 0x36000000u) {                           /* TBZ/TBNZ */
        if (!gread(*gdef, BITS(i, 4, 0))) return 0;
        *t = pc + (uint64_t)(sext(BITS(i, 18, 5), 14) * 4);
        return 4;
    }
    unsigned rd = BITS(i, 4, 0), rn = BITS(i, 9, 5), rm = BITS(i, 20, 16);
    if ((i & 0x1c000000u) == 0x10000000u) {                           /* data processing, immediate */
        unsigned op = BITS(i, 25, 23);
        if (op <= 1) { *gdef |= rd == 31 ? 0 : 1u << rd; return 1; }  /* ADR, ADRP */
        if (op == 5) {                                                /* MOVN/MOVZ/MOVK (MOVK keeps the other bits of Rd) */
            if (BITS(i, 30, 29) == 3 && !gread(*gdef, rd)) return 0;
            if (rd != 31) *gdef |= 1u << rd;
            return 1;
        }
        if (op == 2 || op == 3) {                                     /* ADD/SUB immediate (Rn, Rd may be SP) */
            bool s = BIT_S(i);
            if (rn == 31 || (!s && rd == 31)) return 0;
            if (!gread(*gdef, rn)) return 0;
            if (rd != 31) *gdef |= 1u << rd;
            return 1;
        }
        if (op == 4) {                                                /* logical immediate (Rd may be SP unless ANDS) */
            if (rd == 31 && BITS(i, 30, 29) != 3) return 0;
            if (!gread(*gdef, rn)) return 0;
            if (rd != 31) *gdef |= 1u << rd;
            return 1;
        }
        if (op == 6 || op == 7) {                                     /* bitfield, extract */
            if (!gread(*gdef, rn) || (op == 7 && !gread(*gdef, rm))) return 0;
            if (op == 6 && BITS(i, 30, 29) == 1 && !gread(*gdef, rd)) return 0;   /* BFM keeps bits of Rd */
            if (rd != 31) *gdef |= 1u << rd;
            return 1;
        }
        return 0;
    }
    if ((i & 0x0e000000u) == 0x0a000000u) {                           /* data processing, register */
        if ((i & 0x1f200000u) == 0x0b200000u) return 0;               /* add/sub extended: SP operands */
        if ((i & 0x5fe00000u) == 0x5ac00000u) {                       /* data-processing 1 source */
            if (!gread(*gdef, rn)) return 0;
        } else if ((i & 0x1f000000u) == 0x1b000000u) {                /* 3 source: Ra too */
            if (!gread(*gdef, rn) || !gread(*gdef, rm) || !gread(*gdef, BITS(i, 14, 10))) return 0;
        } else if ((i & 0x1fe00000u) == 0x1a400000u) {                /* conditional compare: Rm only in register form */
            if (!gread(*gdef, rn) || (!BITS(i, 11, 11) && !gread(*gdef, rm))) return 0;
            return 1;                                                 /* writes flags only */
        } else {
            if (!gread(*gdef, rn) || !gread(*gdef, rm)) return 0;
        }
        if (rd != 31) *gdef |= 1u << rd;
        return 1;
    }
    if ((i & 0x0a000000u) == 0x08000000u) {                           /* loads and stores */
        bool vec = BITS(i, 26, 26);
        if ((i & 0x3a000000u) == 0x28000000u) {                       /* pair */
            unsigned idx = BITS(i, 24, 23), l = BITS(i, 22, 22), rt2 = BITS(i, 14, 10);
            if (idx == 1 || idx == 3 || rn == 31 || !gread(*gdef, rn)) return 0;   /* writeback or SP */
            if (!vec && BITS(i, 31, 30) == 1 && l) return 0;          /* LDPSW keeps it simple: refuse */
            if (l) {
                if (vec) *vdef |= 1u << rd | 1u << rt2; else { if (rd != 31) *gdef |= 1u << rd; if (rt2 != 31) *gdef |= 1u << rt2; }
            } else if (vec ? !(*vdef >> rd & 1) || !(*vdef >> rt2 & 1) : !gread(*gdef, rd) || !gread(*gdef, rt2)) return 0;
            return 1;
        }
        if ((i & 0x3b000000u) == 0x39000000u || (i & 0x3b200c00u) == 0x38000000u || (i & 0x3b200c00u) == 0x38200800u) {
            /* register: unsigned offset, unscaled (LDUR/STUR), register offset */
            if (rn == 31 || !gread(*gdef, rn)) return 0;
            if ((i & 0x3b200c00u) == 0x38200800u && !gread(*gdef, rm)) return 0;
            unsigned opc = BITS(i, 23, 22), size = BITS(i, 31, 30);
            bool load = vec ? (opc & 1) : opc != 0;
            if (!vec && size == 3 && opc == 2) return 0;              /* PRFM: harmless, but keep the set small */
            if (load) { if (vec) *vdef |= 1u << rd; else if (rd != 31) *gdef |= 1u << rd; }
            else if (vec ? !(*vdef >> rd & 1) : !gread(*gdef, rd)) return 0;
            return 1;
        }
        return 0;                                                     /* exclusives, atomics, writeback, literal, structures */
    }
    return 0;
}

static bool analyze(uint64_t pc)
{
    leaf_path work[32];
    int nw = 0, seen = 0;
    work[nw++] = (leaf_path){pc, 0x3fu | 1u << 30, 0};
    while (nw) {
        leaf_path p = work[--nw];
        for (;;) {
            if (++seen > LEAF_MAX_INSNS || (p.pc & 3)) return false;
            hao_image *im = hao_image_for_code(p.pc);
            if (!im) return false;
            uint32_t i;
            memcpy(&i, hao_code_ptr_im(im, p.pc), 4);
            uint64_t t = 0;
            int r = step(i, p.pc, &p.gdef, &p.vdef, &t);
            if (r == 0) return false;
            if (r == 2) break;
            if (r == 3) { if (t <= p.pc && hao_image_for_code(t) == im && t >= pc) return false; p.pc = t; continue; }   /* no loops */
            if (r == 4) {
                if (t <= p.pc || nw == 32) return false;              /* forward only */
                work[nw++] = (leaf_path){t, p.gdef, p.vdef};
            }
            p.pc += 4;
        }
    }
    return true;
}

bool hao_leaf_ok(uint64_t pc)
{
    const uint64_t *e = hao_gmap_get1(&verdicts, pc);
    if (e) return e[1] == 1;
    bool ok = analyze(pc);
    hao_crit_enter(); pthread_mutex_lock(&lock);
    bool fresh = false;
    uint64_t *slot = hao_gmap_claim1(&verdicts, pc, &fresh);
    if (slot && fresh) { slot[1] = ok ? 1 : 2; hao_gmap_publish1(&verdicts, slot, pc); }
    pthread_mutex_unlock(&lock); hao_crit_leave();
    __atomic_fetch_add(ok ? &st_leaf : &st_not, 1, __ATOMIC_RELAXED);
    return ok;
}
