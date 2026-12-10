// The header is read by a C++ compiler, and a worker in C++ links the C library.
#include "hao_worker.h"

int main() {
    if (!hao_begin("cxx", "1")) return HAO_EXIT_STOP;
    if (!hao_req_check()) return HAO_EXIT_STOP;
    hao_phase_t plan[] = {{"work", "files", 1, 1.0}};
    hao_plan(plan, 1);
    hao_phase("work");
    hao_add(1);
    return hao_done();
}
