/* Native code (inserted with DYLD_INSERT_LIBRARIES, built for the process's
 * architecture) whose signal handler has every signal in its sa_mask, as
 * crash reporters install, and calls a function the program registered:
 * under hao that is a guest function, run with SIGSEGV and SIGBUS blocked
 * (tests/guest/maskhandler.sh). */
#include <signal.h>
#include <string.h>

static void (*registered)(void);

static void on_usr2(int sig)
{
    (void)sig;
    if (registered) registered();
}

void mh_install(void (*fn)(void))
{
    registered = fn;
    struct sigaction sa;
    memset(&sa, 0, sizeof sa);
    sa.sa_handler = on_usr2;
    sigfillset(&sa.sa_mask);
    sigaction(SIGUSR2, &sa, NULL);
}
