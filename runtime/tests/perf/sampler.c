/*
 * In-process sampling profiler for host benchmarks (tests/perf/): loaded
 * with DYLD_INSERT_LIBRARIES into an x86_64 process, it samples the main
 * thread every HAO_SAMPLE_US microseconds (default 200) from its own thread
 * (thread_suspend, thread_get_state, a frame-pointer walk, thread_resume)
 * and at exit prints to stderr the functions most often on the stack
 * ("incl") and at the top ("self"), as percentages of the samples. No
 * debugger, no task port of another process: it reads its own threads only.
 *   DYLD_INSERT_LIBRARIES=sampler.dylib [HAO_SAMPLE_US=200] [HAO_SAMPLE_TOP=25] PROGRAM
 */
#include <dlfcn.h>
#include <mach/mach.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#define MAXF 48
#define NSYM 8192
static thread_t target;
static volatile int stop;
static struct { uint64_t pc, self, incl; } syms[NSYM];   /* by function start (dladdr at exit) */
static uint64_t pcs_n, samples;
static uint64_t (*pcs)[MAXF + 1];
static size_t pcs_cap;

static void *sampler(void *arg)
{
    (void)arg;
    unsigned us = getenv("HAO_SAMPLE_US") ? (unsigned)atoi(getenv("HAO_SAMPLE_US")) : 200;
    while (!stop) {
        usleep(us);
        if (thread_suspend(target) != KERN_SUCCESS) continue;
        x86_thread_state64_t st;
        mach_msg_type_number_t cnt = x86_THREAD_STATE64_COUNT;
        if (thread_get_state(target, x86_THREAD_STATE64, (thread_state_t)&st, &cnt) == KERN_SUCCESS && pcs_n < pcs_cap) {
            uint64_t *row = pcs[pcs_n];
            unsigned n = 0;
            row[1 + n++] = st.__rip;
            uint64_t fp = st.__rbp;
            /* a leaf without a frame yet: its caller is at rsp */
            vm_size_t got;
            uint64_t ra = 0;
            if (vm_read_overwrite(mach_task_self(), st.__rsp, 8, (vm_address_t)&ra, &got) == KERN_SUCCESS && ra > 0x1000)
                row[1 + n++] = ra;
            while (fp && !(fp & 7) && n < MAXF) {
                uint64_t fr[2];
                if (vm_read_overwrite(mach_task_self(), fp, 16, (vm_address_t)fr, &got) != KERN_SUCCESS) break;
                if (!fr[1]) break;
                row[1 + n++] = fr[1];
                if (fr[0] <= fp) break;
                fp = fr[0];
            }
            row[0] = n;
            pcs_n++;
        }
        thread_resume(target);
    }
    return NULL;
}

static int find(uint64_t start)
{
    unsigned h = (unsigned)((start * 0x9E3779B97F4A7C15ull) >> 51) & (NSYM - 1);
    for (unsigned k = 0; k < NSYM; k++, h = (h + 1) & (NSYM - 1)) {
        if (syms[h].pc == start) return (int)h;
        if (!syms[h].pc) { syms[h].pc = start; return (int)h; }
    }
    return -1;
}

static int by_incl(const void *a, const void *b)
{
    const __typeof__(syms[0]) *x = a, *y = b;
    return (x->incl < y->incl) - (x->incl > y->incl);
}
static int by_self(const void *a, const void *b)
{
    const __typeof__(syms[0]) *x = a, *y = b;
    return (x->self < y->self) - (x->self > y->self);
}

static const char *name_of(uint64_t start, char *buf, size_t n)
{
    Dl_info di;
    if (dladdr((void *)(uintptr_t)start, &di) && di.dli_sname) {
        const char *lib = di.dli_fname ? strrchr(di.dli_fname, '/') : NULL;
        snprintf(buf, n, "%s`%s", lib ? lib + 1 : "?", di.dli_sname);
    } else snprintf(buf, n, "%#llx", (unsigned long long)start);
    return buf;
}

static void report(void)
{
    stop = 1;
    usleep(5000);
    samples = pcs_n;
    for (uint64_t s = 0; s < pcs_n; s++) {
        uint64_t starts[MAXF];
        unsigned n = (unsigned)pcs[s][0], u = 0;
        for (unsigned k = 0; k < n; k++) {
            uint64_t pc = pcs[s][1 + k] - (k ? 1 : 0);
            Dl_info di;
            uint64_t st = dladdr((void *)(uintptr_t)pc, &di) && di.dli_saddr ? (uint64_t)(uintptr_t)di.dli_saddr : pc;
            bool dup = false;
            for (unsigned j = 0; j < u; j++) dup |= starts[j] == st;
            if (dup) continue;
            starts[u++] = st;
            int h = find(st);
            if (h < 0) continue;
            syms[h].incl++;
            if (!k) syms[h].self++;
        }
    }
    int top = getenv("HAO_SAMPLE_TOP") ? atoi(getenv("HAO_SAMPLE_TOP")) : 25;
    char buf[512];
    fprintf(stderr, "sampler: %llu samples\n", (unsigned long long)samples);
    if (!samples) return;
    qsort(syms, NSYM, sizeof syms[0], by_incl);
    for (int k = 0; k < top && syms[k].incl; k++)
        fprintf(stderr, "sampler incl %5.1f%% %s\n", 100.0 * syms[k].incl / samples, name_of(syms[k].pc, buf, sizeof buf));
    qsort(syms, NSYM, sizeof syms[0], by_self);
    for (int k = 0; k < top && syms[k].self; k++)
        fprintf(stderr, "sampler self %5.1f%% %s\n", 100.0 * syms[k].self / samples, name_of(syms[k].pc, buf, sizeof buf));
}

__attribute__((constructor)) static void start(void)
{
    if (!pthread_main_np()) return;
    target = mach_thread_self();
    pcs_cap = 200000;
    pcs = calloc(pcs_cap, sizeof *pcs);
    if (!pcs) return;
    pthread_t th;
    pthread_create(&th, NULL, sampler, NULL);
    pthread_detach(th);
    atexit(report);
}
