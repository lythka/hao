// The guest of guest/cli's exec-descriptor cases: its arguments and its open descriptors from 3 up, as one
// line, so that a descriptor hao took over (HaoExec's, include/hao/execfd.h) is shown not to reach it.
#include <fcntl.h>
#include <stdio.h>

int main(int argc, char **argv)
{
    int open3 = 0;
    for (int k = 3; k < 64; k++)
        if (fcntl(k, F_GETFD) >= 0) open3++;
    printf("execfd argc=%d last=%s descriptors-from-3=%d stdin=%s\n", argc, argv[argc - 1], open3,
           fcntl(0, F_GETFD) >= 0 ? "open" : "closed");
    return 0;
}
