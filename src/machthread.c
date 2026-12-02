/*
 * hao — thread queries whose answer depends on the architecture or on hao's
 * guest stacks.
 *
 * thread_get_state / thread_set_state take a flavor number that the kernel
 * reads in its own architecture: arm64's ARM_THREAD_STATE64 (6) is
 * x86_EXCEPTION_STATE64 to the x86_64 kernel, ARM_NEON_STATE64 (17) is
 * x86_AVX_STATE64. And the registers the kernel holds for a guest thread are
 * hao's, not the guest's. A guest caller (a garbage collector that stops
 * threads and scans their registers, a profiler or crash reporter that reads
 * pc/fp) gets the arm64 kernel's answer here instead:
 *
 *   - a guest thread of this process (one with a hao_thread, found by its
 *     port in the registry below): the guest registers from its hao_cpu.
 *     Translated code keeps them in memory; the pc is the guest instruction
 *     at the thread's host rip (hao_jit_locate, as signal delivery does), and
 *     NZCV is read from host RFLAGS where the block keeps it there. A thread
 *     that is in native code reports the guest state at its native call.
 *   - any other thread (hao's own, a native thread that never ran guest code,
 *     a thread of another task): its x86_64 registers, placed so that the
 *     values are all there to scan: pc = rip, sp = rsp, fp = rbp, x0..x13 =
 *     rax rbx rcx rdx rdi rsi r8..r15, lr 0, NZCV from RFLAGS.
 *
 * Another thread is suspended for the read (thread_suspend/thread_resume
 * nest with the caller's own suspension): the snapshot is consistent and the
 * thread cannot exit, and with it unmap its hao_thread, while it is read.
 * Nothing here takes a lock or allocates, so a thread suspended inside one
 * of hao's locks or malloc cannot stop the read.
 *
 * Flavors, counts and errors are those the arm64 kernel gives a 64-bit
 * process (measured with thread_get_state on an arm64 Mac): ARM_THREAD_STATE
 * (the unified form) 70, ARM_VFP_STATE 65 (the first 65 words of the NEON
 * registers, the kernel's 32-bit view of the same save area),
 * ARM_THREAD_STATE64 68, ARM_EXCEPTION_STATE64 and _V2 4 (zero: no
 * exception is being taken), ARM_DEBUG_STATE64 130 (zero: no hardware
 * breakpoints), ARM_NEON_STATE64 132, ARM_PAGEIN_STATE 1 and the flavor
 * lists; a capacity below the flavor's count and every other flavor (the
 * 32-bit ones, SME/SVE, which hao does not implement) are
 * KERN_INVALID_ARGUMENT. A port that is not a thread fails as thread_suspend
 * fails for it (MACH_SEND_INVALID_DEST, KERN_INVALID_ARGUMENT), as the
 * arm64 call does. arm64e pointer fields are reported unsigned, with
 * __DARWIN_ARM_THREAD_STATE64_FLAGS_NO_PTRAUTH set, so the SDK's accessors
 * read them raw (as in the signal context, signals.c).
 *
 * thread_set_state is refused (KERN_INVALID_ARGUMENT) instead of reaching
 * the x86_64 kernel, which would load arm64 register data as hao's x86 state
 * (flavor 17 into the AVX registers), except for a thread in an exception
 * hao raised to a guest port (below): its registers take effect when the
 * handler's reply resumes it. Changing the registers of any other thread
 * from outside is not implemented.
 *
 * pthread_get_stackaddr_np / pthread_get_stacksize_np: guest code runs on a
 * guest stack of its own (runtime.c thread_new), not on its native thread's
 * stack, and a conservative garbage collector scans [sp, stackaddr) of each
 * thread. A thread with a guest stack answers with that stack; one without
 * (it never ran guest code) with its native one.
 *
 * The registry: guest thread states by Mach thread port name, an
 * open-addressing table updated with atomics (hao_thread_register and
 * _unregister run where a guest state is made and freed, runtime.c; both may
 * run in a signal handler).
 */
#include "hao/runtime.h"
#include "hao/bridge.h"
#include <errno.h>
#include <mach/mach.h>
#include <pthread.h>
#include <signal.h>
#include <stddef.h>
#include <stdio.h>
#include <string.h>
#include <sys/ucontext.h>
#include <sched.h>
#include <unistd.h>

#define REG_BITS 13
#define REG_SLOTS (1u << REG_BITS)
#define REG_TOMB 0xFFFFFFFFu   /* a removed entry: lookups probe past it, registrations reuse it */
/* top and size: the thread's guest stack, kept here so that a reader never touches a hao_thread
 * that its thread may be unmapping (pthread_get_stackaddr_np of another thread) */
static struct { uint32_t port; hao_thread *t; uint64_t top, size; } reg[REG_SLOTS];

static uint32_t reg_home(uint32_t port) { return (port * 2654435761u) >> (32 - REG_BITS); }

static uint32_t self_port(void) { return (uint32_t)pthread_mach_thread_np(pthread_self()); }

void hao_thread_register(hao_thread *t)
{
    uint32_t port = self_port(), h = reg_home(port);
    if (!port || port == REG_TOMB) return;
    for (uint32_t i = 0; i < REG_SLOTS; i++) {
        uint32_t k = (h + i) & (REG_SLOTS - 1), cur = __atomic_load_n(&reg[k].port, __ATOMIC_ACQUIRE);
        if (cur == port ||   /* a stale entry */
            ((cur == 0 || cur == REG_TOMB) &&
             __atomic_compare_exchange_n(&reg[k].port, &cur, port, false, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE))) {
            __atomic_store_n(&reg[k].top, (uint64_t)(uintptr_t)t->stack + t->stack_size, __ATOMIC_RELAXED);
            __atomic_store_n(&reg[k].size, (uint64_t)t->stack_size, __ATOMIC_RELAXED);
            __atomic_store_n(&reg[k].t, t, __ATOMIC_RELEASE);
            return;
        }
    }
    /* full: this thread's registers read as a native thread's */
}

void hao_thread_unregister(hao_thread *t)
{
    uint32_t port = self_port(), h = reg_home(port);
    for (uint32_t i = 0; i < REG_SLOTS; i++) {
        uint32_t k = (h + i) & (REG_SLOTS - 1), cur = __atomic_load_n(&reg[k].port, __ATOMIC_ACQUIRE);
        if (!cur) return;
        if (cur == port && __atomic_load_n(&reg[k].t, __ATOMIC_ACQUIRE) == t) {
            __atomic_store_n(&reg[k].t, (hao_thread *)NULL, __ATOMIC_RELEASE);
            __atomic_store_n(&reg[k].port, REG_TOMB, __ATOMIC_RELEASE);
            return;
        }
    }
}

/* A fork child has only the forking thread, under a new port name. */
void hao_thread_registry_fork_child(hao_thread *self)
{
    memset(reg, 0, sizeof reg);
    if (self) hao_thread_register(self);
}

static long reg_slot(uint32_t port)
{
    if (!port || port == REG_TOMB) return -1;
    uint32_t h = reg_home(port);
    for (uint32_t i = 0; i < REG_SLOTS; i++) {
        uint32_t k = (h + i) & (REG_SLOTS - 1), cur = __atomic_load_n(&reg[k].port, __ATOMIC_ACQUIRE);
        if (!cur) return -1;
        if (cur == port) return k;
    }
    return -1;
}

static hao_thread *reg_find(uint32_t port)
{
    long k = reg_slot(port);
    return k < 0 ? NULL : __atomic_load_n(&reg[k].t, __ATOMIC_ACQUIRE);
}

/* the guest stack of the thread with this port: false if it has none (registered) */
static bool reg_stack(uint32_t port, uint64_t *top, uint64_t *size)
{
    long k = reg_slot(port);
    if (k < 0 || !__atomic_load_n(&reg[k].t, __ATOMIC_ACQUIRE)) return false;
    *top = __atomic_load_n(&reg[k].top, __ATOMIC_RELAXED);
    *size = __atomic_load_n(&reg[k].size, __ATOMIC_RELAXED);
    __atomic_thread_fence(__ATOMIC_ACQUIRE);
    return __atomic_load_n(&reg[k].port, __ATOMIC_RELAXED) == port && __atomic_load_n(&reg[k].t, __ATOMIC_RELAXED);
}

/* ---- arm64 thread state */

/* Layouts of Darwin arm64's <mach/arm/_structs.h> (as signals.c's frame). */
typedef struct { uint64_t x[29], fp, lr, sp, pc; uint32_t cpsr, flags; } a64_ss;
typedef struct { unsigned __int128 v[32]; uint32_t fpsr, fpcr; } a64_ns;
_Static_assert(sizeof(a64_ss) == 272 && sizeof(a64_ns) == 528, "arm64 state layout");
#define A64_TS_NO_PTRAUTH 0x1

enum {
    ARM_THREAD_STATE_ = 1, ARM_VFP_STATE_ = 2, ARM_EXCEPTION_STATE_ = 3, ARM_DEBUG_STATE_ = 4,
    ARM_THREAD_STATE64_ = 6, ARM_EXCEPTION_STATE64_ = 7, ARM_EXCEPTION_STATE64_V2_ = 10,
    ARM_DEBUG_STATE64_ = 15, ARM_NEON_STATE64_ = 17, ARM_PAGEIN_STATE_ = 27,
    FLAVOR_LIST = 0, FLAVOR_LIST_NEW = 128, FLAVOR_LIST_10_15 = 131,
};

/* The state of thread `port`, which the caller has suspended (or is). */
static void snapshot(hao_thread *g, bool self, const x86_thread_state64_t *xs, a64_ss *ss, a64_ns *ns)
{
    memset(ss, 0, sizeof *ss);
    memset(ns, 0, sizeof *ns);
    hao_cpu tmp;
    if (g) {
        const hao_cpu *c = &g->cpu;
        uint64_t pc = c->pc, fl = c->flags;
        bool fh = false;
        if (!self && c->host_scratch[HAO_SCRATCH_IN_GUEST]) {
            if (!hao_jit_locate(xs->__rip, &pc, &fh)) {
                if (c->host_scratch[HAO_SCRATCH_HELPER]) pc = c->host_scratch[HAO_SCRATCH_HELPER];
            } else if (fh) fl = hao_flags_from_rflags(xs->__rflags);
        }
        memcpy(ss->x, c->x, sizeof ss->x);
        ss->fp = c->x[29];
        ss->lr = c->x[30];
        ss->sp = c->x[31];
        ss->pc = pc;
        tmp.flags = fl;
        memcpy(ns->v, c->v, sizeof ns->v);
        ns->fpsr = c->fpsr;
        ns->fpcr = c->fpcr;
    } else {
        const uint64_t r[] = {xs->__rax, xs->__rbx, xs->__rcx, xs->__rdx, xs->__rdi, xs->__rsi, xs->__r8,
                              xs->__r9, xs->__r10, xs->__r11, xs->__r12, xs->__r13, xs->__r14, xs->__r15};
        memcpy(ss->x, r, sizeof r);
        ss->fp = xs->__rbp;
        ss->sp = xs->__rsp;
        ss->pc = xs->__rip;
        tmp.flags = hao_flags_from_rflags(xs->__rflags);
    }
    ss->cpsr = hao_nzcv(&tmp) << 28;
    ss->flags = A64_TS_NO_PTRAUTH;
}

/* words a flavor takes, 0: not one the arm64 kernel gives a 64-bit thread */
static uint32_t flavor_count(int flavor)
{
    switch (flavor) {
    case FLAVOR_LIST: case FLAVOR_LIST_NEW: return 4;
    case FLAVOR_LIST_10_15: return 5;
    case ARM_THREAD_STATE_: return 2 + sizeof(a64_ss) / 4;
    case ARM_VFP_STATE_: return 65;
    case ARM_THREAD_STATE64_: return sizeof(a64_ss) / 4;
    case ARM_EXCEPTION_STATE64_: case ARM_EXCEPTION_STATE64_V2_: return 4;
    case ARM_DEBUG_STATE64_: return 130;
    case ARM_NEON_STATE64_: return sizeof(a64_ns) / 4;
    case ARM_PAGEIN_STATE_: return 1;
    default: return 0;
    }
}

/* A thread in a Mach exception that hao raised to a guest port (below): the state it faulted in, which
 * thread_get_state reads and thread_set_state changes until the handler replies. */
typedef struct { uint64_t far; uint32_t esr, exception; } a64_es;
typedef struct exc_rec { a64_ss ss; a64_ns ns; a64_es es; bool changed; } exc_rec;
#define LIVE_SLOTS 64
static struct { uint32_t port; exc_rec *r; } live[LIVE_SLOTS];

static bool live_add(uint32_t port, exc_rec *r)
{
    for (unsigned i = 0; i < LIVE_SLOTS; i++) {
        uint32_t none = 0;
        if (__atomic_compare_exchange_n(&live[i].port, &none, port, false, __ATOMIC_ACQ_REL, __ATOMIC_RELAXED)) {
            __atomic_store_n(&live[i].r, r, __ATOMIC_RELEASE);
            return true;
        }
    }
    return false;   /* 64 faults at once: this one reads as a thread outside an exception */
}

static void live_del(exc_rec *r)
{
    for (unsigned i = 0; i < LIVE_SLOTS; i++)
        if (__atomic_load_n(&live[i].r, __ATOMIC_ACQUIRE) == r) {
            __atomic_store_n(&live[i].r, (exc_rec *)NULL, __ATOMIC_RELEASE);
            __atomic_store_n(&live[i].port, 0, __ATOMIC_RELEASE);
            return;
        }
}

static exc_rec *live_find(uint32_t port)
{
    for (unsigned i = 0; i < LIVE_SLOTS; i++)
        if (port && __atomic_load_n(&live[i].port, __ATOMIC_ACQUIRE) == port) return __atomic_load_n(&live[i].r, __ATOMIC_ACQUIRE);
    return NULL;
}

/* flavor's words of a state into out (capacity *cnt) */
static kern_return_t put_words(int flavor, const a64_ss *ss, const a64_ns *ns, const a64_es *es, uint32_t *out,
                               mach_msg_type_number_t *cnt)
{
    uint32_t need = flavor_count(flavor), w[5] = {0};
    if (!need || *cnt < need) return KERN_INVALID_ARGUMENT;
    switch (flavor) {
    case FLAVOR_LIST: w[0] = ARM_THREAD_STATE_, w[1] = ARM_VFP_STATE_, w[2] = ARM_EXCEPTION_STATE_, w[3] = ARM_DEBUG_STATE_; break;
    case FLAVOR_LIST_10_15: w[4] = ARM_PAGEIN_STATE_; /* fall through */
    case FLAVOR_LIST_NEW: w[0] = ARM_THREAD_STATE_, w[1] = ARM_VFP_STATE_, w[2] = ARM_EXCEPTION_STATE64_, w[3] = ARM_DEBUG_STATE64_; break;
    }
    switch (flavor) {
    case FLAVOR_LIST: case FLAVOR_LIST_NEW: case FLAVOR_LIST_10_15: memcpy(out, w, need * 4); break;
    case ARM_THREAD_STATE_: out[0] = ARM_THREAD_STATE64_, out[1] = sizeof *ss / 4; memcpy(out + 2, ss, sizeof *ss); break;
    case ARM_THREAD_STATE64_: memcpy(out, ss, sizeof *ss); break;
    case ARM_VFP_STATE_: memcpy(out, ns, need * 4); break;
    case ARM_NEON_STATE64_: memcpy(out, ns, sizeof *ns); break;
    case ARM_EXCEPTION_STATE64_: memcpy(out, es, sizeof *es); break;
    case ARM_EXCEPTION_STATE64_V2_: memcpy(out, es, 12); out[3] = 0; break;
    default: memset(out, 0, need * 4); break;   /* debug, page-in: none */
    }
    *cnt = need;
    return KERN_SUCCESS;
}

/* thread_set_state's words into a state: the flavors that hold registers */
static kern_return_t take_words(int flavor, const uint32_t *in, mach_msg_type_number_t cnt, a64_ss *ss, a64_ns *ns)
{
    switch (flavor) {
    case ARM_THREAD_STATE_:
        if (cnt < 2 + sizeof *ss / 4 || in[0] != ARM_THREAD_STATE64_ || in[1] != sizeof *ss / 4) return KERN_INVALID_ARGUMENT;
        memcpy(ss, in + 2, sizeof *ss);
        return KERN_SUCCESS;
    case ARM_THREAD_STATE64_:
        if (cnt < sizeof *ss / 4) return KERN_INVALID_ARGUMENT;
        memcpy(ss, in, sizeof *ss);
        return KERN_SUCCESS;
    case ARM_NEON_STATE64_:
        if (cnt < sizeof *ns / 4) return KERN_INVALID_ARGUMENT;
        memcpy(ns, in, sizeof *ns);
        return KERN_SUCCESS;
    default:
        return KERN_INVALID_ARGUMENT;
    }
}

static kern_return_t get_state(hao_thread *me, mach_port_t port, int flavor, uint32_t *out, mach_msg_type_number_t *cnt)
{
    bool self = port == self_port();
    exc_rec *r = self ? NULL : live_find(port);
    if (r) return put_words(flavor, &r->ss, &r->ns, &r->es, out, cnt);   /* blocked in its exception */
    kern_return_t kr;
    x86_thread_state64_t xs;
    memset(&xs, 0, sizeof xs);
    if (!self) {
        /* also the port check: a dead or non-thread port fails here as the arm64 call fails */
        if ((kr = thread_suspend(port)) != KERN_SUCCESS) return kr;
        mach_msg_type_number_t n = x86_THREAD_STATE64_COUNT;
        if ((kr = thread_get_state(port, x86_THREAD_STATE64, (thread_state_t)&xs, &n)) != KERN_SUCCESS) {
            thread_resume(port);
            return kr;
        }
    }
    kr = flavor_count(flavor) && *cnt >= flavor_count(flavor) ? KERN_SUCCESS : KERN_INVALID_ARGUMENT;
    if (kr == KERN_SUCCESS) {
        a64_ss ss;
        a64_ns ns;
        a64_es es;
        memset(&es, 0, sizeof es);   /* no exception is being taken */
        snapshot(self ? me : reg_find(port), self, &xs, &ss, &ns);
        kr = put_words(flavor, &ss, &ns, &es, out, cnt);
    }
    if (!self) thread_resume(port);
    return kr;
}

/* Only a thread that is in an exception hao raised can be changed: its registers take effect when the
 * handler's reply resumes it. */
static kern_return_t set_state(mach_port_t port, int flavor, const uint32_t *in, mach_msg_type_number_t cnt)
{
    exc_rec *r = port == self_port() ? NULL : live_find(port);
    if (!r) return KERN_INVALID_ARGUMENT;
    kern_return_t kr = take_words(flavor, in, cnt, &r->ss, &r->ns);
    if (kr == KERN_SUCCESS) r->changed = true;
    return kr;
}

/* ---- stack bounds */

/* pthread_get_stackaddr_np / pthread_get_stacksize_np of a thread with a guest stack: that stack,
 * which the thread's guest code runs on (a conservative collector scans [sp, stackaddr)). A thread
 * without one (it never ran guest code) gets the native answer. */
static bool guest_stack_of(hao_thread *me, pthread_t th, uint64_t *top, uint64_t *size)
{
    if (pthread_equal(th, pthread_self())) {
        *top = (uint64_t)(uintptr_t)me->stack + me->stack_size;
        *size = me->stack_size;
        return true;
    }
    return reg_stack((uint32_t)pthread_mach_thread_np(th), top, size);
}

/* ---- exception ports for EXC_BAD_ACCESS
 *
 * hao enters guest code from native code by faulting on the non-executable guest pages, and the x86_64
 * kernel raises EXC_BAD_ACCESS for each of those faults, to the thread's and then the task's exception
 * port, before the signal that on_fault handles. A guest that sets an EXC_BAD_ACCESS port (crash
 * reporters do, at launch) would get those faults as its own; its handler thread blocks the faulting
 * thread until it replies, and the first native->guest call on its own thread (its start routine)
 * waits for itself.
 *
 * So the kernel never gets the guest's EXC_BAD_ACCESS handler. The guest's task_/thread_set_,
 * _get_ and _swap_exception_ports of its own task or of a thread of it pass the other exception types
 * to the kernel and keep EXC_BAD_ACCESS's (port, behavior, flavor) here, holding a send right as the
 * kernel holds one; reads compose the two as the kernel lists them (one entry per distinct handler, in
 * exception-type order, EXC_BAD_ACCESS's first). Until the guest sets one, the kernel's own handler is
 * what it reads back. A fault that is not hao's own is raised here (hao_machexc_raise, from on_fault
 * before any signal handler): to the thread's handler, then the task's, as the arm64 kernel does,
 * with arm64 codes (KERN_INVALID_ADDRESS or KERN_PROTECTION_FAILURE and the address) and, for the
 * state behaviors, the registered arm64 flavor of the guest state. While the handler runs,
 * thread_get_state of the faulting thread reads that state (with the exception state: far, esr) and
 * thread_set_state changes it. A reply of KERN_SUCCESS resumes the thread with the state as the reply
 * or thread_set_state left it; any other ends at the next handler and then at the signal.
 *
 * The handlers are packed into one word each (atomic loads in the signal handler): port name in bits
 * 0-31, behavior (low 5 bits and the three MACH_EXCEPTION_* flags) in 32-39, flavor in 40-62, and
 * H_SET: set by the guest. */
#define EXCB ((exception_mask_t)1 << EXC_BAD_ACCESS)
#define H_SET (1ull << 63)
#define H_FLAVOR_MAX 0x7fffff
static uint64_t task_h;
#define THR_SLOTS 256
static struct { uint32_t port; uint64_t h; } thr[THR_SLOTS];
static uint32_t exc_used;   /* a guest handler was set: on_fault asks */

static uint64_t h_pack(mach_port_t port, exception_behavior_t b, thread_state_flavor_t f)
{
    uint32_t bb = ((uint32_t)b & 0x1f) | ((uint32_t)b >> 29) << 5;
    return H_SET | (uint64_t)port | (uint64_t)bb << 32 | (uint64_t)((uint32_t)f & H_FLAVOR_MAX) << 40;
}
static mach_port_t h_port(uint64_t h) { return (mach_port_t)(uint32_t)h; }
static exception_behavior_t h_beh(uint64_t h)
{
    uint32_t v = (uint32_t)(h >> 32) & 0xff;
    return (exception_behavior_t)((v & 0x1f) | (v >> 5) << 29);
}
static thread_state_flavor_t h_flavor(uint64_t h) { return (thread_state_flavor_t)((h >> 40) & H_FLAVOR_MAX); }

/* thread th is one of this task's */
static bool own_thread(thread_act_t th)
{
    if (th == self_port()) return true;
    thread_act_array_t l;
    mach_msg_type_number_t n;
    if (task_threads(mach_task_self(), &l, &n) != KERN_SUCCESS) return false;
    bool found = false;
    for (mach_msg_type_number_t i = 0; i < n; i++) {
        if (l[i] == th) found = true;
        mach_port_deallocate(mach_task_self(), l[i]);
    }
    vm_deallocate(mach_task_self(), (vm_address_t)l, n * sizeof *l);
    return found;
}

/* the slot of thread port `port` (add: made if missing), or -1 */
static long thr_slot(uint32_t port, bool add)
{
    if (!port || port == REG_TOMB) return -1;
    uint32_t h = reg_home(port) & (THR_SLOTS - 1);
    for (uint32_t i = 0; i < THR_SLOTS; i++) {
        uint32_t k = (h + i) & (THR_SLOTS - 1), cur = __atomic_load_n(&thr[k].port, __ATOMIC_ACQUIRE);
        if (cur == port) return k;
        if (cur == 0 && !add) return -1;
        if (add && (cur == 0 || cur == REG_TOMB) &&
            __atomic_compare_exchange_n(&thr[k].port, &cur, port, false, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE))
            return k;
    }
    return -1;
}

static uint64_t h_load(bool thread, mach_port_t target)
{
    if (!thread) return __atomic_load_n(&task_h, __ATOMIC_ACQUIRE);
    long k = thr_slot(target, false);
    return k < 0 ? 0 : __atomic_load_n(&thr[k].h, __ATOMIC_ACQUIRE);
}

/* A send right of our own for port, as the kernel keeps one: the name, or MACH_PORT_DEAD if it died */
static mach_port_t h_retain(mach_port_t p)
{
    if (!MACH_PORT_VALID(p)) return p;
    return mach_port_mod_refs(mach_task_self(), p, MACH_PORT_RIGHT_SEND, 1) == KERN_SUCCESS ? p : MACH_PORT_DEAD;
}
static void h_release(uint64_t h)
{
    if ((h & H_SET) && MACH_PORT_VALID(h_port(h))) mach_port_deallocate(mach_task_self(), h_port(h));
}

static bool h_store(bool thread, mach_port_t target, mach_port_t port, exception_behavior_t b, thread_state_flavor_t f)
{
    long k = thread ? thr_slot(target, true) : 0;
    if (k < 0) return false;
    uint64_t *slot = thread ? &thr[k].h : &task_h;
    uint64_t h = h_pack(h_retain(port), b, f);
    h_release(__atomic_exchange_n(slot, h, __ATOMIC_ACQ_REL));
    if (MACH_PORT_VALID(port)) __atomic_store_n(&exc_used, 1, __ATOMIC_RELEASE);
    return true;
}

/* A thread's handlers end with it (runtime.c thread_hook, on the exiting thread). */
void hao_machexc_thread_exit(void)
{
    long k = __atomic_load_n(&exc_used, __ATOMIC_ACQUIRE) ? thr_slot(self_port(), false) : -1;
    if (k < 0) return;
    h_release(__atomic_exchange_n(&thr[k].h, 0, __ATOMIC_ACQ_REL));
    __atomic_store_n(&thr[k].port, REG_TOMB, __ATOMIC_RELEASE);
}

/* A fork child has none of these port names (natively it inherits the kernel's handlers). */
void hao_machexc_fork_child(void)
{
    memset(thr, 0, sizeof thr);
    task_h = 0;
    exc_used = 0;
    memset(live, 0, sizeof live);
}

typedef struct {
    exception_mask_t m[EXC_TYPES_COUNT + 1];
    mach_port_t p[EXC_TYPES_COUNT + 1];
    exception_behavior_t b[EXC_TYPES_COUNT + 1];
    thread_state_flavor_t f[EXC_TYPES_COUNT + 1];
    mach_msg_type_number_t n;
} exc_list;

/* out: EXC_BAD_ACCESS's handler (p0, b0, f0; ref0: the caller's send right for p0 is already taken)
 * merged with the kernel's list k, as the kernel lists handlers, cut to *cnt entries */
static void compose(mach_port_t p0, exception_behavior_t b0, thread_state_flavor_t f0, bool ref0, const exc_list *k,
                    exception_mask_t *masks, mach_msg_type_number_t *cnt, mach_port_t *ports,
                    exception_behavior_t *behs, thread_state_flavor_t *fls)
{
    exc_list o;
    o.m[0] = EXCB, o.p[0] = p0, o.b[0] = b0, o.f[0] = f0, o.n = 1;
    bool have = ref0;
    for (mach_msg_type_number_t i = 0; i < k->n; i++) {
        if (k->p[i] == p0 && k->b[i] == b0 && k->f[i] == f0) {
            o.m[0] |= k->m[i];
            if (have) { if (MACH_PORT_VALID(k->p[i])) mach_port_deallocate(mach_task_self(), k->p[i]); }
            else have = true;   /* the kernel's right serves */
            continue;
        }
        o.m[o.n] = k->m[i], o.p[o.n] = k->p[i], o.b[o.n] = k->b[i], o.f[o.n] = k->f[i], o.n++;
    }
    if (!have) o.p[0] = h_retain(p0);
    mach_msg_type_number_t n = o.n < *cnt ? o.n : *cnt;
    for (mach_msg_type_number_t i = n; i < o.n; i++)
        if (MACH_PORT_VALID(o.p[i])) mach_port_deallocate(mach_task_self(), o.p[i]);
    for (mach_msg_type_number_t i = 0; i < n; i++) masks[i] = o.m[i], ports[i] = o.p[i], behs[i] = o.b[i], fls[i] = o.f[i];
    *cnt = n;
}

static kern_return_t k_set(bool thread, mach_port_t target, exception_mask_t mask, mach_port_t port,
                           exception_behavior_t b, thread_state_flavor_t f)
{
    return thread ? thread_set_exception_ports(target, mask, port, b, f) : task_set_exception_ports(target, mask, port, b, f);
}
static kern_return_t k_get(bool thread, mach_port_t target, exception_mask_t mask, exc_list *k)
{
    k->n = EXC_TYPES_COUNT;
    return thread ? thread_get_exception_ports(target, mask, k->m, &k->n, k->p, k->b, k->f)
                  : task_get_exception_ports(target, mask, k->m, &k->n, k->p, k->b, k->f);
}

static bool virtual_target(bool thread, mach_port_t target, exception_mask_t mask)
{
    return (mask & EXCB) && (thread ? own_thread(target) : target == mach_task_self());
}

static kern_return_t exc_set(bool thread, mach_port_t target, exception_mask_t mask, mach_port_t port,
                             exception_behavior_t b, thread_state_flavor_t f)
{
    if (!virtual_target(thread, target, mask) || (uint32_t)f > H_FLAVOR_MAX) return k_set(thread, target, mask, port, b, f);
    /* the kernel checks the arguments and sets the other types (none: only the checks) */
    kern_return_t kr = k_set(thread, target, mask & ~EXCB, port, b, f);
    if (kr != KERN_SUCCESS) return kr;
    if (!h_store(thread, target, port, b, f)) return k_set(thread, target, EXCB, port, b, f);   /* no room: as before */
    return KERN_SUCCESS;
}

static kern_return_t exc_get(bool thread, mach_port_t target, exception_mask_t mask, exception_mask_t *masks,
                             mach_msg_type_number_t *cnt, mach_port_t *ports, exception_behavior_t *behs,
                             thread_state_flavor_t *fls)
{
    uint64_t h = (mask & EXCB) && (thread || target == mach_task_self()) ? h_load(thread, target) : 0;
    if (!(h & H_SET))
        return thread ? thread_get_exception_ports(target, mask, masks, cnt, ports, behs, fls)
                      : task_get_exception_ports(target, mask, masks, cnt, ports, behs, fls);
    exc_list k;
    kern_return_t kr = k_get(thread, target, mask & ~EXCB, &k);
    if (kr != KERN_SUCCESS) return kr;
    compose(h_port(h), h_beh(h), h_flavor(h), false, &k, masks, cnt, ports, behs, fls);
    return KERN_SUCCESS;
}

static kern_return_t exc_swap(bool thread, mach_port_t target, exception_mask_t mask, mach_port_t port,
                              exception_behavior_t b, thread_state_flavor_t f, exception_mask_t *masks,
                              mach_msg_type_number_t *cnt, mach_port_t *ports, exception_behavior_t *behs,
                              thread_state_flavor_t *fls)
{
    if (!virtual_target(thread, target, mask) || (uint32_t)f > H_FLAVOR_MAX)
        return thread ? thread_swap_exception_ports(target, mask, port, b, f, masks, cnt, ports, behs, fls)
                      : task_swap_exception_ports(target, mask, port, b, f, masks, cnt, ports, behs, fls);
    exc_list k;
    k.n = EXC_TYPES_COUNT;
    kern_return_t kr = thread ? thread_swap_exception_ports(target, mask & ~EXCB, port, b, f, k.m, &k.n, k.p, k.b, k.f)
                              : task_swap_exception_ports(target, mask & ~EXCB, port, b, f, k.m, &k.n, k.p, k.b, k.f);
    if (kr != KERN_SUCCESS) return kr;
    uint64_t old = h_load(thread, target);
    mach_port_t p0 = h_port(old);
    exception_behavior_t b0 = h_beh(old);
    thread_state_flavor_t f0 = h_flavor(old);
    bool ref0 = false;
    if (!(old & H_SET)) {   /* the kernel's own handler, which it keeps */
        exc_list kb;
        p0 = MACH_PORT_NULL, b0 = 0, f0 = 0;
        if (k_get(thread, target, EXCB, &kb) == KERN_SUCCESS && kb.n == 1) p0 = kb.p[0], b0 = kb.b[0], f0 = kb.f[0], ref0 = true;
    } else if (MACH_PORT_VALID(p0)) {
        p0 = h_retain(p0);   /* before the store below drops ours */
        ref0 = true;
    }
    if (!h_store(thread, target, port, b, f)) k_set(thread, target, EXCB, port, b, f);
    compose(p0, b0, f0, ref0, &k, masks, cnt, ports, behs, fls);
    return KERN_SUCCESS;
}

/* -- raising */

#pragma pack(push, 4)
typedef struct { mach_msg_header_t h; NDR_record_t ndr; kern_return_t rc; int flavor; mach_msg_type_number_t n; uint32_t w[]; } exc_reply;
#pragma pack(pop)
#define EXC_STATE_MAX 132   /* the largest flavor hao gives or takes (ARM_NEON_STATE64) */

/* One message to handler h, mach_exc.defs/exc.defs as the kernel sends them; the handler's return code */
static kern_return_t raise_one(uint64_t h, int64_t code0, int64_t code1, exc_rec *r)
{
    mach_port_t port = h_port(h);
    exception_behavior_t b = h_beh(h);
    int base = b & ~MACH_EXCEPTION_MASK, flavor = h_flavor(h);
    bool c64 = (b & MACH_EXCEPTION_CODES) != 0, ident = base != EXCEPTION_STATE, state = base != EXCEPTION_DEFAULT;
    if (!MACH_PORT_VALID(port) || base < EXCEPTION_DEFAULT || base > EXCEPTION_STATE_IDENTITY)
        return KERN_FAILURE;   /* the protected behaviors need an identity token hao does not make */
    union { mach_msg_header_t h; uint32_t w[64 + EXC_STATE_MAX]; } m;
    uint32_t *w = m.w + sizeof(mach_msg_header_t) / 4;
    if (ident) {
        *w++ = 2;   /* mach_msg_body_t: the thread and the task */
        mach_msg_port_descriptor_t d[2];
        memset(d, 0, sizeof d);
        d[0].name = self_port(), d[1].name = mach_task_self();
        for (int i = 0; i < 2; i++) d[i].disposition = MACH_MSG_TYPE_COPY_SEND, d[i].type = MACH_MSG_PORT_DESCRIPTOR;
        memcpy(w, d, sizeof d);
        w += sizeof d / 4;
    }
    memcpy(w, &NDR_record, sizeof NDR_record);
    w += sizeof NDR_record / 4;
    *w++ = EXC_BAD_ACCESS;
    *w++ = 2;
    if (c64) {
        memcpy(w, &code0, 8), memcpy(w + 2, &code1, 8);
        w += 4;
    } else {
        *w++ = (uint32_t)code0, *w++ = (uint32_t)code1;
    }
    if (state) {
        mach_msg_type_number_t n = EXC_STATE_MAX;
        if (put_words(flavor, &r->ss, &r->ns, &r->es, w + 2, &n) != KERN_SUCCESS) return KERN_FAILURE;   /* as the kernel's own state read fails */
        w[0] = (uint32_t)flavor, w[1] = n;
        w += 2 + n;
    }
    mach_port_t reply = MACH_PORT_NULL;   /* a port of its own (a trap): not the thread's MIG reply port */
    if (mach_port_allocate(mach_task_self(), MACH_PORT_RIGHT_RECEIVE, &reply) != KERN_SUCCESS) return KERN_FAILURE;
    int id = (c64 ? 2405 : 2401) + base - EXCEPTION_DEFAULT;
    m.h.msgh_bits = MACH_MSGH_BITS(MACH_MSG_TYPE_COPY_SEND, MACH_MSG_TYPE_MAKE_SEND_ONCE) | (ident ? MACH_MSGH_BITS_COMPLEX : 0);
    m.h.msgh_size = (mach_msg_size_t)((char *)w - (char *)m.w);
    m.h.msgh_remote_port = port;
    m.h.msgh_local_port = reply;
    m.h.msgh_voucher_port = MACH_PORT_NULL;
    m.h.msgh_id = id;
    kern_return_t kr = mach_msg(&m.h, MACH_SEND_MSG | MACH_RCV_MSG, m.h.msgh_size, sizeof m, reply, MACH_MSG_TIMEOUT_NONE,
                                MACH_PORT_NULL);
    if (kr == KERN_SUCCESS) {
        const exc_reply *rp = (const exc_reply *)&m;
        if (rp->h.msgh_id != id + 100 || rp->h.msgh_size < offsetof(exc_reply, flavor)) kr = MIG_REPLY_MISMATCH;
        else if ((kr = rp->rc) == KERN_SUCCESS && state) {
            /* the reply's state, in the flavor it names */
            if (rp->h.msgh_size < offsetof(exc_reply, w) || rp->n > EXC_STATE_MAX ||
                rp->h.msgh_size < offsetof(exc_reply, w) + rp->n * 4)
                kr = MIG_TYPE_ERROR;
            else if ((kr = take_words(rp->flavor, rp->w, rp->n, &r->ss, &r->ns)) == KERN_SUCCESS)
                r->changed = true;
        }
        mach_msg_destroy(&m.h);
    }
    mach_port_mod_refs(mach_task_self(), reply, MACH_PORT_RIGHT_RECEIVE, -1);
    return kr;
}

/* The guest registers a handler changed go back into the thread's guest state; a new pc (or any change:
 * the faulting instruction runs again from them) restarts guest execution there, from the dispatcher of
 * the interrupted segment, as a signal handler that moved pc does (signals.c deliver). */
static void apply(hao_thread *t, const exc_rec *r, const exc_rec *orig, ucontext_t *uc, bool flags_in_host, int fe)
{
    hao_cpu *c = &t->cpu;
    if (!memcmp(&r->ss, &orig->ss, sizeof r->ss) && !memcmp(&r->ns, &orig->ns, sizeof r->ns)) return;
    if (!c->host_scratch[HAO_SCRATCH_IN_GUEST] || !t->seg) {
        if (hao_verbose) fprintf(stderr, "hao: exception handler changed registers outside guest execution; ignored\n");
        return;
    }
    memcpy(c->x, r->ss.x, sizeof r->ss.x);
    c->x[29] = r->ss.fp;
    c->x[30] = r->ss.lr;
    c->x[31] = r->ss.sp;
    memcpy(c->v, r->ns.v, sizeof c->v);
    if (r->ns.fpsr != orig->ns.fpsr) a64_fpsr_write(c, r->ns.fpsr);   /* through the accessors: RMode, FZ, flags */
    if (r->ns.fpcr != orig->ns.fpcr) a64_fpcr_write(c, r->ns.fpcr);
    if ((r->ss.cpsr ^ orig->ss.cpsr) >> 28) hao_set_nzcv(c, r->ss.cpsr >> 28);
    else if (flags_in_host) c->flags = hao_flags_from_rflags(uc->uc_mcontext->__ss.__rflags);
    c->pc = r->ss.pc;
    c->host_scratch[0] = 0;
    c->host_scratch[HAO_SCRATCH_IN_GUEST] = c->host_scratch[HAO_SCRATCH_HELPER] = 0;
    pthread_sigmask(SIG_SETMASK, &uc->uc_sigmask, NULL);
    errno = fe;
    _longjmp(t->seg->jb, 1);   /* the interrupted segment's hao_run (runtime.c) */
}

bool hao_machexc_raise(int sig, const siginfo_t *si, ucontext_t *uc, int fe)
{
    if (!__atomic_load_n(&exc_used, __ATOMIC_ACQUIRE) || (sig != SIGSEGV && sig != SIGBUS) || hao_sig_sent(si, uc)) return false;
    uint32_t me = self_port();
    long tk = thr_slot(me, false);
    uint64_t hs[2] = {tk < 0 ? 0 : __atomic_load_n(&thr[tk].h, __ATOMIC_ACQUIRE), __atomic_load_n(&task_h, __ATOMIC_ACQUIRE)};
    if (!MACH_PORT_VALID(h_port(hs[0])) && !MACH_PORT_VALID(h_port(hs[1]))) return false;
    /* the arm64 codes: a translation fault is KERN_INVALID_ADDRESS (SIGSEGV), a permission fault
     * KERN_PROTECTION_FAILURE (SIGBUS, as on x86_64) */
    uint64_t addr = (uint64_t)(uintptr_t)si->si_addr;
    int64_t code0 = sig == SIGSEGV && si->si_code != SEGV_ACCERR ? KERN_INVALID_ADDRESS : KERN_PROTECTION_FAILURE;
    hao_thread *g = hao_current_peek();
    exc_rec r, orig;
    snapshot(g, false, &uc->uc_mcontext->__ss, &r.ss, &r.ns);
    /* a data abort from EL0, as signals.c reports it: WnR from the x86 error code, translation or
     * permission fault */
    uint32_t err = uc->uc_mcontext->__es.__err;
    r.es.far = addr;
    r.es.esr = 0x24u << 26 | 1u << 25 | ((err & 2) ? 1u << 6 : 0) | (code0 == KERN_PROTECTION_FAILURE ? 0x0Fu : 0x07u);
    r.es.exception = 0;
    r.changed = false;
    orig = r;
    bool flags_in_host = false;
    uint64_t gpc;
    if (g && g->cpu.host_scratch[HAO_SCRATCH_IN_GUEST]) (void)hao_jit_locate(uc->uc_mcontext->__ss.__rip, &gpc, &flags_in_host);
    bool listed = live_add(me, &r);
    kern_return_t kr = KERN_FAILURE;
    for (int i = 0; i < 2 && kr != KERN_SUCCESS; i++)
        if (hs[i] & H_SET) kr = raise_one(hs[i], code0, (int64_t)addr, &r);
    if (listed) live_del(&r);
    if (kr != KERN_SUCCESS) return false;
    if (g) apply(g, &r, &orig, uc, flags_in_host, fe);   /* returns when nothing changed */
    return true;
}

enum { MT_GET_STATE, MT_SET_STATE, MT_STACKADDR, MT_STACKSIZE, MT_TASK_SET, MT_TASK_GET, MT_TASK_SWAP, MT_THREAD_SET,
       MT_THREAD_GET, MT_THREAD_SWAP, MT_SUSPEND };

/* ---- thread_suspend by guest code
 *
 * A sampling profiler or crash reporter suspends another thread and then
 * keeps running its own guest code, which may need hao's locks (jit_lock to
 * translate a block it has not run before). On native ARM there are no such
 * locks; here a thread suspended inside one of hao's critical sections
 * would hold it until resumed, and the suspender would wait for it forever.
 * So a guest's suspension of another thread of this task lands only outside
 * them: suspended inside one, the thread is resumed to finish the section
 * and suspended again. thread_suspend returns once the thread has stopped,
 * so its t->crit is read after its last store. Suspension counts nest as
 * the kernel's do: each retry resumes exactly the suspension it added. */
static kern_return_t guest_suspend(thread_act_t th)
{
    if (th == self_port()) return thread_suspend(th);
    for (unsigned k = 0;; k++) {
        kern_return_t kr = thread_suspend(th);
        if (kr != KERN_SUCCESS) return kr;
        hao_thread *g = reg_find(th);
        if (!g || !__atomic_load_n(&g->crit, __ATOMIC_ACQUIRE)) return KERN_SUCCESS;
        if ((kr = thread_resume(th)) != KERN_SUCCESS) return kr;
        if (k < 64) sched_yield();
        else usleep(k < 1000 ? 50 : 1000);
    }
}

static void trap_machthread(hao_thread *t, uint64_t which)
{
    uint64_t *x = t->cpu.x;
    switch (which) {
    case MT_GET_STATE:
        x[0] = (uint32_t)get_state(t, (mach_port_t)x[0], (int)x[1], (uint32_t *)(uintptr_t)x[2],
                                   (mach_msg_type_number_t *)(uintptr_t)x[3]);
        return;
    case MT_STACKADDR: case MT_STACKSIZE: {
        pthread_t th = (pthread_t)(uintptr_t)x[0];
        uint64_t top, size;
        if (guest_stack_of(t, th, &top, &size)) x[0] = which == MT_STACKADDR ? top : size;
        else x[0] = which == MT_STACKADDR ? (uint64_t)(uintptr_t)pthread_get_stackaddr_np(th) : pthread_get_stacksize_np(th);
        return;
    }
    case MT_SUSPEND:
        x[0] = (uint32_t)guest_suspend((thread_act_t)x[0]);
        return;
    case MT_SET_STATE:
        x[0] = (uint32_t)set_state((mach_port_t)x[0], (int)x[1], (const uint32_t *)(uintptr_t)x[2], (mach_msg_type_number_t)x[3]);
        return;
    case MT_TASK_SET: case MT_THREAD_SET:
        x[0] = (uint32_t)exc_set(which == MT_THREAD_SET, (mach_port_t)x[0], (exception_mask_t)x[1], (mach_port_t)x[2],
                                 (exception_behavior_t)x[3], (thread_state_flavor_t)x[4]);
        return;
    case MT_TASK_GET: case MT_THREAD_GET:
        x[0] = (uint32_t)exc_get(which == MT_THREAD_GET, (mach_port_t)x[0], (exception_mask_t)x[1],
                                 (exception_mask_t *)(uintptr_t)x[2], (mach_msg_type_number_t *)(uintptr_t)x[3],
                                 (mach_port_t *)(uintptr_t)x[4], (exception_behavior_t *)(uintptr_t)x[5],
                                 (thread_state_flavor_t *)(uintptr_t)x[6]);
        return;
    case MT_TASK_SWAP: case MT_THREAD_SWAP: {
        const uint64_t *sp = (const uint64_t *)(uintptr_t)x[31];   /* arguments 9 and 10 */
        x[0] = (uint32_t)exc_swap(which == MT_THREAD_SWAP, (mach_port_t)x[0], (exception_mask_t)x[1], (mach_port_t)x[2],
                                  (exception_behavior_t)x[3], (thread_state_flavor_t)x[4],
                                  (exception_mask_t *)(uintptr_t)x[5], (mach_msg_type_number_t *)(uintptr_t)x[6],
                                  (mach_port_t *)(uintptr_t)x[7], (exception_behavior_t *)(uintptr_t)sp[0],
                                  (thread_state_flavor_t *)(uintptr_t)sp[1]);
        return;
    }
    default:
        x[0] = (uint32_t)KERN_INVALID_ARGUMENT;
        return;
    }
}

static const struct { const char *name; uint64_t which; } traps[] = {
    {"_pthread_get_stackaddr_np", MT_STACKADDR},
    {"_pthread_get_stacksize_np", MT_STACKSIZE},
    {"_task_get_exception_ports", MT_TASK_GET},
    {"_task_set_exception_ports", MT_TASK_SET},
    {"_task_swap_exception_ports", MT_TASK_SWAP},
    {"_thread_get_exception_ports", MT_THREAD_GET},
    {"_thread_get_state", MT_GET_STATE},
    {"_thread_set_exception_ports", MT_THREAD_SET},
    {"_thread_set_state", MT_SET_STATE},
    {"_thread_suspend", MT_SUSPEND},
    {"_thread_swap_exception_ports", MT_THREAD_SWAP},
};
static hao_name_index traps_index = HAO_NAME_INDEX(traps, NULL);

bool hao_machthread_interpose(const char *name, uint64_t *addr)
{
    long k = hao_name_find(&traps_index, name);
    if (k < 0) return false;
    *addr = hao_trap_address(traps[k].name, trap_machthread, traps[k].which);
    return true;
}

void hao_machthread_interpose_names(hao_name_fn cb, void *ctx) { hao_name_each(&traps_index, cb, ctx); }
