/* Native helper of tests/guest/perfcount.m: calls a guest function whose
 * address it receives XOR-masked, so no argument scan sees a code pointer
 * and the call reaches guest code by faulting on its non-executable page. */
#include <stdint.h>
int perf_call_masked(uint64_t masked, uint64_t key, int n)
{
    int (*fn)(int) = (int (*)(int))(uintptr_t)(masked ^ key);
    int s = 0;
    for (int i = 0; i < n; i++) s += fn(i);
    return s;
}
