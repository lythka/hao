/* The host CPU as arm64 code sees it (src/translate/hostcpu.c): sysctl by name, by MIB and through sysctlnametomib,
 * the size and short-buffer protocol, host_info's basic info and preferred user architecture, uname's
 * machine and NXGetLocalArchInfo. On an arm64 Mac these are the machine's own values; under hao the same.
 * Then the process's own architecture: sysctl.proc_cputype and proc_translated, and
 * macho_arch_name_for_mach_header(NULL) and PROC_PIDARCHINFO against the program's own header (the
 * reference is arm64, the guest arm64e).
 * Argument "hw": only the machine's facts; "proc": only the process's own architecture (a native-cpu
 * program, src/translate/hostcpu.c, gets the machine's real hardware answers and keeps its own architecture). */
#include <errno.h>
#include <libproc.h>
#include <mach-o/arch.h>
#include <mach-o/utils.h>
#include <mach/mach.h>
#include <stdio.h>
#include <string.h>
#include <sys/sysctl.h>
#include <sys/utsname.h>
#include <unistd.h>

extern const struct mach_header *_NSGetMachExecuteHeader(void);

static void by_name(const char *n)
{
    int v = -1;
    size_t len = sizeof v;
    int r = sysctlbyname(n, &v, &len, NULL, 0);
    printf("%s: r=%d v=%d len=%zu\n", n, r, v, len);
}

int main(int argc, char **argv)
{
    const char *only = argc > 1 ? argv[1] : "";
    if (strcmp(only, "proc")) {
        by_name("hw.cputype");
        by_name("hw.cpusubtype");
        by_name("hw.optional.arm64");
        by_name("hw.optional.floatingpoint");
        by_name("hw.optional.neon");
        char m[32] = "";
        size_t len = sizeof m;
        printf("hw.machine: r=%d %s len=%zu\n", sysctlbyname("hw.machine", m, &len, NULL, 0), m, len);
        len = 0;
        printf("hw.machine size: r=%d len=%zu\n", sysctlbyname("hw.machine", NULL, &len, NULL, 0), len);
        char shortbuf[2];
        len = sizeof shortbuf;
        int r = sysctlbyname("hw.machine", shortbuf, &len, NULL, 0);
        printf("hw.machine short: r=%d errno=%s\n", r, r ? (errno == ENOMEM ? "ENOMEM" : "other") : "-");
        int mib[2] = {CTL_HW, HW_MACHINE};
        len = sizeof m;
        memset(m, 0, sizeof m);
        printf("CTL_HW.HW_MACHINE: r=%d %s\n", sysctl(mib, 2, m, &len, NULL, 0), m);
        const char *viamib[] = {"hw.cputype", "hw.cpusubtype", "hw.optional.arm64"};
        for (int k = 0; k < 3; k++) {
            int dyn[CTL_MAXNAME], v = -1;
            size_t n = CTL_MAXNAME, vl = sizeof v;
            int a = sysctlnametomib(viamib[k], dyn, &n);
            int b = a ? -9 : sysctl(dyn, (u_int)n, &v, &vl, NULL, 0);
            printf("%s via mib: %d %d v=%d\n", viamib[k], a, b, v);
        }
        host_basic_info_data_t hb;
        mach_msg_type_number_t cnt = HOST_BASIC_INFO_COUNT;
        kern_return_t kr = host_info(mach_host_self(), HOST_BASIC_INFO, (host_info_t)&hb, &cnt);
        printf("host_info basic: kr=%d cpu_type=%#x cpu_subtype=%d\n", kr, hb.cpu_type, hb.cpu_subtype);
        host_preferred_user_arch_data_t pa;
        cnt = HOST_PREFERRED_USER_ARCH_COUNT;
        kr = host_info(mach_host_self(), HOST_PREFERRED_USER_ARCH, (host_info_t)&pa, &cnt);
        printf("host_info preferred: kr=%d cpu_type=%#x cpu_subtype=%d\n", kr, pa.cpu_type, pa.cpu_subtype);
        struct utsname u;
        printf("uname: %d %s\n", uname(&u), u.machine);
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
        const NXArchInfo *ai = NXGetLocalArchInfo();
        printf("NXGetLocalArchInfo: %s %#x\n", ai ? ai->name : "NULL", ai ? ai->cputype : 0);
    }
    if (!strcmp(only, "hw")) return 0;
    int r;
    by_name("sysctl.proc_cputype");
    by_name("sysctl.proc_translated");
    const struct mach_header *mh = _NSGetMachExecuteHeader();
    const char *self = macho_arch_name_for_mach_header(NULL), *own = macho_arch_name_for_mach_header(mh);
    printf("macho_arch_name_for_mach_header(NULL): %s\n", self && own && !strcmp(self, own) ? "own header" : "other");
    struct proc_archinfo pa2 = {0, 0};
    r = proc_pidinfo(getpid(), PROC_PIDARCHINFO, 0, &pa2, sizeof pa2);
    printf("PROC_PIDARCHINFO: r=%d cputype=%#x subtype %s\n", r, pa2.p_cputype,
           pa2.p_cpusubtype == mh->cpusubtype ? "own header" : "other");
    return 0;
}
