// Mach exception ports for EXC_BAD_ACCESS set by the guest. hao takes faults on
// non-executable guest pages to enter guest code from native code; natively a
// port sees only the program's own faults, here one per scenario:
//   - qsort, a CFArray sort and a new thread (native->guest calls) send no message;
//   - EXCEPTION_DEFAULT: the handler reads the faulting thread's registers and
//     exception state, then declines (KERN_FAILURE): the signal handler runs;
//   - a thread port before the task port: both see the fault, in that order;
//   - EXCEPTION_STATE_IDENTITY: the reply's new state skips the instruction
//     and sets x0; EXCEPTION_STATE on a write to a read-only page;
//   - EXCEPTION_DEFAULT whose handler moves the thread with thread_set_state;
//   - task_get/swap_exception_ports read back what was set.
// build: -framework CoreFoundation
#include <stdio.h>
#include <stdarg.h>
#include <stddef.h>
#include <stdlib.h>
#include <string.h>
#include <setjmp.h>
#include <signal.h>
#include <pthread.h>
#include <unistd.h>
#include <ptrauth.h>
#include <sys/mman.h>
#include <mach/mach.h>
#include <CoreFoundation/CoreFoundation.h>

#pragma pack(push, 4)
typedef struct { mach_msg_header_t h; mach_msg_body_t b; mach_msg_port_descriptor_t thread, task; NDR_record_t ndr;
                 exception_type_t exc; mach_msg_type_number_t ncode; int64_t code[2]; } raise_msg;
typedef struct { mach_msg_header_t h; NDR_record_t ndr; exception_type_t exc; mach_msg_type_number_t ncode;
                 int64_t code[2]; } state_msg;
typedef struct { mach_msg_header_t h; mach_msg_body_t b; mach_msg_port_descriptor_t thread, task; NDR_record_t ndr;
                 exception_type_t exc; mach_msg_type_number_t ncode; int64_t code[2]; } ident_msg;
typedef struct { mach_msg_header_t h; NDR_record_t ndr; kern_return_t rc; int flavor; mach_msg_type_number_t nstate;
                 uint32_t state[1296]; } state_reply;
#pragma pack(pop)

extern char fault_insn[];   /* the load below */
__attribute__((noinline)) static long fault_load(long *p)
{
    register long x0 __asm__("x0") = (long)p;
    __asm__ volatile(".globl _fault_insn\n_fault_insn: ldr x0, [x0]" : "+r"(x0) : : "memory");
    return x0;
}

enum { DECLINE, SKIP_STATE, SKIP_SETSTATE };
static volatile int mode;
static char logbuf[4096];
static int loglen;
static pthread_mutex_t loglock = PTHREAD_MUTEX_INITIALIZER;
static void logf_(const char *fmt, ...) __attribute__((format(printf, 1, 2)));
static void logf_(const char *fmt, ...)
{
    va_list ap;
    va_start(ap, fmt);
    pthread_mutex_lock(&loglock);
    loglen += vsnprintf(logbuf + loglen, sizeof logbuf - loglen, fmt, ap);
    pthread_mutex_unlock(&loglock);
    va_end(ap);
}
static void logflush(const char *what)
{
    pthread_mutex_lock(&loglock);
    printf("%s:%s\n", what, logbuf);
    loglen = 0;
    logbuf[0] = 0;
    pthread_mutex_unlock(&loglock);
}

static volatile long *ro;   /* a read-only page */
static const char *addr(int64_t a)
{
    static char b[32];
    if (a && a == (int64_t)(uintptr_t)ro) return "the read-only page";
    snprintf(b, sizeof b, "%#llx", (unsigned long long)a);
    return b;
}

static const char *pcwhere(uint64_t pc) { return pc == (uint64_t)(uintptr_t)fault_insn ? "at the load" : "elsewhere"; }

/* the faulting thread's registers and exception state, as a crash reporter reads them */
static void read_thread(mach_port_t th)
{
    arm_thread_state64_t ts;
    mach_msg_type_number_t n = ARM_THREAD_STATE64_COUNT;
    kern_return_t kr = thread_get_state(th, ARM_THREAD_STATE64, (thread_state_t)&ts, &n);
    logf_(" get_state %d pc %s", kr, kr ? "-" : pcwhere(arm_thread_state64_get_pc(ts)));
    arm_exception_state64_t es;
    memset(&es, 0, sizeof es);
    n = ARM_EXCEPTION_STATE64_COUNT;
    kr = thread_get_state(th, ARM_EXCEPTION_STATE64, (thread_state_t)&es, &n);
    logf_(" exc_state %d far %s esr_ec %#x", kr, addr((int64_t)es.__far), es.__esr >> 26);
}

static void skip_insn(arm_thread_state64_t *ts, uint64_t x0)
{
    uint64_t pc = arm_thread_state64_get_pc(*ts) + 4;
    arm_thread_state64_set_pc_fptr(*ts, ptrauth_sign_unauthenticated((void *)(uintptr_t)pc, ptrauth_key_function_pointer, 0));
    ts->__x[0] = x0;
}

static mach_port_t P1, P2;
static const char *pname(mach_port_t p) { return p == P1 ? "P1" : p == P2 ? "P2" : p ? "other" : "null"; }

static void *server(void *arg)
{
    mach_port_t port = (mach_port_t)(uintptr_t)arg;
    for (;;) {
        union { mach_msg_header_t h; raise_msg r; state_msg s; ident_msg i; char buf[8192]; } in;
        if (mach_msg(&in.h, MACH_RCV_MSG, 0, sizeof in, port, MACH_MSG_TIMEOUT_NONE, MACH_PORT_NULL)) continue;
        state_reply r;
        memset(&r, 0, sizeof r);
        r.ndr = NDR_record;
        r.rc = KERN_FAILURE;
        mach_msg_size_t rsize = offsetof(state_reply, state);
        int id = in.h.msgh_id;
        logf_(" [%s id %d", pname(port), id);
        if (id == 2405) {
            logf_(" exc %d codes %u %#llx %s", in.r.exc, in.r.ncode, (unsigned long long)in.r.code[0], addr(in.r.code[1]));
            read_thread(in.r.thread.name);
            if (mode == SKIP_SETSTATE) {
                arm_thread_state64_t ts;
                mach_msg_type_number_t n = ARM_THREAD_STATE64_COUNT;
                thread_get_state(in.r.thread.name, ARM_THREAD_STATE64, (thread_state_t)&ts, &n);
                skip_insn(&ts, 7);
                r.rc = thread_set_state(in.r.thread.name, ARM_THREAD_STATE64, (thread_state_t)&ts, n);
                logf_(" set_state %d", r.rc);
            }
            mach_port_deallocate(mach_task_self(), in.r.thread.name);
            mach_port_deallocate(mach_task_self(), in.r.task.name);
            rsize = offsetof(state_reply, flavor);
        } else if (id == 2406 || id == 2407) {
            int ncode = id == 2406 ? (int)in.s.ncode : (int)in.i.ncode;
            int64_t *code = id == 2406 ? in.s.code : in.i.code;
            /* the flavor and state follow the codes actually sent */
            int *fp = (int *)(code + ncode);
            int flavor = fp[0];
            mach_msg_type_number_t nstate = (mach_msg_type_number_t)fp[1];
            uint32_t *st = (uint32_t *)(fp + 2);
            logf_(" exc %d codes %d %#llx %s flavor %d count %u", id == 2406 ? in.s.exc : in.i.exc, ncode,
                  (unsigned long long)code[0], addr(code[1]), flavor, nstate);
            if (flavor == ARM_THREAD_STATE64 && nstate == ARM_THREAD_STATE64_COUNT) {
                arm_thread_state64_t ts;
                memcpy(&ts, st, sizeof ts);
                logf_(" pc %s", pcwhere(arm_thread_state64_get_pc(ts)));
                if (mode == SKIP_STATE) {
                    skip_insn(&ts, 42);
                    r.rc = KERN_SUCCESS;
                    r.flavor = flavor;
                    r.nstate = nstate;
                    memcpy(r.state, &ts, sizeof ts);
                    rsize = offsetof(state_reply, state) + nstate * 4;
                }
            }
            if (id == 2407) {
                mach_port_deallocate(mach_task_self(), in.i.thread.name);
                mach_port_deallocate(mach_task_self(), in.i.task.name);
            }
        }
        logf_(" -> %d]", r.rc);
        r.h.msgh_bits = MACH_MSGH_BITS(MACH_MSGH_BITS_REMOTE(in.h.msgh_bits), 0);
        r.h.msgh_remote_port = in.h.msgh_remote_port;
        r.h.msgh_size = rsize;
        r.h.msgh_id = id + 100;
        mach_msg(&r.h, MACH_SEND_MSG, rsize, 0, MACH_PORT_NULL, MACH_MSG_TIMEOUT_NONE, MACH_PORT_NULL);
    }
    return 0;
}

static mach_port_t new_port(void)
{
    mach_port_t p;
    mach_port_allocate(mach_task_self(), MACH_PORT_RIGHT_RECEIVE, &p);
    mach_port_insert_right(mach_task_self(), p, p, MACH_MSG_TYPE_MAKE_SEND);
    pthread_t t;
    pthread_create(&t, 0, server, (void *)(uintptr_t)p);
    pthread_detach(t);
    return p;
}

static void show(const char *what, kern_return_t kr, mach_msg_type_number_t n, exception_mask_t *masks,
                 mach_port_t *ports, exception_behavior_t *beh, thread_state_flavor_t *fl)
{
    printf("%s: %d count %u", what, kr, n);
    for (unsigned i = 0; i < n; i++) {
        printf(" {%#x %s %#x %d}", masks[i], pname(ports[i]), beh[i], fl[i]);
        if (ports[i]) mach_port_deallocate(mach_task_self(), ports[i]);
    }
    printf("\n");
}

static void show_ports(const char *what, exception_mask_t want)
{
    exception_mask_t masks[EXC_TYPES_COUNT];
    mach_port_t ports[EXC_TYPES_COUNT];
    exception_behavior_t beh[EXC_TYPES_COUNT];
    thread_state_flavor_t fl[EXC_TYPES_COUNT];
    mach_msg_type_number_t n = EXC_TYPES_COUNT;
    kern_return_t kr = task_get_exception_ports(mach_task_self(), want, masks, &n, ports, beh, fl);
    show(what, kr, n, masks, ports, beh, fl);
}

static void *worker(void *arg) { return (void *)((long)arg * 3); }
static int cmp(const void *a, const void *b) { return *(const int *)a - *(const int *)b; }
static CFComparisonResult cfcmp(const void *a, const void *b, void *c)
{
    long x = (long)a, y = (long)b;
    return x < y ? kCFCompareLessThan : x > y ? kCFCompareGreaterThan : kCFCompareEqualTo;
}
static sigjmp_buf jb;
static volatile int caught;
static void on_sig(int s) { caught = s; siglongjmp(jb, 1); }

static void fault(const char *what, long *p)
{
    caught = 0;
    long v = -1;
    if (!sigsetjmp(jb, 1)) v = fault_load(p);
    usleep(20000);
    char b[96];
    snprintf(b, sizeof b, "%s: value %ld signal %d", what, caught ? -1 : v, caught);
    logflush(b);
}

int main(void)
{
    setvbuf(stdout, 0, _IOLBF, 0);
    signal(SIGSEGV, on_sig);
    signal(SIGBUS, on_sig);
    P1 = new_port();
    P2 = new_port();
    show_ports("initial", EXC_MASK_BAD_ACCESS);
    printf("set %d\n", task_set_exception_ports(mach_task_self(), EXC_MASK_BAD_ACCESS | EXC_MASK_BREAKPOINT, P1,
                                                EXCEPTION_DEFAULT | MACH_EXCEPTION_CODES, THREAD_STATE_NONE));
    show_ports("after set", EXC_MASK_BAD_ACCESS | EXC_MASK_BREAKPOINT);
    show_ports("bad access only", EXC_MASK_BAD_ACCESS);

    int a[64];
    for (int i = 0; i < 64; i++) a[i] = (i * 37) % 64;
    qsort(a, 64, sizeof(int), cmp);
    CFMutableArrayRef arr = CFArrayCreateMutable(0, 0, NULL);
    for (long i = 0; i < 32; i++) CFArrayAppendValue(arr, (void *)((i * 7) % 32));
    CFArraySortValues(arr, CFRangeMake(0, 32), cfcmp, NULL);
    usleep(20000);
    pthread_t w;
    void *wr = 0;
    pthread_create(&w, 0, worker, (void *)14);
    pthread_join(w, &wr);
    printf("thread %ld\n", (long)wr);
    printf("qsort %d %d CF %ld %ld\n", a[0], a[63], (long)CFArrayGetValueAtIndex(arr, 0), (long)CFArrayGetValueAtIndex(arr, 31));
    logflush("after callbacks");

    mode = DECLINE;
    fault("default", (long *)8);

    thread_act_t self = mach_thread_self();
    printf("thread set %d\n", thread_set_exception_ports(self, EXC_MASK_BAD_ACCESS, P2,
                                                          EXCEPTION_DEFAULT | MACH_EXCEPTION_CODES, THREAD_STATE_NONE));
    {
        exception_mask_t masks[EXC_TYPES_COUNT];
        mach_port_t ports[EXC_TYPES_COUNT];
        exception_behavior_t beh[EXC_TYPES_COUNT];
        thread_state_flavor_t fl[EXC_TYPES_COUNT];
        mach_msg_type_number_t n = EXC_TYPES_COUNT;
        kern_return_t kr = thread_get_exception_ports(self, EXC_MASK_BAD_ACCESS, masks, &n, ports, beh, fl);
        show("thread get", kr, n, masks, ports, beh, fl);
    }
    fault("thread then task", (long *)16);
    printf("thread clear %d\n", thread_set_exception_ports(self, EXC_MASK_BAD_ACCESS, MACH_PORT_NULL,
                                                            EXCEPTION_DEFAULT, THREAD_STATE_NONE));
    mach_port_deallocate(mach_task_self(), self);

    {
        exception_mask_t masks[EXC_TYPES_COUNT];
        mach_port_t ports[EXC_TYPES_COUNT];
        exception_behavior_t beh[EXC_TYPES_COUNT];
        thread_state_flavor_t fl[EXC_TYPES_COUNT];
        mach_msg_type_number_t n = EXC_TYPES_COUNT;
        kern_return_t kr = task_swap_exception_ports(mach_task_self(), EXC_MASK_BAD_ACCESS, P1,
                                                     EXCEPTION_STATE_IDENTITY | MACH_EXCEPTION_CODES, ARM_THREAD_STATE64,
                                                     masks, &n, ports, beh, fl);
        show("swap", kr, n, masks, ports, beh, fl);
    }
    show_ports("after swap", EXC_MASK_BAD_ACCESS | EXC_MASK_BREAKPOINT);
    mode = SKIP_STATE;
    fault("state identity", (long *)24);

    task_set_exception_ports(mach_task_self(), EXC_MASK_BAD_ACCESS, P1, EXCEPTION_STATE | MACH_EXCEPTION_CODES,
                             ARM_THREAD_STATE64);
    ro = mmap(0, 16384, PROT_READ, MAP_ANON | MAP_PRIVATE, -1, 0);
    mode = DECLINE;
    caught = 0;
    if (!sigsetjmp(jb, 1)) *ro = 1;
    usleep(20000);
    char b[64];
    snprintf(b, sizeof b, "write read-only: signal %d", caught);
    logflush(b);

    task_set_exception_ports(mach_task_self(), EXC_MASK_BAD_ACCESS, P1, EXCEPTION_DEFAULT | MACH_EXCEPTION_CODES,
                             THREAD_STATE_NONE);
    mode = SKIP_SETSTATE;
    fault("set_state", (long *)32);

    printf("clear %d\n", task_set_exception_ports(mach_task_self(), EXC_MASK_BAD_ACCESS | EXC_MASK_BREAKPOINT,
                                                  MACH_PORT_NULL, EXCEPTION_DEFAULT, THREAD_STATE_NONE));
    show_ports("after clear", EXC_MASK_BAD_ACCESS);
    mode = DECLINE;
    fault("no port", (long *)40);
    return 0;
}
