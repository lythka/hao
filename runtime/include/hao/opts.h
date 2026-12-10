/*
 * hao — the switch snapshot. Every HAO_* switch and hao_* boot argument hao
 * honours is read once, at startup, before any guest code or second thread runs, into
 * hao_opt; readers load its fields. A guest's own setenv cannot change hao's
 * behaviour, and no hot path calls getenv.
 */
#ifndef HAO_OPTS_H
#define HAO_OPTS_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef struct {
    int verbose;                /* -v/-vv, HAO_VERBOSE=N, PID 1: hao=v|V, hao_verbose=N */
    bool aot_mapped;            /* HAO_AOT_MAPPED: allow signed fixture pins in open-tier test builds */
    bool no_mapped_aot;         /* HAO_NO_MAPPED_AOT: use copied AOT instead of file-backed code */
    bool interp, stats;         /* --interp/HAO_INTERP, --stats (PID 1: hao=i|s) */
    bool allow_unsigned;        /* --allow-unsigned (HAO_FLAGS u, open tier): run an unsigned CLI guest */
    unsigned watchdog;          /* HAO_WATCHDOG=N seconds (open tier: it takes SIGALRM and exits 124) */
    unsigned jit_cache_mb;      /* HAO_JIT_CACHE_MB=N: translated-code space (0 = default) */
    unsigned aot_limit_kb;      /* HAO_AOT_LIMIT_KB=N: AOT loading's memory limit instead of the kernel's (tests; jit.c aot_fits) */
    uint64_t cpu_clear;         /* HAO_CPU_FEATURES=HEX (tests): the optional CPU features (hao/cpufeat.h) the mask
                                   leaves out, which hao then never uses; it can only clear bits (a value that is not
                                   hexadecimal clears all of them) */
    /* boolean knobs: environment HAO_<NAME> (empty or 0 = off); boot argument hao_<name>=1 for those listed below */
    bool nx_stats, crash_trace, jit_helpers_only, no_aot, no_chain, no_msgsend, no_closures, no_swiftreg,
         no_block_thunks, no_fixup_thunks, no_struct_thunks, aot_learn, no_jit_memory, bridge_check, bridge_abort,
         no_varsniff, no_libval, bridge_stats, no_ifunits, no_swift_thunks, no_thunks, no_swift_values,
         no_leaf,                /* HAO_NO_LEAF: guest leaf functions native code calls take the ordinary callback (jit.c) */
         metadata_count,         /* HAO_METADATA_COUNT: count guest Swift metadata requests by answer (metacount.c) */
         diag_time,              /* HAO_DIAG_TIME: diagnostics lines stamped with the mach clock, and startup phase
                                    lines (runtime.c hao_phase) */
         no_objc_record,         /* HAO_NO_OBJC_RECORD: guest messages to native methods derive their method's facts
                                    on every message instead of from objc.c's per-(class, selector, IMP) record (A/B timing) */
         native_app_libs,        /* HAO_NATIVE_APP_LIBS: try app libraries natively first (open tier only) */
         native_libcxx,          /* HAO_NATIVE_LIBCXX: libc++ stays native (no guest libc++ from the arm64e cache) */
         sigreturn_kernel,       /* HAO_SIGRETURN_KERNEL: hao's signal handlers return through __sigreturn (signals.c) */
         sigreturn_user,         /* HAO_SIGRETURN_USER: resume in user space under Rosetta too (tests; signals.c) */
         no_probe,               /* HAO_NO_PROBE: no fault-tolerant reads; blocks.c reads candidates through Mach (signals.c) */
         code_alias,             /* HAO_CODE_ALIAS: hao reads guest code from an alias, the guest's text pages poisoned (code.c) */
         fork_noexec,            /* HAO_FORK_NOEXEC: a fork child's executable memory is left read-only and not taken
                                    again, as an Intel Mac leaves it (tests; jit.c wx_fork_child) */
         libval_user,            /* HAO_LIBVAL_USER: library validation's signer checks in user space, as on an x86_64 kernel (tests; libval.c) */
         swift_value_passthrough, /* HAO_SWIFT_VALUE_PASSTHROUGH (open tier, no boot argument): experimental, for
                                    triage only, accepting memory corruption: a Swift value hao cannot certify goes on
                                    to native code instead of being refused (swiftvalue.c decline) */
         swift_value_strict,     /* HAO_SWIFT_VALUE_STRICT (tests; a HAO_TEST_SWITCHES build only): refuse a Swift
                                    value no row or rule certifies even where its types are listed for report-only
                                    (swiftvalue.c uncertified, report_listed) */
         swift_value_report,     /* boot argument hao_swift_value_report=1 (every process, every build) or
                                    HAO_SWIFT_VALUE_REPORT (open tier): a Swift value no row or rule certifies is
                                    reported and passed as found whatever its types, as in v0.0.1, accepting the
                                    corruption a wrong guess causes; for a boot that lists them
                                    (tools/hao_sv_reportlist.py) or one an unlisted type stops */
         swift_value_audit,      /* boot argument hao_swift_value_audit=1 (every process, every tier) or
                                    HAO_SWIFT_VALUE_AUDIT (open tier): a survey image's setting, accepting memory
                                    corruption as the pass-through does: a value hao cannot certify goes on, and one
                                    machine-readable "hao-swift-audit" record per (type, reason) names it
                                    (swiftvalue.c audit_record); only in a survey build (make SURVEY=1) or a
                                    test build */
         aot_use,                /* HAO_AOT_USE (guarded too) / boot argument hao_aot_use=1: AOT use records to the
                                    unified log (aot_use.c, tools/hao-aot-use) */
         bridge_routes,          /* HAO_BRIDGE_ROUTES (open tier, no boot argument): a "bridge: BIND" line per bound
                                    import and a "bridge: ROUTE" line at the first call of each native entry point and
                                    each trap, naming the route class and where its type came from (bridge.c
                                    hao_bridge_bind, hao_bridge_count; runtime.c run_trap); prints only, for
                                    hao-coverage boundary-diff */
         swift_keys,             /* HAO_SWIFT_KEYS, boot argument hao_swift_keys=1 (every process): one
                                    machine-readable "hao-swift-key" record per Swift type the value walk looks up
                                    in its facts table (swiftvalue/Facts.c key_met); prints only */
#ifdef HAO_PERF_BUILD
         perf,                   /* HAO_PERF (guarded too) / boot argument hao_perf=1 of a PERF=1 build (hao/perf.h) */
#endif
         crash;                  /* boot argument hao_crash=1 (every process; HAO_CRASH in tests): diagnostics also to
                                    /dev/console and /private/var/log/hao (runtime.c hao_diag_init) */
    bool swift_value_audit_ignored;  /* the audit was asked for and this build ignores it (said once, swiftvalue.c) */
    char cache[1024];           /* HAO_CACHE ("" = unset) */
    char guest_root[1024];      /* HAO_GUEST_ROOT ("" = unset) */
    char aot_list_dir[1024];    /* HAO_AOT_LIST_DIR: where hao --aot with no FILE reads its lists (tests; "" = /usr/lib/hao) */
    char native_cpu_dir[1024];  /* HAO_NATIVE_CPU_DIR: the native-cpu list's directory, owned by the user (tests; hostcpu.c) */
    bool arm_app_host;          /* HAO_ARM_APP_HOST: hardware queries answered as for a selected ARM app (tests; hostcpu.c) */
    char aot_free_mb[128];      /* HAO_AOT_FREE_MB=N[,N...]: free megabytes hao --aot --auto measures, one value per
                                   measurement, the last repeated (tests; "" = statfs; main.c aot_space) */
    char if_dir[1024];          /* HAO_IF_DIR: interface units (hao/bridge.h) instead of /usr/lib/hao/if ("" = unset) */
    char objc_enum_hide[256];   /* HAO_OBJC_ENUM_HIDE: leave the compiled ObjC enum rows of these classes out (a
                                   comma-separated list; tests;
                                   objc.c enum_init; "" = unset) */
    char defs_dir[1024];        /* HAO_DEFS_DIR: definitions files from DIR/base and DIR/update, owned by the user, instead of
                                   the system directories (tests; hao/defs.h; "" = unset) */
    char async_contract_library[1024]; /* explicitly selected own-code async provider; open tier only */
    char trust_list[1024];      /* HAO_TRUST_LIST: extra cdhash list for CLI guests (guest_sig.c; "" = unset) */
    char diag_dir[1024];        /* HAO_DIAG_DIR: diagnostics log directory (runtime.c; "" = unset: hao_crash=1's) */
    char swift_walk_facts[1024]; /* HAO_SWIFT_WALK_FACTS: a fixture of the Swift walk's facts table (tests;
                                    swiftvalue/Facts.c; "" = unset) */
    char swift_value_list[1024]; /* HAO_SWIFT_VALUE_LIST: more report-only type keys, one per line (tests;
                                    swiftvalue.c report_listed) */
    char swift_guest_facts[1024]; /* HAO_SWIFT_GUEST_FACTS: a fixture of the guest-type rows (tests; Facts.c) */
    char swift_pop[16];         /* HAO_SWIFT_POP: "signature" or "frame" ("" = both; runtime.c callee_pop) */
    char strict[1024];          /* HAO_STRICT=1|/abs/file (tests; a HAO_TEST_SWITCHES build only): every report hao makes
                                   and continues past (an uncertified Swift value, an UNKNOWN route's first call, a
                                   HAO_BRIDGE_CHECK mismatch) also counts as a strict failure: a hao-strict line, and
                                   exit status HAO_STRICT_EXIT (runtime.c hao_strict_failure); a path also gets each line
                                   appended ("" = off) */
    char ignored[512];          /* comma-separated switches the tier ignored */
    bool ready;
} hao_opts_t;

extern hao_opts_t hao_opt;

/* Pure (src/opts.c, in libhaocore.a): fill o from an environment block, the
 * HAO_FLAGS letters (v, V, i, s, u; NULL = none), the kernel boot arguments
 * (NULL = none) and the environment tier (hao/aot.h). Precedence, lowest to
 * highest: defaults, boot arguments, flags, environment.
 *
 * Boot arguments are set by root and apply in every tier, so only these are
 * read: in every process hao_crash=1, hao_nx_stats=1, hao_crash_trace=1,
 * hao_bridge_stats=1, hao_diag_time=1, hao_swift_keys=1, hao_aot_use=1, hao_no_aot=1, hao_no_mapped_aot=1, hao_no_chain=1, hao_jit_helpers_only=1,
 * hao_no_objc_record=1,
 * hao_swift_value_audit=1 (a survey build only, make SURVEY=1: swiftvalue.c audit_record);
 * in PID 1 also hao=FLAGS (v, V, i, s) and hao_verbose=N. No boot argument
 * turns a check off (there is no hao_no_libval and no hao=u). A build with
 * HAO_TEST_SWITCHES defined also reads the bring-up knobs that change
 * bridging or signal return (src/opts.c: BOOT_DEV).
 *
 * flags and the environment are filtered by hao_env_switch_allowed(). The
 * test switches (HAO_LIBVAL_USER, HAO_SIGRETURN_USER, HAO_AOT_LIMIT_KB,
 * HAO_BRIDGE_ABORT, HAO_NO_JIT_MEMORY, HAO_CODE_ALIAS, HAO_FORK_NOEXEC, HAO_CPU_FEATURES,
 * HAO_AOT_LIST_DIR, HAO_NATIVE_CPU_DIR, HAO_ARM_APP_HOST, HAO_AOT_FREE_MB, HAO_CRASH, HAO_SWIFT_VALUE_STRICT, HAO_DEFS_DIR, HAO_OBJC_ENUM_HIDE, HAO_STRICT) are read only by a
 * HAO_TEST_SWITCHES build, from an open-tier environment. */
void hao_opts_parse(hao_opts_t *o, char **envp, const char *flags, const char *bootargs, bool pid1, int tier);
/* Runtime (src/trust.c): once per process, from environ and kern.bootargs. */
void hao_opts_init(const char *flags);

#endif
