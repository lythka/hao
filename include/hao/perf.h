/*
 * hao — performance counters, in a measurement build only (make PERF=1 B=build-perf, HAO_PERF_BUILD;
 * never the build that ships), where HAO_PERF=1 or the boot argument hao_perf=1 turns them on. Where a
 * translated process spends its time and how often it crosses between guest and native code, for a
 * long-running process measured around one interaction. In every other build HAO_PERF_ON is the constant 0,
 * hao_thread has no counters, src/perf.c is not linked and the code at each site goes away.
 *
 * Each thread keeps, in its hao_thread, the state it is in (translated
 * code, interpreter helper, interpreter, translator, hao itself, native
 * code) and the TSC cycles spent in each, plus a count and the inclusive
 * cycles of each crossing kind. The transitions below already leave
 * translated code (dispatcher, helper calls, native calls, callbacks), so
 * the inline code translated blocks run is unchanged. A thread adds its
 * numbers to process-wide totals about once a millisecond of TSC time
 * (hao_perf_flush) and when it ends.
 *
 * Snapshots: every process with the switch prints the change since its last
 * snapshot when the notify(3) name HAO_PERF_NOTIFY is posted
 * (`notifyutil -p org.hao.perf.snapshot`), and once more at exit. src/perf.c.
 *
 * On, it costs about two rdtsc per transition: call-dense code runs measurably slower, so compare the
 * shares it reports, and take absolute timings with the normal build.
 */
#ifndef HAO_PERF_H
#define HAO_PERF_H

#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include "hao/opts.h"

#define HAO_PERF_NOTIFY "org.hao.perf.snapshot"

/* Where a thread is (exclusive time). NATIVE includes time a native call
 * spends waiting (a run loop's mach_msg): compare with the process CPU time
 * the snapshot prints. */
enum {
    HAO_PS_HAO,        /* hao: the dispatcher and anything not split out below */
    HAO_PS_GUEST,      /* translated code (JIT or AOT) */
    HAO_PS_HELPER,     /* an interpreter helper a translated block calls */
    HAO_PS_INTERP,     /* whole instructions interpreted (--interp, a full code cache) */
    HAO_PS_TRANSLATE,  /* the JIT translating a block */
    HAO_PS_NATIVE,     /* a native function guest code called */
    /* hao's own time, split by kind */
    HAO_PS_AOT,        /* installing an AOT cache's block on first use */
    HAO_PS_PLAN,       /* finding or building the bridge plan of a native call site */
    HAO_PS_ARGS,       /* argument scan and thunks for guest code in a native call's arguments */
    HAO_PS_SWIFTVAL,   /* Swift value and witness hooks (their native witness call excluded) */
    HAO_PS_MSGSEND,    /* objc_msgSend's lookup and conversions (the IMP call excluded) */
    HAO_PS_TRAP,       /* other hao traps */
    HAO_PS_CALLBACK,   /* a callback's entry and exit: arguments, Swift conversions, guest stack */
    HAO_PS_N
};

/* Events: a count and inclusive cycles (nested crossings count in both). */
enum {
    /* guest -> native calls by their plan's class (hao/bridge.h HAO_BR_*), then without a plan */
    HAO_PE_NC_UNKNOWN, HAO_PE_NC_EXACT, HAO_PE_NC_TYPED, HAO_PE_NC_REFUSED, HAO_PE_NC_NOPLAN,
    HAO_PE_NC_PAIR,      /* a generated thunk pair: continues in its guest half */
    HAO_PE_NC_HOOK,      /* taken over by a Swift value or witness hook */
    HAO_PE_TRAP,         /* a hao trap (objc_msgSend included) */
    HAO_PE_MSG_NATIVE,   /* objc_msgSend to a native method */
    HAO_PE_MSG_GUEST,    /* objc_msgSend to a guest method (stays in translated code) */
    HAO_PE_MSG_NIL,      /* objc_msgSend to nil */
    /* native -> guest calls by how they arrived */
    HAO_PE_CB_FAULT,     /* an NX fault on a guest page */
    HAO_PE_CB_TRAPFAULT, /* an NX fault on a trap (native caller of an interposed entry) */
    HAO_PE_CB_THUNK,     /* a plain thunk */
    HAO_PE_CB_SIG,       /* a signature thunk */
    HAO_PE_CB_SWIFT,     /* a Swift reverse thunk */
    HAO_PE_NX_HANDLER,   /* hao's part of an NX fault: from its handler to the callback (the kernel's is not seen) */
    /* the dispatcher (hao_jit_run_block) */
    HAO_PE_D_ENTRY,      /* every entry into translated code from the dispatcher */
    HAO_PE_D_HINT, HAO_PE_D_JC, HAO_PE_D_TABLE, HAO_PE_D_AOT, HAO_PE_D_TRANSLATE, HAO_PE_D_INTERP,
    HAO_PE_X_BRANCH,     /* exits at a direct branch */
    HAO_PE_X_CHAINED,    /* ... that this exit chained */
    HAO_PE_X_OTHER,      /* indirect branches, returns, native calls and traps, SVC */
    HAO_PE_HELPER,       /* interpreter helper calls */
    HAO_PE_CB_LEAF,      /* callbacks run as a guest leaf (leaf.c; also counted by how they arrived) */
    HAO_PE_NC_RAW,       /* raw Swift runtime calls from translated code (runtime.c raw_call) */
    HAO_PE_NC_PROBE,     /* other native calls made from translated code without leaving it (hao_native_from_code) */
    HAO_PE_N
};

typedef struct {
    uint64_t mark;               /* TSC at the last transition, 0 before the first */
    uint64_t flush_at;           /* TSC at which the next transition flushes */
    uint64_t fault_tsc;          /* TSC at the NX handler's entry, for HAO_PE_NX_HANDLER */
    uint32_t state;
    uint32_t kind;               /* the HAO_PE_NC_* or HAO_PE_TRAP the current native step turned out to be */
    uint32_t fault_kind;         /* HAO_PE_CB_FAULT or HAO_PE_CB_TRAPFAULT, with fault_tsc */
    uint64_t inner;              /* cycles of the callbacks nested in the current native step (its exclusive time) */
    uint32_t leaf_hit;           /* set by leaf_callback, read and cleared by hao_callback */
    uint64_t acc[HAO_PS_N];
    uint64_t n[HAO_PE_N], cyc[HAO_PE_N];
} hao_perf_thread;

#ifdef HAO_PERF_BUILD
#define HAO_PERF_ON __builtin_expect(hao_opt.perf, 0)
#define HAO_PERF_T(t) (&(t)->perf)
#define HAO_PERF_KIND(t, k) ((void)((t)->perf.kind = (uint32_t)(k)))   /* what this native step was */
#else
#define HAO_PERF_ON 0
#define HAO_PERF_T(t) ((void)(t), (hao_perf_thread *)0)
#define HAO_PERF_KIND(t, k) ((void)0)
#endif

static inline uint64_t hao_perf_now(void)
{
#if defined(__x86_64__)
    return __builtin_ia32_rdtsc();
#else
    return 0;
#endif
}

void hao_perf_flush(hao_perf_thread *p, uint64_t now);
void hao_perf_thread_end(hao_perf_thread *p);

/* Enter state s; returns the state left, for the matching hao_perf_to back. */
static inline unsigned hao_perf_to(hao_perf_thread *p, unsigned s)
{
    uint64_t now = hao_perf_now();
    unsigned was = p->state;
    if (p->mark) p->acc[was] += now - p->mark;
    p->mark = now;
    p->state = s;
    if (now >= p->flush_at) hao_perf_flush(p, now);
    return was;
}

static inline void hao_perf_ev(hao_perf_thread *p, unsigned e, uint64_t cycles)
{
    p->n[e]++;
    p->cyc[e] += cycles;
}

/* Per-target tables (src/perf.c): guest -> native by native address, native ->
 * guest by guest target; inclusive cycles. */
void hao_perf_native_site(uint64_t pc, uint64_t cycles, uint64_t exclusive);
void hao_perf_callback_site(uint64_t target, uint64_t cycles);

/* Kernel and dyld queries hao makes on its own paths (not the guest's), by site: a count and their cycles. */
enum {
    HAO_PK_REGION_BLOCK,     /* blocks.c writable(): mach_vm_region for a guest block passed to native code */
    HAO_PK_REGION_CBSTRUCT,  /* callbacks.c in_writable_region(): mach_vm_region per callback structure */
    HAO_PK_REGION_HOSTCODE,  /* bridge.c not_host_code(): mach_vm_region_recurse (address in no native image) */
    HAO_PK_DLADDR_HOSTCODE,  /* bridge.c image_exec_at(): dladdr */
    HAO_PK_DLADDR_BIND,      /* bridge.c bind_bare(): dladdr for the label */
    HAO_PK_VMREAD,           /* mach_vm_read_overwrite safe reads (Swift values, results, blocks, ObjC) */
    HAO_PK_N
};
#ifdef HAO_PERF_BUILD
void hao_perf_kcall(unsigned site, uint64_t cycles);
/* a guarded read that went to the kernel (blocks.c), also by the function that asked for it */
void hao_perf_vmread(uint64_t caller, uint64_t cycles);
#define HAO_PERF_KCALL(site, expr) (__extension__({                                   \
    uint64_t hao_pk_t0_ = HAO_PERF_ON ? hao_perf_now() : 0;                           \
    __typeof__(expr) hao_pk_r_ = (expr);                                              \
    if (hao_pk_t0_) hao_perf_kcall((site), hao_perf_now() - hao_pk_t0_);              \
    hao_pk_r_; }))
#define HAO_PERF_VMREAD(expr) (__extension__({                                        \
    uint64_t hao_pk_t0_ = HAO_PERF_ON ? hao_perf_now() : 0;                           \
    __typeof__(expr) hao_pk_r_ = (expr);                                              \
    if (hao_pk_t0_) hao_perf_vmread((uint64_t)(uintptr_t)__builtin_return_address(0), hao_perf_now() - hao_pk_t0_); \
    hao_pk_r_; }))
#else
#define HAO_PERF_KCALL(site, expr) (expr)
#define HAO_PERF_VMREAD(expr) (expr)
#endif

#ifdef HAO_PERF_BUILD
void hao_perf_init(void);              /* once, after hao_opts_init: the snapshot thread and the exit report */
void hao_perf_fork_child(void);       /* the report lock re-made (runtime.c fork_child); the child reports at exit only */
#else
static inline void hao_perf_init(void) { }
static inline void hao_perf_fork_child(void) { }
#endif
/* src/jit.c: the helper histogram by instruction class and masked
 * encoding, printed as the change since the previous call. */
void hao_jit_perf_report(FILE *f, double ns_per_cycle);
/* src/swiftmeta.c: callbacks into guest functions that Swift metadata fields name, by field kind */
void hao_swiftmeta_perf_callback(uint64_t target, bool nx, uint64_t cycles);
void hao_swiftmeta_perf_report(FILE *f, double ns_per_cycle);

#endif
