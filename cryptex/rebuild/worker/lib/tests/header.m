// The header is read by an Objective-C compiler.
#import "hao_worker.h"

int main(void) {
    @autoreleasepool {
        if (!hao_begin("objc", "1")) return HAO_EXIT_STOP;
        if (!hao_req_check()) return HAO_EXIT_STOP;
        hao_phase_t plan[] = {{"work", NULL, HAO_UNKNOWN, 1.0}};
        hao_plan(plan, 1);
        hao_phase("work");
        return hao_done();
    }
}
