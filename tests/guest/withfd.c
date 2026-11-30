// withfd [-n] [-0] [-b] FILE COMMAND...: hold a descriptor of FILE the way HaoExec gives a routed process its
// program (read-only, non-blocking, no close-on-exec: include/hao/execfd.h) and run COMMAND. -n: none;
// -0: close standard input first, so the descriptor is 0; -b: blocking (not HaoExec's mark).
#include <fcntl.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>

int main(int argc, char **argv)
{
    // Start this descriptor-ownership test with only stdio. A parallel make
    // can pass its jobserver pipe through the test runner; those unrelated
    // descriptors must not change the guest's expected descriptor count.
    int limit = getdtablesize();
    for (int fd = 3; fd < limit; fd++) close(fd);
    int i = 1, none = 0, blocking = 0;
    for (; i < argc && argv[i][0] == '-'; i++) {
        if (!strcmp(argv[i], "-n")) none = 1;
        else if (!strcmp(argv[i], "-0")) close(0);
        else if (!strcmp(argv[i], "-b")) blocking = 1;
        else return 2;
    }
    if (argc < i + 2) return 2;
    if (!none && open(argv[i], O_RDONLY | (blocking ? 0 : O_NONBLOCK)) < 0) { perror("withfd: open"); return 2; }
    execv(argv[i + 1], argv + i + 1);
    perror("withfd: execv");
    return 127;
}
