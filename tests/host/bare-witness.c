/* Readable bytes that look like a value witness table are not proof that a
 * native function has that ABI. The caller can change on its next call.
 * The script strips this local function's symbol to exercise bare binding. */
#include "hao/runtime.h"
#include "hao/bridge.h"
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

__attribute__((noinline)) static uint64_t ordinary(uint64_t x, uint64_t y, uint64_t z)
{
    return x ^ y ^ z;
}
static bool scanned(const hao_plan *p)
{
    return p && p->cls == HAO_BR_UNKNOWN && (!(p->flags & HAO_PLAN_MASKED) || p->argmask == HAO_BR_SCAN_ALL);
}
int main(void)
{
    hao_opts_init(NULL); hao_bridge_init(); hao_install_fault_handler();
    hao_thread *t = hao_current();
    uint64_t table[14] = {0}, words[3] = {(uintptr_t)table, 0, 0};
    uint64_t pc = (uintptr_t)ordinary;
    Dl_info info;
    if (dladdr((void *)(uintptr_t)pc,&info) && info.dli_saddr == (void *)(uintptr_t)pc) {
        puts("bare-witness: FAIL ordinary function still has an exact symbol"); return 1;
    }
    table[2] = pc;
    t->cpu.x[2] = (uintptr_t)(words + 1);
    const hao_plan *first = hao_bridge_plan_for_call(t,pc);
    bool ok = scanned(first);
    memset(t->cpu.x,0,sizeof t->cpu.x);
    const hao_plan *later = hao_bridge_plan_for_call(t,pc);
    ok &= scanned(later);
    printf("bare metadata-shaped bytes %s first=%u later=%u\n",ok ? "PASS" : "FAIL",first->cls,later->cls);
    void *swift = dlopen("/usr/lib/swift/libswiftCore.dylib",RTLD_NOW);
    uint64_t retain = swift ? (uintptr_t)dlsym(swift,"swift_retain") : 0;
    if (!retain) { puts("bare-witness: FAIL swift_retain unavailable"); return 1; }
    hao_bridge_bind("_swift_retain","_swift_retain",retain);
    const hao_plan *known = hao_bridge_lookup(retain);
    bool exact = known && known->cls == HAO_BR_EXACT && known->src == HAO_BRS_SWIFTABI &&
                 (known->flags & HAO_PLAN_MASKED) && !known->argmask && known->raw;
    printf("known refcount ABI %s\n",exact ? "PASS" : "FAIL");
    return ok && exact ? 0 : 1;
}
