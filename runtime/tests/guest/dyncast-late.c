/* Start without Swift loaded, then enter guest Swift through dlsym. */
#include <dlfcn.h>
#include <stdio.h>
int main(int argc, char **argv)
{
    if (argc != 2 && argc != 3) return 2;
    /* A real native call before dlopen tests a lookup miss cached too early. */
    if (argc == 3) puts("loading Swift");
    void *library = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!library) { fprintf(stderr, "%s\n", dlerror()); return 3; }
    void (*run)(void) = (void (*)(void))dlsym(library, "run_casts");
    if (!run) return 4;
    run();
    return 0;
}
