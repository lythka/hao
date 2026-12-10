/* hao — hybrid runtime: guest threads, dispatch, native bridge, traps. */
#ifndef HAO_RUNTIME_H
#define HAO_RUNTIME_H

#include "hao/cpu.h"
#include "hao/macho.h"
#include "hao/code.h"
#include "hao/gmap.h"
#include "hao/perf.h"
#include <setjmp.h>

/* Guest return sentinel: a guest `ret` to this address ends hao_run(). It is
 * a canonical 47-bit address, so a guest that strips its own return address
 * (XPACLRI, XPACI: a64_xpac) keeps it, as it keeps a real one natively; no
 * process can map it (above MACH_VM_MAX_ADDRESS for x86_64 and arm64).
 * bridge_x86_64.S has a copy. */
#define HAO_RETURN_MAGIC 0x00007ffffffff000ull

#include <signal.h>

struct hao_thread;
struct hao_swift_value_scope;

/* One guest segment: a hao_run() invocation, i.e. guest frames entered from
 * native code (hao_call_guest, hao_callback, a signature callback) and run
 * until the guest returns to HAO_RETURN_MAGIC. Segments nest through native
 * frames; the record lives in hao_run's frame (see unwind.c). */
typedef struct hao_seg {
    struct hao_seg *prev;      /* enclosing segment, or NULL */
    struct hao_thread *t;
    const hao_cpu *outer;      /* enclosing segment's guest state, saved by whoever entered this one */
    int depth;                 /* t->depth while this segment runs */
    int fault_at_entry;        /* t->in_fault_handler when the segment was entered */
    int nest_at_entry;         /* t->sig_nest when the segment was entered */
    bool tsan_at_entry;        /* t->tsan_ignoring when the segment was entered */
    unsigned tsan_frames_at_entry;   /* t->tsan_frames when the segment was entered */
    struct hao_swift_value_scope *swift_values_at_entry;
    unsigned cpu_saves_at_entry;   /* t->cpu_saves_n while this segment runs guest code */
    jmp_buf jb;                /* re-entry point: a guest longjmp from an inner segment
                                * (hao_longjmp_segment), a signal handler that moved pc (signals.c) */
    /* run_loop -> native_step, for the native call about to run (runtime.c, native-target cache):
     * nc_hit: the cache gave the plan (nc_plan) for native target nc_target; else nc_key, when
     * nonzero, is the address the guest branched to (before shared-cache redirects, which set x1 to
     * nc_x1 when nonzero) and nc_gen the cache generation its classification started in */
    const struct hao_plan *nc_plan;
    uint64_t nc_target, nc_key, nc_x1, nc_gen;
    bool nc_hit;
    uint64_t async_target;  /* guest continuation of the pending native async tail call */
    bool async_resume;  /* native_step resumes the guest continuation at cpu.pc */
    uint8_t sync_state;  /* HAO_SYNC_*: whether SIGSEGV or SIGBUS is blocked in this segment (hao_probe_safe) */
} hao_seg;
enum { HAO_SYNC_UNKNOWN, HAO_SYNC_OPEN, HAO_SYNC_BLOCKED };

/* An exception whose guest handler the search phase found (unwind.c). */
typedef struct hao_eh_rec {
    void *ue;                  /* struct _Unwind_Exception * */
    hao_seg *seg;
    int depth;
    uint64_t cfa, lp, adj;
    int64_t sel;
    const uint8_t *lsda, *action;
} hao_eh_rec;

#define HAO_EH_RECS 8

#define HAO_JIT_JC_SLOTS 2048   /* a power of two */
#define HAO_JIT_JC_VICTIMS 64
#define HAO_JIT_JC_WORDS (3 * HAO_JIT_JC_SLOTS + HAO_JIT_JC_VICTIMS)
#define HAO_NCACHE_SLOTS 256    /* a power of two */
#define HAO_STEP_RING 16        /* a power of two */
#define HAO_SWIFT_MADE_RING 64  /* a power of two */
typedef struct hao_thread {
    hao_cpu cpu;               /* must be first (16-byte aligned) */
    uint8_t *stack;
    size_t stack_size;
    int depth;                 /* nested hao_run() levels on this thread */
    uint64_t native_calls, callbacks, traps, steps, blocks;
    unsigned swift_objects_building;
    unsigned dlsym_depth;      /* hao_dlsym lookups in progress (a guest malloc zone can re-enter) */
    int crit;                  /* hao_crit_depth, readable by a thread that suspends this one (machthread.c) */
    unsigned swift_results_resolving;
    bool async_contract_resolving;
    struct hao_swift_value_scope *swift_values;
    struct hao_ffi_active *ffi_active;
    /* Nils a guest call of an Optional witness made and hao wrote in the
     * guest's encoding (swiftvalue.c witness_to_guest), a ring: a callback
     * returning such a value to native code as its indirect result gets the
     * native encoding back (hao_swift_witness_result). Nested callbacks
     * share it; each entry keeps its index, so one a later note overwrote
     * is seen as lost (counted), not taken for another. */
    struct { uint64_t value, at, native, arm; unsigned idx; } swift_made[HAO_SWIFT_MADE_RING];
    unsigned swift_made_n;
    /* The guest state a native-to-guest call saves and restores (1 KB),
     * from the fifth nesting level on kept here instead of on the native
     * stack: a LIFO in a mapping made at first use (runtime.c
     * cpu_save_push), reset by each segment to its entry count. */
    hao_cpu *cpu_saves;
    hao_cpu *leaf_cpu;          /* jit.c hao_jit_leaf_run: scratch state for guest leaf functions native code calls */
    uint32_t leaf_busy;         /* 1 while one runs (a nested one takes the ordinary path) */
    unsigned cpu_saves_n;
    /* where a callback without a signature lets the guest store an indirect result the
     * native caller gave no buffer for (runtime.c callback_plain): made at first use */
    uint8_t *noret;
    hao_seg *seg;              /* innermost running segment */
    void *eh_landed;           /* exception that stopped at this segment's native-call guard */
    void *eh_resume;           /* exception to resume natively after the current native step */
    uint8_t eh_direct;         /* a native call translated code made (hao_native_from_code) left this
                                * for run_loop, once translated code has exited: 2 an exception landed
                                * at its guard (hao_eh_landed), 1 eh_resume only */
    hao_eh_rec eh_rec[HAO_EH_RECS];
    /* signals (signals.c): a handler that moves pc resumes at the innermost
     * segment's jmp_buf (seg->jb) */
    uint32_t sig_pending;      /* arrived inside a hao critical section, not yet redelivered */
    uint32_t sig_redeliver;    /* re-raised by hao_crit_leave: use the saved siginfo */
    int in_fault_handler;      /* guest SIGSEGV/SIGBUS handler running (no SA_NODEFER) */
    int sig_depth;             /* segment depth of the innermost guest signal handler running, or 0 */
    int sig_nest;              /* signal handlers tramp/hao_signal_forward are running on this thread */
    /* a native SIGSEGV/SIGBUS handler hao_signal_forward is running without
     * SA_NODEFER (its signal blocked, as natively): the address of a word in
     * the forwarding frame and the token it holds. A handler that left by
     * longjmp leaves them stale; the frame check tells (signals.c). */
    uint64_t nh_at, nh_tok;
    uint32_t nh_blocked;       /* the SIGSEGV/SIGBUS bits such handlers block */
    uint32_t nh_deferred;      /* SIGSEGV/SIGBUS sent (not faults) while such a handler ran: raised after it */
    uint64_t nh_defer_rip;     /* where the last one was deferred */
    siginfo_t sig_info[NSIG];  /* siginfo of each pending signal */
    /* the thread's signal mask blocks SIGSEGV or SIGBUS (set when the state is
     * created, kept by libhao_identity's pthread_sigmask/sigprocmask
     * interposers): hao_probe_read8 must not fault then */
    int sync_masked;
    /* jit.c: the thread's jump cache, one slot per low part of a branch
     * target, and one miss record (two words) per slot behind them (zero
     * until the thread first runs translated code), followed by a small
     * secondary cache of displaced translation-entry pointers. */
    uint64_t jit_jc[HAO_JIT_JC_WORDS];
    /* runtime.c: the thread's native-target cache (guest branch target -> native target, x1, plan),
     * an entry valid while hao_ncache_gen equals its gen; read and written only by this thread */
    struct { uint64_t pc, gen, target, x1; const struct hao_plan *plan; } ncache[HAO_NCACHE_SLOTS];
    /* ncache_owner: 0, or the segment depth (depth) of the cache store in progress on this thread, set and
     * cleared by single stores (a signal handler on top of it neither probes nor stores); ncache_wseq:
     * completed stores, so a probe a handler's store interrupted sees the change */
    int ncache_owner;
    uint32_t ncache_wseq;
    /* runtime.c native_step: the last HAO_STEP_RING native calls and traps of this thread (target, lr,
     * x0), a ring the abort report prints (how guest code reached the failing call) */
    struct { uint64_t pc, lr, x0; } step_ring[HAO_STEP_RING];
    uint32_t step_n;
    bool tsan_ignoring;        /* hao_tsan_ignore: this thread's AnnotateIgnoreSync state */
    unsigned tsan_frames;      /* hao_tsan_native_call: guest call sites pushed with __tsan_func_entry */
    bool guest_bundle_lookup;  /* runtime.c: CFBundle looks up a function for translated code (bundle_sym) */
    /* runtime.c native_step: the native function the guest is calling (0: none), for the Swift value
     * audit's records (swiftvalue.c); a nested call's is restored when it returns */
    uint64_t native_target;
    /* runtime.c callback_plain / callback_swift_run: the guest function native code is calling (0: none),
     * for the same records; a nested callback's is restored when it returns */
    uint64_t callback_guest;
#ifdef HAO_PERF_BUILD
    hao_perf_thread perf;      /* hao/perf.h: this thread's time and crossings */
#endif
} hao_thread;

/* Frames at segment depth `depth` and deeper were abandoned (a nonlocal jump or an exception): a cache
 * store among them never finishes, so its ownership ends. An owner at a smaller depth is a store still
 * suspended below the code that left (runtime.c). */
static inline void hao_ncache_abandon(hao_thread *t, int depth)
{
    int o = __atomic_load_n(&t->ncache_owner, __ATOMIC_RELAXED);
    if (o && o >= depth) __atomic_store_n(&t->ncache_owner, 0, __ATOMIC_RELAXED);
}

/* Where guest execution stands, for a signal that interrupts it. The
 * runtime keeps these in the cpu block's host scratch words. */
#define HAO_SCRATCH_IN_GUEST 1  /* host_scratch[1]: 1 while translated code or the interpreter runs */
#define HAO_SCRATCH_HELPER   2  /* host_scratch[2]: guest pc of the instruction the interpreter runs */

typedef struct {
    uint64_t gpr[6];
    uint64_t target;
    uint64_t *stack_args;
    uint8_t xmm[8][16];
    uint64_t swift[4];    /* r12 error, r13 self, r14 async context, rax indirect result */
    uint64_t sig;         /* r10: hsig*, tagged Swift recipe, HAO_CB_FAULT from NX, else 0 */
    uint64_t ret;         /* return address into the native caller */
    uint64_t rbp;         /* the native caller's rbp at entry */
} hao_cb_frame;
#define HAO_CB_FAULT 1
/* r10 of an island entry (swiftmeta.c), whose guest function is a Swift function: swiftcc passes an indirect
 * result's buffer in rax, which hao_callback hands the guest as x8 (a plain C entry's rax is no buffer) */
#define HAO_CB_SWIFTCC 4
/* r10 of a guest witness's signature thunk whose requirement has a Swift call map row (swiftcall.c): the row | 5 */
#define HAO_CB_SWIFTCALL_TAG 5ull

typedef void (*hao_trap_fn)(hao_thread *t, uint64_t arg);

/* bridge_x86_64.S */
void hao_native_call(uint64_t fn, hao_cpu *cpu, uint64_t nstack);
/* The guest's native calls go through hao_native_invoke (below); hao_native_call's own address marks
 * return addresses in it (guest_caller_image, the fault report). */
/* ThreadSanitizer (runtime.c hao_tsan_init): with its runtime loaded, hao's own code runs with
 * synchronization ignored (AnnotateIgnoreSyncBegin), so hao's internal locks give the guest's threads
 * no happens-before edges they would not have natively; every native call the guest makes runs with it
 * observed again. hao_tsan_sync_end is set last. */
extern void (*hao_tsan_sync_begin)(const char *, int), (*hao_tsan_sync_end)(const char *, int);
void hao_tsan_init(void);   /* before any guest code runs */
bool hao_tsan_ignore(struct hao_thread *t, bool on);   /* returns the previous state */
void hao_tsan_native_call(uint64_t fn, hao_cpu *cpu, uint64_t nstack);
void hao_tsan_frames_to(struct hao_thread *t, unsigned n);   /* pop pushed call sites an unwind skipped */
/* unwind.c: the return address of the first native frame, not hao's, that entered t's innermost
 * segment (what a guest frame's lr is natively when hao's is HAO_RETURN_MAGIC), or 0 */
uint64_t hao_seg_native_caller(struct hao_thread *t);
static inline __attribute__((always_inline)) void hao_native_invoke(uint64_t fn, hao_cpu *cpu, uint64_t nstack)
{
    if (__builtin_expect(__atomic_load_n(&hao_tsan_sync_end, __ATOMIC_RELAXED) != NULL, 0)) hao_tsan_native_call(fn, cpu, nstack);
    else hao_native_call(fn, cpu, nstack);
}
void hao_callback_entry(void);
/* Call fn(seg) in a frame whose personality is hao_eh_personality; returns
 * 1 when an exception stopped unwinding there, else 0. */
#define HAO_GUARD_NATIVE 1     /* around one native call or trap of a segment */
#define HAO_GUARD_ENTRY  2     /* around a whole segment */
long hao_eh_guard(void (*fn)(void *), hao_seg *seg, long kind);
/* bridge_x86_64.S: a NATIVE guard (hao_eh_guard's frame and landing pad) around hao_swift_objects_args(t)
 * and the C call fn(x0..x5) of c, the result to x0; 1 when it stopped an exception (runtime.c raw_call) */
long hao_eh_guard_raw(hao_seg *seg, hao_thread *t, hao_cpu *c, uint64_t fn);
uint64_t hao_eh_guard_pad(void);
long hao_raw_syscall(long num, const uint64_t args[9], uint64_t *rdx_out, int *err_out);

/* runtime.c */
hao_thread *hao_current(void);       /* this thread's guest state, created on first use; async-signal-safe */
hao_thread *hao_current_peek(void);  /* the same, or NULL; never allocates */
/* machthread.c: guest thread states by Mach thread port (async-signal-safe) */
void hao_thread_register(hao_thread *t);
void hao_thread_unregister(hao_thread *t);
void hao_thread_registry_fork_child(hao_thread *self);
/* machthread.c: the guest's EXC_BAD_ACCESS exception ports, which the kernel never gets. raise: a fault
 * that is not hao's own goes to them (from on_fault, outside hao's critical sections); true: a handler
 * took it and the faulting context resumes (a handler that changed the guest registers restarts guest
 * execution from the interrupted segment instead, and this does not return). fe: the faulting code's errno. */
bool hao_machexc_raise(int sig, const siginfo_t *si, ucontext_t *uc, int fe);
void hao_machexc_thread_exit(void);
void hao_machexc_fork_child(void);
extern uint64_t hao_threads_live, hao_threads_freed;  /* guest thread states alive / freed at thread exit */
void hao_fork_init(void);              /* register the fork child handler; once, before guest code */
/* hao's own critical sections: every hao mutex that guest execution can
 * reach (jit_lock, thunk_lock, sig_lock, invoke_lock, the signal table) and
 * hao's allocations on guest paths. A guest signal that arrives on a thread
 * inside one is recorded and re-raised when the outermost section ends
 * (signals.c), so a guest handler never runs on top of a hao lock or
 * malloc. They nest; hao_crit_depth is async-signal-safe. */
void hao_crit_enter(void);
void hao_crit_leave(void);
int hao_crit_depth(void);
void hao_run(hao_thread *t, const hao_cpu *outer);   /* outer: the caller's saved guest state */
uint64_t hao_call_guest(hao_thread *t, uint64_t fn, const uint64_t *args, int nargs);
uint64_t hao_trap_address(const char *name, hao_trap_fn fn, uint64_t arg);
bool hao_is_trap(uint64_t pc);
/* metacount.c (HAO_METADATA_COUNT): the Swift metadata entry point PC is (-1: none), and one request's answer */
int hao_metacount_entry(uint64_t pc);
void hao_metacount_note(int entry, uint64_t result);
void hao_metacount_prebuilt(uint64_t metadata);
#define HAO_TRAP_BYTES (65536u * 16)       /* the trap table: HAO_TRAP_BYTES from *hao_trap_base_slot() (0 before it is made) */
uint8_t *const *hao_trap_base_slot(void);
void hao_install_fault_handler(void);
/* trust.c: how far the environment is trusted (hao/aot.h); the switches
 * themselves are read once into hao_opt (hao/opts.h, hao_opts_init). */
int hao_env_tier(void);                   /* HAO_ENV_OPEN / GUARDED / SETUGID */
/* A set-ID process: dyld expands no @ path and takes no relative dependency
 * path, which hao's own loader follows too (so does a __RESTRICT main
 * executable). dyld_process_is_restricted is not this rule: it also holds
 * for every hardened-runtime program, where dyld does expand @rpath. */
bool hao_env_restricted(void);
/* hao_opts_init for the CLI's stage 2: flags is the inherited HAO_FLAGS,
 * argv_flags the letters of hao's own command-line switches, each honoured
 * where the environment switch of the same effect is (trust.c). */
void hao_opts_init_cli(const char *flags, const char *argv_flags);
/* guest_sig.c: code-signature policy for a CLI-form guest, checked on the
 * descriptor the loader then maps (hao_load_main_image); path names the file
 * in diagnostics. 0 = run it; -1 = refused, diagnostic printed. */
int hao_guest_sig_enforce(int fd, const char *path);
/* Explicit untouched-app developer route: no identity or entitlement emulation. */
int hao_guest_sig_enforce_app(int fd, const char *path);
/* A main executable whose verified signature s requires library validation:
 * the switches that add code or trust (HAO_CACHE, HAO_GUEST_ROOT,
 * HAO_IF_DIR, HAO_ASYNC_CONTRACT_LIBRARY, HAO_TRUST_LIST) are cleared, each
 * named on the diagnostics channel. Both front ends call it before the
 * runtime starts (guest_sig.c). */
void hao_guest_switches_for(const hao_codesig *s);
/* hostcpu.c: a program whose signing identifier the user lists in native-cpu is told the machine's
 * real CPU by the hardware queries (hw.*, host_info, uname, NXGetLocalArchInfo); the process's own
 * architecture stays the guest's. Called with the main executable's verified signature. */
void hao_hostcpu_choose(const hao_codesig *s);
const char *hao_env_tier_name(int tier);
/* Fatal diagnostics: stderr, or the console with boot argument hao_crash=1
 * (daemons' stderr usually goes nowhere and AMFI denies their core dumps),
 * and with hao_crash=1 also /private/var/log/hao/console.log (HAO_DIAG_DIR:
 * another directory), which hardware keeps when nothing records the console
 * (runtime.c, "diagnostics channel"). */
#include <stdio.h>
#include "hao/opts.h"
extern FILE *hao_diag_file;
#define HAO_DIAG (hao_diag_file ? hao_diag_file : stderr)
void hao_diag_init(void);                 /* once, at startup (hao_install_fault_handler) */
void hao_diag_write(const char *b, size_t n);   /* async-signal-safe: console and log, whole */
size_t hao_diag_fmt_u64(char *out, uint64_t v, unsigned base);   /* async-signal-safe: v in base 10 or 16 */
void hao_diag_write_fatal(const char *b, size_t n);   /* the same for a fatal report: may also open a log still waiting for its volume */
/* Async-signal-safe fatal line: "hao[PROG:PID]: what" and each of n values in hex, through
 * hao_diag_write, then abort (no stdio, no dladdr, no allocation) */
__attribute__((noreturn)) void hao_fatal_safe(const char *what, const uint64_t *v, int n);
extern size_t hao_diag_log_cap;           /* the log's size limit (bytes) */
/* A multi-line report written with one hao_diag_write (hao_diag_block_end):
 * fprintf into hao_diag_block's FILE (HAO_DIAG if no memory). Not in signal handlers. */
typedef struct { FILE *f; char *buf; size_t len; } hao_diag_blk;
FILE *hao_diag_block(hao_diag_blk *b);
void hao_diag_block_end(hao_diag_blk *b);
void hao_diag_prefix(FILE *f);            /* "hao[prog:pid]: " */
/* A refusal's public record (runtime.c): "hao-refusal v1 kind=KIND process=\"P\" key=\"K\" reason=\"R\"", once per
 * (KIND, KEY) in a process, as a public unified-log error (subsystem com.hao, category refusal) and a line
 * of hao's diagnostics. Async-signal-safe (fixed buffers, atomics); the unified-log record is written by
 * a background thread, so the caller never waits for the logging system.
 * KEY and REASON are names and policy text, never addresses or guest data. */
void hao_refusal_record(const char *kind, const char *key, const char *reason);
void hao_refusal_log_init(void);          /* the process ends next: its records wait (2 s at most) to be logged */
/* Strict canaries (a HAO_TEST_SWITCHES build only, HAO_STRICT=1|/abs/file; runtime.c). A report hao makes and
 * then continues past also counts as a strict failure: after its own line, once per (KIND, KEY, REASON) in a
 * process, the line "hao-strict v1 kind=KIND process=\"P\" key=\"K\" reason=\"R\"" among hao's diagnostics
 * (with a path, also appended to that file with pid= and exe=), and the process then ends with status
 * HAO_STRICT_EXIT through exit() (an atexit handler: a process that ends through _exit or a signal keeps its
 * own status, its lines still count). KIND: swift-value (an uncertified Swift value or call map row, reported
 * and passed as found), unknown-route (the first call of a route inferred from guest code), bridge-check (a
 * mismatch HAO_BRIDGE_CHECK=1 finds). Async-signal-safe (fixed buffers, atomics, open/write). A build without
 * HAO_TEST_SWITCHES has none of it: hao_strict_on() is false and the calls are empty. */
#ifdef HAO_TEST_SWITCHES
#define HAO_STRICT_EXIT 86
#define hao_strict_on() (hao_opt.strict[0] != 0)
void hao_strict_failure(const char *kind, const char *key, const char *reason);
void hao_strict_init(void);               /* once, after the switch snapshot (trust.c opts_init) */
#else
#define hao_strict_on() false
static inline void hao_strict_failure(const char *kind, const char *key, const char *reason) { (void)kind, (void)key, (void)reason; }
static inline void hao_strict_init(void) {}
#endif
/* hao's diagnostic line: HAO_LOG(level, fmt, ...) writes "hao[prog:pid]: "
 * and the message to HAO_DIAG (stderr, or the console and hao_crash's log)
 * in one write, when level <= hao_verbose: 0 always, 1 under -v, 2 under
 * -vv, 3 under -vvv. The arguments are evaluated only then. fmt ends the
 * line itself ("\n"). Not in signal handlers (stdio). */
#define HAO_LOG(level, ...) do { if ((level) <= hao_verbose) hao_log_line(__VA_ARGS__); } while (0)
void hao_log_line(const char *fmt, ...) __attribute__((format(printf, 1, 2)));
/* HAO_DIAG_TIME startup phases (runtime.c): mark the front end's start, print exec/front/diag once the
 * diagnostics channel is up, then one line per phase. No-ops without the switch. */
void hao_phase_mark(void);
void hao_phase_begin(void);
void hao_phase(const char *what);
/* hao's own bookkeeping got no memory (`what` names the table): one
 * diagnostic, then abort, never a table that silently lost an entry. Not in
 * signal handlers. hao_alloc_check: p, or hao_oom(what) when p is NULL. */
__attribute__((noreturn, cold)) void hao_oom(const char *what);
static inline void *hao_alloc_check(void *p, const char *what) { if (!p) hao_oom(what); return p; }
void hao_diag_guest_addr(FILE *f, uint64_t a);   /* " (image+off, file vmaddr V)" when a is guest code */
const char *hao_diag_guest_where(uint64_t a, char *buf, size_t n);   /* the same text in buf ("" otherwise) */
uint64_t hao_resolve_import(hao_image *img, int ordinal, const char *name, bool weak, bool *found);
/* Load the main executable from fd, the open descriptor its launcher has
 * checked (main.c); path only names it, entry is the launcher
 * (HAO_ENTRY_CLI or HAO_ENTRY_EMBEDDED, hao/macho.h). The loader owns fd
 * from here on. hao_main_image is set before its imports bind. */
hao_image *hao_load_main_image(const char *path, int fd, hao_slice *mapped, int entry, char *err, size_t errlen);
/* Load every image's remaining dependencies, then run the initialisation of
 * each image not yet initialised, dependencies first (main.c
 * hao_guest_image_init: TLV, ObjC, Swift, blocks, fnslots, AOT, initializers). */
uint32_t hao_dyld_guest_images(uint32_t wanted, hao_image **match);
bool hao_guest_framework_loaded(const char *path);
bool hao_run_initializers(void);
/* A guest library hao loads for itself (thunks.c), mapped and bound; NULL with err set. */
hao_image *hao_load_guest_library(const char *path, char *err, size_t n);

/* dsc.c: guest images from the arm64e dyld shared cache */
typedef uint64_t (*hao_dsc_binder)(const char *lib, const char *sym, bool *ok);
bool hao_dsc_has(const char *path);
/* The cache image at path can run as guest code next to native libraries:
 * an arm64 dylib with no ObjC, Swift or thread-local metadata whose every
 * pointer and ADRP+ADD into another cache image names an export (dsc.c).
 * false with the reason in why. */
bool hao_dsc_eligible(const char *path, char *why, size_t n);
hao_image *hao_dsc_load(const char *path, hao_mapped_fn mapped, void *ctx, char *err, size_t errlen);
void hao_dsc_bind(hao_image *img, hao_dsc_binder bind);
/* After hao_dsc_bind: every type_info img exports names native_lib's _ZTS
 * of the same type (one type identity for both copies); the count shared. */
int hao_dsc_share_type_names(hao_image *img, hao_dsc_binder bind, const char *native_lib);
/* A guest branch to cache address pc outside every guest image: *native is
 * where execution continues, and *x1 is nonzero when the target is an
 * objc_msgSend stub, which sets x1 to that native selector first. */
bool hao_dsc_redirect(uint64_t pc, uint64_t *native, uint64_t *x1);
/* pc lies where hao_dsc_redirect looks: a guest cache image is loaded and pc is in the cache */
bool hao_dsc_covers(uint64_t pc);
/* Pre-optimised ObjC metadata of cache images (objc.c): the runtime address
 * of the selector buffer that direct relative method lists are offsets
 * from (0 without one); a pointer-sized field anywhere in the cache, decoded
 * from the slide info when no guest image owns (and so rewrote) it; whether
 * `a` lies in the cache but in no guest image; and making [a, a+n) of a
 * guest cache image writable. */
uint64_t hao_dsc_selector_base(void);
/* The arm64e cache's selector strings (slid; span 0 without a cache): a
 * selector built in code that hao could not patch is such a string, which is
 * no native SEL. hao_dsc_sel_map returns the native selector for x1 in the
 * range (counted in hao_dsc_sels_mapped), else x1. */
extern uint64_t hao_dsc_sel_lo, hao_dsc_sel_span, hao_dsc_sels_mapped;
uint64_t hao_dsc_sel_map(uint64_t x1);
const char *hao_dsc_method_encoding(const char *path, const char *cls, bool meta, const char *selector, const char *symbol);
uint64_t hao_dsc_load_ptr(uint64_t a);
bool hao_dsc_foreign(uint64_t a);
void hao_dsc_writable(uint64_t a, uint64_t n);
/* executable room for Swift metadata island entries within rel32 reach of [lo, hi), carved out of the arm64e
 * cache's reservation (dsc.c); NULL if none */
void *hao_dsc_island(uint64_t lo, uint64_t hi, uint64_t size);
/* What hao_dsc_bind wrote to the pointer-sized cache slot at a (a uniqued
 * GOT slot an image's code or Swift metadata reaches); 0 if it rewrote none. */
uint64_t hao_dsc_bound_ptr(uint64_t a);
/* Bind the cache slot at a as hao_dsc_bind binds a GOT slot (named and bound
 * natively, or slid); true if it is bound now (swiftmeta.c: key path patterns). */
bool hao_dsc_bind_slot(uint64_t a);
extern hao_image *hao_main_image;
extern char hao_app_domain_root[1024];
extern int hao_verbose;
extern int hao_use_jit;
enum { HAO_LAZY_INVALID, HAO_LAZY_READY, HAO_LAZY_DEFERRED };
int hao_try_lazy_load(uint64_t state, uint64_t mach_header);
/* Set by host test drivers that load and register an image without running
 * any of its code: hao_run aborts instead of entering the guest. */
extern bool hao_no_guest_code;

/* objc.c: hao_objc_register_image = hao_objc_read_image (selectors,
 * protocols, classes, categories) + hao_objc_run_loads (+load methods). */
void hao_objc_register_image(hao_image *img);
/* The method-table epoch (libhao_identity's hao_identity_method_epoch) message records recheck types
 * against, and how to move it; unset, every record hit looks the method up again (objc.c msg_record) */
void hao_objc_set_method_epoch(const uint64_t *epoch, void (*changed)(void));
void hao_objc_read_image(hao_image *img);
void hao_objc_run_loads(hao_image *img);

/* interpose.c */
void hao_ffi_fork_child(void);
void hao_ffi_require_live_frame(hao_thread *thread, int destination);
const char *hao_not_host_code(uint64_t pc);
bool hao_ffi_native(const char *name, void *implementation, uint64_t *address);
bool hao_interpose_lookup(const char *name, uint64_t *addr);
int hao_interpose_selfcheck(char *why, size_t n);   /* tests: table order and name indexes; 0 = sound */
/* name is an ABI repair of a native C++ function (applies to native binds only) */
bool hao_interpose_abi_repair(const char *name);
void hao_tlv_setup(hao_image *img);

/* Native entry points the register bridge cannot call exactly have plans
 * (hao/bridge.h, src/bridge.c): imports keep their native address, so
 * native callers and function-pointer comparisons are unaffected; the
 * generic native-call path (hao_run) looks the target's plan up and either
 * extends a narrow result or makes a signature-driven call:
 *   'B' bool, 'c'/'C' signed/unsigned char, 's'/'S' signed/unsigned short:
 *       Apple arm64 callers rely on the callee extending such a result to
 *       32 bits; x86_64 defines only al/ax. Extend x0 after the call.
 *   'A': call through hao_call_native_sig with the plan's encoding
 *       (aggregates by value, arm64 stack arguments packed at their natural
 *       size where SysV uses 8-byte slots, ...). */
const char *hao_stackargs_enc(const char *name);                 /* stackargs_gen.inc signature, or NULL */
/* varsniff.c: bind a variadic native function that no interposer table names */
bool hao_varsniff_bind(const char *name, uint64_t native, uint64_t *addr);
bool hao_varsniff_prologue(const uint8_t *code, int *ngp, int *nfp);
bool hao_varsniff_native(uint64_t fn, int *ngp, int *nfp);   /* checks fn is in an image's __TEXT first */
/* the same, also taking a prologue that saves no GPR as *ngp = 6 (six or more fixed: ObjC IMPs, whose
 * encoding gives the count) */
bool hao_varsniff_native_imp(uint64_t fn, int *ngp, int *nfp);
/* the varsniff bridge for a native variadic fn: fmt = index of the format among the ngp fixed arguments
 * (-1: none), fkind = its SDK family ('p', 'C', ...; 0: typed only as a guest-image constant); returns
 * whether the variadic slots were typed */
bool hao_varsniff_call(struct hao_thread *t, uint64_t fn, int ngp, int nfp, char narrow, int fmt, char fkind, char family);
/* the prologue verdict of a native ObjC IMP, kept per IMP (lock-free reads); decode false in a guest
 * signal handler; *fresh when this call decoded a variadic one */
bool hao_varsniff_imp(uint64_t imp, bool decode, int *ngp, int *nfp, bool *fresh);
bool hao_varsniff_imp_note(uint64_t imp, unsigned bit);   /* one-time reports per IMP (bits 0-5) */
void hao_varsniff_fork_child(void);
/* objc.c: the plan for a native variadic IMP (prologue counts g, f) of a method (enc, sel): false when
 * the encoding disagrees (declined); else the fixed GPR count, the format's index and SDK family */
bool hao_objcva_plan(int g, int f, const char *enc, const char *sel, int *ngp, int *fmt, char *fk);
char hao_narrowret_kind_for_name(const char *name);   /* imported symbol (with '_'); 0 if wide */
char hao_narrowret_kind_for_enc(const char *enc);     /* ObjC/block type encoding's return type */
/* x0 as an Apple arm64 callee leaves it: extended to 32 bits, upper half zero */
static inline uint64_t hao_narrowret_extend(uint64_t v, char kind)
{
    switch (kind) {
    case 'B': case 'C': return (uint8_t)v;
    case 'c': return (uint32_t)(int32_t)(int8_t)v;
    case 's': return (uint32_t)(int32_t)(int16_t)v;
    case 'S': return (uint16_t)v;
    default: return v;
    }
}

/* unwind.c: exceptions and longjmp across native frames */
void hao_eh_landed(hao_thread *t);
void hao_eh_resume_native(hao_thread *t);
void hao_eh_trap_resume(hao_thread *t, uint64_t arg);
void hao_eh_forget(hao_thread *t, int above_depth);
/* backtrace(3) for this thread: native frames and each segment's guest frames, innermost first,
 * without hao's own frames; from_fp: start the innermost guest walk at that guest frame record */
int hao_guest_backtrace(hao_thread *t, uint64_t *out, int max, uint64_t from_fp);
void hao_longjmp_segment(hao_thread *t, int depth);   /* noreturn: re-enter segment `depth` */
/* on_fault: a libunwind personality call to a non-canonical address (the x86_64 libdispatch callout CIE)
 * returns _URC_FATAL_PHASE1_ERROR, as the arm64e noexcept personality does; init before on_fault is installed */
void hao_eh_fault_init(void);
bool hao_eh_fault(ucontext_t *uc);
/* rip is the instruction after a `callq *%rax` in libunwind's __TEXT: where hao_eh_fault leaves a context */
bool hao_eh_fault_target(uint64_t rip);
extern uint64_t hao_eh_badpers_hits;

/* syscall.c */
void hao_guest_svc(hao_thread *t);

/* signals.c */
void hao_signals_init(void);
void hao_guest_brk(void);  /* x86 INT3 followed by RET; signals.c recognizes both saved PCs */
int hao_signal_raw_sigaction(int sig, const void *nsa, void *osa);   /* a guest svc sigaction(2) */
void hao_signals_stats(void);
void hao_signals_fork_child(void);   /* the disposition lock */
void hao_vafmt_fork_child(void);     /* vafmt.c: constant formats being made */
bool hao_signal_forward(int sig, siginfo_t *info, void *uc);
/* on_fault gives up on a fault: SIG_DFL, the signal and SIGILL/SIGTRAP unblocked (also in the
 * context the kernel restores), a sent signal raised again: the default action is certain */
void hao_signal_giveup(int sig, const siginfo_t *info, ucontext_t *uc);
/* the kernel's sigaction, past libhao_identity's interposers (hao's own dispositions) */
int hao_sys_sigaction(int sig, const struct sigaction *act, struct sigaction *oact);
void hao_signals_hook(void);           /* native sigaction of SIGSEGV/SIGBUS -> the shadow; after on_fault is installed */
/* after on_fault is installed: a kernel disposition that wraps it (a sanitizer runtime) makes resumes return through the kernel */
void hao_signals_check_delivery(void (*entry)(int, siginfo_t *, void *));
extern uint64_t hao_sig_native_installs;   /* native installs of SIGSEGV/SIGBUS kept in the shadow */
/* bridge_x86_64.S: fn(sig, info, uctx); bit mask of callee-saved registers it changed (1 rbx, 4 r12, ...) */
int hao_sig_call_native(uint64_t fn, int sig, siginfo_t *info, void *uctx);
void hao_signal_redeliver(hao_thread *t, uint32_t pending);
void hao_signals_block_async(void);    /* on hao's own threads: no asynchronous signal is delivered there */
/* Leave on_fault without __sigreturn and without any system call: restore every register ctx's mcontext holds
 * and jump to its rip (never returns; the mask is already the ucontext's), or return when it must go back
 * through the kernel (switch off, Rosetta, alternate stack, a state or rip outside what it resumes).
 * path: what on_fault did, for the counts. */
enum { HAO_RESUME_NX, HAO_RESUME_TRAP, HAO_RESUME_COMMPAGE, HAO_RESUME_STALE, HAO_RESUME_GIVEUP, HAO_RESUME_EHPERS, HAO_RESUME_PROBE, HAO_RESUME_EXCPORT, HAO_RESUME_NPATHS };
void hao_sig_resume(void *ctx, int path);
/* bridge_x86_64.S: *out = the 8 bytes at a, or false when the read faults (on_fault resumes at the fail
 * label). Only where hao_probe_safe(t) holds. */
bool hao_probe_read8(uint64_t a, uint64_t *out);
extern char hao_probe_read8_load[], hao_probe_read8_fail[];
/* t may take a fault in hao_probe_read8: not inside a signal handler hao runs (tramp, hao_signal_forward)
 * and SIGSEGV/SIGBUS not blocked, as far as libhao_identity's mask interposers tell */
bool hao_probe_safe(const hao_thread *t);
/* a may be read by hao_probe_read8: not in the main thread's stack reservation below its stack, where
 * xnu turns a protection fault into SIGSEGV with SIG_DFL forced (handle_ux_exception) */
bool hao_probe_addr_ok(uint64_t a);
/* a lies in [user_stack - MAXSSIZ, user_stack): the main thread's stack and its guard reservation (known bounds only) */
bool hao_in_main_stack_window(uint64_t a);
bool hao_main_stack_live(uint64_t a, uint64_t n);   /* signals.c: in the calling main thread's live frames */
/* Nonempty, nonoverflowing word spans: aligned, or one unaligned word wholly
 * within one page. Same guarded reader and VM-generation-aware unreadable-page
 * cache as block argument scans; both unaligned endpoints check stack guards. */
bool hao_probe_read_words(const hao_thread *t, uint64_t a, uint64_t *out, unsigned n);
/* The N bytes at A, or false when any is unreadable: what mach_vm_read_overwrite answers, through
 * hao_probe_read_words (no system call) where the calling thread may take the fault, else through
 * Mach. For readers on per-call paths (metadata checks at native calls), which a Mach message per
 * read made cost microseconds. */
bool hao_read_guarded(uint64_t a, void *out, size_t n);
extern uint64_t hao_probe_faults;     /* hao_probe_read8 reads that faulted */
/* libhao_identity's count of calls that can map memory or make it readable (src/blocks.c read_words), or NULL */
extern const uint64_t *hao_vm_gen;
/* a fetch fault at addr whose context stands at _sigtramp's entry (another signal's frame came first) */
bool hao_sig_stale(const ucontext_t *uc, uint64_t addr);
/* a data fault at addr whose context stands at _sigtramp's entry and whose interrupted context stands at pc */
bool hao_sig_stale_at(const ucontext_t *uc, uint64_t addr, uint64_t pc);
/* a SIGSEGV/SIGBUS that was sent (kill, pthread_kill), not raised by a fault */
bool hao_sig_sent(const siginfo_t *si, const ucontext_t *uc);
void hao_sig_resume_print(FILE *f);    /* the "hao: signal returns:" line (--stats, hao_nx_stats) */
size_t hao_sig_resume_line(char *b, size_t cap);   /* the same line into b (async-signal-safe); 0: none */
/* SIG's default action now, from inside a handler: SIG_DFL, SIG unblocked, raised; never returns */
__attribute__((noreturn)) void hao_signal_die(int sig);
/* the shadow handler of SIGSEGV/SIGBUS (what hao_signal_forward would call), else 0 */
uint64_t hao_signal_shadow_handler(int sig);
/* The last action hao's signal handlers (on_fault, tramp) took on this thread, kept for the failed-__sigreturn
 * report (runtime.c on_abort). uctx/tok: the delivery's ucontext and sigreturn token (tok 0: not known). */
enum { HAO_ACT_NX = 1, HAO_ACT_NX_TRAP, HAO_ACT_COMMPAGE, HAO_ACT_FORWARD, HAO_ACT_GIVEUP, HAO_ACT_TRAMP, HAO_ACT_STALE, HAO_ACT_EHPERS, HAO_ACT_PROBE };
void hao_fault_act_note(int kind, int sig, uint64_t a, uint64_t b, const void *uctx, uint64_t tok);
/* bridge_x86_64.S: the kernel's handlers for on_fault and on_abort, fn(sig, info, uctx), which call
 * hao_on_fault/hao_on_abort(sig, info, uctx, r12): r12 is the sigreturn token _sigtramp keeps there */
void hao_fault_entry(int sig, siginfo_t *info, void *uctx);
void hao_abort_entry(int sig, siginfo_t *info, void *uctx);

/* jit.c */
int hao_jit_run_block(hao_thread *t);   /* returns exit reason */
hao_cpu *hao_jit_leaf_run(hao_thread *th, uint64_t pc, const uint64_t args[6]);   /* jit.c: NULL = not run */
bool hao_leaf_ok(uint64_t pc);
void hao_swift_objects_leaf_result(hao_thread *t, uint64_t target, uint64_t x[4]);   /* swiftobjects.c */          /* leaf.c: guest code at PC is a leaf hao_jit_leaf_run may run */
int hao_native_from_code(hao_cpu *c);   /* runtime.c, for the probe stub (jit.c): 0 = the native call was made */
int hao_native_fused(hao_cpu *c);       /* runtime.c, for the fused import-call stub (jit.c): 0 made, 1 leave, 2 not a known native target, 3 made, elsewhere */
void *hao_jit_translate(uint64_t pc);   /* host tests: translate, do not run; NULL: interpreted */
/* The guest instruction a host pc inside translated code belongs to:
 * false if host_pc is not in a translated block. *flags_in_host: the guest
 * NZCV lives in host RFLAGS there, not in cpu.flags. */
bool hao_jit_locate(uint64_t host_pc, uint64_t *guest_pc, bool *flags_in_host);
/* The same, and where each guest register x0..x30, SP (31) is held besides
 * hao_cpu.x there: xhost[k] is the x86 register number (jit.c's register
 * cache keeps some in r9-r11 and r13-r15) or -1; registers that share one
 * hold the same value. A changed register must be written to both before
 * the code resumes. *at_start: nothing of the guest instruction has run
 * yet, so it can be restarted from the dispatcher instead. xhost is all -1
 * when false. */
bool hao_jit_locate_regs(uint64_t host_pc, uint64_t *guest_pc, bool *flags_in_host, int8_t xhost[32], bool *at_start);
bool hao_aot_mapped_address(uint64_t addr);   /* mapped AOT text or its metadata (jit.c) */
bool hao_aot_mapped_text(uint64_t addr);      /* mapped AOT text: translated code outside the arena */
bool hao_jit_init(void);      /* false: no executable memory (interpreter, no thunks) */
bool hao_have_thunks(void);
/* Fixed cache-relative data pool, RW/non-executable, owned for the process lifetime. */
#define HAO_ASYNC_RECORD_SLOTS 8192u
#define HAO_ASYNC_RECORD_SIZE 16u
void *hao_jit_async_records(void);
bool hao_thunk_range(uint64_t *lo, uint64_t *hi); /* entire reserved plain-thunk area */
void hao_jit_stats(void);
/* `hao --aot [--cache DIR] [--cpu=SPEC] FILE`: write FILE's AOT cache into cache_dir (absolute), or with
 * NULL into the directory this process writes to, translated for at most the CPU features cpu
 * (hao/cpufeat.h; hao_cpu_profile_parse); 0 or -1 (reported) */
int hao_aot_generate_file_format(const char *path, bool verbose, const char *cache_dir, uint64_t cpu, bool mapped);
int hao_aot_generate_file(const char *path, bool verbose, const char *cache_dir, uint64_t cpu);
int hao_aot_check_file(const char *path, const char *cache_dir, bool print, uint64_t cpu);
bool hao_aot_write_dir(char *out, size_t n);   /* the directory `hao --aot` with no --cache writes to; false: none */
bool hao_aot_generation(uint8_t out[16]);
uint64_t hao_thunk_for(uint64_t guest);
uint64_t hao_swift_thunk_for(uint64_t guest);   /* passed to a native Swift function: entry marked HAO_CB_SWIFTCC */
uint64_t hao_thunk_target(uint64_t thunk);
bool hao_in_code_cache(uint64_t a);
void hao_jit_alias(uint64_t entry, uint64_t guest);
uint64_t hao_sig_thunk(uint64_t guest, void *sig);   /* sig: an hsig* (abi.c); 0 if none can be made */
uint64_t hao_sig_thunk_target(uint64_t thunk);
void hao_jit_fork_child(void);         /* fork child: re-initialise the module's mutexes */
/* W^X (jit.c): hao's executable memory (code cache, Swift islands) is read/execute only. hao_wx_region
 * makes MAP_JIT memory mapped read/write (not executable) such a region; a write maps the bytes it
 * changes read/write elsewhere for its duration: hao_wx_begin (NULL: frozen, a fork child on an Intel
 * Mac) .. hao_wx_end, in a hao critical section, no write inside another. */
typedef struct { uintptr_t x, map, len; } hao_wx_win;
bool hao_wx_region(void *x, size_t size);
bool hao_wx_covers(uint64_t a, uint64_t n);
/* interpose.c: a guest call that would change the mapping (map: map over, unmap) or the protection
 * (prot) of [a, a+n) where it overlaps hao's executable memory, the thunks' table or (map, or prot with
 * write or execute) an image's sealed constant data: refused (EACCES / KERN_PROTECTION_FAILURE) */
bool hao_guest_vm_guarded(uint64_t a, uint64_t n, int prot, bool map);
void *hao_wx_begin(void *x, size_t n, hao_wx_win *win);
void hao_wx_end(hao_wx_win *win, size_t written);
bool hao_wx_write(void *x, const void *src, size_t n);
/* A fork child that could not take its executable memory again (an Intel Mac): nothing written before
 * the fork runs; guest code is interpreted. hao_wx_stub_follow runs an entry stub there (the fault handler) */
bool hao_wx_frozen(void);
bool hao_wx_stub_follow(uint64_t pc, uint64_t *r10, uint64_t *r11, bool *xor10);
/* blocks.c */
void hao_thunk_native_args(hao_thread *t);
void hao_thunk_native_blocks(hao_thread *t);
void hao_thunk_native_code_slots(hao_thread *t, unsigned slots);   /* typed slots (hao_sig_msgsend_facts) */
void hao_blocks_register_image(hao_image *img);
bool hao_blocks_heal(uint64_t a0, uint64_t target);
void hao_blocks_stats(void);
void hao_blocks_fork_child(void);
void hao_dsc_fork_child(void);
/* gss.c: GSS-API calls and data with x86_64 pack(2) layouts (gss_gen.inc) */
bool hao_gss_interpose(const char *name, uint64_t *addr);
void hao_gss_fork_child(void);
void hao_objc_fork_child(void);      /* objc.c: the deferred-category lock, type strings being made */
/* objc.c: categories deferred to Swift-runtime realization, attached since, classes realized so */
void hao_objc_late_stats(uint64_t *deferred, uint64_t *attached, uint64_t *classes);
/* swiftcc.c: x86_64 swifttailcc argument area (callee pop) of a guest async
 * function from its own code, or -1 when it cannot be analysed */
int64_t hao_swift_async_arg_area(uint64_t fn, const char **why);
/* Whether hao gave TYPE's native metadata the arm64 layout and verified it
 * (swift.c: Swift.Float16's 2-byte POD witnesses). */
bool hao_swift_relaid_type(const void *type);
/* its x86_64 stack-slot count (-1: not analysable), whether the arm64 pop at
 * an exit set it, and the instruction that did (offline checks) */
int hao_swift_async_slots(uint64_t fn, int *from_pop, uint64_t *at);
/* Narrow results of native Swift async functions reach the guest as an
 * argument of its continuation: kinds 'b' Bool, 'h'/'H' Int8/UInt8,
 * 't'/'T' Int16/UInt16 (the kind of the native entry's plan). */
char hao_swift_async_result_kind(const char *sym);           /* "_$s...": 0 if not async or wide */
char hao_swift_async_kind_for_demangled(const char *d);
void hao_swift_async_note_call(uint64_t ctx, char kind);     /* guest calls such a function, x22 = its context */
uint64_t hao_swift_async_extend_result(uint64_t target, uint64_t x0);   /* native resumes guest `target` */
void hao_swiftcc_fork_child(void);
/* Native generic results (swiftcc.c): a native method or getter whose result is
 * G?, G a generic parameter of Self's type, gets the outer nils it makes in
 * guest storage in the guest's encoding. bind: at binding (true: the plan
 * gets HAO_PLAN_GENRESULT); call: at each guest call, 0 or the address to
 * convert with *type after a synchronous call returns (an async call is
 * converted when its callee resumes the guest); result: that conversion. */
bool hao_swift_genres_bind(uint64_t native, const char *sym, bool is_async);
bool hao_swift_genres_demangled(const char *d, char *context, size_t n, int *param, bool *throwing);
/* a protocol requirement's dispatch thunk whose result is A.Assoc? (Self's associated type): its protocol, Assoc */
bool hao_swift_genres_thunk_demangled(const char *d, char *proto, size_t n, char *assoc, size_t an, bool *throwing);
/* One synchronous call's conversions (swiftcc.c genres): the result's type and address; a tuple's element
 * addresses and the formal arguments lent as converted copies in MORE (heap, NULL none: kept off the
 * native stack, which every guest->native->guest level repeats). */
typedef struct { const void *type; uint64_t result; void *more; } hao_genres_call;
bool hao_swift_genres_free_demangled(const char *d, unsigned *ngen, unsigned *nformal, unsigned *nres, uint8_t *params);
/* A native generic function's call shape from its demangled entity (swiftcc.c gencall): the argument
 * registers its formal parameters take (x0.. after NRES indirect tuple results), the formal arguments to lend
 * as native-encoded copies (register, generic parameter, how: GENRES_* order, 0 plain, 2 Optional, 3 inout),
 * the generic result's element(s), and whether self may take registers between the formal arguments and the
 * generic parameters' metadata (an instance method). False when any part's registers are not certain. */
typedef struct {
    uint8_t ngen, nres, ngpr, nlend, has_self, throwing;
    uint8_t result;                                       /* 0 none, 1 one in x8 (res[0]), 2 NRES in x0..,
                                                             3 an associated type of the context's first parameter
                                                             (assoc, assoc_opt) in x8 */
    /* generic parameters: GC_OWN | index for the function's own, else the context's index (a method of a generic
     * type or a protocol extension, ctx_generic); flattened at binding to the call's metadata order */
    struct { uint8_t reg, letter, how; } lend[8];
    uint8_t res[8], res_how[8];                           /* each result element: generic parameter, how */
    uint8_t nmeta;                                        /* formal metatype parameters A.Type: */
    struct { uint8_t reg, letter; } meta[4];              /* each must hold A's metadata */
    uint8_t ctx_generic, nown, fnvalue, assoc_opt;
    char assoc[32];
} hao_gencall_shape;
#define HAO_GC_OWN 0x80
bool hao_swift_gencall_demangled(const char *d, hao_gencall_shape *s);
/* Whether constraints preserve the opaque generic metadata/witness model. */
bool hao_swift_gencall_opaque_requirements(const char *d);
/* A guest call of swift_dynamicCast(dest, src, srcType, targetType, flags) (swiftvalue.c): before, the source is
 * lent native-encoded (a copy in x1); after, a successful cast's destination gets the guest's encoding. NATIVE
 * the call's address: false when it is not swift_dynamicCast. */
typedef struct { void *copy; uint64_t dest; const void *target; } hao_dyncast_call;
bool hao_swift_dyncast_before(hao_cpu *c, uint64_t native, hao_dyncast_call *k);
void hao_swift_dyncast_after(hao_cpu *c, hao_dyncast_call *k);
bool hao_swift_genres_call(hao_cpu *c, uint64_t native, hao_genres_call *call);
void hao_swift_genres_result(hao_cpu *c, hao_genres_call *call);
/* Native View modifiers (swiftcc.c): a native protocol extension method of
 * SwiftUI.View lends self (x20) to native witnesses with Self's nils in the
 * native encoding. bind: at binding (true: the plan gets HAO_PLAN_VIEWSELF);
 * call: at each guest call, NULL or a converted copy of self to pass in x20
 * for the call (then freed). */
bool hao_swift_viewself_bind(uint64_t native, const char *sym);
/* The Swift call map (swiftcall.c): bind, at binding, the row of the native
 * function at NATIVE (its symbol, or the implementation of a dispatch thunk's
 * or method descriptor's row), NULL none; before and after, around each
 * guest call of it, its arguments to the native encoding and its results to
 * the guest's. symbol_at: the row's symbol for NATIVE (audit records). */
struct hao_swiftcall;
const struct hao_swiftcall *hao_swiftcall_bind(uint64_t native);
void hao_swiftcall_before(hao_cpu *c, const struct hao_swiftcall *s, uint64_t native);
void hao_swiftcall_after(hao_cpu *c, const struct hao_swiftcall *s, uint64_t native);
const char *hao_swiftcall_symbol_at(uint64_t native);
/* The callback direction: the row of a protocol requirement (its descriptor
 * at REQ) for native calls of a guest witness, and around such a call its
 * arguments to the guest's encoding (RESULTS false) and its results to the
 * native one. */
const struct hao_swiftcall *hao_swiftcall_requirement(uint64_t req);
/* For the Swift value audit: the native descriptor the guest function at GUEST implements (swiftmeta.c: a
 * requirement's, or with *OVERRIDE the overridden method's), 0 none; the guest image's own symbol at
 * exactly PC (runtime.c), NULL none. */
uint64_t hao_swiftmeta_callee_descriptor(uint64_t guest, bool *override);
const char *hao_guest_symbol_at(uint64_t pc);
void hao_swiftcall_callback(hao_cpu *c, hao_cb_frame *f, const struct hao_swiftcall *s, bool results);
void hao_swiftcall_fork_child(void);
void *hao_swift_viewself_call(const hao_cpu *c, uint64_t native);
/* Packed stack arguments of a native Swift function without a layout record
 * (swiftcc.c; plan kind HAO_KIND_SITEPACK): the layout the guest call site
 * returning to c->x[30] stored for its call of native, as hao_ifunit_stackpack
 * gives one (at most HAO_SITEPACK_MAX entries, offsets past 255), or 0 when the
 * word copy is right or unproven. */
#define HAO_SITEPACK_MAX 64
int hao_swift_sitepack(const hao_cpu *c, uint64_t native, uint16_t *off, uint8_t *width);
uint64_t hao_swift_float16_description(const char *name, void *constructor);
void *hao_swift_float16_array(void);
void hao_swift_note_dispatch_thunk(const char *gname, uint64_t native);
int hao_swift_callee_stack_slots(uint64_t native);   /* SysV stack arguments past x6, x7 its code reads; -1 not shown */
/* interpose.c: a page the guest mapped or made executable itself (POSIX
 * or Mach VM calls): arm64 code generated at run time, which hao does not run */
bool hao_guest_exec_mapped(uint64_t a);
void hao_guest_vm_note(uint64_t a, uint64_t n, bool exec);   /* the guest mapped [a, a+n): executable or not */
void hao_interpose_fork_child(void);
static inline bool hao_swift_async_kind(char k) { return k == 'b' || k == 'h' || k == 'H' || k == 't' || k == 'T'; }
/* fnslots.c */
void hao_fnslots_image(hao_image *img);
void hao_fnslots_stats(void);
/* taken[k] = 1 for each fn[k] (sorted, distinct) whose address the image's code materializes */
void hao_fnslots_address_taken(hao_image *img, const uint64_t *fn, size_t nfn, uint8_t *taken);
/* swiftmeta.c: relative pointers in Swift metadata to guest functions ->
 * thunks in islands within rel32 range of the image */
/* a layout string a guest metadata instantiation function hands to swift_cvw_instantiateLayoutString: its
 * enum-tag and resilient-accessor functions get island entries (once per string) */
void hao_swiftmeta_layout_template(uint64_t ls);
void hao_swiftmeta_image(hao_image *img);
/* The ObjC class stub a non-generic Swift class descriptor in a guest image names
 * (TargetObjCResilientClassStubInfo: a class with resilient ancestry), else 0. */
uint64_t hao_swift_class_stub(uint64_t descriptor);
void hao_swiftmeta_stats(void);
/* The relative indirect(able) references of an image's Swift metadata whose
 * slot lies outside the image, by kind (hao_swiftmeta_slots, swiftmeta.c). */
enum {
    HAO_SK_TYPEREF_CTX, HAO_SK_TYPEREF_CONF, HAO_SK_TYPEREF_ASSOC, HAO_SK_TYPEREF_OBJCPROTO,
    HAO_SK_TYPE_RECORD, HAO_SK_PROTO_RECORD, HAO_SK_PARENT,
    HAO_SK_REQ_PROTO, HAO_SK_REQ_OBJCPROTO, HAO_SK_REQ_CONF,
    HAO_SK_CONF_PROTO, HAO_SK_CONF_TYPEREF, HAO_SK_CONF_OBJCCLASS, HAO_SK_CONF_RETRO, HAO_SK_CONF_WITNESS,
    HAO_SK_CONF_GLOBALACTOR, HAO_SK_SUPERCLASS, HAO_SK_OVERRIDE_CLASS, HAO_SK_OVERRIDE_METHOD,
    HAO_SK_DEFOVER_REPL, HAO_SK_DEFOVER_ORIG, HAO_SK_PATTERN_VWT, HAO_SK_SHAPE_VWT,
    HAO_SK_REPLACE_KEY, HAO_SK_REPLACE2_ORIG, HAO_SK_N
};
typedef void (*hao_swift_slot_fn)(void *ctx, int kind, uint64_t field, uint64_t slot);
size_t hao_swiftmeta_slots(hao_image *img, hao_swift_slot_fn fn, void *ctx);
const char *hao_swiftmeta_slot_kind(int kind);
bool hao_swiftmeta_is_island(uint64_t a);
uint64_t hao_swiftmeta_island_target(uint64_t entry);   /* guest function of an island entry, else 0 */
bool hao_swiftmeta_interpose(const char *name, uint64_t *addr);   /* swift_continuation_init, swift_task_create, ... */
void hao_swiftmeta_resume_parent(uint64_t ctx);
void hao_async_contract_prepare(hao_cpu *, uint64_t target, const char *symbol);
void hao_async_contract_fork_child(void);
void hao_swiftmeta_async_args(hao_cpu *c);   /* async function records in x0-x7 for a native Swift function (HAO_PLAN_ASYNCARG) */
bool hao_swift_async_param(const char *sym);   /* a Swift function with a parameter of async function type (swiftcc.c) */
/* "_$s...": a type metadata accessor or a value witness, whose signature the metadata ABI fixes, or a `dynamic`
 * function prologue's runtime call (swiftcc.c) */
bool hao_swift_fixed_abi(const char *sym);
bool hao_swift_runtime_raw(const char *sym);   /* swiftcc.c: see hao_plan.raw */
bool hao_swift_async_param_demangled(const char *d);
/* NSTextAlignment (arm64 Center 1 Right 2, x86_64 the reverse) in a native Swift function's signature:
 * bits 0-7 argument registers x0-x7, HAO_SWIFT_ENUM_RESULT the result (swiftcc.c) */
#define HAO_SWIFT_ENUM_RESULT 0x100
#define HAO_SWIFT_ENUM_PENDING 0x8000   /* decided again at the first call (an Objective-C class not yet registered) */
uint16_t hao_swift_textalign(const char *sym, bool final);
uint16_t hao_swift_textalign_demangled(const char *d, bool final);
uint64_t hao_swift_textalign_value(uint64_t v);   /* the other architecture's value (an involution) */
void hao_swiftmeta_fork_child(void);   /* an AsyncContext handed to native code: thunk its ResumeParent */
/* callbacks.c */
bool hao_callbacks_interpose(const char *name, uint64_t *addr);
/* libm.c: <fenv.h> with the arm64 values; long double functions bound to their double twins */
bool hao_libm_interpose(const char *name, uint64_t *addr);
void hao_callbacks_stats(void);
/* abi.c */
bool hao_sig_simple(const char *enc);
/* Stable parsed identity by encoding content (or NULL), never descriptor address. */
const void *hao_sig_identity(const char *enc);
/* every argument of enc an integer, pointer, float or double and the result one too (or void): their
 * GPR and FP counts (self and _cmd included); false otherwise */
bool hao_sig_scalar_args(const char *enc, int *ngp, int *nfp);
bool hao_call_native_sig(hao_cpu *c, uint64_t fn, const char *enc);
/* enc's interned parse (opaque) and the interned copy of enc, both kept for the process; NULL for NULL */
const void *hao_sig_interned(const char *enc, const char **copy);
/* hao_call_native_sig with the parse in hand */
bool hao_call_native_parsed(hao_cpu *c, uint64_t fn, const void *sig, const char *enc);
/* an ObjC method encoding's parse, for objc_msgSend to a native IMP: *simple when the register bridge is
 * exact (hao_sig_simple); *codeslots: the arm64 argument slots holding code ('^?' function pointers, '@?'
 * blocks, such fields of by-value aggregates; hao/bridge.h argmask bits), *fnret: a '^?' result,
 * *memret: x86_64 returns the result through a hidden pointer (the _stret ABI) */
void hao_sig_msgsend_facts(const void *sig, bool *simple, unsigned *codeslots, bool *fnret, bool *memret);
uint64_t hao_guest_entry_for_exact_sig(uint64_t guest, const char *enc);
uint64_t hao_guest_entry_for_sig(uint64_t guest, const char *enc);
/* Explicit API callback contract: only supported unambiguous simple void
 * signatures receive a typed entry; everything else keeps a plain thunk. */
uint64_t hao_guest_entry_for_void_sig(uint64_t guest, const char *enc);
void hao_abi_fork_child(void);
void *hao_guest_sig(uint64_t guest);   /* signature noted for a guest function that has no signature thunk */
/* native entry point (plain or signature thunk, Swift metadata island entry) -> guest function, else 0 */
static inline uint64_t hao_guest_of_entry(uint64_t a)
{
    uint64_t g = hao_thunk_target(a);
    if (!g) g = hao_sig_thunk_target(a);
    return g ? g : hao_swiftmeta_island_target(a);
}
bool hao_aot_load(hao_image *im);
/* AOT use records (HAO_AOT_USE, aot_use.c): set up once before the first image is initialised; one record per image */
void hao_aot_use_init(void);
void hao_aot_use_image(hao_image *im);
/* phys_footprint and its limit (launchd's jetsam limit), bytes; false: no limit or unreadable (jit.c) */
bool hao_footprint_limit(uint64_t *footprint, uint64_t *limit);

/* Closure fields discovered from Swift allocation metadata. */
void hao_swift_object_prepare(uint64_t object);
void hao_objc_prepare_generic_class(uint64_t metadata);
void hao_swift_objects_args(hao_thread *t);
/* a value of struct or tuple TYPE guest code made, lent to native Swift code: its closure fields get Swift entries */
void hao_swift_value_closures(uint64_t type, uint64_t value);
/* swiftcc.c: the Body a guest body witness returned in native memory (A: its x0-x5): its closures get Swift entries */
void hao_swift_body_result(uint64_t target, const uint64_t *a, uint64_t value);
void hao_swift_objects_result(hao_thread *t, uint64_t target, uint64_t indirect);
bool hao_swift_objects_interpose(const char *name, uint64_t *addr);
/* valist_builder.c: Swift's __VaListBuilder with the arm64 semantics guest code inlines */
bool hao_valist_builder_interpose(const char *name, uint64_t *addr);
extern uint64_t hao_vb_metadata_calls, hao_vb_va_lists, hao_vb_deallocs, hao_vb_destroyed;
void hao_swift_objects_fork_child(void);
void hao_leaf_fork_child(void);
void hao_metacount_fork_child(void);
struct hao_image;
void hao_swmd_graph_start(const struct hao_image *main_image);
/* The guest's swift_getForeignTypeMetadata(request, CANDIDATE) answered ANSWER
 * in STATE (src/swmd_ready.h). */
void hao_swmd_foreign_note(uintptr_t candidate, uintptr_t answer, uintptr_t state);
/* One line on what guest-record first requests decided so far (printed at
 * exit under HAO_VERBOSE and with each HAO_METADATA_COUNT report); false when
 * the process has none (no version 3 provider, or nothing deferred). */
bool hao_swmd_first_requests(char *line, size_t size);
void hao_swift_objects_stats(void);

#endif
