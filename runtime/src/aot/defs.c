/*
 * hao — definitions files (hao/defs.h): find and check the definitions files of the
 * running build, choose a definitions file per table, and `hao --defs-check`.
 *
 * Trust is by who could write the file, as for AOT caches in the system
 * directories (hao_aot_open_trusted: the directory and each one above it
 * root-owned, no group or other write, no write-granting ACL, the file a
 * regular file reached through no symlink), plus a root:wheel file. libhao
 * checks no signature: the installer (`hao update definitions`) does. The header,
 * the sha256 of the stored body and the build catch corruption and a definitions file
 * for another system; they cannot make an untrusted file safe.
 *
 * A process reads the definitions files once (hao_defs_init, from run_guest before any
 * guest code, or from the first table loader in a process started
 * otherwise). The chosen texts are immutable after that and never freed;
 * the table loaders make their rows from them under their own locks, never
 * in a signal handler.
 */
#include "hao/defs.h"
#include "hao/aot.h"
#include "hao/bridge.h"
#include "hao/opts.h"
#include "hao/runtime.h"
#include <CommonCrypto/CommonDigest.h>
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/sysctl.h>
#include <unistd.h>

static const char *const table_names[HAO_DEFS_NTABLES] = {"walk", "call", "objc-enum", "ifunit"};

/* ------------------------------------------------------- lines and fields */
bool hao_defs_next(hao_defs_lines *it, hao_defs_tok *tok, int *ntok)
{
    while (it->p < it->end) {
        const char *nl = memchr(it->p, '\n', (size_t)(it->end - it->p));
        const char *e = nl ? nl : it->end;
        const char *hash = memchr(it->p, '#', (size_t)(e - it->p));
        const char *stop = hash ? hash : e;
        int n = 0;
        it->line++;
        for (const char *q = it->p; q < stop;) {
            while (q < stop && (*q == ' ' || *q == '\t')) q++;
            if (q >= stop) break;
            const char *b = q;
            while (q < stop && *q != ' ' && *q != '\t') q++;
            if (n < HAO_DEFS_MAX_TOKS) tok[n] = (hao_defs_tok){b, (size_t)(q - b)};
            n++;
        }
        it->p = nl ? nl + 1 : it->end;
        if (n) {
            *ntok = n > HAO_DEFS_MAX_TOKS ? HAO_DEFS_MAX_TOKS + 1 : n;
            return true;
        }
    }
    return false;
}

bool hao_defs_is(const hao_defs_tok *t, const char *word)
{
    size_t n = strlen(word);
    return t->n == n && !memcmp(t->s, word, n);
}

char *hao_defs_dup(const hao_defs_tok *t)
{
    char *d = malloc(t->n + 1);
    if (d) { memcpy(d, t->s, t->n); d[t->n] = 0; }
    return d;
}

bool hao_defs_cpy(const hao_defs_tok *t, char *buf, size_t cap)
{
    if (t->n >= cap) return false;
    memcpy(buf, t->s, t->n);
    buf[t->n] = 0;
    return true;
}

bool hao_defs_u64(const hao_defs_tok *t, uint64_t max, uint64_t *out)
{
    uint64_t v = 0;
    if (!t->n || t->n > 20 || (t->n > 1 && t->s[0] == '0')) return false;
    for (size_t k = 0; k < t->n; k++) {
        if (t->s[k] < '0' || t->s[k] > '9') return false;
        unsigned d = (unsigned)(t->s[k] - '0');
        if (v > (UINT64_MAX - d) / 10) return false;
        v = v * 10 + d;
    }
    if (v > max) return false;
    *out = v;
    return true;
}

static int hexval(char c)
{
    return c >= '0' && c <= '9' ? c - '0' : c >= 'a' && c <= 'f' ? c - 'a' + 10 : c >= 'A' && c <= 'F' ? c - 'A' + 10 : -1;
}

bool hao_defs_uuid(const hao_defs_tok *t, uint8_t out[16])
{
    if (t->n != 32) return false;
    for (unsigned k = 0; k < 16; k++) {
        int hi = hexval(t->s[2 * k]), lo = hexval(t->s[2 * k + 1]);
        if (hi < 0 || lo < 0) return false;
        out[k] = (uint8_t)(hi << 4 | lo);
    }
    return true;
}

/* --------------------------------------------------------------- the build */
static const char *os_build(void)
{
    static char build[64];
    static bool done;
    if (!done) {
        size_t len = sizeof build;
        if (sysctlbyname("kern.osversion", build, &len, NULL, 0) != 0) build[0] = 0;
        build[sizeof build - 1] = 0;
        done = true;
    }
    return build;
}

/* ------------------------------------------------------------ base64 */
static int b64(char c)
{
    return c >= 'A' && c <= 'Z' ? c - 'A' : c >= 'a' && c <= 'z' ? c - 'a' + 26 : c >= '0' && c <= '9' ? c - '0' + 52 :
           c == '+' ? 62 : c == '/' ? 63 : -1;
}
/* Standard alphabet, padded; malloc'd (16-byte aligned), NULL when malformed or too large. */
static uint8_t *b64_decode(const hao_defs_tok *t, uint64_t *size)
{
    if (!t->n || t->n % 4 || t->n / 4 * 3 > HAO_IF_MAX_FILE + 2) return NULL;
    size_t pad = t->s[t->n - 1] == '=' ? (t->s[t->n - 2] == '=' ? 2 : 1) : 0;
    size_t out = t->n / 4 * 3 - pad;
    uint8_t *b = malloc(out ? out : 1);
    if (!b) return NULL;
    for (size_t i = 0, o = 0; i < t->n; i += 4) {
        bool last = i + 4 == t->n;
        int v[4];
        for (unsigned k = 0; k < 4; k++) {
            v[k] = b64(t->s[i + k]);
            if (v[k] < 0 && !(last && t->s[i + k] == '=' && k >= 4 - pad)) { free(b); return NULL; }
            if (v[k] < 0) v[k] = 0;
        }
        uint32_t w = (uint32_t)v[0] << 18 | (uint32_t)v[1] << 12 | (uint32_t)v[2] << 6 | (uint32_t)v[3];
        uint8_t x[3] = {(uint8_t)(w >> 16), (uint8_t)(w >> 8), (uint8_t)w};
        for (unsigned k = 0; k < 3 && o < out; k++) b[o++] = x[k];
        if (last && pad && (w & (pad == 2 ? 0xffff : 0xff))) { free(b); return NULL; }   /* not canonical */
    }
    *size = out;
    return b;
}

/* A definitions file's ifunit lines. WANT NULL: check each (decoded, hao_ifunit_check
 * against its UUID, no UUID twice) and count them. WANT set: the unit of
 * that UUID, decoded into *buf (malloc, the caller keeps it). */
static int ifunit_lines(const hao_defs_src *s, const uint8_t *want, uint8_t **buf, uint64_t *size, unsigned *count,
                        char *why, size_t n)
{
    hao_defs_lines it = hao_defs_lines_of(s);
    hao_defs_tok tok[HAO_DEFS_MAX_TOKS];
    int nt;
    unsigned k = 0;
    uint8_t (*seen)[16] = NULL;
    char w[300];
    while (hao_defs_next(&it, tok, &nt)) {
        if (!hao_defs_is(&tok[0], "ifunit")) continue;
        uint8_t u[16];
        if (nt != 3) { snprintf(w, sizeof w, "ifunit: UUID BASE64"); goto bad; }
        if (!hao_defs_uuid(&tok[1], u)) { snprintf(w, sizeof w, "ifunit: UUID %.*s", (int)tok[1].n, tok[1].s); goto bad; }
        if (want && memcmp(u, want, 16)) continue;
        if (!want) {
            for (unsigned j = 0; j < k; j++)
                if (!memcmp(seen[j], u, 16)) { snprintf(w, sizeof w, "ifunit %.32s: listed twice", tok[1].s); goto bad; }
            uint8_t (*g)[16] = realloc(seen, (k + 1) * sizeof *seen);
            if (!g) { snprintf(w, sizeof w, "no memory"); goto bad; }
            seen = g;
            memcpy(seen[k], u, 16);
        }
        uint64_t sz = 0;
        uint8_t *b = b64_decode(&tok[2], &sz);
        char cw[256];
        if (!b) { snprintf(w, sizeof w, "ifunit %.32s: not base64 of at most %llu MB", tok[1].s, HAO_IF_MAX_FILE >> 20); goto bad; }
        if (hao_ifunit_check(b, sz, u, NULL, cw, sizeof cw) != 0) {
            free(b);
            snprintf(w, sizeof w, "ifunit %.32s: %s", tok[1].s, cw);
            goto bad;
        }
        k++;
        if (want) { *buf = b; *size = sz; free(seen); return 0; }
        free(b);
    }
    free(seen);
    if (count) *count = k;
    return want ? 1 : 0;
bad:
    free(seen);
    snprintf(why, n, "line %u: %s", it.line, w);
    return -1;
}

/* --------------------------------------------------------------- one definitions file */
typedef struct {
    hao_defs_src src;
    char path[PATH_MAX + 80];
    char build[64];
    long version;
    unsigned rows[HAO_DEFS_NTABLES], shadowed;
} defs_file;

static const char *const kinds[] = {"type", "require", "layout", "override", "image", "call", "value", "objc-enum", "ifunit", NULL};

/* Every check, every line. 0: *pk is the definitions file; -1: refused (why); 1: no such file. */
static int defs_load(const hao_aot_dir *d, const char *name, bool check_name, defs_file *pk, char *why, size_t n)
{
    struct stat st;
    char w[400];
    uint8_t *file = NULL;
    memset(pk, 0, sizeof *pk);
    snprintf(pk->path, sizeof pk->path, "%s/%s", d->path, name);
#define REFUSE(...) do { snprintf(why, n, __VA_ARGS__); free(file); return -1; } while (0)
    int fd = hao_aot_open_trusted(d, name, &st, w, sizeof w);
    if (fd < 0) {
        if (!w[0]) return 1;
        REFUSE("%s", w);
    }
    if (d->kind != HAO_AOT_EXPLICIT && st.st_gid != 0) { close(fd); REFUSE("group %u, not wheel", (unsigned)st.st_gid); }
    if (st.st_size < 1 || (uint64_t)st.st_size > HAO_DEFS_MAX_FILE) {
        close(fd);
        REFUSE("%lld bytes, not 1 to %llu MB", (long long)st.st_size, HAO_DEFS_MAX_FILE >> 20);
    }
    size_t size = (size_t)st.st_size, got = 0;
    file = malloc(size);
    while (file && got < size) {
        ssize_t r = pread(fd, file + got, size - got, (off_t)got);
        if (r < 0 && errno == EINTR) continue;
        if (r <= 0) break;
        got += (size_t)r;
    }
    close(fd);
    if (!file) REFUSE("no memory");
    if (got != size) REFUSE("cannot read it");

    /* hao-defs FORMAT build=BUILD version=N */
    const char *b = (const char *)file, *end = b + size, *nl = memchr(b, '\n', size < 256 ? size : 256);
    static const char magic[] = "hao-defs ";
    if (!nl || (size_t)(nl - b) < sizeof magic - 1 || memcmp(b, magic, sizeof magic - 1)) REFUSE("not a hao definitions file");
    const char *p = b + sizeof magic - 1, *sp = memchr(p, ' ', (size_t)(nl - p));
    if (!sp) sp = nl;
    if (sp - p != 1 || *p != '0' + HAO_DEFS_FORMAT)
        REFUSE("format %.*s; this runtime reads format %d", (int)(sp - p > 16 ? 16 : sp - p), p, HAO_DEFS_FORMAT);
    p = sp + 1;
    if (sp == nl || nl - p < 6 || memcmp(p, "build=", 6)) REFUSE("header: no build");
    p += 6;
    size_t bl = strspn(p, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789");
    if (!bl || bl >= sizeof pk->build || p + bl > nl) REFUSE("header: build");
    memcpy(pk->build, p, bl);
    pk->build[bl] = 0;
    p += bl;
    if (nl - p < 9 || memcmp(p, " version=", 9)) REFUSE("header: no version");
    p += 9;
    hao_defs_tok vt = {p, (size_t)(nl - p)};
    uint64_t v;
    if (!hao_defs_u64(&vt, INT32_MAX, &v) || !v) REFUSE("header: version %.*s is not an integer from 1", (int)(vt.n > 16 ? 16 : vt.n), p);
    pk->version = (long)v;
    if (strcmp(pk->build, os_build())) REFUSE("for build %s; this system is %s", pk->build, os_build()[0] ? os_build() : "unknown");
    if (check_name) {
        char want[128];
        snprintf(want, sizeof want, "%s-%ld" HAO_DEFS_SUFFIX, pk->build, pk->version);
        if (strcmp(name, want)) REFUSE("its header names %s", want);
    }
    /* sha256 HEX */
    const char *h = nl + 1, *nl2 = h < end ? memchr(h, '\n', (size_t)(end - h)) : NULL;
    if (!nl2 || nl2 - h != 7 + 64 || memcmp(h, "sha256 ", 7)) REFUSE("line 2 is not sha256 and 64 hex digits");
    uint8_t want[CC_SHA256_DIGEST_LENGTH], have[CC_SHA256_DIGEST_LENGTH];
    for (unsigned k = 0; k < sizeof want; k++) {
        int hi = h[7 + 2 * k], lo = h[8 + 2 * k];
        if (!((hi >= '0' && hi <= '9') || (hi >= 'a' && hi <= 'f')) || !((lo >= '0' && lo <= '9') || (lo >= 'a' && lo <= 'f')))
            REFUSE("line 2 is not sha256 and 64 lowercase hex digits");
        want[k] = (uint8_t)(hexval((char)hi) << 4 | hexval((char)lo));
    }
    const char *body = nl2 + 1;
    size_t tlen = (size_t)(end - body);
    CC_SHA256(body, (CC_LONG)tlen, have);
    if (memcmp(want, have, sizeof want)) REFUSE("its body does not have the header's sha256");
    char *text = malloc(tlen + 1);   /* NUL-terminated, kept for the process's life */
    if (!text) REFUSE("no memory");
    memcpy(text, body, tlen);
    text[tlen] = 0;
    free(file);
    file = NULL;
    pk->src = (hao_defs_src){text, tlen, pk->path, pk->version};
#undef REFUSE
#define REFUSE(...) do { snprintf(why, n, __VA_ARGS__); free(text); pk->src.text = NULL; return -1; } while (0)
    unsigned line = 1;
    for (size_t k = 0; k < tlen; k++) {
        unsigned char c = (unsigned char)text[k];
        if (c == '\n') line++;
        else if (c != '\t' && (c < 0x20 || c > 0x7e)) REFUSE("line %u: byte %#x", line, c);
    }
    hao_defs_lines it = hao_defs_lines_of(&pk->src);
    hao_defs_tok tok[HAO_DEFS_MAX_TOKS];
    int nt;
    while (hao_defs_next(&it, tok, &nt)) {
        bool known = false;
        for (unsigned k = 0; kinds[k] && !known; k++) known = hao_defs_is(&tok[0], kinds[k]);
        if (!known) REFUSE("line %u: unknown line %.*s", it.line, (int)(tok[0].n > 32 ? 32 : tok[0].n), tok[0].s);
    }
    if (hao_walk_defs_parse(&pk->src, false, &pk->rows[HAO_DEFS_WALK], &pk->shadowed, w, sizeof w) != 0 ||
        hao_swiftcall_defs_parse(&pk->src, &pk->rows[HAO_DEFS_CALL], w, sizeof w) != 0 ||
        hao_objc_enum_defs_parse(&pk->src, &pk->rows[HAO_DEFS_OBJC_ENUM], w, sizeof w) != 0 ||
        ifunit_lines(&pk->src, NULL, NULL, NULL, &pk->rows[HAO_DEFS_IFUNIT], w, sizeof w) != 0)
        REFUSE("%s", w);
#undef REFUSE
    return 0;
}

/* ------------------------------------------------------------ the process */
static pthread_once_t once = PTHREAD_ONCE_INIT;
static const hao_defs_src *chosen[HAO_DEFS_NTABLES];
static defs_file *base_defs, *update_defs;

static int version_desc(const void *a, const void *b)
{
    long x = *(const long *)a, y = *(const long *)b;
    return x < y ? 1 : x > y ? -1 : 0;
}

/* The highest version in D for this build that passes every check; each refused one is one diagnostic line. */
static defs_file *best_in(const hao_aot_dir *d)
{
    const char *build = os_build();
    size_t bl = strlen(build), sl = strlen(HAO_DEFS_SUFFIX);
    if (!bl) return NULL;
    DIR *dir = opendir(d->path);
    if (!dir) return NULL;
    long *vers = NULL;
    unsigned nv = 0;
    struct dirent *e;
    while ((e = readdir(dir)) && nv < 4096) {
        size_t len = strlen(e->d_name);
        if (len <= bl + 1 + sl || strncmp(e->d_name, build, bl) || e->d_name[bl] != '-' ||
            strcmp(e->d_name + len - sl, HAO_DEFS_SUFFIX)) continue;
        hao_defs_tok t = {e->d_name + bl + 1, len - bl - 1 - sl};
        uint64_t v;
        if (!hao_defs_u64(&t, INT32_MAX, &v) || !v) continue;
        long *g = realloc(vers, (nv + 1) * sizeof *vers);
        if (!g) break;
        vers = g;
        vers[nv++] = (long)v;
    }
    closedir(dir);
    if (nv) qsort(vers, nv, sizeof *vers, version_desc);
    defs_file *pk = NULL;
    for (unsigned i = 0; i < nv; i++) {
        char name[128], why[512];
        snprintf(name, sizeof name, "%s-%ld" HAO_DEFS_SUFFIX, build, vers[i]);
        if (!pk && !(pk = malloc(sizeof *pk))) break;
        int r = defs_load(d, name, true, pk, why, sizeof why);
        if (r == 0) { free(vers); return pk; }
        if (r < 0) HAO_LOG(0, "definitions file %s refused: %s\n", pk->path, why);
    }
    free(pk);
    free(vers);
    return NULL;
}

static void defs_init_once(void)
{
    hao_aot_dir base = {HAO_DEFS_SYS_DIR, HAO_AOT_SYS_RO}, update = {HAO_DEFS_DATA_DIR, HAO_AOT_SYS};
    if (hao_test_switches && hao_opt.defs_dir[0]) {
        /* tests: the user's own directories, under the same mode and ACL rules */
        snprintf(base.path, sizeof base.path, "%s/base", hao_opt.defs_dir);
        snprintf(update.path, sizeof update.path, "%s/update", hao_opt.defs_dir);
        base.kind = update.kind = HAO_AOT_EXPLICIT;
    }
    /* PID 1 may start before the Data volume is mounted: then it has no
     * update directory and keeps the baseline for its life. */
    base_defs = best_in(&base);
    update_defs = best_in(&update);
    if (base_defs && update_defs && update_defs->version <= base_defs->version) {
        HAO_LOG(1, "definitions file %s: version %ld is not above the baseline's %ld: not used\n", update_defs->path,
                update_defs->version, base_defs->version);
        free((void *)update_defs->src.text);
        free(update_defs);
        update_defs = NULL;
    }
    for (int t = 0; t < HAO_DEFS_NTABLES; t++) {
        const defs_file *from = update_defs && update_defs->rows[t] ? update_defs : base_defs && base_defs->rows[t] ? base_defs : NULL;
        chosen[t] = from ? &from->src : NULL;
        if (from) HAO_LOG(1, "definitions file %s: %u %s rows\n", from->path, from->rows[t], table_names[t]);
    }
    /* The walk's rows are made now, before guest code: their install
     * registers dyld callbacks, which no lookup may do under its lock. */
    if (chosen[HAO_DEFS_WALK]) {
        unsigned rows;
        char why[400];
        if (hao_walk_defs_parse(chosen[HAO_DEFS_WALK], true, &rows, NULL, why, sizeof why) != 0)
            HAO_LOG(0, "definitions file %s: %s\n", chosen[HAO_DEFS_WALK]->path, why);
    }
}

void hao_defs_init(void)
{
    hao_crit_enter();
    pthread_once(&once, defs_init_once);
    hao_crit_leave();
}

const hao_defs_src *hao_defs_source(int table)
{
    if (table < 0 || table >= HAO_DEFS_NTABLES) return NULL;
    hao_defs_init();
    return chosen[table];
}

/* Decoded units, kept: a library unloaded and loaded again finds its copy. */
typedef struct unit_copy { struct unit_copy *next; uint8_t uuid[16]; uint8_t *buf; uint64_t size; } unit_copy;
static unit_copy *units;
static pthread_mutex_t units_lock = PTHREAD_MUTEX_INITIALIZER;
void hao_defs_fork_child(void) { units_lock = (pthread_mutex_t)PTHREAD_MUTEX_INITIALIZER; }

bool hao_defs_ifunit(const uint8_t uuid[16], const void **buf, uint64_t *size)
{
    const hao_defs_src *s = hao_defs_source(HAO_DEFS_IFUNIT);
    if (!s) return false;
    bool found = false;
    hao_crit_enter();
    pthread_mutex_lock(&units_lock);
    unit_copy *u = units;
    while (u && memcmp(u->uuid, uuid, 16)) u = u->next;
    if (!u) {
        uint8_t *b;
        uint64_t sz;
        char why[300];
        int r = ifunit_lines(s, uuid, &b, &sz, NULL, why, sizeof why);
        if (r < 0) HAO_LOG(0, "definitions file %s: %s\n", s->path, why);
        if (r == 0 && (u = calloc(1, sizeof *u))) {
            memcpy(u->uuid, uuid, 16);
            u->buf = b;
            u->size = sz;
            u->next = units;
            units = u;
        } else if (r == 0) free(b);
    }
    if (u) { *buf = u->buf; *size = u->size; found = true; }
    pthread_mutex_unlock(&units_lock);
    hao_crit_leave();
    return found;
}

/* ---------------------------------------------------------- --defs-check */
static int check_usage(void)
{
    fprintf(stderr, "usage: hao --defs-check [--no-owner-check] FILE | hao --defs-formats\n"
                    "  Checks a definitions file as libhao loads one: ownership and modes, header, build, sha256, every line\n"
                    "  (not the name: in a directory only <build>-<version>.haodefs naming its header is loaded).\n"
                    "  --defs-formats prints each definitions file format this runtime reads, one a line.\n"
                    "  --no-owner-check: the file and its directories may be the caller's own (tests).\n");
    return 2;
}

int hao_defs_check_main(int argc, char **argv)
{
    if (!strcmp(argv[1], "--defs-formats")) {
        if (argc != 2) return check_usage();
        printf("%d\n", HAO_DEFS_FORMAT);
        return 0;
    }
    bool own = false;
    int k = 2;
    if (k < argc && !strcmp(argv[k], "--no-owner-check")) { own = true; k++; }
    if (k + 1 != argc || !argv[k][0]) return check_usage();
    const char *file = argv[k], *slash = strrchr(file, '/');
    const char *name = slash ? slash + 1 : file;
    hao_aot_dir d = {"", own ? HAO_AOT_EXPLICIT : HAO_AOT_SYS};
    char cwd[PATH_MAX];
    int dl = slash ? (int)(slash - file) : 0;
    if (!name[0]) return check_usage();
    if (file[0] == '/') snprintf(d.path, sizeof d.path, "%.*s", dl ? dl : 1, file);
    else if (!getcwd(cwd, sizeof cwd)) { fprintf(stderr, "hao: --defs-check: cannot get the working directory\n"); return 1; }
    else if (dl) snprintf(d.path, sizeof d.path, "%s/%.*s", cwd, dl, file);
    else snprintf(d.path, sizeof d.path, "%s", cwd);
    /* The content, not the name: an installer checks its temporary file (.NAME.part) before renaming it. */
    defs_file pk;
    char why[512];
    int r = defs_load(&d, name, false, &pk, why, sizeof why);
    if (r != 0) {
        printf("%s: refused: %s\n", file, r > 0 ? "no such file" : why);
        return 1;
    }
    printf("%s: accepted: format %d, build %s, version %ld\n", file, HAO_DEFS_FORMAT, pk.build, pk.version);
    for (int t = 0; t < HAO_DEFS_NTABLES; t++) {
        if (t == HAO_DEFS_WALK) printf("  %-9s %u (%u where a generated row is found first)\n", table_names[t], pk.rows[t], pk.shadowed);
        else printf("  %-9s %u\n", table_names[t], pk.rows[t]);
    }
    free((void *)pk.src.text);
    return 0;
}
