/*
 * hao — the typed guest/native boundary (docs/architecture.md).
 *
 * Every native entry point that guest code calls gets one plan, decided when
 * the import binds (hao_bridge_bind, from runtime.c native_sym) or, for an
 * address the guest obtained some other way (dlsym, a native function
 * pointer in native data), on its first call (dladdr names it). A plan has
 * exactly one class:
 *
 *   EXACT    the register bridge is proven correct for this signature
 *            (an interface unit says so): direct call.
 *   TYPED    a runtime signature or a generated thunk pair exists: a
 *            narrow result to extend, an aggregate signature for abi.c,
 *            a Swift async narrow result, a native block's signature.
 *   REFUSED  an object whose layout differs between the architectures would
 *            cross and the exporter cannot become guest code, or a required
 *            generated adapter is unavailable: diagnostic trap.
 *   UNKNOWN  no authoritative type: the raw bridge with the full argument
 *            scan (x0-x7 and 8 stack slots), counted per symbol
 *            (hao_bridge_stats) and named on its first call by
 *            HAO_BRIDGE_CHECK=1.
 *
 * A bare address that names a function hao interposes (printf, setjmp,
 * ...: the import would have bound to a trap) gets a plan that redirects
 * the call to that trap, so a function pointer from dlsym behaves as the
 * import does.
 *
 * Plans come from two sources, merged at bind time:
 *   - interface units: one file per native library, keyed by the x86_64
 *     library's LC_UUID (/usr/lib/hao/if/<uuid>, or an absolute HAO_IF_DIR),
 *     trusted like AOT caches (src/aot_policy.c) and validated by
 *     hao_ifunit_check; a library whose UUID has no unit stays UNKNOWN;
 *   - the tables compiled into libhao (stackargs_gen, sigdb_gen with
 *     aggspi_gen, narrowret_gen; Swift async narrow results by demangling;
 *     Swift type metadata accessors and value witnesses by demangling, EXACT;
 *     native block signatures seen at run time). Interposers (variadics,
 *     varsniff, setjmp, ...) bind the import to a trap and are counted as
 *     TYPED binds; they never reach the plan table.
 *
 * Plans are keyed by code identity: the defining x86_64 image and the
 * function's offset from its mach header (the plan table by native address).
 * Names are labels. A unit's records resolve to addresses when the unit is
 * loaded (the unit is keyed by its library's LC_UUID, so a name resolves to
 * exactly one function there: one walk of the library's export trie), and the
 * trap table's and compiled-in tables' names resolve through every loaded
 * image's trie (re-exports through dyld). A function reached under any name
 * (a renamed re-export such as CoreGraphics' _CGSX -> SkyLight's _SLSX, an
 * alias at the same address, a dlsym'd or stub-slot address) gets the records
 * of every name its address has: the import's own name first, then the
 * others; two names typed differently is REFUSED. A function an interposer
 * answers under one name is answered by its trap under every name
 * (hao_bridge_trap_at). A unit record under a name the library does not
 * export at an address is found by that name only.
 *
 * The argument mask (argmask) says which argument slots may carry guest code
 * (a function pointer, a block, a byref, void *, id): bits 0-7 are x0-x7,
 * bits 8-15 the first 8 stack argument slots. Only a plan with
 * HAO_PLAN_MASKED has an authoritative mask; every other plan gets the full
 * scan, as before typed plans existed.
 *
 * Generated thunk pairs (src/thunks.c; the generator is not part of this repository): a TYPED plan
 * with thunk_guest set is called through its pair instead of the register
 * bridge. hao_run continues at thunk_guest (an arm64e function with the
 * callee's own prototype, lowered by clang for AAPCS64) with the guest's
 * registers, stack and lr unchanged and x18 = &tp (Apple arm64 reserves x18:
 * no compiled code allocates it). The guest half stores its arguments into an
 * array of 8-byte slots (aggregates by address) and calls tp[1], the native
 * half (x86_64, the same prototype lowered by clang for SysV), which loads
 * them, converts the leaves whose layout differs, gives guest code among them
 * native entry points (tp[2] = hao_bridge_code_arg) and calls tp[0], the
 * native function. The native half's own plan is EXACT with an empty mask.
 */
#ifndef HAO_BRIDGE_H
#define HAO_BRIDGE_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include "hao/aot.h"
#include "hao/swift_reverse.h"

/* Visit direct regular exports from the original mapped image's complete trie.
 * False means absent/malformed export information; no negative proof is valid. */
typedef void (*hao_native_export_visitor)(void *, const char *, const void *);
bool hao_bridge_native_exports(const void *address, hao_native_export_visitor visit, void *context);
/* whether any image dyld has loaded exports name (C name, no leading underscore), in any visibility */
bool hao_native_exported(const char *name);

enum { HAO_BR_UNKNOWN = 0, HAO_BR_EXACT = 1, HAO_BR_TYPED = 2, HAO_BR_REFUSED = 3, HAO_BR_NCLASS = 4 };

/* Where a plan's type came from. */
enum {
    HAO_BRS_NONE,          /* nothing: UNKNOWN */
    HAO_BRS_UNIT,          /* an interface unit record */
    HAO_BRS_STACKARGS,     /* stackargs_gen.inc */
    HAO_BRS_SIGDB,         /* sigdb_gen.inc, aggspi_gen.inc and the hand entries in interpose.c */
    HAO_BRS_NARROWRET,     /* narrowret_gen.inc */
    HAO_BRS_SWIFTASYNC,    /* a Swift async function's narrow result, from its mangled name */
    HAO_BRS_BLOCKSIG,      /* a native block's signature (blocks.c hao_note_native_block) */
    HAO_BRS_TRAP,          /* an interposer bound the import to a trap */
    HAO_BRS_VARSNIFF,      /* varsniff.c bound an untabled variadic to a trap */
    HAO_BRS_THISRET,       /* a C++ constructor or non-deleting destructor, from its mangled name (kind 'P') */
    HAO_BRS_THUNK,         /* the native half of a generated thunk pair (src/thunks.c) */
    HAO_BRS_SWIFTABI,      /* a Swift type metadata accessor or value witness, by its mangled name, or a dynamic
                            * replacement lookup (swiftcc.c hao_swift_fixed_abi): EXACT, no argument is guest
                            * code to be called */
    HAO_BRS_OBJCIMP,       /* a native ObjC method's IMP called bare: its method's encoding, found from the
                            * call's receiver and selector (objc.c hao_objc_imp_types) */
    HAO_BRS_CXXSTR,        /* cxxstr_gen.inc: std::string parameters converted (kind 'Z') */
    HAO_BRS_N
};

#define HAO_BR_SCAN_ALL 0xffffu       /* argmask: x0-x7 (bits 0-7), stack slots 0-7 (bits 8-15) */

/* plan flags */
#define HAO_PLAN_MASKED  0x01         /* argmask is authoritative (scan only the slots it names) */
#define HAO_PLAN_DLADDR  0x02         /* bound on the first call of a bare address */
#define HAO_PLAN_SWIFTASYNC 0x04      /* a Swift async function (its library exports the async function pointer
                                       * NAME + "Tu"): x22 is the callee's AsyncContext (swiftmeta.c) */
#define HAO_PLAN_ASYNCARG 0x08        /* a Swift function with a parameter of async function type (its demangled
                                       * name): async function records in x0-x7 get hao's copy (swiftmeta.c) */
#define HAO_PLAN_PROVEN 0x10          /* unit type justified by the bounded code prover */
#define HAO_PLAN_GENRESULT 0x40       /* a native generic result G? (swiftcc.c hao_swift_genres_bind) */
#define HAO_PLAN_VIEWSELF 0x80        /* a native SwiftUI.View modifier: self lent converted (swiftcc.c hao_swift_viewself_bind) */
#define HAO_PLAN_PROBE  0x20          /* an untyped bare address: later calls may still find its ObjC type
                                       * (a receiver or block the first call did not carry) */
/* resmask (for W6: native function pointers and blocks the guest receives) */
#define HAO_RES_CODE     0x01         /* the result may be a native function pointer */
#define HAO_RES_BLOCK    0x02         /* the result may be a native block */

/* A native Swift function's row of the call map (swiftcall.c, src/swiftcall_gen.inc). */
typedef struct hao_swiftcall hao_swiftcall;

typedef struct hao_plan {
    uint64_t native;                  /* the native entry point */
    const char *name;                 /* Mach-O symbol name ('_'...), NULL when nobody needs it */
    const char *enc;                  /* arm64 type encoding for hao_call_native_sig (kind 'A') */
    const char *why;                  /* REFUSED/UNKNOWN reason from a unit, or NULL */
    const void *thunk_guest, *thunk_native;   /* generated thunk pair (src/thunks.c), or NULL */
    uint64_t tp[3];                   /* x18 for the guest half: {native, thunk_native, hao_bridge_code_arg} */
    uint64_t redirect;                /* a trap (hao_trap_address) that answers this entry point: an
                                       * interposed function reached through a bare address (dlsym) */
    uint64_t calls;                   /* counted only with hao_bridge_stats or HAO_BRIDGE_CHECK */
    uint16_t argmask;
    uint8_t cls, src, flags, resmask;
    char kind;                        /* 'A' (abi.c with enc), 'B' 'c' 'C' 's' 'S' (narrow result),
                                       * 'b' 'h' 'H' 't' 'T' (Swift async narrow result),
                                       * 'P' (returns its this argument on arm64, void on x86_64),
                                       * 'K' (Swift packed stack arguments: enc is the layout,
                                       * hao_ifunit_stackpack),
                                       * 'Z' (std::string parameters converted, roles in enc: src/cxxstr.c),
                                       * 'D' (Foundation.Data? nils converted, roles in enc: hao_optdata_enc_ok),
                                       * 'k' (UNKNOWN synchronous Swift function: packed stack arguments from the
                                       * call site, HAO_KIND_SITEPACK), 0 */
    uint8_t reported;                 /* HAO_BRIDGE_CHECK printed its first-call line */
    uint16_t swift_enum;              /* NSTextAlignment registers converted (hao_swift_textalign, or a C function
                                       * of enumabi_gen.inc, bridge.c enum_fn_regs): bits 0-7
                                       * arguments x0-x7, HAO_SWIFT_ENUM_RESULT the result */
    uint8_t probes;                   /* HAO_PLAN_PROBE: calls that looked for an ObjC type */
    uint8_t raw;                      /* a Swift runtime reference counting or exclusivity entry point (swiftcc.c
                                       * hao_swift_runtime_raw): C calling convention, integer arguments in x0-x5
                                       * and result in x0, nothing to convert; translated code calls it directly
                                       * (runtime.c hao_native_from_code) */
    uint8_t swiftfn;                  /* 1: bound under a Swift mangled name (a guest function passed to it is a
                                       * Swift function value); kept by every later plan of the address */
    uint64_t sel;                     /* HAO_BRS_OBJCIMP: the selector the method was found by */
    uint64_t bsig;                    /* HAO_BRS_BLOCKSIG: the typing block's signature string when it lies in
                                       * the shared cache (never freed), else 0 (hao_bridge_block_recheck) */
    const hao_swiftcall *swiftcall;   /* its call map row: values converted around the call (swiftcall.c) */
} hao_plan;

/* The plan table: open addressing keyed by native address, grown by
 * replacement (a new, larger table is published; old ones stay valid for
 * readers that still hold them). Reads take no lock and never allocate, so
 * they are safe in signal handlers. */
typedef struct { uint64_t key; const hao_plan *plan; } hao_plan_slot;
typedef struct hao_plan_table {
    uint32_t mask, shift, used, limit;
    struct hao_plan_table *prev;
    uint64_t pad;
    hao_plan_slot s[];
} hao_plan_table;
extern hao_plan_table *hao_plan_tab;

static inline const hao_plan *hao_bridge_lookup(uint64_t a)
{
    const hao_plan_table *t = __atomic_load_n(&hao_plan_tab, __ATOMIC_ACQUIRE);
    if (!t || !a) return NULL;
    uint32_t h = (uint32_t)((a * 0x9E3779B97F4A7C15ull) >> t->shift);
    for (;;) {
        uint64_t k = __atomic_load_n(&t->s[h].key, __ATOMIC_ACQUIRE);
        if (k == a) return __atomic_load_n(&t->s[h].plan, __ATOMIC_ACQUIRE);
        if (!k) return NULL;
        h = (h + 1) & t->mask;
    }
}

/* Calls of an untyped bare address (HAO_PLAN_PROBE) that look again for its ObjC type: a
 * method's first call may come with a nil receiver, say. */
#define HAO_PLAN_OBJC_PROBES 8

/* hao_bridge_plan_for_call(t, p->native) returns p itself, with no side effect, for as long as
 * the table holds p (it may be remembered per call target: runtime.c's native-target cache) */
static inline bool hao_bridge_plan_settled(const struct hao_plan *p)
{
    return p && (!(p->flags & HAO_PLAN_PROBE) || __atomic_load_n(&p->probes, __ATOMIC_RELAXED) >= HAO_PLAN_OBJC_PROBES);
}

/* Counting is on with hao_bridge_stats or HAO_BRIDGE_CHECK (hao_bridge_init). */
extern bool hao_bridge_counting;

struct hao_thread;
void hao_bridge_init(void);           /* once, after hao_opts_init */
/* Import resolution: guest_name is the import ('_'...), native_name the
 * symbol the x86_64 library exports (a variant may differ), native its
 * address. Records the plan; returns its class. */
int hao_bridge_bind(const char *guest_name, const char *native_name, uint64_t native);
/* An import an interposer or varsniff bound to a trap (src HAO_BRS_TRAP/VARSNIFF). */
void hao_bridge_bind_trap(const char *name, int src);
/* A native entry point typed at run time (a native block's invoke, ...):
 * becomes TYPED unless it already has a typed plan. */
void hao_bridge_note(uint64_t native, char kind, const char *enc, int src);
/* The plan kind an ObjC method or block encoding needs on a guest -> native
 * call: 'A' (abi.c, when the encoding is not register-exact), a narrow
 * result kind, or 0 (the register bridge is exact). */
char hao_bridge_kind_for_enc(const char *enc);
/* Native code whose type the ObjC runtime records, called bare by guest code
 * (an IMP from class_getMethodImplementation, method_getImplementation,
 * -methodForSelector: or any other route, a native block's invoke): the
 * encoding from the call itself. objc.c: the method at or above x0's class
 * whose IMP for selector x1 is imp; blocks.c: the signature of the native
 * block in x0 whose invoke is inv. Reads are guarded (mach_vm_read_overwrite);
 * NULL when the registers do not show one. */
const char *hao_objc_imp_types(uint64_t self, uint64_t sel, uint64_t imp);
/* vecsig.c: an ObjC method's encoding with the vector types clang could not spell, from
 * src/vecmeth_gen.inc by selector and lossy encoding (cls: the receiver's class, a Class), or enc */
const char *hao_vecmeth_enc(void *cls, uint64_t sel, const char *enc);
int hao_vecmeth_selfcheck(char *why, size_t n);
/* abi.c: a value of the type an ObjC type encoding begins with, when it is or holds a long double
 * (arm64 8 bytes, x86_64 16): its guest size and alignment and native size, and conversions of its
 * bytes between the two layouts (Foundation's by-type interfaces: NSValue, NSGetSizeAndAlignment) */
bool hao_ld_value_sizes(const char *enc, size_t *gsize, size_t *galign, size_t *nsize);
void hao_ld_value_to_native(const char *enc, const void *g, void *n);
void hao_ld_value_to_guest(const char *enc, const void *n, void *g);
/* AppKit's TARGET_ABI_USES_IOS_VALUES enums at typed method boundaries.
 * callback=true verifies a native -> guest method target; zero target is a
 * resolved objc_msgSend. The returned token describes the result conversion. */
struct hao_cpu;
unsigned hao_objc_enum_args(struct hao_cpu *c, uint64_t target, bool callback);
void hao_objc_enum_result(struct hao_cpu *c, unsigned token);
bool hao_objc_enum_selector(uint64_t sel);
/* NSUnarchiver type strings whose BOOL codes were passed as x86_64's, and ones with a 'B' left as
 * they were (not in a guest image, or the table full) */
extern uint64_t hao_objc_bool_strings, hao_objc_bool_unconverted;
const char *hao_native_block_sig(uint64_t a, uint64_t inv);
/* A native IMP the runtime handed back detached from its method (the old IMP
 * of class_replaceMethod, method_setImplementation): typed now by enc. */
void hao_bridge_note_imp(uint64_t imp, const char *enc, uint64_t sel);
/* objc.c: a native variadic IMP's trap (bridged as objc_msgSend bridges its method), else 0.
 * decode false: only an IMP already decoded (a guest signal handler runs). */
uint64_t hao_objc_variadic_imp_trap(uint64_t imp, bool decode);
/* A call through an ObjC-typed IMP plan with another selector than it was
 * typed by: the plan to use for this call (p, or tmp filled for it). */
struct hao_cpu;
const hao_plan *hao_bridge_objc_recheck(const struct hao_cpu *c, const hao_plan *p, hao_plan *tmp);
/* A call through a plan typed by a native block's signature (HAO_BRS_BLOCKSIG): the plan to use
 * for the block in x0 (p, or tmp filled from that block's own signature). */
struct hao_thread;
const hao_plan *hao_bridge_block_recheck(struct hao_thread *t, const hao_plan *p, hao_plan *tmp);
/* blocks.c: the signature address of the native block at a whose invoke is inv, read as the argument
 * scan reads (0: no such block, or no signature); whether a lies in the shared cache (never freed) */
uint64_t hao_native_block_sigptr(const struct hao_thread *t, uint64_t a, uint64_t inv);
bool hao_native_static_addr(uint64_t a);
/* The plan for a guest -> native call of pc: the table, else (outside
 * signal handlers) a first-call bind by dladdr. NULL: UNKNOWN, unnamed. */
const hao_plan *hao_bridge_plan_for_call(struct hao_thread *t, uint64_t pc);
/* Per-call bookkeeping with counting on (stats, HAO_BRIDGE_CHECK lines). */
void hao_bridge_count(struct hao_thread *t, const hao_plan *p, uint64_t pc);
/* HAO_BRIDGE_CHECK: the full scan would have changed a slot the mask skips. */
void hao_bridge_check_mask(struct hao_thread *t, const hao_plan *p);
/* A call to a REFUSED native function: diagnostic, then abort. */
__attribute__((noreturn)) void hao_bridge_refused(struct hao_thread *t, const hao_plan *p);
void hao_bridge_stats(void);          /* the per-process report (stderr or the console) */
/* A guest signal handler is running on this thread: no dladdr, no first-call decoding. */
bool hao_bridge_in_signal_handler(struct hao_thread *t);
/* objc.c: native variadic methods sent through objc_msgSend (varsniff verdict per IMP): IMPs found,
 * calls bridged, calls whose slots no format typed, and IMPs whose encoding disagreed (not bridged) */
extern uint64_t hao_objcva_imps, hao_objcva_calls, hao_objcva_untyped, hao_objcva_declined;
/* guest messages (objc.c trap_msgsend) by what they reached: nil, a guest method, a native one; with
 * hao_bridge_stats only, about one in 256 of them timed (mach ticks) */
extern uint64_t hao_objc_msgs[3], hao_objc_msgs_timed[3], hao_objc_msgs_ticks[3];
/* per-(class, selector, IMP) records of native methods kept (objc.c msg_record), and records not kept
 * because the table was full */
extern uint64_t hao_objc_records, hao_objc_records_full;
void hao_bridge_fork_child(void);
void hao_bridge_stats_atexit(void);
/* Every name an interposer answers with a trap (interpose.c and the modules it
 * asks: runtime, signals, callbacks, swiftobjects, gss, libm, swiftmeta,
 * objc, regvar), and every name of the compiled-in tables (hao_tables_plan):
 * cb(name, ctx) for each; names are static strings. */
typedef void (*hao_name_fn)(const char *name, void *ctx);
void hao_interpose_names(hao_name_fn cb, void *ctx);
void hao_tables_names(hao_name_fn cb, void *ctx);
/* A name-sorted index over a static table whose entries begin with their
 * name (const char *), built at its first use (interpose.c). hao_name_find
 * answers a name with the table's first entry of that name, as a linear scan
 * would, or -1; hao_name_each lists the same names in table order, so an
 * interposer whose lookup and names both go through one index cannot
 * answer a name it does not list. keep (may be NULL) leaves entries out of
 * both. Every index that has been used is checked by
 * hao_interpose_selfcheck. */
typedef struct hao_name_index {
    const void *base;
    size_t stride, n;
    bool (*keep)(const void *e);
    uint32_t *idx;                 /* NULL until built */
    size_t len;
    struct hao_name_index *next;   /* the built indexes */
} hao_name_index;
#define HAO_NAME_INDEX(t, keep) {(t), sizeof *(t), sizeof (t) / sizeof *(t), (keep), NULL, 0, NULL}
long hao_name_find(hao_name_index *ix, const char *name);
void hao_name_each(hao_name_index *ix, hao_name_fn cb, void *ctx);
const char *hao_name_at(const hao_name_index *ix, size_t k);   /* entry k's name */
/* The call plans that still read a demangler's spelling (swiftcc.c: Swift
 * async narrow results and async parameters; cxxstr.c: std::string-family
 * parameters) checked against fixed symbols: 0 as expected, n > 0 mismatches
 * (the first in why), -1 when that demangler is not loaded. hao -v reports a
 * mismatch; tests/host/bridge.c requires none. */
int hao_swift_demangle_selfcheck(char *why, size_t n);
int hao_cxx_demangle_selfcheck(char *why, size_t n);
/* The runtime's own interposer (runtime.c: __dyld_lazy_load). */
bool hao_runtime_interpose(const char *name, uint64_t *addr);
void hao_runtime_interpose_names(hao_name_fn cb, void *ctx);
void hao_signal_interpose_names(hao_name_fn cb, void *ctx);
void hao_callbacks_interpose_names(hao_name_fn cb, void *ctx);
void hao_swift_objects_interpose_names(hao_name_fn cb, void *ctx);
void hao_valist_builder_interpose_names(hao_name_fn cb, void *ctx);
void hao_gss_interpose_names(hao_name_fn cb, void *ctx);
void hao_libm_interpose_names(hao_name_fn cb, void *ctx);
bool hao_ioreg_interpose(const char *name, uint64_t *addr);
void hao_ioreg_interpose_names(hao_name_fn cb, void *ctx);
bool hao_hostcpu_interpose(const char *name, uint64_t *addr);   /* hostcpu.c: an arm64e host for guests */
void hao_hostcpu_interpose_names(hao_name_fn cb, void *ctx);
bool hao_machthread_interpose(const char *name, uint64_t *addr);   /* machthread.c: arm64 thread-state flavors */
void hao_machthread_interpose_names(hao_name_fn cb, void *ctx);
bool hao_apilayout_interpose(const char *name, uint64_t *addr);   /* apilayout.c: C API data layouts */
void hao_apilayout_interpose_names(hao_name_fn cb, void *ctx);
void hao_swiftmeta_interpose_names(hao_name_fn cb, void *ctx);
void hao_objc_interpose_names(hao_name_fn cb, void *ctx);
void hao_regvar_interpose_names(hao_name_fn cb, void *ctx);
/* The trap that answers the native function at `native` under one of its other
 * names (runtime.c native_sym binds the import to it): 1 with *trap, 0 for
 * none, -1 when two of its names have different traps (the plan is REFUSED). */
int hao_bridge_trap_at(uint64_t native, uint64_t *trap);
/* interpose.c: the compiled-in tables by guest import name. Returns the
 * source (HAO_BRS_STACKARGS, _SIGDB, _NARROWRET) with *kind ('A' with *enc,
 * or a narrow kind), or 0. */
int hao_tables_plan(const char *name, char *kind, const char **enc);
/* name ('_'...) is a C++ constructor (C1, C2, CI1, CI2) or non-deleting
 * destructor (D1, D2): Apple arm64 returns `this` from it in x0 (the ARM C++
 * ABI that Apple arm64 follows; clang's AppleARM64CXXABI HasThisReturn),
 * x86_64 returns void. */
bool hao_cxx_this_return(const char *name);
/* ObjC BOOL is bool on arm64 and signed char on x86_64 (objc.h
 * OBJC_BOOL_IS_BOOL), so a C++ function with BOOL in its signature has two
 * mangled names: b in the arm64 slice, a in the x86_64 one. The offsets in
 * name ("__Z...", a function's encoding) of the builtin type b: their count,
 * or -1 for data, special and local names, what the walk does not read and
 * more than HAO_CXX_BOOL_MAX. */
#define HAO_CXX_BOOL_MAX 6
int hao_cxx_bool_types(const char *name, size_t off[HAO_CXX_BOOL_MAX]);
/* blocks.c: the argument scan. hao_thunk_native_args_mask scans the slots
 * mask names (HAO_BR_SCAN_ALL: hao_thunk_native_args); hao_args_code_slots
 * reports, changing nothing, which slots the full scan would act on. */
void hao_thunk_native_args_mask(struct hao_thread *t, unsigned mask, bool swiftcc);   /* swiftcc: a Swift callee */
void hao_thunk_native_stack_swift(struct hao_thread *t, const uint16_t *off, int n, unsigned mask);   /* a Swift callee's stack words */
unsigned hao_args_code_slots(struct hao_thread *t);

/* cxxstr.c: native C++ functions outside libc++ that take a std::string
 * (src/cxxstr_gen.inc). A kind 'Z' plan's enc is 'P' (the arm64 function
 * returns this: a constructor or destructor) or '.', then one role per
 * integer argument register x0..x5: '-' none, 'r' const std::string&,
 * 'v' std::string by value (by address on both ABIs), 'w' std::string&
 * (written back). At least one role. */
static inline bool hao_cxxstr_enc_ok(const char *e)
{
    if (!e || (e[0] != 'P' && e[0] != '.')) return false;
    size_t n = 0, roles = 0;
    for (const char *p = e + 1; *p; p++, n++) {
        if (*p != '-' && *p != 'r' && *p != 'v' && *p != 'w') return false;
        if (*p != '-') roles++;
    }
    return n >= 1 && n <= 6 && roles;
}
/* Foundation.Data? (Optional<Data>) passed or returned directly by a native
 * Swift function (plan kind 'D', from an interface unit). A live Data has the
 * same 16 bytes on both architectures (its tag is the top two bits of byte 15:
 * 00 inline, 01 slice, 11 empty); only the Optional's nil differs:
 * (0, 0xf000000000000000) on arm64, (0, 0xff00000000000000) on x86_64. The
 * arm64 nil read by x86_64 code is a live empty Data, so a nil argument
 * arrives as "present, 0 bytes". enc is 'R' (the result in x0/x1 is a
 * Data? too) or '.', then one role per integer argument register x0..x7:
 * 'd' the first word of a Data? argument, '+' its second word (always next),
 * '-' anything else (trailing '-' may be left out: 'R' alone is a result-only
 * function). At least one Data?. Only exact nil words are rewritten;
 * live values pass unchanged. */
#define HAO_OPTDATA_NIL_ARM UINT64_C(0xf000000000000000)
#define HAO_OPTDATA_NIL_X86 UINT64_C(0xff00000000000000)
static inline bool hao_optdata_enc_ok(const char *e)
{
    if (!e || (e[0] != 'R' && e[0] != '.')) return false;
    size_t n = 0, pairs = e[0] == 'R';
    for (const char *p = e + 1; *p; p++, n++) {
        if (*p == 'd') { if (p[1] != '+') return false; pairs++; p++; n++; }
        else if (*p != '-') return false;
    }
    return n <= 8 && pairs;
}
struct hao_cpu;
/* The call (kind 'Z'): guest strings converted to native ones around it. */
void hao_cxxstr_call(struct hao_cpu *c, uint64_t pc, const char *enc);
/* The generated table by name: 1 typed (*enc), -1 REFUSED (*why), 0 not listed. */
int hao_cxxstr_lookup(const char *name, const char **enc, const char **why);
/* the table's names (hao_tables_names: they resolve by address, src/bridge.c labels_at) */
void hao_cxxstr_names(hao_name_fn cb, void *ctx);
/* A native C++ function outside libc++ whose signature names a type whose
 * layout differs (std::string, std::function, string streams): the reason to
 * refuse it, or NULL. lib: the defining image's path. */
const char *hao_cxxstr_divergent(const char *name, const char *lib);

/* thunks.c: generated thunk pairs. hao_thunks_init loads the thunk
 * libraries of the interface-unit directory (before the main image, so
 * before library validation applies: src/libval.c); hao_thunks_pair finds a
 * pair by key (false: none, the plan stays without one). */
void hao_thunks_init(void);
void hao_thunks_load(const hao_aot_dir *dir, char *const *names, size_t n);
bool hao_thunks_pair(const char *key, uint64_t *guest_half, uint64_t *native_half);
void hao_thunks_stats(void);
/* Resolve by symbol and library UUID, not the address-keyed forward plan:
 * the linker may fold distinct dispatch functions with different signatures. */
const hao_swift_reverse *hao_bridge_swift_requirement(uint64_t requirement,
    const hao_swift_result_signature **result);
/* A native half's guest-code argument: a guest function gets its native
 * entry (enc: its arm64 type encoding when it needs a signature thunk, or
 * NULL), a guest block or byref gets its helpers thunked (blocks.c). */
uint64_t hao_bridge_code_arg(uint64_t a, const char *enc);
/* bridge.c: the plan of a native half (EXACT, empty mask) */
void hao_bridge_note_native_half(uint64_t nh);

/* ----------------------------------------------- interface units (pure)
 * file = hdr | recs[nrecs] | strtab[strtab_size]
 * Records are sorted by name (strcmp, strictly increasing). strtab[0] and
 * its last byte are NUL; string fields are strtab offsets, 0 = none.
 * payload_hash = hao_aot_hash64(recs..end of strtab). Integrity only;
 * trust comes from ownership (hao_aot_open_trusted). */
#define HAO_IF_MAGIC "HAOIF01"
#define HAO_IF_VERSION 2
#define HAO_IF_MAX_FILE (64ull << 20)
#define HAO_IF_MAX_RECS (1u << 20)
#define HAO_IF_SYS_DIR "/usr/lib/hao/if"

typedef struct {
    char magic[8];
    uint32_t version, hdr_size;
    uint8_t uuid[16];                 /* LC_UUID of the x86_64 library the unit describes */
    uint32_t nrecs, rec_size;
    uint32_t strtab_off, strtab_size;
    uint64_t file_size, payload_hash;
} hao_if_hdr;

/* record flags */
#define HAO_IFR_MASKED 0x01           /* argmask is authoritative */
#define HAO_IFR_SIG    0x02           /* call through abi.c with enc (kind 'A') */
#define HAO_IFR_THUNK  0x04           /* call through the generated thunk pair named by thunk
                                       * (_hao_gh_KEY / _hao_nh_KEY in a thunk library); with
                                       * HAO_IFR_SIG too, enc is the abi.c equivalent (HAO_NO_THUNKS,
                                       * the differential check) */
#define HAO_IFR_PROVEN 0x08           /* versioned scalar code proof, not a source prototype */
#define HAO_IFR_FLAGS  (HAO_IFR_MASKED | HAO_IFR_SIG | HAO_IFR_THUNK | HAO_IFR_PROVEN)
/* Versioned code proofs. Earlier scalar proofs (scalar-leaf-v1,
 * scalar-call-v1/v2) accepted arguments used as memory: their units are rejected and must be regenerated. */
#define HAO_IF_PROOF_PREFIX "source=code: proof=scalar-call-v3;"
/* Result-only evidence never authorizes an argument mask or an EXACT claim. */
#define HAO_IF_RESULT_PROOF_PREFIX "source=code: proof=result-only-v1;"
#define HAO_IF_MAX_KEY 64

typedef struct {
    uint32_t name, enc, why, thunk;   /* strtab offsets; thunk: the pair's key ([A-Za-z0-9_]) */
    uint16_t argmask;
    uint8_t cls, kind, flags, resmask;
    uint16_t rsv;                     /* 0 */
} hao_if_rec;

typedef struct {
    const hao_if_hdr *hdr;
    const hao_if_rec *recs;
    const char *str;
    uint32_t nrecs, str_size;
} hao_if_view;

/* Validate a whole unit held in memory (4-byte aligned). uuid: the library
 * it must describe (NULL: any). 0 = valid, v filled in; -1 = rejected with
 * the reason in why. Never reads outside buf[0..size). */
int hao_ifunit_check(const void *buf, uint64_t size, const uint8_t *uuid, hao_if_view *v, char *why, size_t n);
/* Record kind 'K' (generated outside this repository): a Swift function whose Apple arm64 stack arguments
 * are packed at natural size. enc "OFF.W,OFF.W,..." names, for SysV slots 2, 3, ... (x6 and x7
 * take slots 0 and 1), the arm64 byte offset and width of the argument each carries. Returns the
 * number of slots (offsets and widths filled in), or -1 for an invalid layout. */
#define HAO_IF_KIND_STACKPACK 'K'
/* Plan kind (never a unit record's): an UNKNOWN synchronous native Swift function, whose packed stack
 * arguments, if any, come from the guest call site (swiftcc.c hao_swift_sitepack). */
#define HAO_KIND_SITEPACK 'k'
#define HAO_IF_MAX_PACK 32
int hao_ifunit_stackpack(const char *enc, uint8_t off[HAO_IF_MAX_PACK], uint8_t width[HAO_IF_MAX_PACK]);
/* The record for a symbol name in a validated unit, or NULL. */
const hao_if_rec *hao_ifunit_find(const hao_if_view *v, const char *name);
/* The directory interface units load from; returns 1, or 0 (none, with
 * the reason in why). An absolute if_dir (HAO_IF_DIR, honoured in the OPEN
 * tier only, kind HAO_AOT_EXPLICIT) replaces the system directory
 * HAO_IF_SYS_DIR (kind HAO_AOT_SYS_RO, root-owned). */
int hao_if_dirs_for(int tier, const char *if_dir, hao_aot_dir *out, char *why, size_t n);

const void *hao_bridge_original(const void *p);
#endif
