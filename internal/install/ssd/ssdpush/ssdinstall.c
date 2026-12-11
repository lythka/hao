/*
 * ssdinstall: install an image bundle (`ssdimg bundle`, src/installer/ssdimg/streamfile.py) from a USB disk on a disk through
 * ssdpush-agent, without this Mac: the Recovery side of "Reinstall macOS" (patches/rec-reinstall). It plays the bundle's frame stream
 * into the agent exactly as `ssdimg push` does over the cable, so the block copy, hash check and read-back are the
 * agent's own; this program adds what push.py does on the host: the backup GPT relocated to the end of the target,
 * the end verify pass (every chunk re-read and hash-checked, chunk 0 / tail / GPT compared byte for byte), --delta.
 *
 *   ssdinstall list-disks                      eligible targets: physical internal fixed whole disks
 *   ssdinstall list-images [DIR...]            bundles (default: a bundle folder at the top level of any volume,
 *                                              /Volumes/x/x/IMAGE)
 *   ssdinstall list-images --find | --server URL [--model M] [--find-port P] [--to ADDR]...
 *                                              bundles a NetBoot server offers (src/installer/netboot): --find searches for
 *                                              servers first; each line's path is the URL install takes
 *   ssdinstall list-images --all [--model M] [--find-port P]
 *                                              one list for the installer: the bundles on attached volumes
 *                                              (source=volume), then those of every server the search finds
 *                                              (source=network server=NAME); dhcp=1 marks the server that gave this
 *                                              Mac its address, which on a direct cable is the one it started from
 *   ssdinstall find-servers [--model M] [--find-port P] [--wait S] [--to ADDR]...
 *                                              SERVER<TAB>URL<TAB>name=<TAB>from= for each server that answers
 *   ssdinstall pull URL [--model M]           the handshake, then every frame read from the server and checked
 *                                              against the index, nothing written: the network's rate
 *   ssdinstall install BUNDLE TARGET [--yes] [--delta] [--no-verify] [--file] [--agent PATH] [--startup]
 *                                   [--model M] [--confirm-timeout S] [--external] [--meta-out DIR]
 *       BUNDLE  a bundle folder, or a server's http://HOST:PORT/v1/images/ID (list-images --find prints them): the
 *               handshake first (CODE line; the build Mac's user confirms), then the same install from HTTP. A
 *               dropped connection resumes at the frame it stopped on. No SSH and no key on this Mac.
 *       TARGET  /dev/diskN (must pass the list-disks checks; unmounted first) or, with --file, a regular file
 *               (tests / --simulate in the app). Without --yes it prints "ASK erase NAME" and reads NAME (the
 *               disk's name, or the file's path) from stdin before anything is written.
 *       --startup  afterwards make the installed disk's OpenCore the firmware default (startup-internal; a NetBoot
 *                  default is kept and the new disk starts once)
 *       --meta-out DIR  before anything is written, save the bundle's IMAGE (from a server: the one the code was
 *                  computed from) and its FINISH.json (checked against IMAGE's sha256.FINISH.json) into DIR, the
 *                  installer's finish reads them there (tools/hao/src/waydown.py)
 *       --external TARGET is an external disk (USB, Thunderbolt), never the Mac's own internal fixed disk: the rule
 *                  of tools/hao/src/disks.py's "external" policy; without it only internal fixed disks are accepted
 *   A disk target: refused when it holds the bundle itself; afterwards the APFS container is grown to the disk
 *   (the image is smaller than most disks), as `ssdimg push` does.
 *
 * Machine-readable output on stdout (the app parses it), one per line:
 *   STEP <handshake|confirm|prepare|delta|write|gpt|flush|verify|grow|startup|done>   PROGRESS <phase> <done> <total>
 *   CODE <ddd ddd>   ASK erase <name>   INFO <text>   ERROR <text>   DONE seconds=<s> ...
 * Exit status 0 only when everything was written and verified.
 *
 * Integrity: IMAGE's sha256 of index.bin / head.bin / tail.bin is checked first; every frame header read from the
 * stream must equal its index entry (offset, length, hash, size) before it is forwarded; the agent checks each
 * chunk's BLAKE2b-160 before writing it; the verify pass re-reads the disk. IMAGE itself is not signed; from a
 * server, its sha256 is part of the handshake code, so the IMAGE (and through it the index) is the one the build
 * Mac's user confirmed, or the install stops before it writes (src/installer/netboot/README.md, "The handshake").
 */
#include <CommonCrypto/CommonDigest.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/ps/IOPowerSources.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <arpa/inet.h>
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <glob.h>
#include <ifaddrs.h>
#include <limits.h>
#include <net/if.h>
#include <netdb.h>
#include <netinet/in.h>
#include <poll.h>
#include <signal.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mount.h>
#include <sys/resource.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/sysctl.h>
#include <sys/time.h>
#include <sys/wait.h>
#include <unistd.h>

#define ENTRY 64
#define QBATCH 4096
#define MAXREAD (1u << 20)

typedef struct { char type; uint16_t seg; uint64_t spos, off; uint32_t wlen, clen; uint8_t hash[20]; } frame_t;

static char bundle[PATH_MAX];
static char kv_keys[64][64], kv_vals[64][256];
static int nkv;
static frame_t *fr;
static uint32_t nfr;
static uint64_t img_size, stream_total;
static uint32_t cs, sector;
static int64_t tail_index = -1;
static uint8_t *head, *tailbuf;
static size_t tail_len;
static FILE *to_agent, *from_agent;
static pid_t agent_pid;
static uint64_t target_size;
static uint32_t target_bsize;
static double t_start;

/* a bundle on a NetBoot server (src/installer/netboot): http://HOST:PORT/v1/images/ID */
static int remote;
static char r_host[256], r_port[16], r_id[128], r_sid[64], r_code[8];
static uint8_t r_digest[32], r_nt[32], r_ns[32];
static void r_done(int ok, const char *why);
static int discard;                        /* pull: frames are read and checked, not sent to an agent */

static double now(void) { struct timeval t; gettimeofday(&t, NULL); return t.tv_sec + t.tv_usec / 1e6; }

static void fail(const char *fmt, ...) {
    char msg[1024];
    va_list ap; va_start(ap, fmt);
    vsnprintf(msg, sizeof msg, fmt, ap);
    va_end(ap);
    printf("ERROR %s\n", msg); fflush(stdout);
    if (agent_pid > 0) kill(agent_pid, SIGTERM);
    static int failing;
    if (remote && r_sid[0] && !failing) { failing = 1; r_done(0, msg); }
    exit(1);
}

static const char *kv(const char *k) {
    for (int i = 0; i < nkv; i++) if (!strcmp(kv_keys[i], k)) return kv_vals[i];
    return NULL;
}

/* IMAGE's key=value lines (also the server's replies) into kv_keys / kv_vals */
static void parse_kv(const uint8_t *b, size_t n) {
    nkv = 0;
    for (size_t i = 0; i < n && nkv < 64; ) {
        size_t e = i; while (e < n && b[e] != '\n') e++;
        char line[512]; size_t l = e - i < sizeof line - 1 ? e - i : sizeof line - 1;
        memcpy(line, b + i, l); line[l] = 0;
        char *eq = strchr(line, '=');
        if (eq) { *eq = 0; snprintf(kv_keys[nkv], 64, "%s", line); snprintf(kv_vals[nkv], 256, "%s", eq + 1); nkv++; }
        i = e + 1;
    }
}

static int read_kv(const char *dir) {
    char p[PATH_MAX]; snprintf(p, sizeof p, "%s/IMAGE", dir);
    FILE *f = fopen(p, "r");
    if (!f) return -1;
    uint8_t b[16384]; size_t n = fread(b, 1, sizeof b, f);
    fclose(f);
    parse_kv(b, n);
    return kv("format") && !strcmp(kv("format"), "ssdstream1") ? 0 : -1;
}

static uint8_t *r_get(const char *name, size_t *len, int *status);

static uint8_t *slurp(const char *name, size_t *len) {
    if (remote) {
        int st = 0; uint8_t *b = r_get(name, len, &st);
        if (st == 403) fail("the server refuses %s: the request is not confirmed there", name);
        return st == 200 ? b : NULL;
    }
    char p[PATH_MAX]; snprintf(p, sizeof p, "%s/%s", bundle, name);
    int fd = open(p, O_RDONLY);
    if (fd < 0) return NULL;
    struct stat st; fstat(fd, &st);
    uint8_t *b = malloc(st.st_size + 1);
    size_t got = 0;
    while (got < (size_t)st.st_size) { ssize_t r = read(fd, b + got, st.st_size - got); if (r <= 0) break; got += r; }
    close(fd);
    if (got != (size_t)st.st_size) { free(b); return NULL; }
    *len = got;
    return b;
}

static void sha256hex(const uint8_t *b, size_t n, char out[65]) {
    uint8_t d[32]; CC_SHA256(b, (CC_LONG)n, d);
    for (int i = 0; i < 32; i++) sprintf(out + 2 * i, "%02x", d[i]);
}

static uint8_t *checked(const char *name, size_t *len, int required) {
    char key[64]; snprintf(key, sizeof key, "sha256.%s", name);
    const char *want = kv(key);
    if (!want) { if (required) fail("IMAGE has no %s", key); return NULL; }
    uint8_t *b = slurp(name, len);
    if (!b) fail("cannot read %s/%s", bundle, name);
    char h[65]; sha256hex(b, *len, h);
    if (strcmp(h, want)) fail("%s: sha256 mismatch (bundle damaged)", name);
    return b;
}

static uint64_t le64(const uint8_t *p) { uint64_t v = 0; for (int i = 7; i >= 0; i--) v = v << 8 | p[i]; return v; }
static uint32_t le32(const uint8_t *p) { return p[0] | p[1] << 8 | p[2] << 16 | (uint32_t)p[3] << 24; }
static void put64(uint8_t *p, uint64_t v) { for (int i = 0; i < 8; i++) p[i] = v >> (8 * i); }
static void put32(uint8_t *p, uint32_t v) { for (int i = 0; i < 4; i++) p[i] = v >> (8 * i); }

/* ------------------------------------------------------------------ network (a bundle on a NetBoot server) */
#define NET_RETRIES 60                     /* attempts per frame before a dropped connection fails the install */
#define NET_TIMEOUT 30                     /* seconds without a byte before a connection counts as dropped */
static const char COMMIT_LABEL[] = "hao-netboot commit v1";   /* + NUL: src/installer/netboot/netboot-server.py */
static const char CODE_LABEL[] = "hao-netboot code v1";

typedef struct { int fd; size_t r, w; uint8_t buf[1 << 16]; } conn_t;

static void hex(const uint8_t *b, size_t n, char *out) { for (size_t i = 0; i < n; i++) sprintf(out + 2 * i, "%02x", b[i]); }
static int unhex(const char *s, uint8_t *b, size_t n) {
    if (!s || strlen(s) != 2 * n) return -1;
    for (size_t i = 0; i < n; i++) { unsigned v; if (sscanf(s + 2 * i, "%2x", &v) != 1) return -1; b[i] = (uint8_t)v; }
    return 0;
}

static void urlenc(const char *s, char *out, size_t n) {
    size_t o = 0;
    for (; *s && o + 4 < n; s++) {
        unsigned char c = *s;
        if ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || strchr("-._~", c)) out[o++] = c;
        else o += snprintf(out + o, n - o, "%%%02X", c);
    }
    out[o] = 0;
}

/* http://HOST[:PORT][/PATH]: host and port into r_host / r_port, the path (or "/") into path */
static int parse_url(const char *url, char *path, size_t pn) {
    if (strncmp(url, "http://", 7)) return -1;
    const char *h = url + 7, *e = h + strcspn(h, ":/");
    if (e == h || (size_t)(e - h) >= sizeof r_host) return -1;
    memcpy(r_host, h, e - h); r_host[e - h] = 0;
    snprintf(r_port, sizeof r_port, "80");
    if (*e == ':') {
        const char *pe = e + 1 + strcspn(e + 1, "/");
        if (pe == e + 1 || pe - e - 1 >= (long)sizeof r_port) return -1;
        memcpy(r_port, e + 1, pe - e - 1); r_port[pe - e - 1] = 0; e = pe;
    }
    snprintf(path, pn, "%s", *e ? e : "/");
    return 0;
}

static int tcp_connect(void) {
    struct addrinfo hints = { .ai_family = AF_INET, .ai_socktype = SOCK_STREAM }, *ai;
    if (getaddrinfo(r_host, r_port, &hints, &ai)) return -1;
    int fd = socket(AF_INET, SOCK_STREAM, 0);
    if (fd < 0) { freeaddrinfo(ai); return -1; }
    int one = 1;
    setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, sizeof one);
    struct timeval tv = { NET_TIMEOUT, 0 };
    setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof tv);
    setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof tv);
    int big = 4 << 20;
    setsockopt(fd, SOL_SOCKET, SO_RCVBUF, &big, sizeof big);
    int fl = fcntl(fd, F_GETFL);
    fcntl(fd, F_SETFL, fl | O_NONBLOCK);              /* connect within 10 s, then blocking with timeouts */
    int r = connect(fd, ai->ai_addr, ai->ai_addrlen);
    freeaddrinfo(ai);
    if (r && errno == EINPROGRESS) {
        struct pollfd p = { fd, POLLOUT, 0 };
        int err = 0; socklen_t el = sizeof err;
        r = poll(&p, 1, 10000) == 1 && !getsockopt(fd, SOL_SOCKET, SO_ERROR, &err, &el) && !err ? 0 : -1;
    }
    if (r) { close(fd); return -1; }
    fcntl(fd, F_SETFL, fl);
    return fd;
}

static int c_fill(conn_t *c) {
    if (c->r == c->w) c->r = c->w = 0;
    ssize_t n;
    do n = recv(c->fd, c->buf + c->w, sizeof c->buf - c->w, 0); while (n < 0 && errno == EINTR);
    if (n <= 0) return -1;
    c->w += n;
    return 0;
}

/* exactly n bytes: 0, or -1 when the connection ends or stalls first */
static int c_read(conn_t *c, uint8_t *dst, size_t n) {
    while (n) {
        if (c->r < c->w) {
            size_t k = c->w - c->r < n ? c->w - c->r : n;
            memcpy(dst, c->buf + c->r, k); c->r += k; dst += k; n -= k;
        } else if (n >= sizeof c->buf) {              /* large reads straight into the destination */
            ssize_t k;
            do k = recv(c->fd, dst, n, 0); while (k < 0 && errno == EINTR);
            if (k <= 0) return -1;
            dst += k; n -= k;
        } else if (c_fill(c)) return -1;
    }
    return 0;
}

static int c_line(conn_t *c, char *out, size_t n) {
    size_t o = 0;
    for (;;) {
        if (c->r == c->w && c_fill(c)) return -1;
        char ch = c->buf[c->r++];
        if (ch == '\n') { while (o && out[o - 1] == '\r') o--; out[o] = 0; return 0; }
        if (o + 1 < n) out[o++] = ch;
    }
}

static void c_close(conn_t *c) { if (c->fd >= 0) close(c->fd); c->fd = -1; c->r = c->w = 0; }

/* one request (Connection: close); the status (0 = network error) and Content-Length (-1 unknown) */
static int http_open(conn_t *c, const char *method, const char *path, const char *body, int64_t from, int64_t *clen) {
    c->r = c->w = 0;
    if ((c->fd = tcp_connect()) < 0) return 0;
    char req[2048], rng[64] = "", bl[64] = "";
    if (from >= 0) snprintf(rng, sizeof rng, "Range: bytes=%lld-\r\n", (long long)from);
    if (body) snprintf(bl, sizeof bl, "Content-Type: text/plain\r\nContent-Length: %zu\r\n", strlen(body));
    int n = snprintf(req, sizeof req, "%s %s HTTP/1.1\r\nHost: %s:%s\r\nUser-Agent: ssdinstall\r\nConnection: close\r\n%s%s\r\n%s",
                     method, path, r_host, r_port, rng, bl, body ? body : "");
    for (int o = 0; o < n; ) {
        ssize_t k = send(c->fd, req + o, n - o, 0);
        if (k <= 0) { c_close(c); return 0; }
        o += k;
    }
    char line[1024]; int status = 0;
    if (c_line(c, line, sizeof line) || sscanf(line, "HTTP/1.%*d %d", &status) != 1) { c_close(c); return 0; }
    *clen = -1;
    for (;;) {
        if (c_line(c, line, sizeof line)) { c_close(c); return 0; }
        if (!line[0]) break;
        if (!strncasecmp(line, "Content-Length:", 15)) *clen = strtoll(line + 15, NULL, 10);
    }
    return status;
}

/* GET/POST PATH: the whole body (malloc'd, NUL-terminated) and the status; network errors retried a few times */
static uint8_t *http_fetch(const char *method, const char *path, const char *body, size_t *len, int *status) {
    for (int attempt = 0; attempt < 5; attempt++) {
        if (attempt) sleep(attempt);
        conn_t *c = calloc(1, sizeof *c); int64_t cl;
        int st = http_open(c, method, path, body, -1, &cl);
        if (!st) { free(c); continue; }
        size_t cap = cl >= 0 ? (size_t)cl : 65536, n = 0;
        uint8_t *b = malloc(cap + 1);
        int ok = 1;
        if (cl >= 0) ok = !c_read(c, b, cap), n = cap;
        else for (;;) {                                 /* to the end of the connection */
            if (n == cap) b = realloc(b, (cap *= 2) + 1);
            if (c->r == c->w && c_fill(c)) break;
            size_t k = c->w - c->r < cap - n ? c->w - c->r : cap - n;
            memcpy(b + n, c->buf + c->r, k); c->r += k; n += k;
        }
        c_close(c); free(c);
        if (!ok) { free(b); continue; }
        b[n] = 0; *len = n; *status = st;
        return b;
    }
    *status = 0; *len = 0;
    return NULL;
}

static void session_path(const char *name, char *out, size_t n) { snprintf(out, n, "/v1/session/%s/%s", r_sid, name); }

static uint8_t *r_get(const char *name, size_t *len, int *status) {
    char p[256]; session_path(name, p, sizeof p);
    return http_fetch("GET", p, NULL, len, status);
}

/* a bundle file's size on the server, or -1 */
static int64_t r_size(const char *name) {
    char p[256]; session_path(name, p, sizeof p);
    for (int attempt = 0; attempt < 5; attempt++) {
        if (attempt) sleep(attempt);
        conn_t *c = calloc(1, sizeof *c); int64_t cl = -1;
        int st = http_open(c, "HEAD", p, NULL, -1, &cl);
        c_close(c); free(c);
        if (st == 200) return cl;
        if (st) return -1;
    }
    return -1;
}

/* the stream connection: frames are read in order from one ranged GET per segment; a frame that does not arrive
 * whole is read again from its own first byte on a new connection, so nothing partial reaches the agent */
static conn_t sc = { .fd = -1 };
static int sc_seg = -1; static uint64_t sc_pos;
static uint64_t r_resumes;

static void r_read_frame(const frame_t *f, uint8_t *dst, size_t n) {
    for (int attempt = 0;; attempt++) {
        int ok = 0;
        if (sc.fd < 0 || sc_seg != f->seg || sc_pos != f->spos) {
            c_close(&sc);
            char name[32], p[256]; snprintf(name, sizeof name, "stream.%03u", f->seg); session_path(name, p, sizeof p);
            int64_t cl; int st = http_open(&sc, "GET", p, NULL, (int64_t)f->spos, &cl);
            if (st == 403 || st == 404 || st == 416) fail("the server refuses %s (HTTP %d)", name, st);
            if (st == 206 || (st == 200 && !f->spos)) { sc_seg = f->seg; sc_pos = f->spos; ok = 1; }
            else c_close(&sc);
        } else ok = 1;
        if (ok && !c_read(&sc, dst, n)) { sc_pos += n; return; }
        c_close(&sc);
        if (attempt >= NET_RETRIES) fail("network: the server is not reachable any more (frame at disk offset %llu)", f->off);
        r_resumes++;
        printf("INFO network: connection lost at stream.%03u byte %llu (disk offset %llu); resuming at that frame "
               "(attempt %d of %d)\n", f->seg, (unsigned long long)f->spos, (unsigned long long)f->off, attempt + 1, NET_RETRIES);
        fflush(stdout);
        sleep(attempt < 4 ? 1 + attempt : 5);
    }
}

static void r_done(int ok, const char *why) {
    char p[256], body[1200]; snprintf(p, sizeof p, "/v1/session/%s/done", r_sid);
    if (ok) snprintf(body, sizeof body, "ok=1\nseconds=%.0f\nresumes=%llu\n", now() - t_start, (unsigned long long)r_resumes);
    else snprintf(body, sizeof body, "ok=0\nerror=%.1000s\n", why);
    for (char *q = body; *q; q++) if (*q == '\r') *q = ' ';
    size_t n; int st; free(http_fetch("POST", p, body, &n, &st));
}

static void this_model(char *out, size_t n) {
    size_t l = n; out[0] = 0;
    if (sysctlbyname("hw.model", out, &l, NULL, 0)) snprintf(out, n, "?");
}

/* the six-digit code (src/installer/netboot/README.md, "The handshake") */
static void sas(char out[8]) {
    uint8_t m[sizeof CODE_LABEL + 96], d[32];
    memcpy(m, CODE_LABEL, sizeof CODE_LABEL);                        /* with its NUL */
    memcpy(m + sizeof CODE_LABEL, r_digest, 32); memcpy(m + sizeof CODE_LABEL + 32, r_nt, 32);
    memcpy(m + sizeof CODE_LABEL + 64, r_ns, 32);
    CC_SHA256(m, (CC_LONG)sizeof m, d);
    uint64_t v = 0; for (int i = 0; i < 8; i++) v = v << 8 | d[i];
    unsigned c = (unsigned)(v % 1000000);
    snprintf(out, 8, "%03u %03u", c / 1000, c % 1000);
}

/* request -> commitment; our number -> the server's number, checked against its commitment; then the code. Waits
 * until the build Mac's user confirms (or refuses) the request. */
static void r_handshake(const char *model, int timeout) {
    printf("STEP handshake\n"); fflush(stdout);
    char body[512];
    snprintf(body, sizeof body, "model=%s\nimage=%s\n", model, r_id);
    size_t n; int st;
    uint8_t *b = http_fetch("POST", "/v1/request", body, &n, &st);
    if (!b) fail("network: no answer from the server at %s:%s", r_host, r_port);
    parse_kv(b, n); free(b);
    if (st != 200) fail("the server refuses the request: %s", kv("error") ?: "?");
    uint8_t commit[32];
    if (!kv("session") || strlen(kv("session")) >= sizeof r_sid || unhex(kv("digest"), r_digest, 32) || unhex(kv("commit"), commit, 32))
        fail("the server's answer is not a handshake");
    snprintf(r_sid, sizeof r_sid, "%s", kv("session"));
    arc4random_buf(r_nt, sizeof r_nt);
    char nth[65]; hex(r_nt, 32, nth);
    snprintf(body, sizeof body, "session=%s\nnonce=%s\n", r_sid, nth);
    b = http_fetch("POST", "/v1/nonce", body, &n, &st);
    if (!b) fail("network: no answer from the server at %s:%s", r_host, r_port);
    parse_kv(b, n); free(b);
    if (st != 200 || unhex(kv("reveal"), r_ns, 32)) fail("the server refuses the handshake: %s", kv("error") ?: "?");
    uint8_t m[sizeof COMMIT_LABEL + 32], h[32];
    memcpy(m, COMMIT_LABEL, sizeof COMMIT_LABEL); memcpy(m + sizeof COMMIT_LABEL, r_ns, 32);
    CC_SHA256(m, (CC_LONG)sizeof m, h);
    if (memcmp(h, commit, 32)) fail("the server's number does not match what it committed to: refusing this server");
    sas(r_code);
    printf("CODE %s\n", r_code);
    printf("INFO the build Mac shows a request from this Mac; confirm it there only if it shows the code %s\n", r_code);
    printf("STEP confirm\n"); fflush(stdout);
    double t0 = now();
    char p[256]; snprintf(p, sizeof p, "/v1/session/%s?wait=20", r_sid);
    for (;;) {
        b = http_fetch("GET", p, NULL, &n, &st);
        if (b) { parse_kv(b, n); free(b); }
        const char *s = b && st == 200 ? kv("state") : NULL;
        if (s && !strcmp(s, "confirmed")) break;
        if (s && strcmp(s, "waiting")) fail("the build Mac %s the request", !strcmp(s, "refused") ? "refused" : s);
        if (b && st != 200) fail("the server forgot the request (HTTP %d)", st);
        if (now() - t0 > timeout) fail("the request was not confirmed on the build Mac within %d s", timeout);
        if (!b) sleep(2);
    }
    printf("INFO confirmed on the build Mac (code %s)\n", r_code); fflush(stdout);
}

/* ---- finding servers: HAOFIND1 MODEL NONCE to every IPv4 interface's broadcast addresses (and each DHCP server
 * and --to address), HAOHERE1 NONCE URL NAME back */
#define MAXSRV 16
static char srv_url[MAXSRV][256], srv_name[MAXSRV][128], srv_from[MAXSRV][64];
static int srv_dhcp[MAXSRV];                  /* the answer came from this Mac's DHCP server (the server on a cable) */

static int find_servers(const char *model, int port, double wait, char **to, int nto) {
    int socks[64], ns = 0, nsrv = 0;
    uint8_t nb[16]; char nonce[33]; arc4random_buf(nb, sizeof nb); hex(nb, 16, nonce);
    char msg[256]; int ml = snprintf(msg, sizeof msg, "HAOFIND1 %s %s", model, nonce);
    struct sockaddr_in dst[128]; int dsock[128], nd = 0;
    struct in_addr dhcp[64]; int ndhcp = 0;
    int one = 1;
    int uni = socket(AF_INET, SOCK_DGRAM, 0);         /* unicast: --to addresses and DHCP servers */
    setsockopt(uni, SOL_SOCKET, SO_BROADCAST, &one, sizeof one);
    socks[ns++] = uni;
    #define ADD(sock, addr) do { if (nd < 128) { memset(&dst[nd], 0, sizeof dst[nd]); dst[nd].sin_family = AF_INET; \
        dst[nd].sin_len = sizeof dst[nd]; dst[nd].sin_port = htons(port); dst[nd].sin_addr = (addr); dsock[nd++] = (sock); } } while (0)
    for (int i = 0; i < nto; i++) { struct in_addr a; if (inet_aton(to[i], &a)) ADD(uni, a); }
    if (!nto) {
        struct ifaddrs *ifs, *x;
        if (!getifaddrs(&ifs)) {
            for (x = ifs; x; x = x->ifa_next) {
                if (!x->ifa_addr || x->ifa_addr->sa_family != AF_INET || !(x->ifa_flags & IFF_UP) || (x->ifa_flags & IFF_LOOPBACK)) continue;
                if (ns >= 64) break;
                int s = socket(AF_INET, SOCK_DGRAM, 0);   /* one per interface: macOS sends a limited broadcast only
                                                          * from a socket bound to an interface */
                unsigned idx = if_nametoindex(x->ifa_name);
                setsockopt(s, SOL_SOCKET, SO_BROADCAST, &one, sizeof one);
                if (idx) setsockopt(s, IPPROTO_IP, IP_BOUND_IF, &idx, sizeof idx);
                socks[ns++] = s;
                struct in_addr all = { htonl(INADDR_BROADCAST) };
                ADD(s, all);
                if ((x->ifa_flags & IFF_BROADCAST) && x->ifa_broadaddr) ADD(s, ((struct sockaddr_in *)x->ifa_broadaddr)->sin_addr);
                char cmd[128], l[64] = ""; struct in_addr sid;           /* the DHCP server: the NetBoot server on a cable */
                snprintf(cmd, sizeof cmd, "/usr/sbin/ipconfig getoption %.32s server_identifier 2>/dev/null", x->ifa_name);
                FILE *p = popen(cmd, "r");
                if (p) { if (fgets(l, sizeof l, p)) l[strcspn(l, "\n")] = 0; pclose(p); }
                if (l[0] && inet_aton(l, &sid)) { ADD(uni, sid); if (ndhcp < 64) dhcp[ndhcp++] = sid; }
            }
            freeifaddrs(ifs);
        }
    }
    double t0 = now(), next = 0;
    while (now() - t0 < wait) {
        if (now() >= next) {                           /* again every 0.5 s: UDP may be lost */
            for (int k = 0; k < nd; k++) sendto(dsock[k], msg, ml, 0, (struct sockaddr *)&dst[k], sizeof dst[k]);
            next = now() + 0.5;
        }
        struct pollfd pf[64];
        for (int k = 0; k < ns; k++) pf[k] = (struct pollfd){ socks[k], POLLIN, 0 };
        if (poll(pf, ns, 100) <= 0) continue;
        for (int k = 0; k < ns; k++) {
            if (!(pf[k].revents & POLLIN)) continue;
            char r[512]; struct sockaddr_in from; socklen_t fl = sizeof from;
            ssize_t n = recvfrom(socks[k], r, sizeof r - 1, 0, (struct sockaddr *)&from, &fl);
            if (n <= 0) continue;
            r[n] = 0; r[strcspn(r, "\r\n")] = 0;
            char tag[16], rn[40], url[256]; int off = 0;
            if (sscanf(r, "%15s %39s %255s %n", tag, rn, url, &off) < 3 || strcmp(tag, "HAOHERE1") || strcmp(rn, nonce)) continue;
            if (strncmp(url, "http://", 7)) continue;
            int dup = 0; for (int j = 0; j < nsrv; j++) dup |= !strcmp(srv_url[j], url);
            if (dup || nsrv >= MAXSRV) continue;
            snprintf(srv_url[nsrv], sizeof srv_url[nsrv], "%s", url);
            snprintf(srv_name[nsrv], sizeof srv_name[nsrv], "%s", off ? r + off : "");
            for (char *q = srv_name[nsrv]; *q; q++) if (*q == '\t') *q = ' ';
            snprintf(srv_from[nsrv], sizeof srv_from[nsrv], "%s", inet_ntoa(from.sin_addr));
            srv_dhcp[nsrv] = 0;
            for (int j = 0; j < ndhcp; j++) srv_dhcp[nsrv] |= dhcp[j].s_addr == from.sin_addr.s_addr;
            nsrv++;
        }
    }
    for (int k = 0; k < ns; k++) close(socks[k]);
    return nsrv;
}

/* a server's bundles for MODEL as list-images lines (path = the URL install takes); the number printed */
static int list_server(const char *url, const char *model, const char *sname, int is_dhcp) {
    char path[512], mod[128];
    if (parse_url(url, path, sizeof path)) { fprintf(stderr, "%s: not an http:// URL\n", url); return 0; }
    urlenc(model, mod, sizeof mod);
    char p[256]; snprintf(p, sizeof p, "/v1/images?model=%s", mod);
    size_t n; int st; uint8_t *b = http_fetch("GET", p, NULL, &n, &st);
    if (!b || st != 200) { fprintf(stderr, "%s: no image list (HTTP %d)\n", url, st); free(b); return 0; }
    int count = 0;
    for (char *l = (char *)b, *e; *l; l = e) {
        e = l + strcspn(l, "\n"); if (*e) *e++ = 0;
        if (strncmp(l, "id=", 3)) continue;
        char id[128]; size_t il = strcspn(l + 3, "\t"); if (il >= sizeof id) continue;
        memcpy(id, l + 3, il); id[il] = 0;
        printf("http://%s:%s/v1/images/%s%s\tsource=network\tserver=%s%s\n", r_host, r_port, id, l + 3 + il,
               sname ? sname : r_host, is_dhcp ? "\tdhcp=1" : "");
        count++;
    }
    free(b);
    return count;
}

static void load_bundle(const char *dir) {
    if (remote) {                                  /* IMAGE must be the one the handshake code was computed from */
        snprintf(bundle, sizeof bundle, "%s", dir);
        size_t n; uint8_t *img = slurp("IMAGE", &n), d[32];
        if (!img) fail("cannot read IMAGE from the server");
        CC_SHA256(img, (CC_LONG)n, d);
        if (memcmp(d, r_digest, 32))
            fail("the server's IMAGE is not the one the code %s was computed from (changed on the server after the "
                 "handshake?): refusing it", r_code);
        parse_kv(img, n); free(img);
        if (!kv("format") || strcmp(kv("format"), "ssdstream1")) fail("%s: not an image bundle", bundle);
    } else {
        if (!realpath(dir, bundle)) fail("%s: %s", dir, strerror(errno));
        if (read_kv(bundle)) fail("%s: not an image bundle (no IMAGE with format=ssdstream1)", bundle);
    }
    img_size = strtoull(kv("size"), NULL, 10); cs = atoi(kv("chunk_size")); sector = atoi(kv("sector_size"));
    stream_total = strtoull(kv("stream_bytes"), NULL, 10);
    tail_index = kv("tail_index") ? strtoll(kv("tail_index"), NULL, 10) : -1;
    size_t n;
    uint8_t *idx = checked("index.bin", &n, 1);
    nfr = (uint32_t)(n / ENTRY);
    if (n % ENTRY || nfr != strtoul(kv("frames"), NULL, 10)) fail("index.bin does not match IMAGE frames=%s", kv("frames"));
    fr = calloc(nfr + 1, sizeof *fr);
    for (uint32_t i = 0; i < nfr; i++) {
        const uint8_t *e = idx + (size_t)i * ENTRY;
        fr[i].type = e[0]; fr[i].seg = e[2] | e[3] << 8; fr[i].spos = le64(e + 8); fr[i].off = le64(e + 16);
        fr[i].wlen = le32(e + 24); fr[i].clen = le32(e + 28); memcpy(fr[i].hash, e + 32, 20);
        if ((fr[i].type != 'D' && fr[i].type != 'Z') || fr[i].off % cs || fr[i].wlen > cs || fr[i].off + fr[i].wlen > img_size)
            fail("index entry %u is invalid", i);
    }
    free(idx);
    /* every segment present and long enough before anything is written (a missing one would stop mid-disk) */
    int nseg = kv("segments") ? atoi(kv("segments")) : 0;
    for (int s = 0; s < nseg; s++) {
        uint64_t need = 0;
        for (uint32_t i = 0; i < nfr; i++)
            if (fr[i].seg == s && fr[i].spos + (fr[i].type == 'D' ? 37 + fr[i].clen : 13) > need) need = fr[i].spos + (fr[i].type == 'D' ? 37 + fr[i].clen : 13);
        char p[PATH_MAX]; snprintf(p, sizeof p, "%s/stream.%03d", bundle, s);
        long long have;
        if (remote) {
            char name[32]; snprintf(name, sizeof name, "stream.%03d", s);
            if ((have = r_size(name)) < 0) fail("%s: not on the server (bundle incomplete)", name);
        } else {
            struct stat st;
            if (stat(p, &st)) fail("%s: %s (bundle incomplete)", p, strerror(errno));
            have = st.st_size;
        }
        if ((uint64_t)have < need) fail("%s is %lld bytes, the index needs %llu (bundle incomplete)", p, have, need);
    }
    for (uint32_t i = 0; i < nfr; i++) if (fr[i].seg >= nseg) fail("index entry %u names segment %u of %d", i, fr[i].seg, nseg);
    head = checked("head.bin", &n, 1);
    if (n != cs) fail("head.bin is %zu bytes, chunk size %u", n, cs);
    tailbuf = checked("tail.bin", &tail_len, 0);
    if ((tail_index >= 0) != (tailbuf != NULL)) fail("tail.bin and IMAGE tail_index disagree");
}

/* ------------------------------------------------------------------ GPT (port of ssdimg/gpt.py relocated) */
static uint32_t crc32(const uint8_t *b, size_t n) {
    uint32_t c = 0xFFFFFFFF;
    for (size_t i = 0; i < n; i++) { c ^= b[i]; for (int k = 0; k < 8; k++) c = c >> 1 ^ (0xEDB88320 & -(c & 1)); }
    return ~c;
}

typedef struct { uint64_t off; uint32_t len; uint8_t *data; } rwrite_t;
static rwrite_t rw[5];

static void gpt_relocate(uint64_t total_sectors) {
    const uint8_t *h = head + sector;
    if (memcmp(h, "EFI PART", 8)) fail("head.bin: no GPT signature at LBA 1");
    uint32_t hsz = le32(h + 12), crc = le32(h + 16);
    if (hsz < 92 || hsz > sector) fail("GPT header size %u", hsz);
    uint8_t hb[512]; memcpy(hb, h, hsz); memset(hb + 16, 0, 4);
    if (crc32(hb, hsz) != crc) fail("primary GPT header CRC mismatch");
    uint64_t entries_lba = le64(h + 72); uint32_t num = le32(h + 80), esz = le32(h + 84), ecrc = le32(h + 88);
    size_t elen = (size_t)num * esz, esec = (elen + sector - 1) / sector;
    if ((entries_lba + esec) * sector > cs) fail("GPT entries beyond chunk 0");
    const uint8_t *ent = head + entries_lba * sector;
    if (crc32(ent, elen) != ecrc) fail("GPT entry array CRC mismatch");
    uint64_t end = 0;
    for (uint32_t i = 0; i < num; i++) {
        const uint8_t *e = ent + (size_t)i * esz; int used = 0;
        for (int k = 0; k < 16; k++) used |= e[k];
        if (used && le64(e + 40) + 1 > end) end = le64(e + 40) + 1;
    }
    uint64_t last = total_sectors - 1, b_entries = last - esec, last_usable = b_entries - 1;
    if (end - 1 > last_usable) fail("partitions end at LBA %llu, the target allows up to %llu", end - 1, last_usable);
    uint8_t *entries = calloc(1, esec * sector); memcpy(entries, ent, elen);
    for (int k = 0; k < 2; k++) {
        uint8_t *x = calloc(1, sector); memcpy(x, h, hsz);
        put64(x + 24, k ? last : 1); put64(x + 32, k ? 1 : last); put64(x + 48, last_usable);
        put64(x + 72, k ? b_entries : entries_lba);
        memset(x + 16, 0, 4); put32(x + 16, crc32(x, hsz));
        rw[k ? 4 : 1] = (rwrite_t){ (k ? last : 1) * sector, sector, x };
    }
    uint8_t *mbr = malloc(sector); memcpy(mbr, head, sector);
    if (mbr[446 + 4] == 0xEE) put32(mbr + 446 + 12, total_sectors - 1 > 0xFFFFFFFFull ? 0xFFFFFFFF : (uint32_t)(total_sectors - 1));
    rw[0] = (rwrite_t){ 0, sector, mbr };
    rw[2] = (rwrite_t){ entries_lba * sector, (uint32_t)(esec * sector), entries };
    rw[3] = (rwrite_t){ b_entries * sector, (uint32_t)(esec * sector), entries };
}

/* ------------------------------------------------------------------ agent */
static void agent_start(const char *agent, const char *target) {
    int in[2], out[2];
    if (pipe(in) || pipe(out)) fail("pipe: %s", strerror(errno));
    agent_pid = fork();
    if (agent_pid < 0) fail("fork: %s", strerror(errno));
    if (!agent_pid) {
        dup2(in[0], 0); dup2(out[1], 1); close(in[1]); close(out[0]);
        execl(agent, agent, target, (char *)NULL);
        printf("ERR exec %s: %s\n", agent, strerror(errno)); _exit(127);
    }
    close(in[0]); close(out[1]);
    to_agent = fdopen(in[1], "w"); from_agent = fdopen(out[0], "r");
    static char wbuf[8 << 20]; setvbuf(to_agent, wbuf, _IOFBF, sizeof wbuf);
}

static void agent_line(char *buf, size_t n, const char *want) {
    fflush(to_agent);
    if (!fgets(buf, (int)n, from_agent)) {
        int st = 0; waitpid(agent_pid, &st, 0); agent_pid = 0;
        fail("agent exited (status %d)", WIFEXITED(st) ? WEXITSTATUS(st) : -1);
    }
    buf[strcspn(buf, "\n")] = 0;
    if (strncmp(buf, want, strlen(want))) fail("agent: %s", buf);
}

static void asend(const void *b, size_t n) {
    if (fwrite(b, 1, n, to_agent) != n) {
        char l[512] = "";
        if (fgets(l, sizeof l, from_agent)) { l[strcspn(l, "\n")] = 0; fail("agent: %s", l); }
        fail("agent connection lost");
    }
}

static void exact(void *b, size_t n) {
    fflush(to_agent);
    if (fread(b, 1, n, from_agent) != n) fail("agent exited during a read");
}

static void read_at(uint64_t off, uint8_t *dst, size_t n) {   /* 4096-aligned 'P' reads */
    uint64_t a = target_bsize > 4096 ? target_bsize : 4096, s = off / a * a, e = (off + n + a - 1) / a * a;
    if (e > target_size) e = target_size;
    uint8_t *buf = malloc(e - s);
    for (uint64_t p = s; p < e; ) {
        uint32_t l = e - p > MAXREAD ? MAXREAD : (uint32_t)(e - p);
        uint8_t h[13] = { 'P' }; put64(h + 1, p); put32(h + 9, l); asend(h, 13);
        exact(buf + (p - s), l); p += l;
    }
    memcpy(dst, buf + (off - s), n); free(buf);
}

/* ------------------------------------------------------------------ frames */
static FILE *segf; static int seg_open = -1; static uint64_t seg_pos;

/* one whole frame (header + data) from the folder or the server, checked against the index, then to the agent */
static void send_frame(uint32_t i) {
    frame_t *f = &fr[i];
    size_t hl = f->type == 'D' ? 37 : 13, n = hl + (f->type == 'D' ? f->clen : 0);
    static uint8_t *buf; static size_t cap;
    if (n > cap) { free(buf); cap = n; buf = malloc(cap); }
    if (remote) r_read_frame(f, buf, n);
    else {
        if (f->seg != seg_open) {
            if (segf) fclose(segf);
            char p[PATH_MAX]; snprintf(p, sizeof p, "%s/stream.%03u", bundle, f->seg);
            if (!(segf = fopen(p, "r"))) fail("%s: %s", p, strerror(errno));
            static char rbuf[4 << 20]; setvbuf(segf, rbuf, _IOFBF, sizeof rbuf);
            seg_open = f->seg; seg_pos = 0;
        }
        if (seg_pos != f->spos) { if (fseeko(segf, f->spos, SEEK_SET)) fail("seek stream.%03u", f->seg); seg_pos = f->spos; }
        if (fread(buf, 1, n, segf) != n) fail("stream.%03u: short read at %llu", f->seg, f->spos);
        seg_pos += n;
    }
    const uint8_t *h = buf;
    int ok = h[0] == f->type && le64(h + 1) == f->off && le32(h + 9) == f->wlen;
    if (f->type == 'D') ok = ok && !memcmp(h + 13, f->hash, 20) && le32(h + 33) == f->clen;
    if (!ok) fail("stream.%03u at %llu: frame header differs from the index (bundle damaged)", f->seg, f->spos);
    if (!discard) asend(buf, n);
}

static uint64_t frame_bytes(uint32_t i) { return fr[i].type == 'D' ? 37 + fr[i].clen : 13; }

static int overlaps_rw(uint64_t off, uint32_t len) {
    for (int k = 0; k < 5; k++) if (rw[k].off < off + len && off < rw[k].off + rw[k].len) return 1;
    return 0;
}

/* frames to check with 'Q': not chunk 0, not the partial tail, nothing the relocated GPT rewrote */
static int q_ok(uint32_t i) {
    return fr[i].off && (int64_t)(fr[i].off / cs) != tail_index && fr[i].wlen == cs && !overlaps_rw(fr[i].off, cs);
}

/* 'Q' over the listed frames, pipelined one batch ahead; returns the frames whose hash differs (count in *nbad) */
static uint32_t *query(uint32_t *list, uint32_t n, const char *phase, uint32_t *nbad) {
    uint32_t nb = (n + QBATCH - 1) / QBATCH, *bad = malloc((n + 1) * sizeof *bad), m = 0;
    uint8_t *body = malloc(5 + QBATCH * 32);
    for (uint32_t b = 0; b <= nb; b++) {
        if (b < nb) {                                     /* queue batch b, then answer batch b - 1 */
            uint32_t s = b * QBATCH, c = n - s < QBATCH ? n - s : QBATCH;
            body[0] = 'Q'; put32(body + 1, c);
            for (uint32_t k = 0; k < c; k++) {
                frame_t *f = &fr[list[s + k]];
                put64(body + 5 + 32 * k, f->off); put32(body + 13 + 32 * k, cs); memcpy(body + 17 + 32 * k, f->hash, 20);
            }
            asend(body, 5 + 32 * c);
        }
        if (b) {
            uint8_t b4[4]; exact(b4, 4);
            uint32_t mm = le32(b4), s = (b - 1) * QBATCH;
            for (uint32_t k = 0; k < mm; k++) { exact(b4, 4); bad[m++] = list[s + le32(b4)]; }
            printf("PROGRESS %s %llu %llu\n", phase, (unsigned long long)(b * (uint64_t)QBATCH > n ? n : b * (uint64_t)QBATCH) * cs,
                   (unsigned long long)n * cs);
            fflush(stdout);
        }
    }
    free(body);
    *nbad = m;
    return bad;
}

/* ------------------------------------------------------------------ disks (diskutil plists) */
static CFTypeRef plist_cmd(const char *cmd) {
    FILE *p = popen(cmd, "r");
    if (!p) return NULL;
    CFMutableDataRef d = CFDataCreateMutable(NULL, 0);
    uint8_t b[65536]; size_t r;
    while ((r = fread(b, 1, sizeof b, p)) > 0) CFDataAppendBytes(d, b, r);
    int st = pclose(p);
    CFTypeRef v = st ? NULL : CFPropertyListCreateWithData(NULL, d, kCFPropertyListImmutable, NULL, NULL);
    CFRelease(d);
    return v;
}
static int dbool(CFDictionaryRef d, const char *k) {
    CFStringRef s = CFStringCreateWithCString(NULL, k, kCFStringEncodingUTF8);
    CFTypeRef v = CFDictionaryGetValue(d, s); CFRelease(s);
    return v && CFGetTypeID(v) == CFBooleanGetTypeID() && CFBooleanGetValue(v);
}
static int dstr(CFDictionaryRef d, const char *k, char *out, size_t n) {
    CFStringRef s = CFStringCreateWithCString(NULL, k, kCFStringEncodingUTF8);
    CFTypeRef v = CFDictionaryGetValue(d, s); CFRelease(s);
    out[0] = 0;
    return v && CFGetTypeID(v) == CFStringGetTypeID() && CFStringGetCString(v, out, n, kCFStringEncodingUTF8);
}
static uint64_t dnum(CFDictionaryRef d, const char *k) {
    CFStringRef s = CFStringCreateWithCString(NULL, k, kCFStringEncodingUTF8);
    CFTypeRef v = CFDictionaryGetValue(d, s); CFRelease(s);
    long long x = 0;
    if (v && CFGetTypeID(v) == CFNumberGetTypeID()) CFNumberGetValue(v, kCFNumberLongLongType, &x);
    return (uint64_t)x;
}

static int valid_disk_name(const char *n) {
    if (strncmp(n, "disk", 4) || !n[4]) return 0;
    for (const char *p = n + 4; *p; p++) if (*p < '0' || *p > '9') return 0;
    return 1;
}

/* names of the APFS containers whose physical store is a partition of disk (synthesized diskN) */
static int containers_of(const char *disk, char out[][32], int max) {
    int n = 0;
    CFDictionaryRef l = plist_cmd("/usr/sbin/diskutil apfs list -plist");
    CFArrayRef cs_ = l ? CFDictionaryGetValue(l, CFSTR("Containers")) : NULL;
    for (CFIndex i = 0; cs_ && i < CFArrayGetCount(cs_) && n < max; i++) {
        CFDictionaryRef c = CFArrayGetValueAtIndex(cs_, i);
        CFArrayRef ps = CFDictionaryGetValue(c, CFSTR("PhysicalStores"));
        for (CFIndex k = 0; ps && k < CFArrayGetCount(ps); k++) {
            char id[64]; dstr(CFArrayGetValueAtIndex(ps, k), "DeviceIdentifier", id, sizeof id);
            size_t dl = strlen(disk);
            if (!strncmp(id, disk, dl) && id[dl] == 's') { dstr(c, "ContainerReference", out[n++], 32); break; }
        }
    }
    if (l) CFRelease(l);
    return n;
}

/* 0 = eligible; else why not. desc gets "size<TAB>model<TAB>volume names". external: tools/hao disks.py's
 * "external" policy (any physical whole disk but an internal fixed one), else its "internal" policy. */
static int external_target;
static const char *disk_check(const char *disk, char *desc, size_t dn) {
    if (!valid_disk_name(disk)) return "not a whole disk name (diskN)";
    char cmd[128]; snprintf(cmd, sizeof cmd, "/usr/sbin/diskutil info -plist %s", disk);
    CFDictionaryRef i = plist_cmd(cmd);
    if (!i) return "diskutil info failed";
    char model[128], vp[32], bus[64];
    dstr(i, "MediaName", model, sizeof model); dstr(i, "VirtualOrPhysical", vp, sizeof vp); dstr(i, "BusProtocol", bus, sizeof bus);
    uint64_t size = dnum(i, "TotalSize") ? dnum(i, "TotalSize") : dnum(i, "Size");
    const char *why = NULL;
    int removable = dbool(i, "Removable") || dbool(i, "RemovableMedia") || dbool(i, "Ejectable");
    if (!dbool(i, "WholeDisk")) why = "not a whole disk";
    else if (!strcmp(vp, "Virtual")) why = "virtual (disk image / RAM disk)";
    else if (external_target) { if (dbool(i, "Internal") && !removable) why = "internal: --external writes only to an external disk"; }
    else if (!dbool(i, "Internal")) why = "not internal";
    else if (removable) why = "removable";
    else if (!strcmp(bus, "USB")) why = "USB";
    CFRelease(i);
    /* volume names, for the user: what is on it now */
    char names[512] = "", ctr[8][32];
    int nc = containers_of(disk, ctr, 8);
    CFDictionaryRef l = plist_cmd("/usr/sbin/diskutil apfs list -plist");
    CFArrayRef cl = l ? CFDictionaryGetValue(l, CFSTR("Containers")) : NULL;
    for (CFIndex k = 0; cl && k < CFArrayGetCount(cl); k++) {
        CFDictionaryRef c = CFArrayGetValueAtIndex(cl, k); char ref[32]; dstr(c, "ContainerReference", ref, sizeof ref);
        int mine = 0; for (int j = 0; j < nc; j++) mine |= !strcmp(ref, ctr[j]);
        CFArrayRef vols = mine ? CFDictionaryGetValue(c, CFSTR("Volumes")) : NULL;
        for (CFIndex v = 0; vols && v < CFArrayGetCount(vols); v++) {
            CFDictionaryRef vd = CFArrayGetValueAtIndex(vols, v); char nm[128];
            CFArrayRef roles = CFDictionaryGetValue(vd, CFSTR("Roles"));
            int show = !roles || !CFArrayGetCount(roles) || CFArrayContainsValue(roles, CFRangeMake(0, CFArrayGetCount(roles)), CFSTR("System"));
            if (show && dstr(vd, "Name", nm, sizeof nm) && strlen(names) + strlen(nm) + 3 < sizeof names) {
                if (names[0]) strcat(names, ", ");
                strcat(names, nm);
            }
        }
    }
    if (l) CFRelease(l);
    struct statfs *m; int nm = getmntinfo(&m, MNT_NOWAIT);
    for (int k = 0; k < nm; k++) {
        /* never the disk the running system booted from (recoveryOS runs from a RAM disk, so in recovery this
         * only ever excludes something unexpected; on a normal Mac it excludes its own disk) */
        if (!strcmp(m[k].f_mntonname, "/") && !strncmp(m[k].f_mntfromname, "/dev/", 5)) {
            const char *f = m[k].f_mntfromname + 5;
            for (int j = -1; j < nc; j++) {
                const char *nmj = j < 0 ? disk : ctr[j]; size_t l = strlen(nmj);
                if (!strncmp(f, nmj, l) && (f[l] == 's' || !f[l])) why = "holds the running system";
            }
        }
    }
    snprintf(desc, dn, "%llu\t%s\t%s", (unsigned long long)size, model, names[0] ? names : "-");
    return why;
}

static int cmd_list_disks(void) {
    CFDictionaryRef l = plist_cmd("/usr/sbin/diskutil list -plist internal physical");
    CFArrayRef w = l ? CFDictionaryGetValue(l, CFSTR("WholeDisks")) : NULL;
    int n = 0;
    for (CFIndex i = 0; w && i < CFArrayGetCount(w); i++) {
        char d[32], desc[768]; CFStringGetCString(CFArrayGetValueAtIndex(w, i), d, sizeof d, kCFStringEncodingUTF8);
        const char *why = disk_check(d, desc, sizeof desc);
        if (why) fprintf(stderr, "skip %s: %s\n", d, why);
        else { printf("/dev/%s\t%s\n", d, desc); n++; }
    }
    if (l) CFRelease(l);
    return n ? 0 : 1;
}

static void print_image(const char *dir, const char *tail) {
    char real[PATH_MAX];
    if (!realpath(dir, real) || read_kv(real)) return;
    printf("%s", real);
    const char *keys[] = { "name", "model", "macos_version", "macos_build", "size", "data_bytes", "stream_bytes", "created", "commit" };
    for (size_t k = 0; k < sizeof keys / sizeof *keys; k++) printf("\t%s=%s", keys[k], kv(keys[k]) ? kv(keys[k]) : "");
    printf("%s\n", tail);
}

/* the options find-servers and list-images share: --model --find-port --wait --to --server --find --all */
typedef struct { char model[128]; int port; double wait; char *to[16]; int nto; const char *server; int find, all; } netopts_t;

static int net_option(netopts_t *o, int argc, char **argv, int *i) {
    const char *a = argv[*i], *v = *i + 1 < argc ? argv[*i + 1] : NULL;
    if (!strcmp(a, "--find")) { o->find = 1; return 1; }
    if (!strcmp(a, "--all")) { o->all = 1; return 1; }
    if (!v) return 0;
    if (!strcmp(a, "--model")) snprintf(o->model, sizeof o->model, "%s", v);
    else if (!strcmp(a, "--find-port")) o->port = atoi(v);
    else if (!strcmp(a, "--wait")) o->wait = atof(v);
    else if (!strcmp(a, "--to") && o->nto < 16) o->to[o->nto++] = (char *)v;
    else if (!strcmp(a, "--server")) o->server = v;
    else return 0;
    ++*i;
    return 1;
}

static void volume_images(const char *tail) {
    glob_t g;
    if (glob("/Volumes/*/*/IMAGE", 0, NULL, &g) == 0) {
        for (size_t i = 0; i < g.gl_pathc; i++) { char *s = strdup(g.gl_pathv[i]); *strrchr(s, '/') = 0; print_image(s, tail); free(s); }
        globfree(&g);
    }
}

static void net_defaults(netopts_t *o) {
    memset(o, 0, sizeof *o); o->port = 4012; o->wait = 3; this_model(o->model, sizeof o->model);
}

static int cmd_find_servers(int argc, char **argv) {
    netopts_t o; net_defaults(&o);
    for (int i = 0; i < argc; i++) if (!net_option(&o, argc, argv, &i)) { fprintf(stderr, "find-servers: unexpected %s\n", argv[i]); return 2; }
    int n = find_servers(o.model, o.port, o.wait, o.to, o.nto);
    for (int k = 0; k < n; k++) printf("SERVER\t%s\tname=%s\tfrom=%s\n", srv_url[k], srv_name[k], srv_from[k]);
    return n ? 0 : 1;
}

static int cmd_list_images(int argc, char **argv) {
    netopts_t o; net_defaults(&o);
    int nd = 0; char **dirs = calloc(argc + 1, sizeof *dirs);
    for (int i = 0; i < argc; i++) if (!net_option(&o, argc, argv, &i)) dirs[nd++] = argv[i];
    if (o.server) { list_server(o.server, o.model, NULL, 0); return 0; }
    if (o.all) {
        for (int i = 0; i < nd; i++) print_image(dirs[i], "\tsource=volume");
        if (!nd) volume_images("\tsource=volume");
        fflush(stdout);
    }
    if (o.find || o.all) {
        int n = find_servers(o.model, o.port, o.wait, o.to, o.nto);
        for (int k = 0; k < n; k++) list_server(srv_url[k], o.model, srv_name[k][0] ? srv_name[k] : srv_from[k], srv_dhcp[k]);
        return 0;
    }
    if (nd) { for (int i = 0; i < nd; i++) print_image(dirs[i], ""); return 0; }
    volume_images("");
    return 0;
}

/* unmount everything on disk (its partitions and the APFS containers they hold); fail if anything stays mounted */
static void unmount_disk(const char *disk) {
    char cmd[128]; snprintf(cmd, sizeof cmd, "/usr/sbin/diskutil unmountDisk %s >/dev/null 2>&1", disk);
    char ctr[8][32]; int nc = containers_of(disk, ctr, 8);
    for (int k = 0; k < nc; k++) {               /* the synthesized APFS disks first: unmountDisk of the store may not */
        char c2[128]; snprintf(c2, sizeof c2, "/usr/sbin/diskutil unmountDisk %s >/dev/null 2>&1", ctr[k]);
        if (valid_disk_name(ctr[k])) system(c2);
    }
    system(cmd);
    struct statfs *m; int nm = getmntinfo(&m, MNT_NOWAIT);
    for (int k = 0; k < nm; k++) {
        const char *f = m[k].f_mntfromname;
        if (strncmp(f, "/dev/", 5)) continue;
        f += 5;
        const char *names[9]; int nn = 0; names[nn++] = disk; for (int j = 0; j < nc; j++) names[nn++] = ctr[j];
        for (int j = 0; j < nn; j++) {
            size_t l = strlen(names[j]);
            if (!strncmp(f, names[j], l) && (f[l] == 's' || !f[l])) fail("%s is still mounted at %s", m[k].f_mntfromname, m[k].f_mntonname);
        }
    }
}

/* 1 when PATH lives on disk: on one of its partitions or on a volume of an APFS container it holds */
static int path_on_disk(const char *path, const char *disk) {
    struct statfs sf;
    if (statfs(path, &sf) || strncmp(sf.f_mntfromname, "/dev/", 5)) return 0;
    const char *f = sf.f_mntfromname + 5;
    char ctr[8][32]; int nc = containers_of(disk, ctr, 8);
    for (int j = -1; j < nc; j++) {
        const char *n = j < 0 ? disk : ctr[j]; size_t l = strlen(n);
        if (!strncmp(f, n, l) && (f[l] == 's' || !f[l])) return 1;
    }
    return 0;
}

/* the image's APFS container grown to the whole disk (the image is smaller than most disks; as ssdimg push does).
 * The new partition table shows once the agent has closed the disk: wait up to 30 s for it. Failing here leaves a
 * verified install that boots at the image's size, so it is reported, not fatal. */
static void grow(const char *disk) {
    char cmd[1024], l[256] = "";
    snprintf(cmd, sizeof cmd,
             "i=0; while [ $i -lt 30 ]; do p=$(/usr/sbin/diskutil list %s | /usr/bin/awk '/Apple_APFS/{print $NF; exit}');"
             " [ -n \"$p\" ] && break; sleep 1; i=$((i + 1)); done;"
             " [ -n \"$p\" ] && /usr/sbin/diskutil apfs resizeContainer \"$p\" 0 >/dev/null 2>&1 &&"
             " echo \"$p $(/usr/sbin/diskutil info \"$p\" | /usr/bin/awk -F': *' '/Disk Size/{print $2}')\"", disk);
    FILE *p = popen(cmd, "r");
    if (p && fgets(l, sizeof l, p)) l[strcspn(l, "\n")] = 0;
    if (p) pclose(p);
    if (l[0]) printf("INFO grow: APFS container %s\n", l);
    else printf("INFO grow FAILED: the disk keeps the image's size; diskutil apfs resizeContainer <APFS partition> 0\n");
    fflush(stdout);
}

static const char *find_agent(const char *argv0, const char *opt) {
    static char p[PATH_MAX];
    if (opt) return opt;
    char self[PATH_MAX];
    if (realpath(argv0, self)) {
        *strrchr(self, '/') = 0;
        const char *rel[] = { "ssdpush-agent", "bin/ssdpush-agent", "ssdpush-agent-macos-x86_64", "ssdpush-agent-macos" };
        for (size_t i = 0; i < sizeof rel / sizeof *rel; i++) {
            snprintf(p, sizeof p, "%s/%s", self, rel[i]);
#if defined(__x86_64__)
            if (strstr(rel[i], "macos") && !strstr(rel[i], "x86_64")) continue;
#else
            if (strstr(rel[i], "x86_64")) continue;
#endif
            if (access(p, X_OK) == 0) return p;
        }
    }
    if (access("/usr/local/ssdtools/bin/ssdpush-agent", X_OK) == 0) return "/usr/local/ssdtools/bin/ssdpush-agent";
    fail("no ssdpush-agent found (next to ssdinstall or in /usr/local/ssdtools/bin); use --agent");
    return NULL;
}

/* the erase confirmation: "ASK erase NAME" for the app, a prompt for a terminal; NAME back on stdin, else stop */
static void ask_erase(const char *name) {
    printf("ASK erase %s\n", name); fflush(stdout);
    fprintf(stderr, "ALL DATA ON %s WILL BE DESTROYED. Type %s to continue: ", name, name);
    char ans[PATH_MAX] = ""; if (!fgets(ans, sizeof ans, stdin)) ans[0] = 0;
    ans[strcspn(ans, "\n")] = 0;
    if (strcmp(ans, name)) fail("aborted");
}

static int cmd_install(int argc, char **argv, const char *argv0) {
    const char *dir = NULL, *target = NULL, *agent = NULL, *meta_out = NULL;
    int yes = 0, delta = 0, noverify = 0, file = 0, startup = 0, confirm_timeout = 900;
    char model[128]; this_model(model, sizeof model);
    for (int i = 0; i < argc; i++) {
        if (!strcmp(argv[i], "--yes")) yes = 1;
        else if (!strcmp(argv[i], "--model") && i + 1 < argc) snprintf(model, sizeof model, "%s", argv[++i]);
        else if (!strcmp(argv[i], "--confirm-timeout") && i + 1 < argc) confirm_timeout = atoi(argv[++i]);
        else if (!strcmp(argv[i], "--delta")) delta = 1;
        else if (!strcmp(argv[i], "--no-verify")) noverify = 1;
        else if (!strcmp(argv[i], "--file")) file = 1;
        else if (!strcmp(argv[i], "--startup")) startup = 1;
        else if (!strcmp(argv[i], "--external")) external_target = 1;
        else if (!strcmp(argv[i], "--meta-out") && i + 1 < argc) meta_out = argv[++i];
        else if (!strcmp(argv[i], "--agent") && i + 1 < argc) agent = argv[++i];
        else if (!dir) dir = argv[i];
        else if (!target) target = argv[i];
        else fail("unexpected argument %s", argv[i]);
    }
    if (!dir || !target) fail("usage: ssdinstall install BUNDLE TARGET [--yes] [--delta] [--no-verify] [--file] [--agent PATH] [--startup] [--model M] [--confirm-timeout S] [--external] [--meta-out DIR]");
    if (external_target && startup) fail("--startup makes an internal disk the startup default; not with --external");
    double t0 = t_start = now();
    if (!strncmp(dir, "http://", 7)) {
        char path[512];
        if (parse_url(dir, path, sizeof path) || strncmp(path, "/v1/images/", 11) || !path[11] || strlen(path + 11) >= sizeof r_id)
            fail("%s: not a server image (http://HOST:PORT/v1/images/ID, from list-images --find)", dir);
        snprintf(r_id, sizeof r_id, "%s", path + 11);
        remote = 1;
        r_handshake(model, confirm_timeout);
    }
    printf("STEP prepare\n"); fflush(stdout);
    load_bundle(dir);
    if (meta_out) {                       /* IMAGE and its checked FINISH.json, for the installer's finish */
        const char *names[] = { "IMAGE", "FINISH.json" };
        for (int k = 0; k < 2; k++) {
            size_t n = 0;
            uint8_t *b = k ? checked(names[k], &n, 0) : slurp(names[k], &n);
            if (!b) { if (k) continue; fail("cannot read IMAGE again"); }
            char p[PATH_MAX]; snprintf(p, sizeof p, "%s/%s", meta_out, names[k]);
            int fd = open(p, O_WRONLY | O_CREAT | O_TRUNC | O_NOFOLLOW, 0644);
            if (fd < 0 || write(fd, b, n) != (ssize_t)n || close(fd)) fail("--meta-out: cannot write %s: %s", p, strerror(errno));
            free(b);
        }
    }
    printf("INFO image %s (macOS %s %s, %s) %llu bytes, %u frames, %llu bytes to read\n", kv("name"), kv("macos_version") ?: "?",
           kv("macos_build") ?: "?", kv("model") ?: "?", (unsigned long long)img_size, nfr, (unsigned long long)stream_total);
    agent = find_agent(argv0, agent);
    char dev[PATH_MAX] = "", dname[32] = "";
    if (file) {
        struct stat st;
        if (stat(target, &st) || !S_ISREG(st.st_mode)) fail("--file: %s is not a regular file", target);
        snprintf(dev, sizeof dev, "%s", target);
        if (strlen(target) >= sizeof dev) fail("--file: path too long");
        if (!yes) ask_erase(target);
    } else {
        const char *d = !strncmp(target, "/dev/r", 6) ? target + 6 : !strncmp(target, "/dev/", 5) ? target + 5 : target;
        char desc[768]; const char *why = disk_check(d, desc, sizeof desc);
        if (why) fail("/dev/%s: %s; refusing", d, why);
        if (!remote && path_on_disk(bundle, d)) fail("the image is on /dev/%s, the disk it would erase; copy it to a USB disk", d);
        snprintf(dname, sizeof dname, "%.31s", d);
        printf("INFO target /dev/%s\t%s\n", d, desc);
        if (!yes) ask_erase(d);
        unmount_disk(d);
        snprintf(dev, sizeof dev, "/dev/r%s", d);
    }
    CFStringRef ps = IOPSGetProvidingPowerSourceType(NULL);
    printf("INFO power %s\n", ps && CFEqual(ps, CFSTR(kIOPMACPowerKey)) ? "ac" : "battery");
    IOPMAssertionID as1 = 0, as2 = 0;
    IOPMAssertionCreateWithName(kIOPMAssertionTypePreventUserIdleSystemSleep, kIOPMAssertionLevelOn, CFSTR("ssdinstall"), &as1);
    IOPMAssertionCreateWithName(kIOPMAssertionTypePreventSystemSleep, kIOPMAssertionLevelOn, CFSTR("ssdinstall"), &as2);
    signal(SIGPIPE, SIG_IGN);
    agent_start(agent, dev);
    uint8_t hdr[24]; memcpy(hdr, "SSDPUSH1", 8); put64(hdr + 8, img_size); put32(hdr + 16, cs); put32(hdr + 20, file ? 0 : 2);
    asend(hdr, 24);
    char line[512]; agent_line(line, sizeof line, "READY");
    char *p = strstr(line, "size="); target_size = p ? strtoull(p + 5, NULL, 10) : 0;
    p = strstr(line, "bsize="); target_bsize = p ? atoi(p + 6) : 0;
    printf("INFO agent %s\n", line);
    if (target_bsize != sector) fail("target sector size %u != image sector size %u", target_bsize, sector);
    gpt_relocate(target_size / sector);

    uint32_t *todo = malloc((nfr + 1) * sizeof *todo), ntodo = 0;
    if (delta) {
        printf("STEP delta\n"); fflush(stdout);
        uint32_t *q = malloc((nfr + 1) * sizeof *q), nq = 0, nbad;
        for (uint32_t i = 0; i < nfr; i++) if (q_ok(i)) q[nq++] = i;
        uint32_t *bad = query(q, nq, "delta", &nbad);
        char *send_it = calloc(nfr, 1);
        for (uint32_t k = 0; k < nbad; k++) send_it[bad[k]] = 1;
        for (uint32_t i = 0; i < nfr; i++) if (!q_ok(i)) send_it[i] = 1;
        for (uint32_t i = 0; i < nfr; i++) if (send_it[i]) todo[ntodo++] = i;
        printf("INFO delta: %u of %u frames differ\n", ntodo, nfr);
        free(q); free(bad); free(send_it);
    } else {
        for (uint32_t i = 0; i < nfr; i++) todo[ntodo++] = i;
    }
    uint64_t total = 0, done = 0;
    for (uint32_t k = 0; k < ntodo; k++) total += frame_bytes(todo[k]);
    printf("STEP write\n"); fflush(stdout);
    double tw = now(), last = 0;
    for (uint32_t k = 0; k < ntodo; k++) {
        send_frame(todo[k]);
        done += frame_bytes(todo[k]);
        if (now() - last > 0.5 || k + 1 == ntodo) {
            last = now();
            printf("PROGRESS write %llu %llu\n", (unsigned long long)done, (unsigned long long)total); fflush(stdout);
        }
    }
    printf("STEP gpt\n"); fflush(stdout);
    for (int k = 0; k < 5; k++) {
        uint8_t h[13] = { 'R' }; put64(h + 1, rw[k].off); put32(h + 9, rw[k].len);
        asend(h, 13); asend(rw[k].data, rw[k].len);
    }
    printf("STEP flush\n"); fflush(stdout);
    asend("F", 1);
    agent_line(line, sizeof line, "OK");
    double wsec = now() - tw;
    printf("INFO written %llu bytes of stream in %.1fs (%.0f MB/s); agent %s\n", (unsigned long long)total, wsec,
           total / 1e6 / (wsec > 0.001 ? wsec : 0.001), line + 3);

    if (!noverify) {
        printf("STEP verify\n"); fflush(stdout);
        uint32_t *q = malloc((nfr + 1) * sizeof *q), nq = 0, nbad, partial = 0;
        for (uint32_t k = 0; k < ntodo; k++) {
            uint32_t i = todo[k];
            if (q_ok(i)) q[nq++] = i;
            else if (fr[i].off && (int64_t)(fr[i].off / cs) != tail_index) partial++;
        }
        uint32_t *bad = query(q, nq, "verify", &nbad);
        if (nbad) fail("VERIFY FAILED: %u chunks differ from the image (first at offset %llu)", nbad, (unsigned long long)fr[bad[0]].off);
        /* chunk 0 = head.bin with the relocated GPT pieces that fall inside it */
        uint8_t *want = malloc(cs), *got = malloc(cs);
        memcpy(want, head, cs);
        for (int k = 0; k < 5; k++) if (rw[k].off < cs) memcpy(want + rw[k].off, rw[k].data, rw[k].off + rw[k].len <= cs ? rw[k].len : cs - rw[k].off);
        read_at(0, got, cs);
        if (memcmp(want, got, cs)) fail("VERIFY FAILED: chunk 0 (MBR + GPT) differs");
        if (tailbuf) {
            uint64_t toff = (uint64_t)tail_index * cs;
            uint8_t *tw2 = malloc(tail_len), *tg = malloc(tail_len);
            memcpy(tw2, tailbuf, tail_len);
            for (int k = 0; k < 5; k++)
                if (rw[k].off < toff + tail_len && toff < rw[k].off + rw[k].len) {
                    uint64_t s = rw[k].off > toff ? rw[k].off : toff, e = rw[k].off + rw[k].len < toff + tail_len ? rw[k].off + rw[k].len : toff + tail_len;
                    memcpy(tw2 + (s - toff), rw[k].data + (s - rw[k].off), e - s);
                }
            read_at(toff, tg, tail_len);
            if (memcmp(tw2, tg, tail_len)) fail("VERIFY FAILED: the image's last (partial) chunk differs");
            free(tw2); free(tg);
        }
        for (int k = 0; k < 5; k++) {
            if (rw[k].off < cs) continue;
            uint8_t *b = malloc(rw[k].len); read_at(rw[k].off, b, rw[k].len);
            if (memcmp(b, rw[k].data, rw[k].len)) fail("VERIFY FAILED: GPT piece at %llu differs", (unsigned long long)rw[k].off);
            free(b);
        }
        printf("INFO verify: %u chunks re-read and hash-checked, chunk 0 + %s5 GPT pieces compared%s\n", nq,
               tailbuf ? "tail + " : "", partial ? " (some chunks overlapping the relocated GPT: GPT bytes only)" : "");
        free(q); free(bad); free(want); free(got);
    }
    asend("X", 1); fflush(to_agent); fclose(to_agent);
    int st = 0; waitpid(agent_pid, &st, 0); agent_pid = 0;
    if (!WIFEXITED(st) || WEXITSTATUS(st)) fail("agent exited with status %d", WIFEXITED(st) ? WEXITSTATUS(st) : -1);
    if (!file) { printf("STEP grow\n"); fflush(stdout); grow(dname); }
    if (startup && !file) {
        printf("STEP startup\n"); fflush(stdout);
        char self[PATH_MAX], cmd[PATH_MAX + 64] = "";
        if (realpath(argv0, self)) {
            *strrchr(self, '/') = 0;
            const char *rel[] = { "startup-internal", "bin/startup-internal" };
            for (int i = 0; i < 2 && !cmd[0]; i++) {
                char s[PATH_MAX]; snprintf(s, sizeof s, "%s/%s", self, rel[i]);
                if (access(s, R_OK) == 0) snprintf(cmd, sizeof cmd, "/bin/sh '%s' %s", s, dname);
            }
        }
        if (!cmd[0]) fail("startup-internal not found next to ssdinstall");
        FILE *sp = popen(cmd, "r"); char l[512];
        while (sp && fgets(l, sizeof l, sp)) printf("INFO startup: %s", l);
        if (!sp || pclose(sp)) fail("startup-internal failed: the disk is installed and verified, but the firmware default was not set");
    }
    IOPMAssertionRelease(as1); IOPMAssertionRelease(as2);
    if (remote) r_done(1, NULL);
    struct rusage me, kids; getrusage(RUSAGE_SELF, &me); getrusage(RUSAGE_CHILDREN, &kids);
    #define SEC(t) ((t).tv_sec + (t).tv_usec / 1e6)
    printf("STEP done\nDONE seconds=%.0f frames=%u write_seconds=%.1f write_mbps=%.0f cpu=%.1f+%.1f agent_cpu=%.1f+%.1f%s%s\n",
           now() - t0, ntodo, wsec, total / 1e6 / (wsec > 0.001 ? wsec : 0.001), SEC(me.ru_utime), SEC(me.ru_stime),
           SEC(kids.ru_utime), SEC(kids.ru_stime), remote ? " source=network" : "", remote && r_resumes ? " resumed" : "");
    fflush(stdout);
    return 0;
}

/* the network alone: handshake, IMAGE and index checked, every frame read and its header checked; nothing written */
static int cmd_pull(int argc, char **argv) {
    const char *url = NULL; int confirm_timeout = 900;
    char model[128]; this_model(model, sizeof model);
    for (int i = 0; i < argc; i++) {
        if (!strcmp(argv[i], "--model") && i + 1 < argc) snprintf(model, sizeof model, "%s", argv[++i]);
        else if (!strcmp(argv[i], "--confirm-timeout") && i + 1 < argc) confirm_timeout = atoi(argv[++i]);
        else if (!url) url = argv[i];
        else fail("unexpected argument %s", argv[i]);
    }
    char path[512];
    if (!url || parse_url(url, path, sizeof path) || strncmp(path, "/v1/images/", 11) || !path[11] || strlen(path + 11) >= sizeof r_id)
        fail("usage: ssdinstall pull http://HOST:PORT/v1/images/ID [--model M]");
    snprintf(r_id, sizeof r_id, "%s", path + 11);
    remote = discard = 1; t_start = now();
    r_handshake(model, confirm_timeout);
    printf("STEP prepare\n"); fflush(stdout);
    load_bundle(url);
    uint64_t total = 0, done = 0;
    for (uint32_t i = 0; i < nfr; i++) total += frame_bytes(i);
    printf("STEP pull\n"); fflush(stdout);
    double tw = now(), last = 0;
    for (uint32_t i = 0; i < nfr; i++) {
        send_frame(i);
        done += frame_bytes(i);
        if (now() - last > 0.5 || i + 1 == nfr) { last = now(); printf("PROGRESS pull %llu %llu\n", done, total); fflush(stdout); }
    }
    double sec = now() - tw;
    struct rusage me; getrusage(RUSAGE_SELF, &me);
    char why[160]; snprintf(why, sizeof why, "pull only: %llu bytes read and checked in %.1f s, nothing written", total, sec);
    r_done(0, why);
    printf("DONE pull_seconds=%.1f pull_mbps=%.0f bytes=%llu frames=%u cpu=%.1f+%.1f%s\n", sec, total / 1e6 / (sec > 0.001 ? sec : 0.001),
           total, nfr, me.ru_utime.tv_sec + me.ru_utime.tv_usec / 1e6, me.ru_stime.tv_sec + me.ru_stime.tv_usec / 1e6,
           r_resumes ? " resumed" : "");
    return 0;
}

int main(int argc, char **argv) {
    setvbuf(stdout, NULL, _IOLBF, 0);
    if (argc >= 2 && !strcmp(argv[1], "list-disks")) return cmd_list_disks();
    if (argc >= 2 && !strcmp(argv[1], "list-images")) return cmd_list_images(argc - 2, argv + 2);
    if (argc >= 2 && !strcmp(argv[1], "find-servers")) return cmd_find_servers(argc - 2, argv + 2);
    if (argc >= 2 && !strcmp(argv[1], "pull")) return cmd_pull(argc - 2, argv + 2);
    if (argc >= 2 && !strcmp(argv[1], "install")) return cmd_install(argc - 2, argv + 2, argv[0]);
    fprintf(stderr, "usage: ssdinstall list-disks | list-images [DIR... | --find | --server URL] | find-servers | pull URL | install BUNDLE|URL TARGET [--yes] [--delta] [--no-verify] [--file] [--agent PATH] [--startup]\n");
    return 2;
}
