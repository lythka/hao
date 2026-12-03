/* ABI-shape controls: a copied VWT-only prefix must never be treated as
 * metadata carrying a layout-string pointer at metadata[-2]. */
#include "hao/swmd.h"
#include <assert.h>
#include <stdio.h>
int main(void)
{
    uint32_t d[11] = {0x800f2, 0, 0, 0, 0, 1, 1, 0, 0, 0x10001, 0x20001};
    assert(hao_swmd_optional_abi(d, 0x40400003));
    d[0] |= 0x100000;
    assert(!hao_swmd_optional_abi(d, 0x40400003));
    d[0] &= ~0x100000;
    assert(!hao_swmd_optional_abi(d, 0x40400001)); /* no trailing flags */
    d[10]++; assert(!hao_swmd_optional_abi(d, 0x40400003)); /* extra key */
    d[10]--; d[9]++; assert(!hao_swmd_optional_abi(d, 0x40400003));
    assert(hao_swmd_pod_layout(9, 16, 0x200007, true));
    assert(hao_swmd_pod_layout(8, 8, 7, false));
    const uint32_t unsupported[] = {0x10000, 0x100000, 0x400000, 0x800000, 0x1000000, 0x2000000, 0x4000000};
    for (unsigned i = 0; i < sizeof unsupported / sizeof unsupported[0]; i++) {
        assert(!hao_swmd_pod_layout(9, 16, 0x200007 | unsupported[i], true));
        assert(!hao_swmd_pod_layout(8, 8, 7 | unsupported[i], false));
    }
    puts("swmd: unsupported metadata prefix/signature shapes refused");
}
