#pragma once
/* The program's descriptor that HaoExec gives a routed process (kext/HaoExec/HaoExec.c give_exec_fd), as
 * XNU gives Rosetta the main binary's: read-only and non-blocking (its mark: no redirect or inherited
 * descriptor of a program is opened that way), without close-on-exec so that it reaches hao's second stage,
 * of the file the kernel ran. hao loads the program from it, so a sandbox that lets the process run the
 * program but not read it (Swift's macro plug-in server) does not stop the load. Static inline: libhao and
 * libhao_identity each take it from here. */
#include <fcntl.h>
#include <stdbool.h>
#include <sys/stat.h>
#include <unistd.h>

#define HAO_EXEC_FD_SCAN 64   /* the kernel allocates the lowest free descriptor */

static inline bool hao_fd_names(int fd, const struct stat *want)
{
    struct stat st;
    return fstat(fd, &st) == 0 && S_ISREG(st.st_mode) && st.st_dev == want->st_dev && st.st_ino == want->st_ino;
}

/* HaoExec's descriptor of PATH's file, made close-on-exec at 3 or above and the original closed (a process
 * started with a standard descriptor closed keeps it closed); -1 if there is none. */
static inline int hao_exec_fd_take(const char *path)
{
    struct stat want;
    if (!path || stat(path, &want) != 0 || !S_ISREG(want.st_mode)) return -1;
    for (int k = 0; k < HAO_EXEC_FD_SCAN; k++) {
        int fl = fcntl(k, F_GETFL), fdfl = fl < 0 ? -1 : fcntl(k, F_GETFD);
        if (fl < 0 || fdfl < 0 || (fl & O_ACCMODE) != O_RDONLY || !(fl & O_NONBLOCK) || (fdfl & FD_CLOEXEC) ||
            !hao_fd_names(k, &want))
            continue;
        int d = fcntl(k, F_DUPFD_CLOEXEC, 3);
        if (d < 0) return -1;
        close(k);
        return d;
    }
    return -1;
}

/* Any open descriptor of PATH's file, duplicated close-on-exec: hao's own of the program, which a sandboxed
 * process cannot open again by path. -1 if there is none. */
static inline int hao_exec_fd_find(const char *path)
{
    struct stat want;
    if (!path || stat(path, &want) != 0 || !S_ISREG(want.st_mode)) return -1;
    for (int k = 0; k < HAO_EXEC_FD_SCAN; k++) {
        int fl = fcntl(k, F_GETFL);
        if (fl >= 0 && (fl & O_ACCMODE) != O_WRONLY && hao_fd_names(k, &want)) return fcntl(k, F_DUPFD_CLOEXEC, 3);
    }
    return -1;
}
