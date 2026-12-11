/* quad-runtime: the Intel GPU runtime of OCLP's HD 4000 driver (runtime.igil64.split) with hao's quad and SIMD helpers
 * added, and that driver's compiler (iCBE.dylib) with its active-mask emitter repaired: what
 * src/cache/metallib/lib/quad_runtime.py makes, in one process. The helpers are assembled by the HD 4000 compiler's own
 * LLVM (OCLP's 3802 libLLVM.dylib, x86_64), whose bitcode that compiler reads; so this worker is x86_64.
 *
 * Request: "llvm", "runtime", "compiler": absolute paths of OCLP's libLLVM.dylib, runtime.igil64.split, iCBE.dylib.
 * Result: runtime.igil64.split and iCBE.dylib below the folder. iCBE.dylib is not signed: the app signs it.
 * Its own stop: input-differs (facts file, reason, and helper or symbol): an input is not the one hao knows.
 */
#include "hao_worker.h"

#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#include "helpers.h"

#define COUNT (sizeof helpers / sizeof helpers[0])

static uint32_t rd32(const uint8_t *p) { return (uint32_t)p[0] | (uint32_t)p[1] << 8 | (uint32_t)p[2] << 16 | (uint32_t)p[3] << 24; }
static uint64_t rd64(const uint8_t *p) { return rd32(p) | (uint64_t)rd32(p + 4) << 32; }
static void wr32(uint8_t *p, uint32_t v) {
    for (int i = 0; i < 4; i++) p[i] = (uint8_t)(v >> 8 * i);
}

static int differs(const char *file, const char *reason) { return hao_stop("input-differs", "file", file, "reason", reason, NULL); }

/* The whole plain file PATH (one byte more is allocated, so an empty one is not NULL), or NULL. */
static uint8_t *slurp(const char *path, size_t *n) {
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    struct stat st;
    uint8_t *data = NULL;
    if (fd >= 0 && fstat(fd, &st) == 0 && S_ISREG(st.st_mode) && (data = malloc((size_t)st.st_size + 1))) {
        size_t got = 0;
        for (ssize_t k = 1; got < (size_t)st.st_size && k > 0; got += (size_t)k) k = read(fd, data + got, (size_t)st.st_size - got);
        if (got != (size_t)st.st_size) {
            free(data);
            data = NULL;
        }
        *n = got;
    }
    if (fd >= 0) close(fd);
    return data;
}

/* ---- The split runtime: a count, NAME\0 OFFSET for each symbol, then at each OFFSET a size and a bitcode wrapper. ---- */

typedef struct {
    const char *name;
    const uint8_t *block; /* without its size */
    uint32_t size, at;    /* at: where its size is in the file */
} entry;

static int by_name(const void *a, const void *b) { return strcmp(((const entry *)a)->name, ((const entry *)b)->name); }
static int by_place(const void *a, const void *b) {
    uint32_t x = ((const entry *)a)->at, y = ((const entry *)b)->at;
    return x < y ? -1 : x > y;
}

/* The entries of the split runtime D, N bytes, sorted by name; NULL and *WHY on a file that is not one: build.py decode. */
static entry *decode(const uint8_t *d, size_t n, size_t *count, const char **why) {
    *why = "missing-header";
    if (n < 4) return NULL;
    *count = rd32(d);
    *why = "symbol-count";
    if (*count == 0 || *count > n / 6) return NULL;
    entry *e = calloc(*count, sizeof *e);
    size_t at = 4;
    *why = "out-of-memory";
    if (!e) return NULL;
    for (size_t i = 0; i < *count; i++) {
        const uint8_t *end = at < n ? memchr(d + at, 0, n - at) : NULL;
        *why = "symbol";
        if (!end || end == d + at || (size_t)(end - d) + 5 > n) goto bad;
        for (const uint8_t *c = d + at; c < end; c++)
            if (*c >= 0x80) goto bad;
        e[i].name = (const char *)d + at;
        e[i].at = rd32(end + 1);
        at = (size_t)(end - d) + 5;
        *why = "block-range";
        if ((size_t)e[i].at + 4 > n) goto bad;
        e[i].size = rd32(d + e[i].at);
        if (e[i].size < 24 || (size_t)e[i].at + 4 + e[i].size > n) goto bad;
        const uint8_t *b = e[i].block = d + e[i].at + 4;
        *why = "bitcode-wrapper";
        if (rd32(b) != 0x0b17c0de || rd32(b + 4) != 0 || rd32(b + 8) != 20 || 20 + (uint64_t)rd32(b + 12) > e[i].size ||
            memcmp(b + 20, "BC\xc0\xde", 4) != 0)
            goto bad;
    }
    qsort(e, *count, sizeof *e, by_place);
    *why = "blocks-do-not-tile";
    for (size_t i = 0; i < *count; i++)
        if (e[i].at != (i ? e[i - 1].at + 4 + e[i - 1].size : at) || (i + 1 == *count && e[i].at + 4 + (size_t)e[i].size != n)) goto bad;
    qsort(e, *count, sizeof *e, by_name);
    *why = "duplicate-symbol";
    for (size_t i = 1; i < *count; i++)
        if (strcmp(e[i - 1].name, e[i].name) == 0) goto bad;
    return e;
bad:
    free(e);
    return NULL;
}

/* E (COUNT entries, sorted by name) as a split runtime: build.py encode. */
static uint8_t *encode(const entry *e, size_t count, size_t *n) {
    size_t head = 4, body = 0;
    for (size_t i = 0; i < count; i++) head += strlen(e[i].name) + 5, body += 4 + e[i].size;
    uint8_t *out = malloc(head + body), *p = out + 4, *q = out + head;
    if (!out) return NULL;
    wr32(out, (uint32_t)count);
    for (size_t i = 0; i < count; i++) {
        size_t len = strlen(e[i].name) + 1;
        memcpy(p, e[i].name, len);
        wr32(p + len, (uint32_t)(q - out));
        p += len + 4;
        wr32(q, e[i].size);
        memcpy(q + 4, e[i].block, e[i].size);
        q += 4 + e[i].size;
    }
    *n = head + body;
    return out;
}

/* ---- The compiler: Convert_ACTIVE_CHANNEL_MASK compares with NE, which the first SIMD8 half's flag write can change;
 * unsigned GE of 0 stays true, with an unsigned-word source and immediate: compiler_mask.py repair. ---- */

static size_t find(const uint8_t *in, size_t n, const uint8_t *what, size_t len, size_t *count) {
    size_t first = SIZE_MAX;
    *count = 0;
    for (const uint8_t *p = in; n >= len && (p = memmem(p, n - (size_t)(p - in), what, len)); p += len, (*count)++)
        if (first == SIZE_MAX) first = (size_t)(p - in);
    return first;
}

static const char *repair(uint8_t *d, size_t n) {
    if (n < 32 || rd32(d) != 0xfeedfacf) return "not-thin-64-bit";
    uint64_t seg[64][3]; /* vmaddr, fileoff, filesize */
    size_t nseg = 0, at = 32;
    const uint8_t *symtab = NULL;
    for (uint32_t i = 0, ncmds = rd32(d + 16); i < ncmds; i++) {
        if (at + 8 > n || rd32(d + at + 4) < 8 || at + rd32(d + at + 4) > n) return "load-commands";
        uint32_t cmd = rd32(d + at), size = rd32(d + at + 4);
        if (cmd == 0x19 && size >= 72 && nseg < 64) {
            seg[nseg][0] = rd64(d + at + 24), seg[nseg][1] = rd64(d + at + 40), seg[nseg][2] = rd64(d + at + 48);
            nseg++;
        } else if (cmd == 2 && size >= 24) {
            symtab = d + at;
        }
        at += size;
    }
    if (!symtab) return "no-symbol-table";
    uint64_t symoff = rd32(symtab + 8), nsyms = rd32(symtab + 12), stroff = rd32(symtab + 16), strsize = rd32(symtab + 20);
    if (symoff + 16 * nsyms > n) return "symbol-table";
    uint64_t address = 0, end = UINT64_MAX;
    size_t matches = 0;
    for (int pass = 0; pass < 2; pass++)
        for (uint64_t i = 0; i < nsyms; i++) { /* the emitter's address, then the next symbol's */
            const uint8_t *s = d + symoff + 16 * i;
            uint32_t str = rd32(s);
            uint64_t a = rd64(s + 8);
            if ((s[4] & 0xe) != 0xe || str >= strsize) continue;
            if (stroff + str >= n || !memchr(d + stroff + str, 0, n - stroff - str)) return "symbol-name";
            if (pass == 0 && strstr((const char *)d + stroff + str, "Convert_ACTIVE_CHANNEL_MASK")) matches++, address = a;
            if (pass == 1 && a > address && a < end) end = a;
        }
    if (matches != 1) return "active-mask-emitter";
    if (end == UINT64_MAX) return "active-mask-emitter-end";
    for (size_t i = 0; i < nseg; i++) {
        if (seg[i][0] > address || address - seg[i][0] >= seg[i][2]) continue;
        uint64_t off = seg[i][1] + address - seg[i][0];
        if (off > n) return "active-mask-emitter";
        size_t len = (size_t)(end - address < n - off ? end - address : n - off), c1, c2;
        static const uint8_t ne[] = {0x0d, 0, 0, 0, 0x02, 0x41, 0x89, 0x46, 0x30}; /* or eax, NE; store the word */
        static const uint8_t word[] = {0xbe, 1, 0, 0, 0, 0xba, 1, 0, 0, 0, 0xb9, 2, 0, 0, 0, 0x45, 0x31, 0xc0};
        size_t a = find(d + off, len, ne, sizeof ne, &c1), b = find(d + off, len, word, sizeof word, &c2);
        if (c1 != 1 || c2 != 1) return "active-mask-recipe";
        d[off + a + 4] = 4; /* unsigned GE */
        d[off + b + 6] = 0; /* SetSrcImmediate(1, 1, unsigned word, 0) */
        return NULL;
    }
    return "active-mask-emitter-outside-segments";
}

/* ---- The helpers, by the compiler's own LLVM (shader-runtime-helpers/assemble.c, in one process) ---- */

typedef void *ref;
static struct {
    ref (*ContextCreate)(void);
    void (*ContextDispose)(ref);
    ref (*CreateMemoryBufferWithMemoryRangeCopy)(const char *, size_t, const char *);
    int (*ParseIRInContext)(ref, ref, ref *, char **);
    int (*VerifyModule)(ref, int, char **);
    ref (*WriteBitcodeToMemoryBuffer)(ref);
    const char *(*GetBufferStart)(ref);
    size_t (*GetBufferSize)(ref);
    void (*DisposeMemoryBuffer)(ref);
    void (*DisposeModule)(ref);
    void (*DisposeMessage)(char *);
} llvm;

static const char *const names[] = {"LLVMContextCreate", "LLVMContextDispose", "LLVMCreateMemoryBufferWithMemoryRangeCopy",
                                    "LLVMParseIRInContext", "LLVMVerifyModule", "LLVMWriteBitcodeToMemoryBuffer", "LLVMGetBufferStart",
                                    "LLVMGetBufferSize", "LLVMDisposeMemoryBuffer", "LLVMDisposeModule", "LLVMDisposeMessage"};

/* The bitcode of helper H in *OUT (its size the entry's), or the reason it could not be made. */
static const char *assemble(const struct helper *h, entry *out) {
    char *error = NULL;
    const char *why = NULL;
    ref context = llvm.ContextCreate(), module = NULL;
    ref text = llvm.CreateMemoryBufferWithMemoryRangeCopy(h->text, h->size, h->name);
    if (llvm.ParseIRInContext(context, text, &module, &error)) { /* it takes the buffer */
        why = "parse";
    } else if (llvm.VerifyModule(module, 2 /* return the status */, &error)) {
        why = "verify";
    } else {
        ref bc = llvm.WriteBitcodeToMemoryBuffer(module);
        size_t size = bc ? llvm.GetBufferSize(bc) : 0;
        uint8_t *copy = size ? malloc(size) : NULL;
        if (copy) memcpy(copy, llvm.GetBufferStart(bc), size);
        if (bc) llvm.DisposeMemoryBuffer(bc);
        *out = (entry){h->name, copy, (uint32_t)size, 0};
        why = copy && size < UINT32_MAX ? NULL : "write";
    }
    if (error) {
        hao_log(HAO_ERROR, "%s: %s", h->name, error);
        llvm.DisposeMessage(error);
    }
    if (module) llvm.DisposeModule(module);
    llvm.ContextDispose(context);
    return why;
}

/* ---- The worker ---- */

static char made[2][1200];

static int put(int which, const char *name, const uint8_t *data, size_t n) {
    snprintf(made[which], sizeof made[which], "%s/%s", hao_out(), name);
    int fd = open(made[which], O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, 0644);
    if (fd < 0) return hao_stop_io(made[which], errno);
    size_t done = 0;
    for (ssize_t k = 1; done < n && k > 0; done += (size_t)k) k = write(fd, data + done, n - done);
    int error = done != n ? (errno ? errno : EIO) : 0;
    if (close(fd) != 0 && !error) error = errno;
    return error ? hao_stop_io(made[which], error) : 0;
}

static int stopped(void) {
    unlink(made[0]), unlink(made[1]);
    return hao_stop("stopped", NULL);
}

int main(void) {
    if (!hao_begin("quad-runtime", "1")) return HAO_EXIT_STOP;
    const char *path[3] = {hao_req_string("llvm"), hao_req_string("runtime"), hao_req_string("compiler")};
    if (!hao_req_check()) return HAO_EXIT_STOP;
    static const char *const fields[3] = {"llvm", "runtime", "compiler"};
    for (int i = 0; i < 3; i++)
        if (path[i][0] != '/') return hao_stop("bad-request", "field", fields[i], "problem", "not-absolute", NULL);
    /* weights: the phases of a warm run on the build Mac, 10, 8 and 47 ms (the last checksums the result) */
    hao_phase_t plan[] = {{"check", NULL, HAO_UNKNOWN, 1}, {"assemble", "helpers", (int64_t)COUNT, 1}, {"write", NULL, HAO_UNKNOWN, 5}};
    hao_plan(plan, 3);

    hao_phase("check");
    size_t n[2], count = 0;
    uint8_t *runtime = slurp(path[1], &n[0]), *compiler = slurp(path[2], &n[1]);
    const char *why = NULL;
    if (!runtime || !compiler) return hao_stop("input-differs", "file", runtime ? "iCBE.dylib" : "runtime.igil64.split", "reason", "unreadable", NULL);
    entry *old = decode(runtime, n[0], &count, &why);
    if (!old) return differs("runtime.igil64.split", why);
    for (size_t i = 0; i < COUNT; i++) /* never a helper in place of one of the runtime's own */
        if (bsearch(&(entry){helpers[i].name, 0, 0, 0}, old, count, sizeof *old, by_name)) return differs("runtime.igil64.split", "has-helper");
    if ((why = repair(compiler, n[1]))) return differs("iCBE.dylib", why);
    void *lib = dlopen(path[0], RTLD_NOW | RTLD_LOCAL);
    if (!lib) {
        hao_log(HAO_ERROR, "%s", dlerror());
        return differs("libLLVM.dylib", "cannot-load");
    }
    void **fn = (void **)&llvm;
    for (size_t i = 0; i < sizeof names / sizeof names[0]; i++)
        if (!(fn[i] = dlsym(lib, names[i]))) return hao_stop("input-differs", "file", "libLLVM.dylib", "reason", "missing-symbol", "symbol", names[i], NULL);
    if (hao_stopping()) return stopped();

    hao_phase("assemble");
    entry *all = calloc(count + COUNT, sizeof *all);
    if (!all) return hao_stop("fault", "what", "out-of-memory", NULL);
    memcpy(all, old, count * sizeof *old);
    for (size_t i = 0; i < COUNT; i++) {
        if (hao_stopping()) return stopped();
        hao_item(helpers[i].name);
        if ((why = assemble(&helpers[i], &all[count + i])))
            return hao_stop("input-differs", "file", "libLLVM.dylib", "reason", why, "helper", helpers[i].name, NULL);
        hao_add(1);
    }

    hao_phase("write");
    qsort(all, count + COUNT, sizeof *all, by_name);
    size_t size;
    uint8_t *split = encode(all, count + COUNT, &size);
    if (!split) return hao_stop("fault", "what", "out-of-memory", NULL);
    int stop = put(0, "runtime.igil64.split", split, size);
    if (!stop) stop = put(1, "iCBE.dylib", compiler, n[1]);
    if (stop) {
        unlink(made[0]), unlink(made[1]);
        return stop;
    }
    if (hao_stopping()) return stopped();
    if (!hao_file("runtime.igil64.split") || !hao_file("iCBE.dylib")) return hao_stop("fault", "what", "result-unreadable", NULL);
    hao_count("helpers", (int64_t)COUNT);
    return hao_done();
}
