/* test_worker.c: the worker every change to the API is tried on. It makes FILES files of SIZE bytes each from SEED,
 * in four phases, and does nothing else. The same request always gives the same files.
 *
 * Request: out; files, size (whole numbers); seed (0); threads (1): how many threads write; wait (""): a phase at whose
 * start it waits until it is stopped; differs (""): it ends with the stop "input-differs" naming this file.
 */
#include "hao_worker.h"

#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

static char folder[1200];
static int64_t files, size, seed;
static const char *wait_at;
static atomic_long next;
static atomic_int failed; /* the errno of the first write that failed */
static char failed_path[1400];
static pthread_mutex_t failed_mu = PTHREAD_MUTEX_INITIALIZER;

static void name(char *to, size_t n, long i) { snprintf(to, n, "made/file-%04ld.bin", i); }

static void fail(const char *path, int error) {
    pthread_mutex_lock(&failed_mu);
    if (!atomic_load(&failed)) {
        snprintf(failed_path, sizeof failed_path, "%s", path);
        atomic_store(&failed, error);
    }
    pthread_mutex_unlock(&failed_mu);
}

/* Removes what was made: a stopped worker leaves nothing half done. */
static void clean(void) {
    char path[1400], rel[64];
    for (long i = 0; i < files; i++) {
        name(rel, sizeof rel, i);
        snprintf(path, sizeof path, "%s/%s", hao_out(), rel);
        unlink(path);
    }
    snprintf(path, sizeof path, "%s/list.txt", folder);
    unlink(path);
    rmdir(folder);
}

static int stopped(void) {
    clean();
    return hao_stop("stopped", NULL);
}

/* Begins the phase ID; true when the worker was stopped there, or is to wait there until it is. */
static bool begin(const char *id) {
    hao_phase(id);
    while (strcmp(wait_at, id) == 0 && !hao_stopping()) usleep(2000);
    return hao_stopping();
}

static void *writer(void *unused) {
    (void)unused;
    unsigned char chunk[65536];
    for (;;) {
        long i = atomic_fetch_add(&next, 1);
        if (i >= files || hao_stopping() || atomic_load(&failed)) return NULL;
        char rel[64], path[1400];
        name(rel, sizeof rel, i);
        snprintf(path, sizeof path, "%s/%s", hao_out(), rel);
        hao_item(rel);
        int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0644);
        if (fd < 0) {
            fail(path, errno);
            return NULL;
        }
        uint64_t x = (uint64_t)seed * 1000003u + (uint64_t)i + 0x9e3779b97f4a7c15ull;
        for (int64_t left = size; left > 0 && !hao_stopping();) {
            size_t n = left < (int64_t)sizeof chunk ? (size_t)left : sizeof chunk;
            for (size_t k = 0; k < n; k++) {
                x ^= x << 13;
                x ^= x >> 7;
                x ^= x << 17;
                chunk[k] = (unsigned char)x;
            }
            if (write(fd, chunk, n) != (ssize_t)n) {
                fail(path, errno ? errno : EIO);
                break;
            }
            hao_add((int64_t)n);
            left -= (int64_t)n;
        }
        close(fd);
    }
}

int main(void) {
    if (!hao_begin("test-worker", "1")) return HAO_EXIT_STOP;
    files = hao_req_int("files");
    size = hao_req_int("size");
    seed = hao_req_int_or("seed", 0);
    int64_t threads = hao_req_int_or("threads", 1);
    wait_at = hao_req_string_or("wait", "");
    const char *differs = hao_req_string_or("differs", "");
    if (!hao_req_check()) return HAO_EXIT_STOP;
    if (files < 0 || files > 10000) return hao_stop("bad-request", "field", "files", "problem", "out-of-range", NULL);
    if (size < 0 || size > (16 << 20)) return hao_stop("bad-request", "field", "size", "problem", "out-of-range", NULL);
    if (threads < 1 || threads > 16) return hao_stop("bad-request", "field", "threads", "problem", "out-of-range", NULL);

    hao_phase_t plan[] = {
        {"list", "files", HAO_UNKNOWN, 1},
        {"write", "bytes", files * size, 6},
        {"check", "files", files, 3},
        {"finish", NULL, HAO_UNKNOWN, 0.5},
    };
    hao_plan(plan, 4);
    hao_log(HAO_INFO, "%lld files of %lld bytes from seed %lld", (long long)files, (long long)size, (long long)seed);
    printf("test-worker: standard output goes to the log\n");
    fflush(stdout);

    if (begin("list")) return stopped();
    hao_total(files);
    for (long i = 0; i < files; i++) {
        char rel[64];
        name(rel, sizeof rel, i);
        hao_item(rel);
        hao_add(1);
    }
    if (*differs) return hao_stop("input-differs", "file", differs, NULL);

    snprintf(folder, sizeof folder, "%s/made", hao_out());
    if (mkdir(folder, 0755) != 0 && errno != EEXIST) return hao_stop_io(folder, errno);
    if (begin("write")) return stopped();
    pthread_t ids[16];
    for (int64_t t = 0; t < threads; t++) pthread_create(&ids[t], NULL, writer, NULL);
    for (int64_t t = 0; t < threads; t++) pthread_join(ids[t], NULL);
    if (atomic_load(&failed)) {
        int error = atomic_load(&failed);
        clean();
        return hao_stop_io(failed_path, error);
    }
    if (hao_stopping()) return stopped();

    if (begin("check")) return stopped();
    for (long i = 0; i < files; i++) {
        char rel[64];
        name(rel, sizeof rel, i);
        hao_item(rel);
        if (hao_stopping()) return stopped();
        if (!hao_file(rel)) {
            int error = errno;
            clean();
            return hao_stop("fault", "what", strerror(error), NULL);
        }
        hao_add(1);
    }

    if (begin("finish")) return stopped();
    char path[1400];
    snprintf(path, sizeof path, "%s/list.txt", folder);
    FILE *list = fopen(path, "w");
    if (!list) return hao_stop_io(path, errno);
    for (long i = 0; i < files; i++) fprintf(list, "file-%04ld.bin\n", i);
    if (fclose(list) != 0) return hao_stop_io(path, errno);
    if (!hao_file("made/list.txt")) return hao_stop("fault", "what", strerror(errno), NULL);
    hao_count("files", files);
    hao_count("bytes", files * size);
    return hao_done();
}
