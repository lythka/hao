/* The kernel's charged footprint, without acquiring a target task port.
 *
 * ledger(LEDGER_ENTRY_INFO) supplies phys_footprint and page_table. The
 * per-inspector vm.self_region_footprint sysctl makes PROC_PIDREGIONINFO
 * count charged PMap pages, not all dirty pages of backing objects. Set the
 * per-thread reporting page size explicitly to 4096 on both host targets.
 * These interfaces are described by XNU's kern/ledger.h, vm/vm_map.c and
 * bsd/vm/vm_unix.c. No system-wide setting or target state is changed.
 *
 * Only exclusive, nonshared Rosetta regions are subtracted, and each object
 * is counted at most once. Shared/aliased regions, unmapped charges, page
 * tables and unrecognized memory stay charged. Thus uncertainty increases
 * the reported hao overhead. This is stricter than footprint(1)'s category
 * sum, which can be smaller than its auxiliary kernel phys_footprint value.
 */
#include <errno.h>
#include <inttypes.h>
#include <libproc.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <mach/vm_statistics.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/proc_info.h>
#include <sys/sysctl.h>
#include <unistd.h>

/* Private syscall ABI; the SDK does not install kern/ledger.h. */
extern int ledger(int command, void *arg1, void *arg2, void *arg3);
enum { LEDGER_ENTRY_INFO = 1, LEDGER_TEMPLATE_INFO = 2, MAX_ENTRIES = 256, MAX_OBJECTS = 4096, REPORT_PAGE = 4096 };
struct ledger_name { char name[32], group[32], units[32]; };
struct ledger_value { int64_t balance, credit, debit; uint64_t limit, refill_period, last_refill; };
struct measurement { uint64_t total, tables, rosetta, regions; };

static int configure(void)
{
    int value = 1;
    if (sysctlbyname("vm.self_region_footprint", NULL, NULL, &value, sizeof value)) return -1;
    value = REPORT_PAGE;
    return sysctlbyname("vm.self_region_page_size", NULL, NULL, &value, sizeof value);
}

static int measure(pid_t pid, struct measurement *m)
{
    struct ledger_name names[MAX_ENTRIES] = {0};
    struct ledger_value values[MAX_ENTRIES] = {0};
    int64_t count = MAX_ENTRIES;
    int fp = -1, pt = -1;
    memset(m, 0, sizeof *m);
    if (ledger(LEDGER_TEMPLATE_INFO, names, &count, NULL) || count < 1 || count > MAX_ENTRIES) return -1;
    for (int k = 0; k < count; k++) {
        if (!memchr(names[k].name, 0, sizeof names[k].name) ||
            !memchr(names[k].units, 0, sizeof names[k].units)) return -1;
        if (strcmp(names[k].units, "bytes")) continue;
        if (!strcmp(names[k].name, "phys_footprint")) fp = k;
        if (!strcmp(names[k].name, "page_table")) pt = k;
    }
    if (fp < 0 || pt < 0) { errno = ENOTSUP; return -1; }

    uint64_t address = 0;
    uint32_t objects[MAX_OBJECTS];
    unsigned nobjects = 0;
    for (;;) {
        struct proc_regioninfo r = {0};
        int n = proc_pidinfo(pid, PROC_PIDREGIONINFO, address, &r, sizeof r);
        if (n != sizeof r) {
            if (!n && errno == EINVAL && m->regions) break;  /* end of the map */
            return -1;
        }
        if (++m->regions > 1000000 || !r.pri_size || r.pri_address < address ||
            r.pri_size > UINT64_MAX - r.pri_address) { errno = EOVERFLOW; return -1; }
        if (r.pri_user_tag >= VM_MEMORY_ROSETTA && r.pri_user_tag <= VM_MEMORY_ROSETTA_10 &&
            r.pri_share_mode == SM_PRIVATE && !r.pri_flags && r.pri_obj_id) {
            unsigned k = 0;
            while (k < nobjects && objects[k] != r.pri_obj_id) k++;
            if (k == nobjects) {
                if (nobjects == MAX_OBJECTS) { errno = EOVERFLOW; return -1; }
                objects[nobjects++] = r.pri_obj_id;
                m->rosetta += ((uint64_t)r.pri_pages_dirtied + r.pri_pages_swapped_out) * REPORT_PAGE;
            }
        }
        address = r.pri_address + r.pri_size;
    }
    if (ledger(LEDGER_ENTRY_INFO, (void *)(intptr_t)pid, values, &count) || count <= fp || count <= pt ||
        values[fp].balance < 0 || values[pt].balance < 0) return -1;
    m->total = (uint64_t)values[fp].balance;
    m->tables = (uint64_t)values[pt].balance;
    if (m->rosetta > m->total || m->tables > m->total - m->rosetta) { errno = ERANGE; return -1; }
    return 0;
}

/* Independent allocation controls: ordinary touched memory must stay charged,
 * a known exclusive Rosetta-tagged allocation establishes page-count units,
 * and a second mapping of it must never produce a second deduction. */
static int self_test(void)
{
    const uint64_t ordinary_size = 8 * 1024 * 1024, tagged_size = 4 * 1024 * 1024;
    const uint64_t slack = 256 * 1024;  /* inspector stack/page-table growth */
    struct measurement before, ordinary, tagged, aliased;
    mach_vm_address_t a = 0, b = 0, alias = 0;
    mach_port_t entry = MACH_PORT_NULL;
    int failed = 1;
    if (measure(getpid(), &before) || measure(getpid(), &before)) goto done;
    if (mach_vm_allocate(mach_task_self(), &a, ordinary_size, VM_FLAGS_ANYWHERE) != KERN_SUCCESS) goto done;
    memset((void *)(uintptr_t)a, 0x5a, ordinary_size);
    if (measure(getpid(), &ordinary) || ordinary.total < before.total + ordinary_size ||
        ordinary.total > before.total + ordinary_size + slack ||
        ordinary.total - ordinary.rosetta < before.total - before.rosetta + ordinary_size - slack) goto done;
    if (mach_vm_allocate(mach_task_self(), &b, tagged_size,
                         VM_FLAGS_ANYWHERE | VM_MAKE_TAG(VM_MEMORY_ROSETTA)) != KERN_SUCCESS) goto done;
    memset((void *)(uintptr_t)b, 0xa5, tagged_size);
    if (measure(getpid(), &tagged) || tagged.total < ordinary.total + tagged_size ||
        tagged.total > ordinary.total + tagged_size + slack ||
        tagged.rosetta < ordinary.rosetta + tagged_size - slack ||
        tagged.rosetta > ordinary.rosetta + tagged_size + slack) goto done;
    struct proc_regioninfo region;
    if (proc_pidinfo(getpid(), PROC_PIDREGIONINFO, b, &region, sizeof region) != sizeof region ||
        region.pri_address != b || (uint64_t)region.pri_pages_dirtied * REPORT_PAGE != tagged_size) goto done;
    memory_object_size_t size = tagged_size;
    if (mach_make_memory_entry_64(mach_task_self(), &size, b, VM_PROT_READ | VM_PROT_WRITE,
                                 &entry, MACH_PORT_NULL) != KERN_SUCCESS || size != tagged_size) goto done;
    if (mach_vm_map(mach_task_self(), &alias, tagged_size, 0,
                    VM_FLAGS_ANYWHERE | VM_MAKE_TAG(VM_MEMORY_ROSETTA), entry, 0, FALSE,
                    VM_PROT_READ | VM_PROT_WRITE, VM_PROT_READ | VM_PROT_WRITE, VM_INHERIT_NONE) != KERN_SUCCESS) goto done;
    if (measure(getpid(), &aliased) || aliased.rosetta > tagged.rosetta + slack ||
        aliased.total - aliased.rosetta + slack < tagged.total - tagged.rosetta) goto done;
    printf("footprint measurement controls: PASS (ordinary charge, 4096-byte reporting units, alias counted at most once)\n");
    failed = 0;
done:
    if (alias) mach_vm_deallocate(mach_task_self(), alias, tagged_size);
    if (entry) mach_port_deallocate(mach_task_self(), entry);
    if (b) mach_vm_deallocate(mach_task_self(), b, tagged_size);
    if (a) mach_vm_deallocate(mach_task_self(), a, ordinary_size);
    if (failed) fprintf(stderr, "footprint measurement controls: FAIL\n");
    return failed;
}

int main(int argc, char **argv)
{
    if (configure()) { perror("footprint inspector configuration"); return 1; }
    if (argc == 2 && !strcmp(argv[1], "--self-test")) return self_test();
    if (argc != 4 || strcmp(argv[1], "-j")) return 2;
    char *end;
    long pid = strtol(argv[3], &end, 10);
    if (!*argv[3] || *end || pid <= 0 || pid > INT32_MAX) return 2;
    struct measurement m;
    if (measure((pid_t)pid, &m)) { perror("footprint kernel measurement"); return 1; }
    FILE *f = fopen(argv[2], "w");
    if (!f) { perror("footprint measurement output"); return 1; }
    fprintf(f, "{\"reporter\":\"kernel-ledger-exclusive-rosetta-v1\",\"reporting_page_size\":%u,"
               "\"regions\":%" PRIu64 ",\"pid\":%ld,\"total_bytes\":%" PRIu64 ","
               "\"charged_bytes\":%" PRIu64 ",\"page_table_bytes\":%" PRIu64 ",\"rosetta_bytes\":%" PRIu64 "}\n",
            REPORT_PAGE, m.regions, pid, m.total, m.total - m.rosetta, m.tables, m.rosetta);
    return fclose(f) != 0;
}
