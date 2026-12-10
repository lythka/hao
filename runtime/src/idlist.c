/*
 * hao — the stub-identities and native-identities lists (include/hao/idlist.h).
 * No libhao dependency: also built into libhao_codeid.a for Security.framework.
 */
#include "../include/hao/idlist.h"
#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/acl.h>
#include <sys/stat.h>
#include <unistd.h>

#define SYS_DIR "/usr/lib/hao"
#define INSTALLED_DIR "/Library/Application Support/hao"
static const char *const names[] = {"stub-identities", "native-identities"};

static char dir[1024] = SYS_DIR, idir[1024] = INSTALLED_DIR;
static char iroot[1024];                  /* the installed rows' roots are under this ("": /) */
static uid_t owner = 0;                   /* root; the test hook allows the current user */
static hao_idrow *rows;
static size_t nrows;
static pthread_once_t once = PTHREAD_ONCE_INIT;

enum { PATH_MAX_ROW = 1024 };     /* a row's absolute path, with its NUL */

#ifdef HAO_TEST_SWITCHES
void hao_idlist_use_dir_for_test(const char *d)
{
    snprintf(dir, sizeof dir, "%s", d);
    snprintf(idir, sizeof idir, "%s/installed", d);
    owner = getuid();
}
void hao_idlist_installed_root_for_test(const char *root)
{
    snprintf(iroot, sizeof iroot, "%s", root);
}
#endif

/* st is owned by `owner` (or root), not writable by group or others, and path has no extended ACL:
 * the lookup says ENOENT. An ACL that cannot be read (any other error) is not known to be absent. */
static bool safe(const char *path, const struct stat *st)
{
    if ((st->st_uid != owner && st->st_uid != 0) || (st->st_mode & (S_IWGRP | S_IWOTH))) return false;
    errno = 0;
    acl_t a = acl_get_link_np(path, ACL_TYPE_EXTENDED);
    if (a) {
        acl_free(a);
        return false;
    }
    return errno == ENOENT;
}

/* Every directory from / to d (the test hook: d only): a real directory, safe. */
static bool dir_safe(const char *d)
{
    char p[sizeof dir];
    snprintf(p, sizeof p, "%s", d);
    if (p[0] != '/') return false;
    for (char *s = p + strlen(p);; ) {
        struct stat st;
        if (lstat(*p ? p : "/", &st) != 0 || !S_ISDIR(st.st_mode) || !safe(*p ? p : "/", &st)) return false;
        if (!*p || owner != 0) return true;
        while (s > p && *s != '/') s--;
        *s = 0;
    }
}

static int hexv(char c)
{
    return c >= '0' && c <= '9' ? c - '0' : c >= 'a' && c <= 'f' ? c - 'a' + 10 : c >= 'A' && c <= 'F' ? c - 'A' + 10 : -1;
}
static const char *hex20(const char *p, const char *e, uint8_t out[20])
{
    if (e - p < 40) return NULL;
    for (int k = 0; k < 20; k++) {
        int hi = hexv(p[2 * k]), lo = hexv(p[2 * k + 1]);
        if (hi < 0 || lo < 0) return NULL;
        out[k] = (uint8_t)(hi << 4 | lo);
    }
    return p + 40;
}
static const char *spaces(const char *p, const char *e)
{
    const char *s = p;
    while (p < e && (*p == ' ' || *p == '\t')) p++;
    return p > s ? p : NULL;
}

/* One line into r and path (absolute); false if it is not a row (skipped). */
static bool parse_row(const char *p, const char *e, hao_idrow *r, char path[PATH_MAX_ROW])
{
    while (e > p && (e[-1] == '\r' || e[-1] == ' ' || e[-1] == '\t')) e--;
    if (!(p = hex20(p, e, r->observed)) || !(p = spaces(p, e)) || !(p = hex20(p, e, r->reference)) || !(p = spaces(p, e)))
        return false;
    const char *a = p;
    while (p < e && *p != ' ' && *p != '\t') p++;
    if (p == a || (size_t)(p - a) >= sizeof r->arch) return false;
    memcpy(r->arch, a, (size_t)(p - a));
    r->arch[p - a] = 0;
    if (!(p = spaces(p, e)) || p == e || *p == '/' || (size_t)(e - p) + 2 > PATH_MAX_ROW) return false;
    path[0] = '/';
    memcpy(path + 1, p, (size_t)(e - p));
    path[e - p + 1] = 0;
    return !strstr(path, "/../") && memcmp(r->observed, r->reference, 20) != 0;
}

/* installed-identities names Apple's developer tools installed after the image only: a path in an
 * Xcode application (/Applications/Xcode*.app/...) or under /Library/Developer/ (tools/hao-prepare-installed) */
static bool installed_path(const char *path)
{
    size_t r = strlen(iroot), len = strlen(path);
    if (strncmp(path, iroot, r) || strstr(path, "/./") || strstr(path, "//") ||
        (len >= 2 && !strcmp(path + len - 2, "/.")) || (len >= 3 && !strcmp(path + len - 3, "/..")))
        return false;
    path += r;
    if (!strncmp(path, "/Library/Developer/", 19)) return path[19] != 0;
    if (strncmp(path, "/Applications/Xcode", 19)) return false;
    const char *slash = strchr(path + 14, '/');
    return slash && slash - (path + 14) >= 9 && !memcmp(slash - 4, ".app", 4) && slash[1] != 0;
}

/* The rows read so far. Counting (v NULL): n rows and used path bytes only. Filling: into v[cap]
 * and pool[pcap], sized by a count of the same files: a file that grew since stops at the room left. */
typedef struct { hao_idrow *v; size_t n, cap; char *pool; size_t used, pcap; } rowset;

static void add_row(rowset *s, const char *p, const char *e, bool installed)
{
    hao_idrow r;
    char path[PATH_MAX_ROW];
    if (p == e || *p == '#' || !parse_row(p, e, &r, path) || (installed && !installed_path(path))) return;
    size_t len = strlen(path) + 1;
    if (s->v) {
        if (s->n == s->cap || len > s->pcap - s->used) return;
        r.installed = installed;
        r.path = memcpy(s->pool + s->used, path, len);
        s->v[s->n] = r;
    }
    s->n++;
    s->used += len;
}

/* Line by line through a small buffer: a list is read into memory only as the rows it keeps. */
static void read_list(const char *d, const char *name, bool installed, rowset *s)
{
    char path[sizeof dir + 64];
    snprintf(path, sizeof path, "%s/%s", d, name);
    int fd = open(path, O_RDONLY | O_NOFOLLOW | O_CLOEXEC);
    if (fd < 0) return;
    struct stat st;
    if (fstat(fd, &st) == 0 && S_ISREG(st.st_mode) && safe(path, &st) && st.st_size <= (16 << 20)) {
        char buf[4096];
        size_t have = 0;
        off_t got = 0;
        bool skip = false;            /* in a line longer than buf: not a row */
        for (;;) {
            ssize_t k = got < st.st_size ? pread(fd, buf + have, sizeof buf - have, got) : 0;
            if (k < 0 && errno == EINTR) continue;
            if (k > 0 && k > st.st_size - got) k = (ssize_t)(st.st_size - got);
            bool end = k <= 0;
            got += end ? 0 : k;
            have += end ? 0 : (size_t)k;
            const char *p = buf, *e = buf + have;
            for (const char *nl; (nl = memchr(p, '\n', (size_t)(e - p))); p = nl + 1) {
                if (!skip) add_row(s, p, nl, installed);
                skip = false;
            }
            if (end) {
                if (!skip && p < e) add_row(s, p, e, installed);
                break;
            }
            have = (size_t)(e - p);
            if (have == sizeof buf) { skip = true; have = 0; }
            else memmove(buf, p, have);
        }
    }
    close(fd);
}

static void read_lists(rowset *s)
{
    if (dir_safe(dir))
        for (size_t k = 0; k < sizeof names / sizeof *names; k++) read_list(dir, names[k], false, s);
    if (dir_safe(idir)) read_list(idir, "installed-identities", true, s);
}

static int cmp(const void *a, const void *b) { return memcmp(a, b, 20); }

/* an image row (stub-identities, native-identities) for cdhash h, among v[0..n) sorted */
static bool image_row(const hao_idrow *v, size_t n, const uint8_t h[20])
{
    const hao_idrow *r = bsearch(h, v, n, sizeof *v, cmp);
    if (!r) return false;
    for (const hao_idrow *q = r; q >= v && !memcmp(q->observed, h, 20); q--) if (!q->installed) return true;
    for (const hao_idrow *q = r + 1; q < v + n && !memcmp(q->observed, h, 20); q++) if (!q->installed) return true;
    return false;
}

static void load(void)
{
    /* count, then read into exactly that: no table grown by doubling, no copy of a file kept */
    rowset c = {0};
    read_lists(&c);
    if (!c.n) return;
    rowset s = {malloc(c.n * sizeof *s.v), 0, c.n, malloc(c.used), 0, c.used};
    if (!s.v || !s.pool) { free(s.v); free(s.pool); return; }
    read_lists(&s);
    hao_idrow *v = s.v;
    size_t n = s.n;
    if (!n) { free(v); free(s.pool); return; }
    qsort(v, n, sizeof *v, cmp);
    /* no chains: drop a row whose reference is some row's observed cdhash. An observed cdhash with an
     * image row keeps only that: an installed row never changes or removes the image's answer. Otherwise
     * an observed cdhash with two rows of a kind gets neither. */
    size_t w = 0;
    for (size_t k = 0; k < n; k++) {
        if (bsearch(v[k].reference, v, n, sizeof *v, cmp)) continue;
        if (v[k].installed && image_row(v, n, v[k].observed)) continue;
        bool dup = false;
        for (size_t j = k; j-- > 0 && !memcmp(v[j].observed, v[k].observed, 20);) dup |= v[j].installed == v[k].installed;
        for (size_t j = k + 1; j < n && !memcmp(v[j].observed, v[k].observed, 20); j++) dup |= v[j].installed == v[k].installed;
        if (dup) continue;
        v[w++] = v[k];
    }
    rows = v;
    nrows = w;
}

const hao_idrow *hao_idlist_find(const uint8_t cdhash[20])
{
    pthread_once(&once, load);
    return nrows ? bsearch(cdhash, rows, nrows, sizeof *rows, cmp) : NULL;
}
