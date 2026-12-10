/* Target-only untouched application domain test. */
#include <dlfcn.h>
#include <stdio.h>
#include <spawn.h>
#include <sys/wait.h>
extern char **environ;
#ifdef __aarch64__
#define ARCH 64
#else
#define ARCH 86
#endif
#if defined(LIBRARY)
int component_arch(void) { return ARCH; }
#elif defined(HELPER)
int main(void) { printf("helper=%d\n", ARCH); return 0; }
#else
extern int component_arch(void);
int main(int argc, char **argv)
{
    if (argc != 3) return 2;
    printf("main=%d\nlinked=%d\n", ARCH, component_arch());
    void *lib = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    int (*fn)(void) = lib ? (int (*)(void))dlsym(lib, "component_arch") : NULL;
    if (!fn) { fprintf(stderr, "%s\n", dlerror()); return 3; }
    printf("late=%d\n", fn());
    fflush(stdout);
    pid_t pid;
    char *args[] = {argv[2], NULL};
    if (posix_spawn(&pid, argv[2], NULL, NULL, args, environ)) return 4;
    int status;
    return waitpid(pid, &status, 0) != pid || !WIFEXITED(status) || WEXITSTATUS(status);
}
#endif
