/*
 * HaoExec — route arm64/arm64e-only executables to the hao translator on
 * an x86_64 XNU kernel ("reverse Rosetta" exec support).
 *
 * XNU activates images through a short table of activators (Mach-O, fat,
 * interpreter script, then a NULL terminator). HaoExec replaces only the
 * Mach-O slot. For an image with no x86_64 slice it hands the exec to XNU's
 * own `#!` path with a synthetic interpreter line, so argument/environment
 * copying and MAC policy checks are XNU's unmodified code:
 *
 *     /path/to/arm64-tool a b   ->   /usr/libexec/hao -- /path/to/arm64-tool a b
 *
 * ("--": the routed path is the program even if it looks like an option.)
 * hao re-presents the guest's argv to native code and runs it with the
 * native x86_64 libraries.
 *
 * What the `#!` route does NOT preserve (docs/security-model.md):
 *  - code identity: the process is /usr/libexec/hao, validated and
 *    attributed (TCC, sandbox, launchd) as hao. The guest's signature is
 *    checked by hao itself (src/guest_sig.c): invalid or unsigned code and
 *    non-Apple code claiming entitlements are refused. Anyone can also run
 *    /usr/libexec/hao directly, so hao must never be granted privileges.
 *  - setuid/setgid: XNU's shell activator clears them (kern.sugid_scripts=0);
 *    hao refuses such a program rather than run it unprivileged.
 *  - argv[0]: the `#!` path passes the exec path instead of the caller's
 *    argv[0].
 *  - interpreters: a script whose `#!` interpreter is itself an arm64-only
 *    program reaches this hook with IMGPF_INTERPRET set, and XNU cannot
 *    interpret twice, so that exec fails with EBADARCH. Programs that serve
 *    as interpreters (osascript, ...) must be embedded (tools/hao-embed).
 *
 * Every kernel-specific fact (UUID, table address, activator addresses in
 * the BootKC layout, the unslid addresses of the kernel functions this kext
 * calls) is stamped into __DATA,__hao_identity by kext/stamp_identity.py
 * from the BootKC the image boots, and is re-verified at load; an unstamped
 * or mismatched kext stays inactive. The kernel header is read only after
 * every stamped function gives the same slide, so a kext stamped for
 * another kernel never dereferences a guessed address.
 *
 * Controls:  sysctl kern.hao.enabled=0|1   (root; registered at the first exec)
 * Counters:  kern.hao.routed
 * The translator path is the compile-time constant HAO_INTERPRETER. It is
 * not a sysctl: a writable path would let one write redirect every arm64
 * exec on the machine, and would race the activator that reads it.
 *
 * Once the hook is installed the kext refuses to unload. Other threads call
 * the activator through the table slot with no reference on the kext, so no
 * counter kept inside the activator can tell when its text is unused: a
 * thread may have read the slot and not yet entered, or be in the epilogue
 * after its last instruction that touches the counter. Set
 * kern.hao.enabled=0 to stop routing; restart to remove the kext.
 *
 * OS executables normally never reach this hook: tools/hao-embed gives them
 * an x86_64 slice signed with their own identity. The kext covers arm64
 * programs that were not prepared that way.
 */
#include <mach/mach_types.h>
#include <mach/kmod.h>
#include <mach-o/loader.h>
#include <libkern/libkern.h>
#include <libkern/OSAtomic.h>
#include <sys/systm.h>
#include <sys/sysctl.h>
#include <sys/vnode.h>
#include <sys/kauth.h>
#include <sys/fcntl.h>
#include <kern/locks.h>
#include <stddef.h>

/* Filled in by kext/stamp_identity.py (layout "<II16sQQQQQQQQQQQQQQQIIIIIIII", version 3). The exec fd
 * fields are all zero when the stamper did not find the kernel's own descriptor code (see give_exec_fd). */
struct hao_identity {
    uint32_t magic, version;
    unsigned char uuid[16];
    uint64_t header, printf_addr, table, act_mach, act_fat, act_shell;
    uint64_t iosleep_addr, intr_addr, sysctl_reg_addr;   /* unslid: cross-check the slide */
    uint64_t falloc_withinit, procfdtbl_releasefd, fp_drop, vnops, vnop_open, vnop_close;   /* unslid */
    uint32_t off_ctx, off_scriptvp, off_fp_glob, off_fg_flag, off_fg_ops, off_fg_data, off_fd_lock, off_ip_vp;
};
__attribute__((used, section("__DATA,__hao_identity")))
static volatile struct hao_identity hao_id = {0x494F4148, 3, {0}, 0, 0, 0, 0, 0, 0, 0, 0, 0,
                                              0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0};

extern boolean_t ml_set_interrupts_enabled(boolean_t enable);
extern void IOSleep(unsigned milliseconds);   /* linked for the slide cross-check only */

/* bsd/sys/imgact.h struct image_params: only this prefix is touched. */
struct hao_imgp {
    uint64_t ip_user_fname, ip_user_argv, ip_user_envv;
    int ip_seg;
    int pad0;
    void *ip_vp, *ip_vattr, *ip_origvattr;
    int ip_origcputype, ip_origcpusubtype;
    char *ip_vdata;            /* first page of the file */
    int ip_flags;
};
_Static_assert(offsetof(struct hao_imgp, ip_origcputype) == 0x38, "image_params ABI");
_Static_assert(offsetof(struct hao_imgp, ip_vdata) == 0x40, "image_params ABI");
_Static_assert(offsetof(struct hao_imgp, ip_flags) == 0x48, "image_params ABI");
#define IMGPF_INTERPRET 0x00000001
#define IMG_SHSIZE 512

typedef int (*activator_t)(struct hao_imgp *);
static activator_t *table;
static activator_t orig_mach, orig_shell;
static int hooked;

#define HAO_INTERPRETER "/usr/libexec/hao"
static const char hao_shebang[] = "#! " HAO_INTERPRETER " --\n";
_Static_assert(sizeof hao_shebang <= IMG_SHSIZE, "interpreter line fits XNU's script header");

static int hao_enabled = 1;
static uint64_t hao_routed;

/* ------------------------------------------------------- classification */

#define CPU_X86_64 0x01000007
#define CPU_ARM64  0x0100000c

static uint32_t rd32(const unsigned char *b, int big)
{
    return big ? ((uint32_t)b[0] << 24 | (uint32_t)b[1] << 16 | (uint32_t)b[2] << 8 | b[3])
               : ((uint32_t)b[3] << 24 | (uint32_t)b[2] << 16 | (uint32_t)b[1] << 8 | b[0]);
}

/* true: executable with arm64 code and no x86_64 slice */
static int needs_translation(const unsigned char *h, size_t n)
{
    if (n < 32) return 0;
    uint32_t magic = rd32(h, 0);
    if (magic == MH_MAGIC_64)
        return rd32(h + 4, 0) == CPU_ARM64 && rd32(h + 12, 0) == MH_EXECUTE;
    int big;
    size_t entry;
    if (magic == 0xbebafeca) { big = 1; entry = 20; }        /* FAT_MAGIC, read little-endian */
    else if (magic == 0xbfbafeca) { big = 1; entry = 32; }   /* FAT_MAGIC_64 */
    else return 0;
    uint32_t count = rd32(h + 4, big);
    if (count == 0 || count > (n - 8) / entry) return 0;
    int arm = 0;
    for (uint32_t k = 0; k < count; k++) {
        uint32_t cpu = rd32(h + 8 + k * entry, big);
        if (cpu == CPU_X86_64) return 0;
        if (cpu == CPU_ARM64) arm = 1;
    }
    return arm;
}

/* ----------------------------------------------------------- exec fd
 *
 * A routed process gets a read-only descriptor of the program the kernel ran,
 * as XNU gives Rosetta the main binary's (kern_exec.c, CONFIG_ROSETTA), so
 * hao can load a program that a sandbox lets the process run but not read
 * (Swift's macro plug-in server: exec allowed, reads only of *.dylib). The
 * descriptor is made once the exec of hao is past its point of no return (the
 * interpreter pass's Mach-O activator returned 0), so a failed exec never
 * leaves it behind; it has no close-on-exec flag, so it reaches hao's second
 * stage, which takes it over by the file's device and inode and its mark,
 * read-only and non-blocking (include/hao/execfd.h; non-blocking does nothing
 * on a regular file).
 *
 * The steps are those of the kernel's own setuid-script descriptor
 * (exec_shell_imgact): falloc_withinit, the fileglob's flag, ops and data,
 * then procfdtbl_releasefd and fp_drop under the fd lock, with Rosetta's
 * VNOP_OPEN beside the reference so that the close balances. The private
 * callees and the offsets are stamped from that code (stamp_identity.py
 * exec_fd); they are used only with the kernel UUID verified at load.
 *
 * Which file: the routing pass records the guest's vnode against the exec's
 * image_params; the interpreter pass uses it only if ip_scriptvp (where XNU
 * holds an iocount on the script) is that same vnode. */
/* VNOP_OPEN and VNOP_CLOSE are exported but in no KPI symbol set a kext can link: stamped too. */
typedef errno_t (*vnop_fn)(vnode_t vp, int mode, vfs_context_t ctx);
static vnop_fn k_vnop_open, k_vnop_close;
typedef int (*falloc_fn)(void *p, void *cred, vfs_context_t ctx, void **fp, int *fd, void *init, void *arg);
typedef void (*releasefd_fn)(void *p, int fd, void *fp);
typedef int (*fp_drop_fn)(void *p, int fd, void *fp, int locked);
static falloc_fn k_falloc;
static releasefd_fn k_releasefd;
static fp_drop_fn k_fp_drop;
static const void *k_vnops;
static int fd_ready;
static uint64_t hao_exec_fds, hao_exec_fd_errors;

#define PENDING 64
#define PENDING_BUSY ((void *)1)
static struct { void *volatile imgp; void *vp; } pending[PENDING];

static void pending_drop(void *imgp)
{
    for (int k = 0; k < PENDING; k++)
        if (__atomic_load_n(&pending[k].imgp, __ATOMIC_ACQUIRE) == imgp)
            __atomic_store_n(&pending[k].imgp, NULL, __ATOMIC_RELEASE);
}

static void pending_add(void *imgp, void *vp)
{
    pending_drop(imgp);
    for (int k = 0; k < PENDING; k++) {
        void *free_slot = NULL;
        if (__atomic_compare_exchange_n(&pending[k].imgp, &free_slot, PENDING_BUSY, 0, __ATOMIC_ACQ_REL,
                                        __ATOMIC_RELAXED)) {
            pending[k].vp = vp;
            __atomic_store_n(&pending[k].imgp, imgp, __ATOMIC_RELEASE);
            return;
        }
    }
}

static void *pending_peek(void *imgp)
{
    for (int k = 0; k < PENDING; k++)
        if (__atomic_load_n(&pending[k].imgp, __ATOMIC_ACQUIRE) == imgp) return pending[k].vp;
    return NULL;
}

static void *pending_take(void *imgp)
{
    for (int k = 0; k < PENDING; k++) {
        void *want = imgp;
        if (__atomic_load_n(&pending[k].imgp, __ATOMIC_ACQUIRE) != imgp) continue;
        void *vp = pending[k].vp;
        if (__atomic_compare_exchange_n(&pending[k].imgp, &want, NULL, 0, __ATOMIC_ACQ_REL, __ATOMIC_RELAXED))
            return vp;
    }
    return NULL;
}

#define FIELD(base, off, type) (*(type *)((char *)(base) + (off)))

static void give_exec_fd(struct hao_imgp *imgp, void *vp)
{
    vfs_context_t ctx = FIELD(imgp, hao_id.off_ctx, vfs_context_t);
    void *p = ctx ? vfs_context_proc(ctx) : NULL;
    if (!p || FIELD(imgp, hao_id.off_scriptvp, void *) != vp) return;
    if (k_vnop_open((vnode_t)vp, FREAD, ctx) != 0) goto fail;
    if (vnode_ref((vnode_t)vp) != 0) {
        k_vnop_close((vnode_t)vp, FREAD, ctx);
        goto fail;
    }
    void *fp = NULL;
    int fd = -1;
    if (k_falloc(p, vfs_context_ucred(ctx), ctx, &fp, &fd, NULL, NULL) != 0 || !fp) {
        vnode_rele((vnode_t)vp);
        k_vnop_close((vnode_t)vp, FREAD, ctx);
        goto fail;
    }
    void *fg = FIELD(fp, hao_id.off_fp_glob, void *);
    FIELD(fg, hao_id.off_fg_flag, uint32_t) = FREAD | FNONBLOCK;   /* the mark hao takes it by (execfd.h) */
    FIELD(fg, hao_id.off_fg_ops, const void *) = k_vnops;
    FIELD(fg, hao_id.off_fg_data, void *) = vp;
    lck_mtx_t *lock = (lck_mtx_t *)((char *)p + hao_id.off_fd_lock);
    lck_mtx_lock(lock);
    k_releasefd(p, fd, NULL);
    k_fp_drop(p, fd, fp, 1);
    lck_mtx_unlock(lock);
    OSIncrementAtomic64((SInt64 *)&hao_exec_fds);
    return;
fail:
    OSIncrementAtomic64((SInt64 *)&hao_exec_fd_errors);
}

/* ------------------------------------------------------------ activator */

static void register_sysctls(void);
static volatile SInt32 sysctls_claimed;   /* 0 -> 1 once, by the exec that registers them */

static int hao_mach_imgact(struct hao_imgp *imgp)
{
    /* KECs start before the BSD layer is fully up; register the sysctl
     * nodes from the first exec (process context) instead. Exactly one
     * exec wins the claim; the nodes are never unregistered, because the
     * kext does not unload once this activator is installed. */
    if (sysctls_claimed == 0 && OSCompareAndSwap(0, 1, &sysctls_claimed))
        register_sysctls();
    int r;
    if (!hao_enabled || !imgp || !imgp->ip_vdata || imgp->ip_origcputype ||
        (imgp->ip_flags & IMGPF_INTERPRET) || !needs_translation((const unsigned char *)imgp->ip_vdata, 4096)) {
        /* The interpreter pass of an exec this activator routed: hao's own image. */
        bool interp = fd_ready && imgp && (imgp->ip_flags & IMGPF_INTERPRET);
        if (fd_ready && imgp && !interp) pending_drop(imgp);   /* a record whose interpreter pass never came */
        r = orig_mach(imgp);
        /* taken only once hao's Mach-O image is accepted: a fat file passes here first and returns -1 */
        void *vp = r == 0 && interp && pending_peek(imgp) ? pending_take(imgp) : NULL;
        if (vp) give_exec_fd(imgp, vp);
    } else {
        char line[IMG_SHSIZE];
        bzero(line, sizeof line);
        memcpy(line, hao_shebang, sizeof hao_shebang);
        char *saved = imgp->ip_vdata;
        void *vp = imgp->ip_vp;
        imgp->ip_vdata = line;
        r = orig_shell(imgp);
        imgp->ip_vdata = saved;
        if (r == -3 && fd_ready && vp) pending_add(imgp, vp);
        OSIncrementAtomic64((SInt64 *)&hao_routed);
    }
    return r;
}

/* ------------------------------------------------------- kernel writing */

static inline uintptr_t get_cr0(void) { uintptr_t v; __asm__ volatile("mov %%cr0, %0" : "=r"(v)); return v; }
static inline void set_cr0(uintptr_t v) { __asm__ volatile("mov %0, %%cr0" : : "r"(v) : "memory"); }
static inline uintptr_t get_cr4(void) { uintptr_t v; __asm__ volatile("mov %%cr4, %0" : "=r"(v)); return v; }
#define CR4_CET ((uintptr_t)1 << 23)

/* One aligned pointer store into the kernel's read-only activator table.
 * With interrupts off the thread cannot be preempted or migrate, so the
 * CR0.WP change stays on this CPU and lasts for the one store; other CPUs
 * keep write protection and see the old or the new pointer, never a torn
 * one (the caller checks the slot's alignment). An NMI taken inside the
 * window runs without write protection; nothing here can mask it. Called
 * once, from HaoExec_start, and only when CR4.CET is clear (clearing
 * CR0.WP with CET enabled is a #GP). */
static void write_const_ptr(activator_t *slot, activator_t v)
{
    boolean_t intr = ml_set_interrupts_enabled(FALSE);
    uintptr_t cr0 = get_cr0();
    set_cr0(cr0 & ~(uintptr_t)(1u << 16));   /* CR0.WP */
    __atomic_store_n(slot, v, __ATOMIC_SEQ_CST);
    set_cr0(cr0);
    ml_set_interrupts_enabled(intr);
}

static int kernel_matches(uintptr_t slide)
{
    /* Nothing is read through a stamped address until the stamp agrees with
     * the running kernel: every kernel function this kext links gives the
     * same slide (a different kernel build moves them relative to printf),
     * and the header is page aligned and below printf. */
    if ((uintptr_t)&IOSleep - (uintptr_t)hao_id.iosleep_addr != slide ||
        (uintptr_t)&ml_set_interrupts_enabled - (uintptr_t)hao_id.intr_addr != slide ||
        (uintptr_t)&sysctl_register_oid - (uintptr_t)hao_id.sysctl_reg_addr != slide)
        return 0;
    if ((hao_id.header & 0xfff) || hao_id.header >= hao_id.printf_addr || hao_id.printf_addr - hao_id.header > (256u << 20))
        return 0;
    const struct mach_header_64 *h = (const struct mach_header_64 *)(hao_id.header + slide);
    if (h->magic != MH_MAGIC_64 || h->cputype != CPU_X86_64 || h->sizeofcmds > 0x10000) return 0;
    const unsigned char *p = (const unsigned char *)(h + 1), *end = p + h->sizeofcmds;
    for (uint32_t k = 0; k < h->ncmds && p + sizeof(struct load_command) <= end; k++) {
        const struct load_command *lc = (const struct load_command *)p;
        if (lc->cmdsize < sizeof *lc || p + lc->cmdsize > end) return 0;
        if (lc->cmd == LC_UUID) {
            unsigned char want[16];
            for (int j = 0; j < 16; j++) want[j] = hao_id.uuid[j];
            return memcmp(((const struct uuid_command *)p)->uuid, want, 16) == 0;
        }
        p += lc->cmdsize;
    }
    return 0;
}

/* --------------------------------------------------------------- sysctl */

SYSCTL_NODE(_kern, OID_AUTO, hao, CTLFLAG_RW | CTLFLAG_LOCKED, 0, "hao arm64 -> x86_64 translation");
SYSCTL_INT(_kern_hao, OID_AUTO, enabled, CTLFLAG_RW | CTLFLAG_LOCKED, &hao_enabled, 0,
           "route arm64-only executables to the translator");
SYSCTL_QUAD(_kern_hao, OID_AUTO, routed, CTLFLAG_RD | CTLFLAG_LOCKED, &hao_routed, "executables routed");
SYSCTL_INT(_kern_hao, OID_AUTO, exec_fd, CTLFLAG_RD | CTLFLAG_LOCKED, &fd_ready, 0,
           "routed processes get a descriptor of their program");
SYSCTL_QUAD(_kern_hao, OID_AUTO, exec_fds, CTLFLAG_RD | CTLFLAG_LOCKED, &hao_exec_fds, "program descriptors given");
SYSCTL_QUAD(_kern_hao, OID_AUTO, exec_fd_errors, CTLFLAG_RD | CTLFLAG_LOCKED, &hao_exec_fd_errors,
            "program descriptors that could not be made");

static void register_sysctls(void)
{
    sysctl_register_oid(&sysctl__kern_hao);
    sysctl_register_oid(&sysctl__kern_hao_enabled);
    sysctl_register_oid(&sysctl__kern_hao_routed);
    sysctl_register_oid(&sysctl__kern_hao_exec_fd);
    sysctl_register_oid(&sysctl__kern_hao_exec_fds);
    sysctl_register_oid(&sysctl__kern_hao_exec_fd_errors);
}

/* ------------------------------------------------------------ lifecycle */

kern_return_t HaoExec_start(kmod_info_t *ki, void *d);
kern_return_t HaoExec_stop(kmod_info_t *ki, void *d);

kern_return_t HaoExec_start(kmod_info_t *ki, void *d)
{
    (void)ki; (void)d;
    if (hao_id.version != 3 || !hao_id.header || !hao_id.printf_addr || !hao_id.table || !hao_id.iosleep_addr ||
        !hao_id.intr_addr || !hao_id.sysctl_reg_addr) {
        printf("HaoExec: no kernel identity stamped; hook inactive\n");
        return KERN_FAILURE;
    }
    uintptr_t slide = (uintptr_t)&printf - (uintptr_t)hao_id.printf_addr;
    if (!kernel_matches(slide)) {
        printf("HaoExec: kernel UUID does not match the build identity; hook inactive\n");
        return KERN_FAILURE;
    }
    table = (activator_t *)(hao_id.table + slide);
    if ((uintptr_t)table & (sizeof(activator_t) - 1)) {
        printf("HaoExec: image activator table is not pointer aligned; hook inactive\n");
        return KERN_FAILURE;
    }
    /* exactly [mach, fat, shell, NULL]: orig_shell below is table[2] */
    if ((uintptr_t)table[0] != hao_id.act_mach + slide || (uintptr_t)table[1] != hao_id.act_fat + slide ||
        (uintptr_t)table[2] != hao_id.act_shell + slide || table[3] != NULL) {
        printf("HaoExec: image activator table differs from the build identity; hook inactive\n");
        return KERN_FAILURE;
    }
    if (get_cr4() & CR4_CET) {
        printf("HaoExec: CR4.CET is set, the activator table cannot be written; hook inactive\n");
        return KERN_FAILURE;
    }
    orig_mach = table[0];
    orig_shell = table[2];
    /* The exec fd: every field stamped, and the image_params ip_vp offset the one this kext reads. */
    if (hao_id.falloc_withinit && hao_id.procfdtbl_releasefd && hao_id.fp_drop && hao_id.vnops &&
        hao_id.vnop_open && hao_id.vnop_close &&
        hao_id.off_ctx && hao_id.off_scriptvp && hao_id.off_fp_glob && hao_id.off_fg_flag && hao_id.off_fg_ops &&
        hao_id.off_fg_data && hao_id.off_fd_lock && hao_id.off_ip_vp == offsetof(struct hao_imgp, ip_vp)) {
        k_falloc = (falloc_fn)(uintptr_t)(hao_id.falloc_withinit + slide);
        k_releasefd = (releasefd_fn)(uintptr_t)(hao_id.procfdtbl_releasefd + slide);
        k_fp_drop = (fp_drop_fn)(uintptr_t)(hao_id.fp_drop + slide);
        k_vnops = (const void *)(uintptr_t)(hao_id.vnops + slide);
        k_vnop_open = (vnop_fn)(uintptr_t)(hao_id.vnop_open + slide);
        k_vnop_close = (vnop_fn)(uintptr_t)(hao_id.vnop_close + slide);
        fd_ready = 1;
    } else {
        printf("HaoExec: no exec descriptor code stamped; routed processes get no program descriptor\n");
    }
    hooked = 1;   /* before the store: from here on the text must stay mapped */
    write_const_ptr(&table[0], hao_mach_imgact);
    printf("HaoExec: arm64-only executables now run through " HAO_INTERPRETER "\n");
    return KERN_SUCCESS;
}

kern_return_t HaoExec_stop(kmod_info_t *ki, void *d)
{
    (void)ki; (void)d;
    /* See the header comment: there is no point at which the activator is
     * known to be unused, so a hooked kext stays. The slot is left alone
     * too; kern.hao.enabled=0 turns routing off. (A start that failed
     * installed nothing and registered no sysctl node.) */
    if (hooked) {
        printf("HaoExec: the exec hook is installed; not unloading (kern.hao.enabled=0 stops routing)\n");
        return KERN_FAILURE;
    }
    return KERN_SUCCESS;
}

KMOD_EXPLICIT_DECL(com.apple.kec.HaoExec, "0.3.0", HaoExec_start, HaoExec_stop)
__private_extern__ kmod_start_func_t *_realmain = HaoExec_start;
__private_extern__ kmod_stop_func_t *_antimain = HaoExec_stop;
__private_extern__ int _kext_apple_cc = __APPLE_CC__;
