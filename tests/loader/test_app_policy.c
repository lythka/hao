/* Validate fixtures as data; never enter their executable code. */
#include "hao/runtime.h"
#include <fcntl.h>
#include <stdio.h>
#include <unistd.h>
int main(int argc, char **argv)
{
    if (argc != 2) return 64;
    int fd = open(argv[1], O_RDONLY | O_CLOEXEC);
    if (fd < 0) return 2;
    int result = hao_guest_sig_enforce_app(fd, argv[1]);
    close(fd);
    return result ? 126 : 0;
}
