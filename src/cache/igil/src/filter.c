/* Conservative per-query pruning for IGIL's original root traversal.
 * LLVM objects, root ordering and the forward search stay owned by Apple.
 * See README.md for the no-false-negatives argument and frame adapter.
 */
#include <stddef.h>
#include <stdint.h>
#include <stdatomic.h>

typedef void *Value;
typedef struct {
    Value (*is_user)(Value);
    Value (*is_load)(Value);
    Value (*is_store)(Value);
    Value (*is_gep)(Value);
    int (*num_operands)(Value);
    Value (*operand)(Value, unsigned);
    int (*at_exit)(void (*)(void));
    long (*write)(int, const void *, unsigned long);
} API;
extern void *old_dlsym(void *, const char *);
extern void *old_malloc(size_t);
extern void old_free(void *);
extern void *old_memset(void *, int, size_t);
extern char *old_getenv(const char *);
extern int old_snprintf(char *, size_t, const char *, ...);
extern void old_abort(void) __attribute__((noreturn));

typedef struct {
    Value *slots, *queue;
    size_t capacity, count, queue_capacity;
} Ancestors;

/* invoke supplies a frame-local context to the two query calls in trackArg.
 * A null context runs the original function without any pruning.
 */
extern int igil_invoke(Value, Value, Value *, const Ancestors *);
extern int igil_guarded_invoke(Value, Value, Value *, Ancestors *, int);
extern unsigned char old_is_used(void *, Value, Value, void *, void *);

static _Atomic(API *) api;
static _Atomic unsigned long calls, roots, skipped, nodes, fallbacks, verified;
static _Atomic int report_enabled;

static void report(void) {
    API *a = atomic_load_explicit(&api, memory_order_acquire);
    char text[320];
    int n = old_snprintf(text, sizeof text,
        "[igil] calls=%lu roots=%lu skipped=%lu ancestors=%lu fallback=%lu verified=%lu\n",
        atomic_load(&calls), atomic_load(&roots), atomic_load(&skipped),
        atomic_load(&nodes), atomic_load(&fallbacks), atomic_load(&verified));
    if (a && n > 0 && (size_t)n < sizeof text) a->write(2, text, (size_t)n);
}

static API *get_api(void) {
    API *a = atomic_load_explicit(&api, memory_order_acquire);
    if (a) return a;
    a = old_malloc(sizeof *a);
    if (!a) return 0;
    /* RTLD_SELF resolves from this image's dependency closure, including the
     * matching LLVM. RTLD_DEFAULT could choose a different loaded LLVM.
     */
#define GET(field, name) do { \
    *(void **)(&a->field) = old_dlsym((void *)-3, name); \
    if (!a->field) { old_free(a); return 0; } \
} while (0)
    GET(is_user, "LLVMIsAUser");
    GET(is_load, "LLVMIsALoadInst");
    GET(is_store, "LLVMIsAStoreInst");
    GET(is_gep, "LLVMIsAGetElementPtrInst");
    GET(num_operands, "LLVMGetNumOperands");
    GET(operand, "LLVMGetOperand");
    GET(at_exit, "atexit");
    GET(write, "write");
#undef GET
    API *expected = 0;
    if (!atomic_compare_exchange_strong_explicit(&api, &expected, a,
            memory_order_release, memory_order_acquire)) {
        old_free(a);
        return expected;
    }
    if (old_getenv("IGIL_FILTER_REPORT")) {
        report_enabled = 1;
        a->at_exit(report);
    }
    return a;
}

static size_t hash(Value v) {
    uintptr_t n = (uintptr_t)v >> 3;
    n ^= n >> 30; n *= UINT64_C(0xbf58476d1ce4e5b9);
    n ^= n >> 27; n *= UINT64_C(0x94d049bb133111eb);
    return n ^ (n >> 31);
}

static int contains(const Ancestors *s, Value v) {
    if (!v || !s->capacity) return 0;
    size_t i = hash(v) & (s->capacity - 1);
    while (s->slots[i]) {
        if (s->slots[i] == v) return 1;
        i = (i + 1) & (s->capacity - 1);
    }
    return 0;
}

static int insert(Ancestors *s, Value v) {
    if (!v || contains(s, v)) return 1;
    if (s->count >= s->capacity / 2) {
        size_t capacity = s->capacity ? s->capacity * 2 : 64;
        if (capacity <= s->capacity || capacity > SIZE_MAX / sizeof(Value)) return 0;
        Value *slots = old_malloc(capacity * sizeof(Value));
        if (!slots) return 0;
        old_memset(slots, 0, capacity * sizeof(Value));
        for (size_t j = 0; j < s->count; ++j) {
            size_t i = hash(s->queue[j]) & (capacity - 1);
            while (slots[i]) i = (i + 1) & (capacity - 1);
            slots[i] = s->queue[j];
        }
        old_free(s->slots); s->slots = slots; s->capacity = capacity;
    }
    if (s->count == s->queue_capacity) {
        size_t capacity = s->queue_capacity ? s->queue_capacity * 2 : 32;
        if (capacity <= s->queue_capacity || capacity > SIZE_MAX / sizeof(Value)) return 0;
        Value *queue = old_malloc(capacity * sizeof(Value));
        if (!queue) return 0;
        for (size_t i = 0; i < s->count; ++i) queue[i] = s->queue[i];
        old_free(s->queue); s->queue = queue; s->queue_capacity = capacity;
    }
    size_t i = hash(v) & (s->capacity - 1);
    while (s->slots[i]) i = (i + 1) & (s->capacity - 1);
    s->slots[i] = v; s->queue[s->count++] = v;
    return 1;
}

static int build(API *a, Ancestors *s, Value target) {
    if (!insert(s, target)) return 0;
    for (size_t i = 0; i < s->count; ++i) {
        Value v = s->queue[i];
        if (!a->is_user(v)) continue;
        int count = a->num_operands(v);
        if (count < 0) return 0;
        if (v == target) {
            /* The original accepts the target before its traversal rules.
             * Loads/stores accept only their pointer operand at this point.
             */
            if (a->is_load(v) || a->is_store(v)) {
                unsigned p = a->is_store(v) ? 1 : 0;
                if ((unsigned)count <= p || !insert(s, a->operand(v, p))) return 0;
                continue;
            }
        } else {
            if (a->is_load(v) || a->is_store(v)) continue;
            if (a->is_gep(v)) count = count ? 1 : 0;
        }
        /* Calls and constant expressions intentionally overapproximate.
         * Original isValueUsed still decides whether a candidate succeeds.
         */
        for (int j = 0; j < count; ++j)
            if (!insert(s, a->operand(v, (unsigned)j))) return 0;
    }
    return 1;
}

unsigned char igil_filter_used(void *seen, Value target, Value root,
                              void *begin, void *end, const Ancestors *s) {
    if (s) {
        if (report_enabled) atomic_fetch_add_explicit(&roots, 1, memory_order_relaxed);
        if (!contains(s, root)) {
            if (report_enabled) atomic_fetch_add_explicit(&skipped, 1, memory_order_relaxed);
            return 0;
        }
    }
    return old_is_used(seen, target, root, begin, end);
}

void igil_release(void *ancestors) {
    Ancestors *s = ancestors;
    old_free(s->queue); old_free(s->slots);
}

int igil_track(Value function, Value target, Value *out) {
    Ancestors s = {0};
    API *a = get_api();
    int ready = a && build(a, &s, target);
    if (report_enabled) {
        atomic_fetch_add_explicit(&calls, 1, memory_order_relaxed);
        atomic_fetch_add_explicit(&nodes, s.count, memory_order_relaxed);
        if (!ready) atomic_fetch_add_explicit(&fallbacks, 1, memory_order_relaxed);
    }
    int result = igil_guarded_invoke(function, target, out, &s, ready);
#if IGIL_VERIFY
    Value original_out = 0;
    int original = igil_invoke(function, target, &original_out, 0);
    if (result != original || *out != original_out) {
        static const char message[] = "[igil] DIFFERENTIAL MISMATCH\n";
        if (a) a->write(2, message, sizeof message - 1);
        old_abort();
    }
    atomic_fetch_add_explicit(&verified, 1, memory_order_relaxed);
#endif
    return result;
}
