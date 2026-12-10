/*
 * hao — performance counters: process-wide totals, per-target tables and
 * the snapshot report (hao/perf.h). Linked only into a PERF=1 build.
 */
#include "hao/perf.h"
#include "hao/runtime.h"
#include "hao/opts.h"
#include "hao/macho.h"

#include <dlfcn.h>
#include <errno.h>
#include <notify.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>
#include <sys/resource.h>
#include <sys/sysctl.h>
#include <unistd.h>

static uint64_t g_acc[HAO_PS_N], g_n[HAO_PE_N], g_cyc[HAO_PE_N];
static uint64_t flush_cycles = 2500000;   /* about 1 ms; from the TSC frequency at init */
static double ns_per_cycle = 0.4;

static const char *const state_names[HAO_PS_N] = {"hao", "translated", "helper", "interp", "translate", "native",
                                                  "aot-install", "plan", "args", "swift-value", "msgsend", "trap", "callback"};
static const char *const event_names[HAO_PE_N] = {
    "native-unknown", "native-exact", "native-typed", "native-refused", "native-noplan", "native-thunkpair",
    "native-hooked", "trap", "msgsend-native", "msgsend-guest", "msgsend-nil",
    "callback-nxfault", "callback-nxtrap", "callback-thunk", "callback-sigthunk", "callback-swift", "nx-handler",
    "dispatch-entry", "dispatch-hint", "dispatch-jumpcache", "dispatch-table", "dispatch-aot", "dispatch-translate",
    "dispatch-interp", "exit-branch", "exit-chained", "exit-other", "helper", "callback-leaf", "native-raw", "native-probe",
};

void hao_perf_flush(hao_perf_thread *p, uint64_t now)
{
    for (int k = 0; k < HAO_PS_N; k++)
        if (p->acc[k]) { __atomic_fetch_add(&g_acc[k], p->acc[k], __ATOMIC_RELAXED); p->acc[k] = 0; }
    for (int k = 0; k < HAO_PE_N; k++) {
        if (p->n[k]) { __atomic_fetch_add(&g_n[k], p->n[k], __ATOMIC_RELAXED); p->n[k] = 0; }
        if (p->cyc[k]) { __atomic_fetch_add(&g_cyc[k], p->cyc[k], __ATOMIC_RELAXED); p->cyc[k] = 0; }
    }
    p->flush_at = now + flush_cycles;
}

static uint64_t k_n[HAO_PK_N], k_cyc[HAO_PK_N], k_pn[HAO_PK_N], k_pcyc[HAO_PK_N];
static const char *const k_names[HAO_PK_N] = {
    "mach_vm_region (guest block to native)", "mach_vm_region (callback structure)",
    "mach_vm_region_recurse (host-code check)", "dladdr (host-code check)", "dladdr (first-call bind)",
    "mach_vm_read_overwrite (safe reads)",
};
void hao_perf_kcall(unsigned site, uint64_t cycles)
{
    __atomic_fetch_add(&k_n[site], 1, __ATOMIC_RELAXED);
    __atomic_fetch_add(&k_cyc[site], cycles, __ATOMIC_RELAXED);
}

void hao_perf_thread_end(hao_perf_thread *p)
{
    hao_perf_to(p, p->state);   /* the time since the last transition */
    hao_perf_flush(p, hao_perf_now());
}

/* ------------------------------------------------------------ per-target tables */

#define SITES 8192
typedef struct { uint64_t key, n, cyc, xcyc, pn, pcyc, pxcyc; } site;
static site native_sites[SITES], callback_sites[SITES], read_sites[SITES];
static uint64_t sites_full;

static void site_add(site *tab, uint64_t key, uint64_t cycles, uint64_t exclusive)
{
    if (!key) return;
    for (uint32_t k = 0, h = (uint32_t)((key * 0x9E3779B97F4A7C15ull) >> 53) & (SITES - 1); k < 64; k++) {
        site *s = &tab[(h + k) & (SITES - 1)];
        uint64_t cur = __atomic_load_n(&s->key, __ATOMIC_ACQUIRE), zero = 0;
        if (cur == 0 && __atomic_compare_exchange_n(&s->key, &zero, key, false, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE)) cur = key;
        else if (cur == 0) cur = zero;
        if (cur == key) {
            __atomic_fetch_add(&s->n, 1, __ATOMIC_RELAXED);
            __atomic_fetch_add(&s->cyc, cycles, __ATOMIC_RELAXED);
            __atomic_fetch_add(&s->xcyc, exclusive, __ATOMIC_RELAXED);
            return;
        }
    }
    __atomic_fetch_add(&sites_full, 1, __ATOMIC_RELAXED);
}

void hao_perf_native_site(uint64_t pc, uint64_t cycles, uint64_t exclusive) { site_add(native_sites, pc, cycles, exclusive); }
void hao_perf_callback_site(uint64_t target, uint64_t cycles) { site_add(callback_sites, target, cycles, cycles); }
void hao_perf_vmread(uint64_t caller, uint64_t cycles)
{
    hao_perf_kcall(HAO_PK_VMREAD, cycles);
    site_add(read_sites, caller, cycles, cycles);
}

typedef struct { uint64_t key, n, cyc, xcyc; } site_delta;
static bool sort_exclusive;
static int delta_cmp(const void *a, const void *b)
{
    const site_delta *p = a, *q = b;
    uint64_t x = sort_exclusive ? p->xcyc : p->cyc, y = sort_exclusive ? q->xcyc : q->cyc;
    return x < y ? 1 : x > y ? -1 : 0;
}

static const char *requirement_name(uint64_t desc)
{
    Dl_info di = {0};
    return dladdr((void *)(uintptr_t)desc, &di) && di.dli_sname ? di.dli_sname : "(unnamed requirement)";
}

static void print_sites(FILE *f, site *tab, bool native, const char *what)
{
    static site_delta d[SITES];
    unsigned nd = 0;
    for (unsigned k = 0; k < SITES; k++) {
        uint64_t key = __atomic_load_n(&tab[k].key, __ATOMIC_ACQUIRE);
        if (!key) continue;
        uint64_t n = __atomic_load_n(&tab[k].n, __ATOMIC_RELAXED), c = __atomic_load_n(&tab[k].cyc, __ATOMIC_RELAXED),
                 x = __atomic_load_n(&tab[k].xcyc, __ATOMIC_RELAXED);
        if (n == tab[k].pn) continue;
        d[nd++] = (site_delta){key, n - tab[k].pn, c - tab[k].pcyc, x - tab[k].pxcyc};
        tab[k].pn = n;
        tab[k].pcyc = c;
        tab[k].pxcyc = x;
    }
    if (!nd) return;
    for (int pass = 0; pass < (native ? 2 : 1); pass++) {
    sort_exclusive = pass == 1;
    qsort(d, nd, sizeof d[0], delta_cmp);
    if (sort_exclusive)
        fprintf(f, "hao-perf: top %s by exclusive time, nested callbacks excluded (count, exclusive ms, inclusive ms, target):\n", what);
    else
        fprintf(f, "hao-perf: top %s by time (count, total ms, avg ns, target):\n", what);
    for (unsigned k = 0; k < nd && k < (sort_exclusive ? 40u : 20u); k++) {
        if (sort_exclusive)
            fprintf(f, "hao-perf:   %10llu %10.3f %10.3f  ", (unsigned long long)d[k].n, d[k].xcyc * ns_per_cycle / 1e6,
                    d[k].cyc * ns_per_cycle / 1e6);
        else
            fprintf(f, "hao-perf:   %10llu %10.3f %8.0f  ", (unsigned long long)d[k].n, d[k].cyc * ns_per_cycle / 1e6,
                    d[k].cyc * ns_per_cycle / (double)d[k].n);
        if (native) {
            Dl_info di = {0};
            bool found = dladdr((void *)(uintptr_t)d[k].key, &di);
            const char *fn = found && di.dli_fname ? (strrchr(di.dli_fname, '/') ? strrchr(di.dli_fname, '/') + 1 : di.dli_fname) : "?";
            if (found && di.dli_sname)
                fprintf(f, "%s`%s+%#llx\n", fn, di.dli_sname, (unsigned long long)(d[k].key - (uint64_t)(uintptr_t)di.dli_saddr));
            else
                fprintf(f, "%s %#llx\n", fn, (unsigned long long)d[k].key);
        } else {
            hao_image *im = hao_image_for_code(d[k].key);
            const char *p = im ? (strrchr(im->path, '/') ? strrchr(im->path, '/') + 1 : im->path) : "?";
            bool override = false;
            uint64_t desc = hao_swiftmeta_callee_descriptor(d[k].key, &override);
            const char *own = hao_guest_symbol_at(d[k].key);
            fprintf(f, "%s %#llx %s req=%s sym=%s\n", p, (unsigned long long)(im ? d[k].key - im->slide : d[k].key),
                    desc ? (override ? "override" : "witness") : "plain", desc ? requirement_name(desc) : "-", own ? own : "-");
        }
    }
    }
    if (native) return;
    /* callbacks by the Swift requirement the target implements */
    enum { REQS = 256 };
    static struct { const char *req; uint64_t n, cyc; } rq[REQS];
    unsigned nr = 0;
    for (unsigned k = 0; k < nd; k++) {
        bool override = false;
        uint64_t desc = hao_swiftmeta_callee_descriptor(d[k].key, &override);
        const char *req = desc ? requirement_name(desc) : "(not a Swift requirement)";
        unsigned j = 0;
        while (j < nr && strcmp(rq[j].req, req)) j++;
        if (j == nr) {
            if (nr == REQS) continue;
            rq[nr++] = (typeof(rq[0])){req, 0, 0};
        }
        rq[j].n += d[k].n;
        rq[j].cyc += d[k].cyc;
    }
    for (unsigned a = 0; a < nr; a++)
        for (unsigned b = a + 1; b < nr; b++)
            if (rq[b].cyc > rq[a].cyc) { typeof(rq[0]) x = rq[a]; rq[a] = rq[b]; rq[b] = x; }
    fprintf(f, "hao-perf: callbacks by Swift requirement (count, total ms, requirement):\n");
    for (unsigned a = 0; a < nr && a < 40; a++)
        fprintf(f, "hao-perf:   %10llu %10.3f  %s\n", (unsigned long long)rq[a].n, rq[a].cyc * ns_per_cycle / 1e6, rq[a].req);
}

/* ------------------------------------------------------------ report */

static pthread_mutex_t report_lock = PTHREAD_MUTEX_INITIALIZER;
void hao_perf_fork_child(void) { report_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER; }
static uint64_t prev_acc[HAO_PS_N], prev_n[HAO_PE_N], prev_cyc[HAO_PE_N], prev_tsc;
static struct timeval prev_user, prev_sys;
static unsigned snapshot_no;

static double tv_s(struct timeval a, struct timeval b) { return (double)(a.tv_sec - b.tv_sec) + (a.tv_usec - b.tv_usec) / 1e6; }

static void report(const char *why)
{
    pthread_mutex_lock(&report_lock);
    hao_thread *self = hao_current_peek();
    if (self) hao_perf_thread_end(&self->perf);   /* this thread's own numbers (the exit report) */
    uint64_t now = hao_perf_now();
    struct rusage ru;
    getrusage(RUSAGE_SELF, &ru);
    double wall = (now - prev_tsc) * ns_per_cycle / 1e9;
    hao_diag_blk blk;
    FILE *f = hao_diag_block(&blk);
    unsigned no = ++snapshot_no;
    fprintf(f, "hao-perf: %s[%d] snapshot %u (%s): %.3f s since the %s, cpu %.3f s (user %.3f, sys %.3f), threads %llu\n",
            getprogname(), (int)getpid(), no, why, wall, no > 1 ? "last snapshot" : "start",
            tv_s(ru.ru_utime, prev_user) + tv_s(ru.ru_stime, prev_sys), tv_s(ru.ru_utime, prev_user),
            tv_s(ru.ru_stime, prev_sys), (unsigned long long)hao_threads_live);
    double cpu = tv_s(ru.ru_utime, prev_user) + tv_s(ru.ru_stime, prev_sys), state_ms[HAO_PS_N];
    uint64_t ev_n[HAO_PE_N] = {0};
    double ev_ms[HAO_PE_N] = {0};
    fprintf(f, "hao-perf: time ms, all threads:");
    for (int k = 0; k < HAO_PS_N; k++) {
        uint64_t v = __atomic_load_n(&g_acc[k], __ATOMIC_RELAXED);
        state_ms[k] = (v - prev_acc[k]) * ns_per_cycle / 1e6;
        fprintf(f, " %s %.3f", state_names[k], state_ms[k]);
        prev_acc[k] = v;
    }
    fprintf(f, " (native includes waits)\n");
    fprintf(f, "hao-perf: %-20s %12s %10s %12s %9s\n", "event", "count", "per s", "total ms", "avg ns");
    for (int k = 0; k < HAO_PE_N; k++) {
        uint64_t n = __atomic_load_n(&g_n[k], __ATOMIC_RELAXED), c = __atomic_load_n(&g_cyc[k], __ATOMIC_RELAXED);
        uint64_t dn = n - prev_n[k], dc = c - prev_cyc[k];
        prev_n[k] = n;
        prev_cyc[k] = c;
        ev_n[k] = dn;
        ev_ms[k] = dc * ns_per_cycle / 1e6;
        if (!dn) continue;
        if (dc)
            fprintf(f, "hao-perf: %-20s %12llu %10.0f %12.3f %9.0f\n", event_names[k], (unsigned long long)dn,
                    wall > 0 ? dn / wall : 0, dc * ns_per_cycle / 1e6, dc * ns_per_cycle / (double)dn);
        else
            fprintf(f, "hao-perf: %-20s %12llu %10.0f\n", event_names[k], (unsigned long long)dn, wall > 0 ? dn / wall : 0);
    }
    bool khead = false;
    for (int k = 0; k < HAO_PK_N; k++) {
        uint64_t n = __atomic_load_n(&k_n[k], __ATOMIC_RELAXED), c = __atomic_load_n(&k_cyc[k], __ATOMIC_RELAXED);
        uint64_t dn = n - k_pn[k], dc = c - k_pcyc[k];
        k_pn[k] = n;
        k_pcyc[k] = c;
        if (!dn) continue;
        if (!khead) { fprintf(f, "hao-perf: kernel and dyld queries by hao (count, per s, total ms, avg ns, site):\n"); khead = true; }
        fprintf(f, "hao-perf:   %10llu %8.0f %10.3f %9.0f  %s\n", (unsigned long long)dn, wall > 0 ? dn / wall : 0,
                dc * ns_per_cycle / 1e6, dc * ns_per_cycle / (double)dn, k_names[k]);
    }
    if (hao_use_jit) hao_jit_perf_report(f, ns_per_cycle);
    hao_swiftmeta_perf_report(f, ns_per_cycle);
    print_sites(f, native_sites, true, "native targets");
    print_sites(f, callback_sites, false, "callback targets");
    print_sites(f, read_sites, true, "callers of guarded reads that went to the kernel");
    uint64_t full = __atomic_load_n(&sites_full, __ATOMIC_RELAXED);
    if (full) fprintf(f, "hao-perf: %llu crossings not in the target tables (full)\n", (unsigned long long)full);
    /* the totals again, one line for tools (names above; events with a count only: [count, ms]) */
    fprintf(f, "hao-perf-json: {\"process\":\"%s\",\"pid\":%d,\"snapshot\":%u,\"why\":\"%s\",\"wall_s\":%.6f,\"cpu_s\":%.6f,\"ms\":{",
            getprogname(), (int)getpid(), no, why, wall, cpu);
    for (int k = 0; k < HAO_PS_N; k++) fprintf(f, "%s\"%s\":%.3f", k ? "," : "", state_names[k], state_ms[k]);
    fprintf(f, "},\"events\":{");
    for (int k = 0, first = 1; k < HAO_PE_N; k++)
        if (ev_n[k]) { fprintf(f, "%s\"%s\":[%llu,%.3f]", first ? "" : ",", event_names[k], (unsigned long long)ev_n[k], ev_ms[k]); first = 0; }
    fprintf(f, "}}\n");
    hao_diag_block_end(&blk);
    prev_tsc = now;
    prev_user = ru.ru_utime;
    prev_sys = ru.ru_stime;
    pthread_mutex_unlock(&report_lock);
}

static void report_exit(void) { report("exit"); }

static void *snapshot_thread(void *arg)
{
    int fd = (int)(intptr_t)arg;
    hao_signals_block_async();
    for (;;) {
        int32_t tok;
        ssize_t r = read(fd, &tok, sizeof tok);
        if (r == (ssize_t)sizeof tok) report("notify");
        else if (r < 0 && errno == EINTR) continue;
        else return NULL;
    }
}

void hao_perf_init(void)
{
    static int done;
    if (!hao_opt.perf || done++) return;
    uint64_t hz = 0;
    size_t n = sizeof hz;
    if (sysctlbyname("machdep.tsc.frequency", &hz, &n, NULL, 0) == 0 && hz > 1000000) {
        ns_per_cycle = 1e9 / (double)hz;
        flush_cycles = hz / 1000;
    }
    prev_tsc = hao_perf_now();
    struct rusage ru;
    getrusage(RUSAGE_SELF, &ru);
    prev_user = ru.ru_utime;
    prev_sys = ru.ru_stime;
    atexit(report_exit);
    int fd = -1, token;
    if (notify_register_file_descriptor(HAO_PERF_NOTIFY, &fd, 0, &token) != NOTIFY_STATUS_OK) {
        hao_diag_prefix(HAO_DIAG);
        fprintf(HAO_DIAG, "hao-perf: cannot register %s: reports at exit only\n", HAO_PERF_NOTIFY);
        return;
    }
    pthread_t th;
    if (pthread_create(&th, NULL, snapshot_thread, (void *)(intptr_t)fd) == 0) pthread_detach(th);
}
