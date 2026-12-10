/* Check every approved enum row through the runtime lookup ABI, including
 * binary masks with embedded zeroes and lengths larger than a machine word. */
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include "hao/gen_stamp.h"
#include "swiftvalue/Tables.h"

#define HAO_MPENUM_ROWS 2
static const struct {
    const char *uuid; uint64_t offset;
    uint32_t payload, empty, xi, flags, arm_xi, x86_extra_bits, arm_extra_bits, mask_offset, mask_bytes;
    const char *x86_mask, *arm_mask;
} expected[] = {
#include "mpenum_gen.inc"
};

int main(int argc, char **argv)
{
    if (argc != 2) return 2;
    void *lib = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!lib) { fprintf(stderr, "%s\n", dlerror()); return 1; }
    int (*lookup)(const uint8_t *, uint64_t, mpenum_row *) = dlsym(lib, "hao_sv_mpenum_lookup");
    if (!lookup) return 1;
    for (size_t k = 0; k < sizeof expected / sizeof *expected; ++k) {
        uint8_t uuid[16];
        for (unsigned b = 0; b < 16; ++b) {
            unsigned v;
            if (sscanf(expected[k].uuid + 2 * b, "%2x", &v) != 1) return 1;
            uuid[b] = v;
        }
        mpenum_row r;
        if (!lookup(uuid, expected[k].offset, &r) ||
            r.payload != expected[k].payload || r.empty != expected[k].empty ||
            r.xi != expected[k].xi || r.flags != expected[k].flags ||
            r.arm_xi != expected[k].arm_xi || r.x86_extra_bits != expected[k].x86_extra_bits ||
            r.arm_extra_bits != expected[k].arm_extra_bits || r.mask_offset != expected[k].mask_offset ||
            r.mask_bytes != expected[k].mask_bytes ||
            memcmp(r.x86_mask, expected[k].x86_mask, r.mask_bytes) ||
            memcmp(r.arm_mask, expected[k].arm_mask, r.mask_bytes)) {
            fprintf(stderr, "FAIL enum table row %zu\n", k); return 1;
        }
    }
    uint8_t absent[16] = {0};
    if (lookup(absent, 0, NULL)) return 1;
    printf("PASS all %zu enum table rows and masks\n", sizeof expected / sizeof *expected);
    return 0;
}
