/* aot-worker: external worker helper (Standard C) that invokes the System's
 * x86_64 AOT cache generator (usr/libexec/hao --aot) under the hao_worker
 * protocol (cryptex/rebuild/worker/README.md).
 *
 * Request fields:
 *   out      (string, required, handled by hao_worker)
 *   tool     (string, required): path to staged hao generator executable
 *   lib_dir  (string, required): directory containing libhao*.dylib (DYLD_LIBRARY_PATH)
 *   cpu      (string, optional, default "baseline"): CPU profile for --cpu=<cpu>
 *   programs (array of strings, required): absolute paths to guest binaries
 *   uuids    (array of strings, required): matching hex UUIDs (<uuid>.aot output names)
 *   threads  (int, optional, default 1, clamped 1..16)
 */
#include "hao_worker.h"

#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <signal.h>
#include <spawn.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <unistd.h>

static bool is_plain_uuid(const char *s) {
    if (!s || !s[0] || strlen(s) > 128) return false;
    if (strcmp(s, ".") == 0 || strcmp(s, "..") == 0) return false;
    for (const char *p = s; *p; p++) {
        if (*p == '/' || *p == '\\') return false;
    }
    return true;
}

static const char *base_name(const char *p) {
    const char *slash = strrchr(p, '/');
    return slash ? slash + 1 : p;
}

typedef struct {
    const char *tool;
    const char *lib_dir;
    const char *cpu;
    const char *const *programs;
    const char *const *uuids;
    size_t count;

    atomic_size_t next;
    atomic_int stop_kind; /* 0=none, 1=stopped, 2=generator-failed, 3=io-error */
    int io_errno;
    char fail_item[512];
    pthread_mutex_t mu;
} ctx_t;

static void record_failure(ctx_t *c, int kind, int err, const char *item) {
    pthread_mutex_lock(&c->mu);
    if (atomic_load(&c->stop_kind) == 0) {
        c->io_errno = err;
        if (item) {
            snprintf(c->fail_item, sizeof c->fail_item, "%s", item);
        } else {
            c->fail_item[0] = '\0';
        }
        atomic_store(&c->stop_kind, kind);
    }
    pthread_mutex_unlock(&c->mu);
}

static void clean_outputs(const char *const *uuids, size_t count) {
    char path[1400];
    for (size_t i = 0; i < count; i++) {
        snprintf(path, sizeof path, "%s/%s.aot", hao_out(), uuids[i]);
        unlink(path);
    }
}

static int run_one(ctx_t *c, const char *prog) {
    char cpu_arg[160];
    snprintf(cpu_arg, sizeof cpu_arg, "--cpu=%s", c->cpu);

    char dyld_env[1400];
    snprintf(dyld_env, sizeof dyld_env, "DYLD_LIBRARY_PATH=%s", c->lib_dir);

    char tmp_env[1400];
    snprintf(tmp_env, sizeof tmp_env, "TMPDIR=%s", hao_out());

    char *argv[] = {
        (char *)c->tool,
        "--aot",
        "--cache",
        (char *)hao_out(),
        cpu_arg,
        "--",
        (char *)prog,
        NULL,
    };
    char *envp[] = {
        "PATH=/usr/bin:/bin:/usr/sbin:/sbin",
        "LC_ALL=C",
        dyld_env,
        tmp_env,
        NULL,
    };

    posix_spawn_file_actions_t actions;
    if (posix_spawn_file_actions_init(&actions) != 0) return -1;
    posix_spawn_file_actions_addopen(&actions, STDIN_FILENO, "/dev/null", O_RDONLY, 0);
    posix_spawn_file_actions_adddup2(&actions, STDOUT_FILENO, STDOUT_FILENO);
    posix_spawn_file_actions_adddup2(&actions, STDERR_FILENO, STDERR_FILENO);

    posix_spawnattr_t attr;
    if (posix_spawnattr_init(&attr) != 0) {
        posix_spawn_file_actions_destroy(&actions);
        return -1;
    }
    /* Isolate child in its own process group and close fd 3 (protocol pipe) by default. */
    posix_spawnattr_setflags(&attr, POSIX_SPAWN_SETPGROUP | POSIX_SPAWN_CLOEXEC_DEFAULT);
    posix_spawnattr_setpgroup(&attr, 0);

    pid_t pid = 0;
    int rc = posix_spawn(&pid, c->tool, &actions, &attr, argv, envp);
    posix_spawnattr_destroy(&attr);
    posix_spawn_file_actions_destroy(&actions);
    if (rc != 0) {
        errno = rc;
        return -2;
    }

    int status = 0;
    bool killed = false;
    int kill_ticks = 0;
    for (;;) {
        pid_t r = waitpid(pid, &status, WNOHANG);
        if (r == pid) break;
        if (r < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (hao_stopping() || atomic_load(&c->stop_kind) != 0) {
            if (!killed) {
                kill(-pid, SIGTERM);
                killed = true;
            } else if (++kill_ticks >= 40) {
                kill(-pid, SIGKILL);
            }
        }
        usleep(5000);
    }
    if (hao_stopping()) return 1;
    if (WIFEXITED(status) && WEXITSTATUS(status) == 0) return 0;
    return -1;
}

static void *worker_thread(void *arg) {
    ctx_t *c = (ctx_t *)arg;
    for (;;) {
        if (hao_stopping() || atomic_load(&c->stop_kind) != 0) return NULL;
        size_t i = atomic_fetch_add(&c->next, 1);
        if (i >= c->count) return NULL;

        hao_item(base_name(c->programs[i]));
        int r = run_one(c, c->programs[i]);
        if (r == 1 || hao_stopping()) {
            record_failure(c, 1, 0, NULL);
            return NULL;
        }
        if (r != 0) {
            record_failure(c, 2, errno, c->programs[i]);
            return NULL;
        }
        hao_add(1);
    }
}

int main(void) {
    if (!hao_begin("aot-worker", "1")) return HAO_EXIT_STOP;

    const char *tool = hao_req_string("tool");
    const char *lib_dir = hao_req_string("lib_dir");
    const char *cpu = hao_req_string_or("cpu", "baseline");
    const char *const *programs = NULL;
    size_t n_programs = hao_req_strings("programs", &programs);
    const char *const *uuids = NULL;
    size_t n_uuids = hao_req_strings("uuids", &uuids);
    int64_t threads = hao_req_int_or("threads", 1);
    if (!hao_req_check()) return HAO_EXIT_STOP;

    if (!tool[0]) return hao_stop("bad-request", "field", "tool", "problem", "must not be empty", NULL);
    if (!lib_dir[0]) return hao_stop("bad-request", "field", "lib_dir", "problem", "must not be empty", NULL);
    if (!cpu[0]) return hao_stop("bad-request", "field", "cpu", "problem", "must not be empty", NULL);
    if (n_programs == 0) return hao_stop("bad-request", "field", "programs", "problem", "must not be empty", NULL);
    if (n_uuids != n_programs) {
        return hao_stop("bad-request", "field", "uuids", "problem", "length must match programs", NULL);
    }
    for (size_t i = 0; i < n_uuids; i++) {
        if (!is_plain_uuid(uuids[i])) {
            return hao_stop("bad-request", "field", "uuids", "problem", "invalid uuid name", NULL);
        }
    }
    if (threads < 1) threads = 1;
    if (threads > 16) threads = 16;
    if ((size_t)threads > n_programs) threads = (int64_t)n_programs;

    hao_phase_t plan[] = {
        {"translate", "programs", (int64_t)n_programs, 1.0},
    };
    hao_plan(plan, 1);

    /* Probe writability of hao_out() before launching any generator process. */
    char probe[1400];
    snprintf(probe, sizeof probe, "%s/.aot-probe", hao_out());
    int pfd = open(probe, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, 0600);
    if (pfd < 0) {
        return hao_stop_io(hao_out(), errno);
    }
    close(pfd);
    unlink(probe);

    hao_phase("translate");
    if (hao_stopping()) {
        return hao_stop("stopped", NULL);
    }

    ctx_t ctx = {
        .tool = tool,
        .lib_dir = lib_dir,
        .cpu = cpu,
        .programs = programs,
        .uuids = uuids,
        .count = n_programs,
        .mu = PTHREAD_MUTEX_INITIALIZER,
    };
    atomic_init(&ctx.next, 0);
    atomic_init(&ctx.stop_kind, 0);

    if (threads == 1) {
        worker_thread(&ctx);
    } else {
        pthread_t tids[16];
        for (int64_t t = 0; t < threads; t++) {
            pthread_create(&tids[t], NULL, worker_thread, &ctx);
        }
        for (int64_t t = 0; t < threads; t++) {
            pthread_join(tids[t], NULL);
        }
    }

    int stop_kind = atomic_load(&ctx.stop_kind);
    if (hao_stopping() || stop_kind == 1) {
        clean_outputs(uuids, n_uuids);
        return hao_stop("stopped", NULL);
    }
    if (stop_kind == 2) {
        clean_outputs(uuids, n_uuids);
        return hao_stop("generator-failed", "program", ctx.fail_item, NULL);
    }

    for (size_t i = 0; i < n_uuids; i++) {
        char rel[256];
        snprintf(rel, sizeof rel, "%s.aot", uuids[i]);
        if (!hao_file(rel)) {
            clean_outputs(uuids, n_uuids);
            return hao_stop("generator-failed", "program", programs[i], NULL);
        }
    }
    hao_count("programs", (int64_t)n_programs);
    return hao_done();
}
