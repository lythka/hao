/* hao_worker.c: see hao_worker.h. One file, the C library and pthreads only (the checksum is libSystem's). */
#define HAO_WORKER_SESSION_API
#include "hao_worker.h"

#include <CommonCrypto/CommonDigest.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <poll.h>
#include <pthread.h>
#include <signal.h>
#include <stdarg.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>

#define MESSAGES 3                    /* the descriptor the messages leave on */
#define MAX_REQUEST (64u << 20)       /* bytes of a request */
#define MAX_ID 64                     /* bytes of a phase id, a stop code, a fact's or a count's name */
#define MAX_ITEM 256                  /* bytes of an item */
#define MAX_LOG 4096                  /* bytes of a log line */
#define MAX_FACT 1024                 /* bytes of a fact's value */
#define MAX_FACTS 32                  /* facts of a stop */
#define MAX_PATH_BYTES 1024           /* bytes of a result file's path */
#define MAX_DEPTH 64                  /* nesting of a request */
#define PACE_NS 100000000ull          /* at most ten progress messages a second */
#define EXIT_FAULT 70                 /* the worker used the library wrongly */
#ifdef HAO_TEST_GRACE_MS              /* the library's own tests do not wait ten seconds */
#define GRACE_NS (HAO_TEST_GRACE_MS * 1000000ull)
#else
#define GRACE_NS (HAO_GRACE_SECONDS * 1000000000ull)
#endif

/* ---- Text that grows ---------------------------------------------------------------------------------------- */

typedef struct {
    char *p;
    size_t n, cap;
} buf;

static void buf_need(buf *b, size_t more) {
    if (b->n + more + 1 <= b->cap) return;
    size_t cap = b->cap ? b->cap : 256;
    while (cap < b->n + more + 1) cap *= 2;
    char *p = realloc(b->p, cap);
    if (!p) abort();
    b->p = p;
    b->cap = cap;
}

static void buf_add(buf *b, const char *s, size_t n) {
    buf_need(b, n);
    memcpy(b->p + b->n, s, n);
    b->n += n;
    b->p[b->n] = 0;
}

static void buf_str(buf *b, const char *s) { buf_add(b, s, strlen(s)); }

static void buf_int(buf *b, int64_t v) {
    char t[32];
    buf_add(b, t, (size_t)snprintf(t, sizeof t, "%lld", (long long)v));
}

static char *copy(const char *s) {
    size_t n = strlen(s) + 1;
    char *p = malloc(n);
    if (!p) abort();
    memcpy(p, s, n);
    return p;
}

/* The length of the well-formed UTF-8 sequence at S, of at most N bytes; 0 when there is none. */
static size_t utf8_at(const unsigned char *s, size_t n) {
    if (n == 0) return 0;
    if (s[0] < 0x80) return 1;
    if (s[0] >= 0xc2 && s[0] <= 0xdf) return n >= 2 && (s[1] & 0xc0) == 0x80 ? 2 : 0;
    if (s[0] >= 0xe0 && s[0] <= 0xef) {
        if (n < 3 || (s[1] & 0xc0) != 0x80 || (s[2] & 0xc0) != 0x80) return 0;
        if (s[0] == 0xe0 && s[1] < 0xa0) return 0; /* overlong */
        if (s[0] == 0xed && s[1] > 0x9f) return 0; /* a surrogate */
        return 3;
    }
    if (s[0] >= 0xf0 && s[0] <= 0xf4) {
        if (n < 4 || (s[1] & 0xc0) != 0x80 || (s[2] & 0xc0) != 0x80 || (s[3] & 0xc0) != 0x80) return 0;
        if (s[0] == 0xf0 && s[1] < 0x90) return 0;
        if (s[0] == 0xf4 && s[1] > 0x8f) return 0;
        return 4;
    }
    return 0;
}

/* S as a JSON string of at most MAX of its bytes: what is not UTF-8 becomes U+FFFD, so the line can always be read. */
static void buf_json(buf *b, const char *s, size_t max) {
    const unsigned char *u = (const unsigned char *)(s ? s : "");
    size_t n = strlen((const char *)u);
    buf_add(b, "\"", 1);
    for (size_t i = 0; i < n;) {
        size_t k = utf8_at(u + i, n - i);
        if (i + (k ? k : 1) > max) break;
        if (k == 0) {
            buf_add(b, "\xef\xbf\xbd", 3);
            i++;
        } else if (k == 1 && (u[i] < 0x20 || u[i] == 0x7f)) {
            char t[8];
            buf_add(b, t, (size_t)snprintf(t, sizeof t, "\\u%04x", u[i]));
            i++;
        } else if (u[i] == '"' || u[i] == '\\') {
            char t[2] = {'\\', (char)u[i]};
            buf_add(b, t, 2);
            i++;
        } else {
            buf_add(b, (const char *)u + i, k);
            i += k;
        }
    }
    buf_add(b, "\"", 1);
}

/* ---- The state ---------------------------------------------------------------------------------------------- */

enum { K_STRING, K_INT, K_NUMBER, K_BOOL, K_NULL, K_LIST, K_OBJECT };

typedef struct {
    char *key;
    int kind;
    char *text;   /* K_STRING: the string */
    int64_t num;  /* K_INT, K_BOOL */
    char *json;   /* the value as it was written */
    char **list;  /* K_LIST of strings, once asked for */
    size_t count;
    bool used;
} field;

typedef struct {
    char *path;
    int64_t size;
    char sha[65];
} made;

typedef struct {
    char *name;
    int64_t n;
} count;

static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
static atomic_bool stopping;
static bool begun, ended, checked, session_mode;
static uint64_t stop_ns; /* when standard input closed */

static field *fields;
static size_t nfields;
static const char *out_dir = "";
static char *bad_field, *bad_problem; /* the request's first fault */

static hao_phase_t *plan;
static size_t nplan;
static long at = -1;           /* the running phase */
static int64_t done, total;    /* its count and its total (HAO_UNKNOWN) */
static char item[MAX_ITEM + 1];
static bool dirty;             /* the count or the item changed since the last message */
static uint64_t sent_ns;

static made *files;
static size_t nfiles;
static count *counts;
static size_t ncounts;

static uint64_t now_ns(void) {
    struct timespec t;
    clock_gettime(CLOCK_MONOTONIC, &t);
    return (uint64_t)t.tv_sec * 1000000000ull + (uint64_t)t.tv_nsec;
}

/* ---- Sending; mu is held ------------------------------------------------------------------------------------ */

/* mu serializes every status write. In a session the client can stop while
 * the status pipe is full. Wait on both pipes, then write one atomic chunk. */
static bool session_writable(void) {
    struct pollfd channels[] = {{MESSAGES, POLLOUT, 0}, {STDIN_FILENO, POLLIN, 0}};
    for (;;) {
        int n = poll(channels, 2, -1);
        if (n < 0 && errno == EINTR) continue;
        if (n < 0 || channels[0].revents & (POLLHUP | POLLERR | POLLNVAL)) return false;
        if (channels[0].revents & POLLOUT) return true;
        if (channels[1].revents & (POLLHUP | POLLERR | POLLNVAL)) return false;
    }
}

static void send_line(buf *b) {
    buf_add(b, "\n", 1);
    for (size_t off = 0; off < b->n;) {
        size_t chunk = b->n - off;
        if (session_mode && chunk > PIPE_BUF) chunk = PIPE_BUF;
        ssize_t w;
        if (session_mode && !session_writable()) w = -1;
        else {
            w = write(MESSAGES, b->p + off, chunk);
            if (w < 0 && errno == EINTR) continue;
        }
        if (w < 0) { /* nobody reads any more: the app is gone */
            if (!atomic_exchange(&stopping, true)) stop_ns = now_ns();
            break;
        }
        off += (size_t)w;
    }
    free(b->p);
    *b = (buf){0};
}

static void send_stop_pairs(const char *code, const char *const *pairs, size_t npairs) {
    if (ended) return;
    buf b = {0};
    buf_str(&b, "{\"stop\":{\"code\":");
    buf_json(&b, code, MAX_ID);
    buf_str(&b, ",\"facts\":{");
    for (size_t i = 0; i < npairs && i < MAX_FACTS; i++) {
        if (i) buf_add(&b, ",", 1);
        buf_json(&b, pairs[2 * i], MAX_ID);
        buf_add(&b, ":", 1);
        buf_json(&b, pairs[2 * i + 1], MAX_FACT);
    }
    buf_str(&b, "}}}");
    send_line(&b);
    ended = true;
}

/* The worker's own code is wrong: say so and end at once, so the mistake is found the first time it runs. */
static _Noreturn void fault(const char *format, ...) __attribute__((format(printf, 1, 2)));

static _Noreturn void fault(const char *format, ...) {
    char what[512];
    va_list ap;
    va_start(ap, format);
    vsnprintf(what, sizeof what, format, ap);
    va_end(ap);
    fprintf(stderr, "hao_worker: %s\n", what);
    const char *pairs[] = {"what", what};
    send_stop_pairs("fault", pairs, 1);
    _exit(EXIT_FAULT);
}

static void send_progress(bool with_total) {
    if (ended || at < 0) return;
    buf b = {0};
    buf_str(&b, "{\"at\":");
    buf_json(&b, plan[at].id, MAX_ID);
    if (plan[at].unit) {
        buf_str(&b, ",\"done\":");
        buf_int(&b, done);
    }
    if (with_total) {
        buf_str(&b, ",\"total\":");
        buf_int(&b, total);
    }
    if (item[0]) {
        buf_str(&b, ",\"item\":");
        buf_json(&b, item, MAX_ITEM);
    }
    buf_add(&b, "}", 1);
    send_line(&b);
    dirty = false;
    sent_ns = now_ns();
}

static void paced(void) {
    dirty = true;
    if (now_ns() - sent_ns >= PACE_NS) send_progress(false);
}

/* ---- Watching standard input -------------------------------------------------------------------------------- */

static void *watch(void *unused) {
    /* The one-shot watcher consumes trailing input. In a session the main thread
     * owns every request byte, so the watcher only observes the pipe closing. */
    const bool session = unused != NULL;
    bool open = true;
    for (;;) {
        struct pollfd p = {.fd = 0, .events = POLLIN};
        int r = open ? poll(&p, 1, 100) : poll(NULL, 0, 100);
        if (r > 0) {
            char drop[4096];
            ssize_t n;
            if (session) {
                n = p.revents & (POLLHUP | POLLERR | POLLNVAL) ? 0 : 1;
                if (n > 0) poll(NULL, 0, 10); /* main consumes the next request */
            } else n = read(0, drop, sizeof drop);
            if (n == 0 || (n < 0 && errno != EINTR && errno != EAGAIN)) {
                open = false;
                pthread_mutex_lock(&mu);
                /* A session client may close immediately after reading result.
                 * That published operation has already been accepted. */
                if ((!session || !ended) && !atomic_exchange(&stopping, true)) stop_ns = now_ns();
                pthread_mutex_unlock(&mu);
            }
        }
        pthread_mutex_lock(&mu);
        if (dirty && now_ns() - sent_ns >= PACE_NS) send_progress(false);
        bool late = atomic_load(&stopping) && now_ns() - stop_ns >= GRACE_NS;
        if (late) {
            const char *pairs[] = {"late", "yes"};
            send_stop_pairs("stopped", pairs, 1);
            /* The app may be gone, so nobody else ends what this worker started: its group goes with it, when it
             * leads one (the app starts every worker as the leader of its own). */
            if (getpgrp() == getpid() && kill(0, SIGKILL) == 0) sleep(2); /* the signal ends this process too */
            _exit(HAO_EXIT_STOP);
        }
        pthread_mutex_unlock(&mu);
    }
    return NULL;
}

/* ---- Reading the request ------------------------------------------------------------------------------------ */

typedef struct {
    const unsigned char *p, *end;
} reader;

static void space(reader *r) {
    while (r->p < r->end && (*r->p == ' ' || *r->p == '\t' || *r->p == '\r' || *r->p == '\n')) r->p++;
}

static bool hex4(reader *r, unsigned *v) {
    if (r->end - r->p < 4) return false;
    *v = 0;
    for (int i = 0; i < 4; i++) {
        unsigned c = r->p[i], d;
        if (c >= '0' && c <= '9') d = c - '0';
        else if (c >= 'a' && c <= 'f') d = c - 'a' + 10;
        else if (c >= 'A' && c <= 'F') d = c - 'A' + 10;
        else return false;
        *v = *v << 4 | d;
    }
    r->p += 4;
    return true;
}

/* A JSON string at R, decoded into OUT (which may be NULL). A NUL is refused: the strings are C strings. */
static bool string(reader *r, buf *out) {
    if (r->p >= r->end || *r->p != '"') return false;
    r->p++;
    while (r->p < r->end) {
        unsigned c = *r->p;
        if (c == '"') {
            r->p++;
            if (out) buf_add(out, "", 0);
            return true;
        }
        if (c < 0x20) return false;
        if (c != '\\') {
            size_t k = utf8_at(r->p, (size_t)(r->end - r->p));
            if (k == 0) return false;
            if (out) buf_add(out, (const char *)r->p, k);
            r->p += k;
            continue;
        }
        if (++r->p >= r->end) return false;
        c = *r->p++;
        unsigned v;
        switch (c) {
        case '"': case '\\': case '/': v = c; break;
        case 'b': v = '\b'; break;
        case 'f': v = '\f'; break;
        case 'n': v = '\n'; break;
        case 'r': v = '\r'; break;
        case 't': v = '\t'; break;
        case 'u':
            if (!hex4(r, &v)) return false;
            if (v >= 0xdc00 && v <= 0xdfff) return false;
            if (v >= 0xd800 && v <= 0xdbff) {
                unsigned low;
                if (r->end - r->p < 6 || r->p[0] != '\\' || r->p[1] != 'u') return false;
                r->p += 2;
                if (!hex4(r, &low) || low < 0xdc00 || low > 0xdfff) return false;
                v = 0x10000 + ((v - 0xd800) << 10) + (low - 0xdc00);
            }
            break;
        default: return false;
        }
        if (v == 0) return false;
        if (out) {
            char t[4];
            size_t n;
            if (v < 0x80) { t[0] = (char)v; n = 1; }
            else if (v < 0x800) { t[0] = (char)(0xc0 | v >> 6); t[1] = (char)(0x80 | (v & 0x3f)); n = 2; }
            else if (v < 0x10000) {
                t[0] = (char)(0xe0 | v >> 12); t[1] = (char)(0x80 | (v >> 6 & 0x3f)); t[2] = (char)(0x80 | (v & 0x3f)); n = 3;
            } else {
                t[0] = (char)(0xf0 | v >> 18); t[1] = (char)(0x80 | (v >> 12 & 0x3f));
                t[2] = (char)(0x80 | (v >> 6 & 0x3f)); t[3] = (char)(0x80 | (v & 0x3f)); n = 4;
            }
            buf_add(out, t, n);
        }
    }
    return false;
}

static bool digits(reader *r) {
    const unsigned char *from = r->p;
    while (r->p < r->end && *r->p >= '0' && *r->p <= '9') r->p++;
    return r->p > from;
}

/* A JSON number at R. *WHOLE: it is written as a whole number that fits, and *V is it. */
static bool number(reader *r, bool *whole, int64_t *v) {
    const unsigned char *from = r->p;
    if (r->p < r->end && *r->p == '-') r->p++;
    if (r->p >= r->end) return false;
    if (*r->p == '0') r->p++;
    else if (!digits(r)) return false;
    *whole = true;
    if (r->p < r->end && *r->p == '.') {
        r->p++;
        *whole = false;
        if (!digits(r)) return false;
    }
    if (r->p < r->end && (*r->p == 'e' || *r->p == 'E')) {
        r->p++;
        *whole = false;
        if (r->p < r->end && (*r->p == '+' || *r->p == '-')) r->p++;
        if (!digits(r)) return false;
    }
    if (*whole) {
        char t[24];
        size_t n = (size_t)(r->p - from);
        if (n >= sizeof t) {
            *whole = false;
            return true;
        }
        memcpy(t, from, n);
        t[n] = 0;
        errno = 0;
        long long x = strtoll(t, NULL, 10);
        if (errno) *whole = false;
        *v = x;
    }
    return true;
}

static bool word(reader *r, const char *w) {
    size_t n = strlen(w);
    if ((size_t)(r->end - r->p) < n || memcmp(r->p, w, n) != 0) return false;
    r->p += n;
    return true;
}

/* Any JSON value at R: checked, and its kind in *KIND. */
static bool value(reader *r, int depth, int *kind) {
    if (depth > MAX_DEPTH) return false;
    space(r);
    if (r->p >= r->end) return false;
    int inner;
    switch (*r->p) {
    case '"':
        *kind = K_STRING;
        return string(r, NULL);
    case '{':
    case '[': {
        bool object = *r->p++ == '{';
        *kind = object ? K_OBJECT : K_LIST;
        space(r);
        if (r->p < r->end && *r->p == (object ? '}' : ']')) {
            r->p++;
            return true;
        }
        for (;;) {
            space(r);
            if (object) {
                if (!string(r, NULL)) return false;
                space(r);
                if (r->p >= r->end || *r->p++ != ':') return false;
            }
            if (!value(r, depth + 1, &inner)) return false;
            space(r);
            if (r->p >= r->end) return false;
            unsigned c = *r->p++;
            if (c == (object ? '}' : ']')) return true;
            if (c != ',') return false;
        }
    }
    case 't': *kind = K_BOOL; return word(r, "true");
    case 'f': *kind = K_BOOL; return word(r, "false");
    case 'n': *kind = K_NULL; return word(r, "null");
    default: {
        bool whole;
        int64_t v;
        if (!number(r, &whole, &v)) return false;
        *kind = whole ? K_INT : K_NUMBER;
        return true;
    }
    }
}

/* The request LINE into fields; NULL, or what is wrong with it. */
static const char *parse(const unsigned char *line, size_t n) {
    reader r = {line, line + n};
    space(&r);
    if (r.p >= r.end || *r.p++ != '{') return "not-an-object";
    space(&r);
    if (r.p < r.end && *r.p == '}') r.p++;
    else for (;;) {
        space(&r);
        buf key = {0};
        if (!string(&r, &key)) {
            free(key.p);
            return "not-json";
        }
        for (size_t i = 0; i < nfields; i++)
            if (strcmp(fields[i].key, key.p) == 0) {
                free(key.p);
                return "field-twice";
            }
        space(&r);
        if (r.p >= r.end || *r.p++ != ':') {
            free(key.p);
            return "not-json";
        }
        space(&r);
        const unsigned char *from = r.p;
        field f = {.key = key.p};
        fields = realloc(fields, (nfields + 1) * sizeof *fields);
        if (!fields) abort();
        fields[nfields++] = f; /* owned from here on, also when the value is wrong */
        if (!value(&r, 1, &f.kind)) return "not-json";
        buf json = {0};
        buf_add(&json, (const char *)from, (size_t)(r.p - from));
        f.json = json.p;
        reader again = {from, r.p};
        if (f.kind == K_STRING) {
            buf text = {0};
            string(&again, &text);
            f.text = text.p;
        } else if (f.kind == K_INT) {
            bool whole;
            number(&again, &whole, &f.num);
        } else if (f.kind == K_BOOL) {
            f.num = *from == 't';
        }
        fields[nfields - 1] = f;
        space(&r);
        if (r.p >= r.end) return "not-json";
        unsigned c = *r.p++;
        if (c == '}') break;
        if (c != ',') return "not-json";
    }
    space(&r);
    return r.p == r.end ? NULL : "not-json";
}

static void bad(const char *key, const char *problem) {
    if (bad_field) return;
    bad_field = copy(key);
    bad_problem = copy(problem);
}

/* The field KEY, marked as asked for; NULL when the request has none. mu is held. */
static field *find(const char *key) {
    for (size_t i = 0; i < nfields; i++)
        if (strcmp(fields[i].key, key) == 0) {
            fields[i].used = true;
            return &fields[i];
        }
    return NULL;
}

static field *want(const char *key, int kind, const char *problem, bool required) {
    if (!begun) fault("hao_req_%s before hao_begin", key);
    field *f = find(key);
    if (!f) {
        if (required) bad(key, "missing");
        return NULL;
    }
    if (f->kind != kind) {
        bad(key, problem);
        return NULL;
    }
    return f;
}

bool hao_req_has(const char *key) {
    pthread_mutex_lock(&mu);
    bool has = false;
    for (size_t i = 0; i < nfields; i++) has = has || strcmp(fields[i].key, key) == 0;
    pthread_mutex_unlock(&mu);
    return has;
}

static const char *req_string(const char *key, const char *otherwise, bool required) {
    pthread_mutex_lock(&mu);
    field *f = want(key, K_STRING, "not-text", required);
    const char *s = f ? f->text : otherwise;
    pthread_mutex_unlock(&mu);
    return s;
}

const char *hao_req_string(const char *key) { return req_string(key, "", true); }
const char *hao_req_string_or(const char *key, const char *otherwise) { return req_string(key, otherwise, false); }

static int64_t req_int(const char *key, int64_t otherwise, bool required) {
    pthread_mutex_lock(&mu);
    field *f = want(key, K_INT, "not-a-whole-number", required);
    int64_t v = f ? f->num : otherwise;
    pthread_mutex_unlock(&mu);
    return v;
}

int64_t hao_req_int(const char *key) { return req_int(key, 0, true); }
int64_t hao_req_int_or(const char *key, int64_t otherwise) { return req_int(key, otherwise, false); }

bool hao_req_bool_or(const char *key, bool otherwise) {
    pthread_mutex_lock(&mu);
    field *f = want(key, K_BOOL, "not-true-or-false", false);
    bool v = f ? f->num != 0 : otherwise;
    pthread_mutex_unlock(&mu);
    return v;
}

size_t hao_req_strings(const char *key, const char *const **list) {
    static const char *const none[] = {NULL};
    pthread_mutex_lock(&mu);
    *list = none;
    size_t n = 0;
    field *f = want(key, K_LIST, "not-a-list-of-text", false);
    if (f && !f->list) {
        reader r = {(const unsigned char *)f->json, (const unsigned char *)f->json + strlen(f->json)};
        r.p++;
        char **all = calloc(1, sizeof *all);
        size_t count = 0;
        bool ok = true;
        for (space(&r); ok && r.p < r.end && *r.p != ']'; space(&r)) {
            buf text = {0};
            ok = string(&r, &text);
            if (ok) {
                all = realloc(all, (count + 2) * sizeof *all);
                if (!all) abort();
                all[count++] = text.p;
                all[count] = NULL;
            } else {
                free(text.p);
            }
            space(&r);
            if (r.p < r.end && *r.p == ',') r.p++;
        }
        if (ok) {
            f->list = all;
            f->count = count;
        } else {
            for (size_t i = 0; i < count; i++) free(all[i]);
            free(all);
            bad(key, "not-a-list-of-text");
            f = NULL;
        }
    }
    if (f && f->list) {
        *list = (const char *const *)f->list;
        n = f->count;
    }
    pthread_mutex_unlock(&mu);
    return n;
}

const char *hao_req_json(const char *key) {
    pthread_mutex_lock(&mu);
    field *f = begun ? find(key) : NULL;
    const char *s = f ? f->json : NULL;
    pthread_mutex_unlock(&mu);
    return s;
}

const char *hao_out(void) { return out_dir; }

bool hao_req_check(void) {
    pthread_mutex_lock(&mu);
    if (!begun) fault("hao_req_check before hao_begin");
    for (size_t i = 0; i < nfields && !bad_field; i++)
        if (!fields[i].used) bad(fields[i].key, "unknown");
    bool ok = !bad_field;
    if (!ok) {
        const char *pairs[] = {"field", bad_field, "problem", bad_problem};
        send_stop_pairs("bad-request", pairs, 2);
    }
    checked = true;
    pthread_mutex_unlock(&mu);
    return ok;
}

/* Called with mu held after the operation returned and all its threads joined. */
static void clear_request(void) {
    for (size_t i = 0; i < nfields; i++) {
        field *f = &fields[i];
        free(f->key);
        free(f->text);
        free(f->json);
        for (size_t j = 0; j < f->count; j++) free(f->list[j]);
        free(f->list);
    }
    free(fields);
    fields = NULL;
    nfields = 0;
    out_dir = "";
    free(bad_field);
    free(bad_problem);
    bad_field = bad_problem = NULL;
    for (size_t i = 0; i < nplan; i++) {
        free((void *)plan[i].id);
        free((void *)plan[i].unit);
    }
    free(plan);
    plan = NULL;
    nplan = 0;
    at = -1;
    for (size_t i = 0; i < nfiles; i++) free(files[i].path);
    free(files);
    files = NULL;
    nfiles = 0;
    for (size_t i = 0; i < ncounts; i++) free(counts[i].name);
    free(counts);
    counts = NULL;
    ncounts = 0;
    ended = checked = dirty = false;
    sent_ns = 0;
}

static void hello(const char *worker, const char *build) {
    buf b = {0};
    buf_str(&b, "{\"hao\":");
    buf_int(&b, HAO_WORKER_VERSION);
    buf_str(&b, ",\"worker\":");
    buf_json(&b, worker, MAX_ID);
    buf_str(&b, ",\"build\":");
    buf_json(&b, build, MAX_ID);
    buf_add(&b, "}", 1);
    send_line(&b);
}

static hao_session_state begin_request(const char *worker, const char *build, bool session) {
    pthread_mutex_lock(&mu);
    const bool first = !begun;
    if (!first) {
        if (!session || !ended) fault("hao_begin twice");
        clear_request();
    } else {
        /* A worker started by hand sends its messages to standard error. */
        if (fcntl(MESSAGES, F_GETFD) < 0) dup2(2, MESSAGES);
        fcntl(MESSAGES, F_SETFD, FD_CLOEXEC);
        fcntl(MESSAGES, F_SETNOSIGPIPE, 1);
        begun = true;
        session_mode = session;
    }
    if (!session) hello(worker, build);
    buf line = {0};
    bool closed = false, whole = false;
    while (!whole && !closed && line.n <= MAX_REQUEST) {
        char chunk[65536];
        ssize_t n = read(0, chunk, sizeof chunk);
        if (n < 0 && errno == EINTR) continue;
        if (n <= 0) {
            closed = true;
            break;
        }
        const char *nl = memchr(chunk, '\n', (size_t)n);
        whole = nl != NULL;
        buf_add(&line, chunk, nl ? (size_t)(nl - chunk) : (size_t)n);
    }
    if (session && line.n == 0 && closed) {
        free(line.p);
        pthread_mutex_unlock(&mu);
        return HAO_SESSION_END;
    }
    if (session) hello(worker, build);
    const char *problem = NULL;
    if (session && closed) problem = ""; /* interrupted while submitting this request */
    else if (line.n > MAX_REQUEST) problem = "too-long";
    else if (line.n == 0 && closed) problem = ""; /* the app went away before it asked for anything */
    else problem = parse((const unsigned char *)line.p, line.n);
    free(line.p);
    if (closed) {
        atomic_store(&stopping, true);
        stop_ns = now_ns();
    }
    if (problem && !*problem) {
        send_stop_pairs("stopped", NULL, 0);
    } else if (problem) {
        const char *pairs[] = {"field", "", "problem", problem};
        send_stop_pairs("bad-request", pairs, 2);
    } else {
        field *f = find("out");
        struct stat st;
        if (!f || f->kind != K_STRING || f->text[0] != '/' || stat(f->text, &st) != 0 || !S_ISDIR(st.st_mode)) {
            const char *pairs[] = {"field", "out", "problem", f ? "not-a-folder" : "missing"};
            send_stop_pairs("bad-request", pairs, 2);
        } else {
            out_dir = f->text;
        }
    }
    if (first && !ended) {
        pthread_t t;
        if (pthread_create(&t, NULL, watch, session ? (void *)&begun : NULL) == 0) pthread_detach(t);
        else if (session) send_stop_pairs("fault", NULL, 0);
    }
    bool ok = !ended;
    pthread_mutex_unlock(&mu);
    return ok ? HAO_SESSION_REQUEST : HAO_SESSION_STOP;
}

bool hao_begin(const char *worker, const char *build) {
    return begin_request(worker, build, false) == HAO_SESSION_REQUEST;
}

hao_session_state hao_session_next(const char *worker, const char *build) {
    return begin_request(worker, build, true);
}

/* ---- How far it is ------------------------------------------------------------------------------------------ */

static bool is_id(const char *s) {
    if (!s || !*s || strlen(s) > MAX_ID || *s == '-') return false;
    for (; *s; s++)
        if (!((*s >= 'a' && *s <= 'z') || (*s >= '0' && *s <= '9') || *s == '-')) return false;
    return true;
}

void hao_plan(const hao_phase_t *phases, size_t count) {
    pthread_mutex_lock(&mu);
    if (!begun || plan) fault("hao_plan before hao_begin, or twice");
    if (count == 0) fault("a plan has at least one phase");
    plan = calloc(count, sizeof *plan);
    if (!plan) abort();
    buf b = {0};
    buf_str(&b, "{\"plan\":[");
    for (size_t i = 0; i < count; i++) {
        hao_phase_t p = phases[i];
        if (!is_id(p.id)) fault("phase %zu: an id is lower-case letters, digits and -", i);
        for (size_t j = 0; j < i; j++)
            if (strcmp(plan[j].id, p.id) == 0) fault("phase %s is in the plan twice", p.id);
        if (p.unit && !is_id(p.unit)) fault("phase %s: a unit is lower-case letters, digits and -", p.id);
        if (!(p.weight > 0) || p.weight > 1e12) fault("phase %s: a weight is more than 0", p.id);
        if (p.total < HAO_UNKNOWN || (!p.unit && p.total != HAO_UNKNOWN))
            fault("phase %s: a total needs a unit and is not negative", p.id);
        plan[i] = (hao_phase_t){copy(p.id), p.unit ? copy(p.unit) : NULL, p.total, p.weight};
        buf_str(&b, i ? ",{\"id\":" : "{\"id\":");
        buf_json(&b, p.id, MAX_ID);
        if (p.unit) {
            buf_str(&b, ",\"unit\":");
            buf_json(&b, p.unit, MAX_ID);
        }
        if (p.total != HAO_UNKNOWN) {
            buf_str(&b, ",\"total\":");
            buf_int(&b, p.total);
        }
        char t[40];
        buf_str(&b, ",\"weight\":");
        buf_add(&b, t, (size_t)snprintf(t, sizeof t, "%.6g", p.weight));
        buf_add(&b, "}", 1);
    }
    nplan = count;
    buf_str(&b, "]}");
    if (ended) free(b.p);
    else send_line(&b);
    pthread_mutex_unlock(&mu);
}

/* The running phase is over: its count must have reached its total. mu is held. */
static void leave(void) {
    if (at < 0) return;
    if (total != HAO_UNKNOWN && done != total)
        fault("phase %s was left at %lld of %lld", plan[at].id, (long long)done, (long long)total);
    if (dirty) send_progress(false);
}

void hao_phase(const char *id) {
    pthread_mutex_lock(&mu);
    if (!plan) fault("hao_phase before hao_plan");
    if (!ended) {
        if ((size_t)(at + 1) >= nplan || strcmp(plan[at + 1].id, id) != 0)
            fault("phase %s is not the next one of the plan", id);
        leave();
        at++;
        done = 0;
        total = plan[at].total;
        item[0] = 0;
        send_progress(false);
    }
    pthread_mutex_unlock(&mu);
}

void hao_total(int64_t t) {
    pthread_mutex_lock(&mu);
    if (!ended) {
        if (at < 0 || !plan[at].unit || total != HAO_UNKNOWN) fault("hao_total: no counted phase without a total runs");
        if (t < done) fault("hao_total: %lld is less than what is done", (long long)t);
        total = t;
        send_progress(true);
    }
    pthread_mutex_unlock(&mu);
}

void hao_add(int64_t n) {
    pthread_mutex_lock(&mu);
    if (!ended) {
        if (at < 0 || !plan[at].unit) fault("hao_add: no counted phase runs");
        if (n < 0 || done > INT64_MAX - n || (total != HAO_UNKNOWN && done + n > total))
            fault("hao_add: phase %s would pass its total", plan[at].id);
        done += n;
        paced();
    }
    pthread_mutex_unlock(&mu);
}

void hao_item(const char *name) {
    pthread_mutex_lock(&mu);
    if (!ended && at >= 0) {
        size_t n = strlen(name), keep = 0;
        while (keep < n) { /* cut between characters, not inside one */
            size_t k = utf8_at((const unsigned char *)name + keep, n - keep);
            if (keep + (k ? k : 1) > MAX_ITEM) break;
            keep += k ? k : 1;
        }
        memcpy(item, name, keep);
        item[keep] = 0;
        paced();
    }
    pthread_mutex_unlock(&mu);
}

void hao_log(int level, const char *format, ...) {
    char text[MAX_LOG + 1];
    va_list ap;
    va_start(ap, format);
    vsnprintf(text, sizeof text, format, ap);
    va_end(ap);
    pthread_mutex_lock(&mu);
    if (begun && !ended) {
        buf b = {0};
        buf_str(&b, "{\"log\":");
        buf_json(&b, text, MAX_LOG);
        buf_str(&b, level == HAO_ERROR ? ",\"level\":\"error\"}" : level == HAO_WARN ? ",\"level\":\"warn\"}"
                                                                                     : ",\"level\":\"info\"}");
        send_line(&b);
    }
    pthread_mutex_unlock(&mu);
}

bool hao_stopping(void) { return atomic_load(&stopping); }

/* ---- The end ------------------------------------------------------------------------------------------------ */

static void check_path(const char *path) {
    size_t n = path ? strlen(path) : 0;
    bool ok = n > 0 && n <= MAX_PATH_BYTES && path[0] != '/';
    for (const char *p = path; ok && *p;) { /* no empty part, no "." and no ".." */
        const char *e = strchr(p, '/');
        size_t len = e ? (size_t)(e - p) : strlen(p);
        ok = len > 0 && !(len == 1 && p[0] == '.') && !(len == 2 && p[0] == '.' && p[1] == '.');
        p += len + (e ? 1 : 0);
        if (e && !*p) ok = false;
    }
    if (!ok) fault("a result file is named by a plain path below the folder");
}

void hao_file_known(const char *path, int64_t size, const char *sha256) {
    pthread_mutex_lock(&mu);
    check_path(path);
    bool hex = sha256 && strlen(sha256) == 64 && strspn(sha256, "0123456789abcdef") == 64;
    if (!hex || size < 0) fault("hao_file_known: a size, and 64 lower-case hexadecimal digits");
    for (size_t i = 0; i < nfiles; i++)
        if (strcmp(files[i].path, path) == 0) fault("the result file %s was given twice", path);
    files = realloc(files, (nfiles + 1) * sizeof *files);
    if (!files) abort();
    files[nfiles].path = copy(path);
    files[nfiles].size = size;
    memcpy(files[nfiles].sha, sha256, 65);
    nfiles++;
    pthread_mutex_unlock(&mu);
}

bool hao_file(const char *path) {
    pthread_mutex_lock(&mu);
    check_path(path);
    pthread_mutex_unlock(&mu);
    buf full = {0};
    buf_str(&full, out_dir);
    buf_str(&full, "/");
    buf_str(&full, path);
    int fd = open(full.p, O_RDONLY | O_NOFOLLOW | O_CLOEXEC);
    free(full.p);
    if (fd < 0) return false;
    struct stat st;
    if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode)) {
        close(fd);
        errno = EINVAL;
        return false;
    }
    CC_SHA256_CTX ctx;
    CC_SHA256_Init(&ctx);
    size_t cap = 1 << 20;
    unsigned char *chunk = malloc(cap);
    if (!chunk) abort();
    int64_t size = 0;
    for (;;) {
        ssize_t n = read(fd, chunk, cap);
        if (n < 0 && errno == EINTR) continue;
        if (n < 0) {
            int e = errno;
            free(chunk);
            close(fd);
            errno = e;
            return false;
        }
        if (n == 0) break;
        CC_SHA256_Update(&ctx, chunk, (CC_LONG)n);
        size += n;
    }
    free(chunk);
    close(fd);
    unsigned char digest[CC_SHA256_DIGEST_LENGTH];
    CC_SHA256_Final(digest, &ctx);
    char hex[65];
    for (int i = 0; i < CC_SHA256_DIGEST_LENGTH; i++) snprintf(hex + 2 * i, 3, "%02x", digest[i]);
    hao_file_known(path, size, hex);
    return true;
}

void hao_count(const char *name, int64_t n) {
    pthread_mutex_lock(&mu);
    if (!is_id(name)) fault("a count's name is lower-case letters, digits and -");
    size_t i = 0;
    while (i < ncounts && strcmp(counts[i].name, name) != 0) i++;
    if (i == ncounts) {
        counts = realloc(counts, (ncounts + 1) * sizeof *counts);
        if (!counts) abort();
        counts[ncounts++].name = copy(name);
    }
    counts[i].n = n;
    pthread_mutex_unlock(&mu);
}

int hao_done(void) {
    pthread_mutex_lock(&mu);
    if (ended) {
        pthread_mutex_unlock(&mu);
        return HAO_EXIT_STOP;
    }
    if (!plan || (size_t)(at + 1) != nplan) fault("hao_done before every phase of the plan has run");
    leave();
    buf b = {0};
    buf_str(&b, "{\"result\":{\"files\":[");
    for (size_t i = 0; i < nfiles; i++) {
        buf_str(&b, i ? ",{\"path\":" : "{\"path\":");
        buf_json(&b, files[i].path, MAX_PATH_BYTES);
        buf_str(&b, ",\"size\":");
        buf_int(&b, files[i].size);
        buf_str(&b, ",\"sha256\":\"");
        buf_str(&b, files[i].sha);
        buf_str(&b, "\"}");
    }
    buf_str(&b, "],\"counts\":{");
    for (size_t i = 0; i < ncounts; i++) {
        if (i) buf_add(&b, ",", 1);
        buf_json(&b, counts[i].name, MAX_ID);
        buf_add(&b, ":", 1);
        buf_int(&b, counts[i].n);
    }
    buf_str(&b, "}}}");
    send_line(&b);
    ended = true;
    pthread_mutex_unlock(&mu);
    return HAO_EXIT_OK;
}

int hao_stop(const char *code, ...) {
    const char *pairs[2 * MAX_FACTS];
    size_t n = 0;
    va_list ap;
    va_start(ap, code);
    for (;;) {
        const char *key = va_arg(ap, const char *);
        if (!key) break;
        const char *text = va_arg(ap, const char *);
        if (!text) break;
        if (n < MAX_FACTS) {
            pairs[2 * n] = key;
            pairs[2 * n + 1] = text;
            n++;
        }
    }
    va_end(ap);
    pthread_mutex_lock(&mu);
    if (!begun) fault("hao_stop before hao_begin");
    if (!is_id(code)) fault("a stop's code is lower-case letters, digits and -");
    for (size_t i = 0; i < n; i++)
        if (!is_id(pairs[2 * i])) fault("stop %s: a fact's name is lower-case letters, digits and -", code);
    send_stop_pairs(code, pairs, n);
    pthread_mutex_unlock(&mu);
    return HAO_EXIT_STOP;
}

int hao_stop_io(const char *path, int error) {
    if (error == ENOSPC || error == EDQUOT) return hao_stop("no-space", "path", path, NULL);
    return hao_stop("cannot-write", "path", path, "reason", strerror(error), NULL);
}
