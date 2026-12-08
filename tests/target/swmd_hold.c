/* Target test helper (tests/target/README.md, swmd_interleave): a native
 * x86_64 library, inserted into the hao process with DYLD_INSERT_LIBRARIES
 * and opened by the translated program. It holds the allocating owner of one
 * generic metadata key at a chosen point, asks for the key from native
 * threads, and releases the owner when the later admission pass asks for the
 * same key, so the order "the pass publishes while the key is requested" is
 * made, not hoped for. No debugger, nothing in the runtime changes.
 *
 * Hold points (dyld interposing, which also applies to dlsym, so the guest's
 * and libhao's bindings reach them):
 *   1 before the provider lookup: _dyld_find_pointer_hash_table_entry, which
 *     the original getLibPrespecializedMetadata calls on the owner before the
 *     cache's lookup consults the guest provider;
 *   2 after a miss: swift_allocateGenericValueMetadata, which the guest's
 *     instantiation function calls once both lookups missed.
 * Release: swift_getGenericMetadata asked for the held key from the queue
 * "hao.swmd.late" (the pass has published its map by then), or a timeout.
 * Every allocation for the key is recorded, so the program can tell the
 * runtime's own object from an adopted prebuilt one.
 *
 * Every function the program calls takes and returns integers only. */
#include <dispatch/dispatch.h>
#include <dlfcn.h>
#include <pthread.h>
#include <stdatomic.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

typedef struct { const void *value; uintptr_t state; } md_response;
extern __attribute__((swiftcall)) md_response swift_getGenericMetadata(uintptr_t, const void *const *, const void *);
extern void *swift_allocateGenericValueMetadata(const void *, const void *const *, const void *, size_t);
extern const void *_dyld_find_pointer_hash_table_entry(const void *, const void *, unsigned, const void *const *);

enum { HOLD_BEFORE_LOOKUP = 1, HOLD_AFTER_MISS = 2 };
enum { BY_PASS = 1, BY_TIMEOUT = 2 };
#define MAX_THREADS 16
#define MAX_ANSWERS 64
#define HOLD_TIMEOUT_S 25

static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t changed = PTHREAD_COND_INITIALIZER;
static struct {
    uintptr_t descriptor, argument, where;   /* the armed key and hold point */
    uintptr_t held;                          /* where the owner is held, 0 = not (yet) */
    uintptr_t released;                      /* BY_PASS or BY_TIMEOUT */
    uintptr_t pass_requested;                /* the pass asked while the owner was held */
    uintptr_t pass_answer;                   /* what the pass got */
    uintptr_t pass_done;                     /* the pass's request returned */
    uintptr_t allocations, allocated;        /* instantiations of the key, the last object */
    uintptr_t owner_native;                  /* the held owner is a native thread */
    uintptr_t answers[MAX_ANSWERS];
    unsigned nanswers;
    pthread_t threads[MAX_THREADS];
    unsigned nthreads;
} st;
static __thread uintptr_t armed_where;      /* this thread's request is the one to hold */
static __thread int native_thread;          /* started by this library */

static int key_is(const void *descriptor, const void *const *arguments)
{
    return st.descriptor && (uintptr_t)descriptor == st.descriptor && arguments &&
           (uintptr_t)arguments[0] == st.argument;
}

static void note_answer(uintptr_t value)
{
    for (unsigned i = 0; i < st.nanswers; i++) if (st.answers[i] == value) return;
    if (st.nanswers < MAX_ANSWERS) st.answers[st.nanswers++] = value;
}

/* The armed thread stops here until the pass asks for the key. */
static void hold(uintptr_t where)
{
    armed_where = 0;
    pthread_mutex_lock(&lock);
    st.held = where;
    st.owner_native = (uintptr_t)native_thread;
    pthread_cond_broadcast(&changed);
    struct timespec until;
    clock_gettime(CLOCK_REALTIME, &until);
    until.tv_sec += HOLD_TIMEOUT_S;
    while (!st.released)
        if (pthread_cond_timedwait(&changed, &lock, &until)) { st.released = BY_TIMEOUT; break; }
    pthread_mutex_unlock(&lock);
}

static const void *hold_find(const void *table, const void *key, unsigned count, const void *const *arguments)
{
    if (armed_where == HOLD_BEFORE_LOOKUP && count >= 1 && key_is(key, arguments)) hold(HOLD_BEFORE_LOOKUP);
    return _dyld_find_pointer_hash_table_entry(table, key, count, arguments);
}

static void *hold_allocate(const void *descriptor, const void *const *arguments, const void *pattern, size_t extra)
{
    int mine = key_is(descriptor, arguments);
    if (mine && armed_where == HOLD_AFTER_MISS) hold(HOLD_AFTER_MISS);
    void *object = swift_allocateGenericValueMetadata(descriptor, arguments, pattern, extra);
    if (mine) {
        pthread_mutex_lock(&lock);
        st.allocations++;
        st.allocated = (uintptr_t)object;
        pthread_mutex_unlock(&lock);
    }
    return object;
}

static int on_late_queue(void)
{
    const char *label = dispatch_queue_get_label(DISPATCH_CURRENT_QUEUE_LABEL);
    return label && !strcmp(label, "hao.swmd.late");
}

static __attribute__((swiftcall)) md_response hold_generic(uintptr_t request, const void *const *arguments,
                                                           const void *descriptor)
{
    int pass = key_is(descriptor, arguments) && on_late_queue();
    if (pass) {
        pthread_mutex_lock(&lock);
        if (st.held && !st.released) { st.pass_requested = 1; st.released = BY_PASS; pthread_cond_broadcast(&changed); }
        pthread_mutex_unlock(&lock);
    }
    md_response r = swift_getGenericMetadata(request, arguments, descriptor);
    if (pass) {
        pthread_mutex_lock(&lock);
        st.pass_answer = (uintptr_t)r.value;
        st.pass_done = 1;
        pthread_cond_broadcast(&changed);
        pthread_mutex_unlock(&lock);
    }
    return r;
}

__attribute__((used, section("__DATA,__interpose"))) static const struct { const void *replacement, *original; }
interposers[] = {
    {(const void *)hold_find, (const void *)_dyld_find_pointer_hash_table_entry},
    {(const void *)hold_allocate, (const void *)swift_allocateGenericValueMetadata},
    {(const void *)hold_generic, (const void *)swift_getGenericMetadata},
};

/* With LOCK held: waits (bounded) until a pass that released the owner has
 * finished its request. 0: it is still running after the timeout. */
static int pass_finished_locked(void)
{
    struct timespec until;
    clock_gettime(CLOCK_REALTIME, &until);
    until.tv_sec += HOLD_TIMEOUT_S;
    while (st.pass_requested && !st.pass_done && !pthread_cond_timedwait(&changed, &lock, &until)) {}
    return !st.pass_requested || st.pass_done;
}

/* ---- called by the program ---- */

/* 1 when this library was inserted (its interposers are in effect). */
uintptr_t swmd_hold_active(void)
{
    return dlsym(RTLD_DEFAULT, "swift_allocateGenericValueMetadata") == (void *)hold_allocate;
}

/* Sets the key and hold point, resetting the record of the previous key.
 * this_thread != 0: the calling thread's next request for the key is held;
 * else the owner is the first thread swmd_hold_native starts. 0, and nothing
 * reset: the previous key's pass is still running (it would write into this
 * key's record); the program must stop. */
uintptr_t swmd_hold_arm(uintptr_t descriptor, uintptr_t argument, uintptr_t where, uintptr_t this_thread)
{
    pthread_mutex_lock(&lock);
    if (!pass_finished_locked()) { pthread_mutex_unlock(&lock); return 0; }
    memset(&st, 0, sizeof st);
    st.descriptor = descriptor; st.argument = argument; st.where = where;
    pthread_mutex_unlock(&lock);
    armed_where = this_thread ? where : 0;
    return 1;
}

/* Waits up to `ms` for the owner to be held; returns where (0: not held). */
uintptr_t swmd_hold_wait(uintptr_t ms)
{
    pthread_mutex_lock(&lock);
    struct timespec until;
    clock_gettime(CLOCK_REALTIME, &until);
    until.tv_sec += (time_t)(ms / 1000);
    until.tv_nsec += (long)(ms % 1000) * 1000000L;
    if (until.tv_nsec >= 1000000000L) { until.tv_sec++; until.tv_nsec -= 1000000000L; }
    while (!st.held && !pthread_cond_timedwait(&changed, &lock, &until)) {}
    uintptr_t where = st.held;
    pthread_mutex_unlock(&lock);
    return where;
}

typedef struct { int owner; unsigned rounds; } native_job;
static native_job jobs[MAX_THREADS];

static void *native_requests(void *p)
{
    native_job *job = p;
    native_thread = 1;
    if (job->owner) armed_where = st.where;
    const void *arguments[1] = {(const void *)st.argument};
    for (unsigned i = 0; i < job->rounds; i++) {
        md_response r = swift_getGenericMetadata(0, arguments, (const void *)st.descriptor);
        pthread_mutex_lock(&lock);
        note_answer((uintptr_t)r.value);
        pthread_mutex_unlock(&lock);
    }
    return NULL;
}

/* Native threads asking for the armed key. owner != 0: the first one is the
 * owner (asks alone; returns once it is held, or after `ms`), the rest ask
 * while it is held. owner == 0: all ask now (the owner is elsewhere). */
uintptr_t swmd_hold_native(uintptr_t threads, uintptr_t rounds, uintptr_t owner, uintptr_t ms)
{
    if (threads > MAX_THREADS) threads = MAX_THREADS;
    unsigned first = 0;
    if (owner && threads) {
        jobs[0] = (native_job){1, 1};
        if (pthread_create(&st.threads[0], NULL, native_requests, &jobs[0])) return 0;
        st.nthreads = 1; first = 1;
        if (!swmd_hold_wait(ms)) return 0;
    }
    for (unsigned i = first; i < threads; i++) {
        jobs[i] = (native_job){0, (unsigned)rounds};
        if (pthread_create(&st.threads[i], NULL, native_requests, &jobs[i])) return 0;
        st.nthreads = i + 1;
    }
    return st.nthreads;
}

/* Joins the native threads; copies their distinct answers into out (at most
 * max) and returns how many there were. */
uintptr_t swmd_hold_join(uintptr_t out, uintptr_t max)
{
    for (unsigned i = 0; i < st.nthreads; i++) pthread_join(st.threads[i], NULL);
    st.nthreads = 0;
    pthread_mutex_lock(&lock);
    unsigned n = st.nanswers;
    for (unsigned i = 0; i < n && i < max; i++) ((uintptr_t *)out)[i] = st.answers[i];
    pthread_mutex_unlock(&lock);
    return n;
}

/* The record of the armed key, as eight words into out:
 * held, released, pass_requested, pass_answer, allocations, allocated, owner_native, where.
 * Joining the requesters does not join the pass: this waits for its answer
 * (pass_answer stays 0 when it did not finish in time, a failure). */
uintptr_t swmd_hold_report(uintptr_t out)
{
    uintptr_t *o = (uintptr_t *)out;
    pthread_mutex_lock(&lock);
    pass_finished_locked();
    o[0] = st.held; o[1] = st.released; o[2] = st.pass_requested; o[3] = st.pass_answer;
    o[4] = st.allocations; o[5] = st.allocated; o[6] = st.owner_native; o[7] = st.where;
    pthread_mutex_unlock(&lock);
    return 8;
}

/* Host self-test only (no cache provider, no admission passes): asks for the
 * armed key from a queue with the pass's label once the owner is held, as
 * the pass would after publishing. */
static void fake_pass(void *unused)
{
    (void)unused;
    const void *arguments[1] = {(const void *)st.argument};
    hold_generic(0, arguments, (const void *)st.descriptor);
}
uintptr_t swmd_hold_fake_pass(uintptr_t delay_ms)
{
    static dispatch_queue_t queue;
    if (!queue) queue = dispatch_queue_create("hao.swmd.late", DISPATCH_QUEUE_SERIAL);
    dispatch_after_f(dispatch_time(DISPATCH_TIME_NOW, (int64_t)delay_ms * 1000000), queue, NULL, fake_pass);
    return 1;
}
