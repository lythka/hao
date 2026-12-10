/*
 * hao — the host CPU as translated code sees it.
 *
 * hao runs arm64 programs, and to them the machine is an arm64 one: native
 * arm64 code gets CPU_TYPE_ARM64 / CPU_SUBTYPE_ARM64E from host_info and
 * sysctl, "arm64" from uname, hw.optional.arm64 = 1. Answered with the Intel
 * values, programs that choose an architecture from the host decide
 * against their own (CoreSimulator's sim_host_arch found no architecture an
 * "x86_64 host" could run in an arm64-only simulator runtime and indexed an
 * empty array). These guest imports answer as an arm64e Mac does; every other
 * name and every native caller (hao included) still sees the real machine.
 * The model, brand string and CPU family stay this machine's: they name the
 * hardware, not an architecture.
 *
 * A program the user lists in native-cpu (below) is answered with the
 * machine's real CPU instead: the hardware names (hw.*, host_info, uname,
 * NXGetLocalArchInfo) are passed through. Xcode's SwiftUI previews build for
 * the CPU it is told of and run it in Apple's native agent; told x86_64, they
 * run natively, told arm64, the agent cannot load them.
 *
 *   sysctlbyname / sysctl / sysctlnametomib: the names below. A name that
 *     does not exist natively (hw.optional.arm64) gets a MIB under an unused
 *     top-level number so that sysctlnametomib + sysctl works as natively.
 *   host_info: HOST_BASIC_INFO's cpu_type and cpu_subtype, and
 *     HOST_PREFERRED_USER_ARCH.
 *   uname: utsname.machine.
 *   NXGetLocalArchInfo: arm64e's NXArchInfo.
 *
 * and the process's own architecture is the guest's, not hao's x86_64 one
 * (Xcode's SwiftPM built package manifests for the architecture
 * macho_arch_name_for_mach_header(NULL) named, x86_64, and could not link
 * them against its arm64-only PackageDescription):
 *   sysctl: sysctl.proc_cputype (CPU_TYPE_ARM64) and sysctl.proc_translated
 *     (0: not under Rosetta, as an arm64 process natively).
 *   macho_arch_name_for_mach_header(NULL): the guest main executable's name.
 *   proc_pidinfo(own pid, PROC_PIDARCHINFO): the guest main executable's
 *     cputype and cpusubtype, as the kernel reports the slice it ran.
 */
#include "hao/runtime.h"
#include "hao/bridge.h"
#include <errno.h>
#include <libproc.h>
#include <pwd.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/stat.h>
#include <mach-o/arch.h>
#include <mach-o/utils.h>
#include <mach/mach.h>
#include <pthread.h>
#include <string.h>
#include <sys/sysctl.h>
#include <sys/utsname.h>
#include <unistd.h>

#define HAO_CPU_TYPE    CPU_TYPE_ARM64
#define HAO_CPU_SUBTYPE CPU_SUBTYPE_ARM64E
#define HOSTCPU_MIB_TOP 0x6861      /* no xnu top-level sysctl number; marks a name that exists only here */

/* hw: a fact about the machine, passed through for a native-cpu program; the rest describe the process */
static const struct { const char *name; int32_t ival; const char *sval; bool hw; } names[] = {
    {"hw.cputype", HAO_CPU_TYPE, NULL, true},
    {"hw.cpusubtype", HAO_CPU_SUBTYPE, NULL, true},
    {"hw.machine", 0, "arm64", true},
    {"hw.optional.arm64", 1, NULL, true},
    {"hw.optional.floatingpoint", 1, NULL, true},
    {"hw.optional.neon", 1, NULL, true},
    {"sysctl.proc_cputype", HAO_CPU_TYPE, NULL, false},
    {"sysctl.proc_translated", 0, NULL, false},
};
#define NNAMES (sizeof names / sizeof *names)

/* the native MIB of each name, or {HOSTCPU_MIB_TOP, k}; built once (sysctlnametomib is cheap and stable) */
static struct { int mib[CTL_MAXNAME]; u_int len; } mibs[NNAMES];
static pthread_once_t mibs_once = PTHREAD_ONCE_INIT;
static void mibs_init(void)
{
    for (size_t k = 0; k < NNAMES; k++) {
        size_t len = CTL_MAXNAME;
        if (sysctlnametomib(names[k].name, mibs[k].mib, &len) == 0) mibs[k].len = (u_int)len;
        else { mibs[k].mib[0] = HOSTCPU_MIB_TOP; mibs[k].mib[1] = (int)k; mibs[k].len = 2; }
    }
}

/* The program is listed in native-cpu: hardware queries get the real machine (set once at startup) */
static bool native_cpu;   /* listed "real" (or with no keyword): the machine's own answers */
static bool arm_listed;   /* listed "arm64e": the arm64e host, whatever the entry route */

/* The arm64e host description is for a universal program deliberately run as ARM (a selected ARM app:
 * hao_app_domain_root, set on both entry routes), whose own code chooses an architecture from the host.
 * Every other translated program, macOS's own ARM-only daemons included, sees the machine it runs on:
 * kernelmanagerd picks this Mac's kernel collections from hw.cputype, and told "arm64e" it expects an
 * Apple silicon auxiliary kernel collection, traps, and the kernel panics. A selected app listed in
 * native-cpu "real" also sees the machine, and any program listed "arm64e" gets the arm64e host. Read at each query: the CLI route records the app after the
 * signature check that runs hao_hostcpu_choose. */
static bool real_cpu(void)
{
    if (native_cpu) return true;
    if (arm_listed) return false;
    return !hao_app_domain_root[0] && !hao_opt.arm_app_host;
}

/* native-cpu: one signing identifier per line, optionally followed by a Team ID that must also
 * match ("#" starts a comment). Read from /Library/Application Support/hao (owned by root) and,
 * for a user account's process (uid FIRST_USER_UID or above) that is not set-ID, the user's own
 * ~/Library/Application Support/hao (owned by the user or root). It is the user's file, not the environment, so entitled programs read it too.
 * Neither may be writable by group or others. It changes only what the program is told about the
 * CPU, so it is the user's choice; no file, no change. A line may end in "arm64e" to give the program
 * the arm64e host even though it is not a selected ARM app (CoreSimulatorService chooses the simulator
 * runtime's architecture from the host), or "real" (the default) for the machine's own answers. */
#define NATIVE_CPU_REL "Library/Application Support/hao/native-cpu"
#define FIRST_USER_UID 501   /* macOS gives a user account this uid or above; below are system and role accounts */

/* The host a list names for this program: LIST_NONE (no line for it), LIST_REAL or LIST_ARM64E. A line is
 * "IDENTIFIER [TEAMID] [real|arm64e]": the keyword defaults to real, a Team ID must match the program's,
 * the first line that matches decides. */
enum { LIST_NONE, LIST_REAL, LIST_ARM64E };
static int listed_in(const char *path, uid_t owner, const char *ident, const char *team)
{
    struct stat st;
    FILE *f = fopen(path, "r");
    if (!f) return LIST_NONE;
    int hit = LIST_NONE;
    if (fstat(fileno(f), &st) != 0 || !S_ISREG(st.st_mode) || (st.st_uid != owner && st.st_uid != 0) ||
        (st.st_mode & (S_IWGRP | S_IWOTH))) {
        hao_diag_prefix(HAO_DIAG);
        fprintf(HAO_DIAG, "%s ignored: it must be a file owned by %s and not writable by others\n", path,
                owner ? "you or root" : "root");
        fclose(f);
        return LIST_NONE;
    }
    char line[512];
    while (hit == LIST_NONE && fgets(line, sizeof line, f)) {
        char *h = strchr(line, '#');
        if (h) *h = 0;
        char *save = NULL, *id = strtok_r(line, " \t\r\n", &save);
        if (!id || strcmp(id, ident)) continue;
        int want = LIST_REAL;
        bool ok = true;
        for (char *w; (w = strtok_r(NULL, " \t\r\n", &save));) {
            if (!strcmp(w, "real")) want = LIST_REAL;
            else if (!strcmp(w, "arm64e")) want = LIST_ARM64E;
            else ok = ok && team && !strcmp(w, team);   /* a Team ID */
        }
        if (ok) hit = want;
    }
    fclose(f);
    return hit;
}

void hao_hostcpu_choose(const hao_codesig *s)
{
    if (!s || !s->cd || !s->ident) return;
    char p[1200];
    int got;
    if (hao_opt.native_cpu_dir[0]) {   /* HAO_NATIVE_CPU_DIR, a test switch: a list of the user's */
        snprintf(p, sizeof p, "%s/native-cpu", hao_opt.native_cpu_dir);
        got = listed_in(p, getuid(), s->ident, s->team);
    } else {
        got = listed_in("/" NATIVE_CPU_REL, 0, s->ident, s->team);
        /* A user's own list only for a user's process: getpwuid asks opendirectoryd, which a daemon
         * started at boot (xpcproxy for every daemon, opendirectoryd's own included) must not wait for,
         * or none starts. System and role accounts (uid below FIRST_USER_UID) use the root list alone. */
        struct passwd *pw = got != LIST_NONE || hao_env_tier() == HAO_ENV_SETUGID || getuid() < FIRST_USER_UID ? NULL : getpwuid(getuid());
        if (pw && pw->pw_dir && pw->pw_dir[0] == '/') {
            snprintf(p, sizeof p, "%s/" NATIVE_CPU_REL, pw->pw_dir);
            got = listed_in(p, getuid(), s->ident, s->team);
        }
    }
    native_cpu = got == LIST_REAL;
    arm_listed = got == LIST_ARM64E;
    if (got != LIST_NONE && hao_opt.verbose) {
        hao_diag_prefix(HAO_DIAG);
        fprintf(HAO_DIAG, "native-cpu: %s is told %s\n", s->ident, native_cpu ? "the machine's own CPU" : "an arm64e host");
    }
}

static long by_name(const char *name)
{
    for (size_t k = 0; name && k < NNAMES; k++)
        if (!strcmp(name, names[k].name)) return real_cpu() && names[k].hw ? -1 : (long)k;
    return -1;
}

static long by_mib(const int *mib, u_int len)
{
    if (!mib || !len) return -1;
    pthread_once(&mibs_once, mibs_init);
    for (size_t k = 0; k < NNAMES; k++)
        if (mibs[k].len == len && !memcmp(mibs[k].mib, mib, len * sizeof *mib)) return real_cpu() && names[k].hw ? -1 : (long)k;
    return -1;
}

/* sysctl's read protocol for name k: size query, short buffer (ENOMEM, as xnu: the length is set), copy.
 * A write is refused as a read-only node refuses it. */
static int answer(long k, void *oldp, size_t *oldlenp, const void *newp)
{
    if (newp) { errno = EPERM; return -1; }
    int32_t iv = names[k].ival;
    const void *src = names[k].sval ? (const void *)names[k].sval : (const void *)&iv;
    size_t n = names[k].sval ? strlen(names[k].sval) + 1 : sizeof iv;
    if (!oldlenp) { errno = EINVAL; return -1; }
    if (!oldp) { *oldlenp = n; return 0; }
    if (*oldlenp < n) { *oldlenp = n; errno = ENOMEM; return -1; }
    memcpy(oldp, src, n);
    *oldlenp = n;
    return 0;
}

#define PTR(v) ((void *)(uintptr_t)hao_tbi(v))

/* the guest's main executable, where the process's own architecture is read */
static const struct mach_header *guest_main(void)
{
    return hao_main_image ? (const struct mach_header *)(uintptr_t)hao_main_image->base : NULL;
}

enum { HC_SYSCTLBYNAME, HC_SYSCTL, HC_NAMETOMIB, HC_HOST_INFO, HC_UNAME, HC_LOCALARCH, HC_ARCHNAME, HC_PIDINFO };
static void trap_hostcpu(hao_thread *t, uint64_t which)
{
    uint64_t *x = t->cpu.x;
    switch (which) {
    case HC_SYSCTLBYNAME: {
        const char *name = PTR(x[0]);
        long k = by_name(name);
        int r = k >= 0 ? answer(k, PTR(x[1]), PTR(x[2]), PTR(x[3]))
                       : sysctlbyname(name, PTR(x[1]), PTR(x[2]), PTR(x[3]), (size_t)x[4]);
        x[0] = (uint64_t)(int64_t)r;
        return;
    }
    case HC_SYSCTL: {
        int *mib = PTR(x[0]);
        u_int len = (u_int)x[1];
        long k = by_mib(mib, len);
        int r = k >= 0 ? answer(k, PTR(x[2]), PTR(x[3]), PTR(x[4]))
                       : sysctl(mib, len, PTR(x[2]), PTR(x[3]), PTR(x[4]), (size_t)x[5]);
        x[0] = (uint64_t)(int64_t)r;
        return;
    }
    case HC_NAMETOMIB: {
        const char *name = PTR(x[0]);
        int *mibp = PTR(x[1]);
        size_t *sizep = PTR(x[2]);
        long k = by_name(name);
        int r;
        if (k < 0) r = sysctlnametomib(name, mibp, sizep);
        else {
            pthread_once(&mibs_once, mibs_init);
            if (!sizep || !mibp) { errno = EINVAL; r = -1; }
            else if (*sizep < mibs[k].len) { errno = ENOMEM; r = -1; }
            else { memcpy(mibp, mibs[k].mib, mibs[k].len * sizeof *mibp); *sizep = mibs[k].len; r = 0; }
        }
        x[0] = (uint64_t)(int64_t)r;
        return;
    }
    case HC_HOST_INFO: {
        host_flavor_t flavor = (host_flavor_t)x[1];
        host_info_t info = PTR(x[2]);
        mach_msg_type_number_t *count = PTR(x[3]);
        kern_return_t kr = host_info((host_t)x[0], flavor, info, count);
        if (kr == KERN_SUCCESS && info && count && !real_cpu()) {
            if (flavor == HOST_BASIC_INFO && *count >= 5) {   /* max_cpus avail_cpus memory_size cpu_type cpu_subtype */
                ((host_basic_info_t)info)->cpu_type = HAO_CPU_TYPE;
                ((host_basic_info_t)info)->cpu_subtype = HAO_CPU_SUBTYPE;
            } else if (flavor == HOST_PREFERRED_USER_ARCH && *count >= 2) {
                ((host_preferred_user_arch_t)info)->cpu_type = HAO_CPU_TYPE;
                ((host_preferred_user_arch_t)info)->cpu_subtype = HAO_CPU_SUBTYPE;
            }
        }
        x[0] = (uint32_t)kr;
        return;
    }
    case HC_UNAME: {
        struct utsname *u = PTR(x[0]);
        int r = uname(u);
        if (r == 0 && !real_cpu()) strlcpy(u->machine, "arm64", sizeof u->machine);
        x[0] = (uint64_t)(int64_t)r;
        return;
    }
    case HC_LOCALARCH:
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
        x[0] = (uint64_t)(uintptr_t)(real_cpu() ? NXGetLocalArchInfo() : NXGetArchInfoFromCpuType(HAO_CPU_TYPE, HAO_CPU_SUBTYPE));
#pragma clang diagnostic pop
        return;
    case HC_ARCHNAME: {
        const struct mach_header *mh = PTR(x[0]);
        if (!mh) mh = guest_main();
        x[0] = (uint64_t)(uintptr_t)macho_arch_name_for_mach_header(mh);
        return;
    }
    case HC_PIDINFO: {
        int pid = (int)x[0], flavor = (int)x[1], size = (int)x[4];
        void *buf = PTR(x[3]);
        int r = proc_pidinfo(pid, flavor, x[2], buf, size);
        const struct mach_header *mh = guest_main();
        if (flavor == PROC_PIDARCHINFO && pid == getpid() && mh && buf && r >= (int)sizeof(struct proc_archinfo)) {
            ((struct proc_archinfo *)buf)->p_cputype = mh->cputype;
            ((struct proc_archinfo *)buf)->p_cpusubtype = mh->cpusubtype;
        }
        x[0] = (uint64_t)(int64_t)r;
        return;
    }
    }
}

static const struct { const char *name; uint64_t which; } traps[] = {
    {"_NXGetLocalArchInfo", HC_LOCALARCH},
    {"_host_info", HC_HOST_INFO},
    {"_macho_arch_name_for_mach_header", HC_ARCHNAME},
    {"_proc_pidinfo", HC_PIDINFO},
    {"_sysctl", HC_SYSCTL},
    {"_sysctlbyname", HC_SYSCTLBYNAME},
    {"_sysctlnametomib", HC_NAMETOMIB},
    {"_uname", HC_UNAME},
};
static hao_name_index traps_index = HAO_NAME_INDEX(traps, NULL);

bool hao_hostcpu_interpose(const char *name, uint64_t *addr)
{
    long k = hao_name_find(&traps_index, name);
    if (k < 0) return false;
    *addr = hao_trap_address(traps[k].name, trap_hostcpu, traps[k].which);
    return true;
}

void hao_hostcpu_interpose_names(hao_name_fn cb, void *ctx) { hao_name_each(&traps_index, cb, ctx); }
