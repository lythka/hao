/* Inserted with DYLD_INSERT_LIBRARIES (tests/perf/run.sh): native code that
 * installs a signal handler with every signal in its sa_mask, as crash
 * reporters do, before hao starts. hao's argument reads must stay
 * fault-tolerant loads outside such a handler. */
#include <signal.h>
#include <string.h>

static void on_usr2(int sig) { (void)sig; }

__attribute__((constructor)) static void install(void)
{
    struct sigaction sa;
    memset(&sa, 0, sizeof sa);
    sa.sa_handler = on_usr2;
    sigfillset(&sa.sa_mask);
    sigaction(SIGUSR2, &sa, NULL);
}
