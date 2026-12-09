/* stubborn.c: a worker that starts a program and never looks at hao_stopping. The library must end both. */
#include "hao_worker.h"

#include <stdio.h>
#include <unistd.h>

int main(void) {
    if (!hao_begin("stubborn", "1")) return HAO_EXIT_STOP;
    if (!hao_req_check()) return HAO_EXIT_STOP;
    hao_phase_t plan[] = {{"work", NULL, HAO_UNKNOWN, 1}};
    hao_plan(plan, 1);
    hao_phase("work");
    pid_t child = fork();
    if (child == 0) {
        execl("/bin/sleep", "sleep", "600", (char *)NULL);
        _exit(1);
    }
    hao_log(HAO_INFO, "child %d", (int)child);
    for (;;) pause();
}
