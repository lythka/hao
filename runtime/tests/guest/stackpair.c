/* Aligned SP-based LDP: lane order, zero registers, offset/writeback and NZCV.
 * Compare every result with native execution; benchmark mode uses the same
 * instruction family without native calls inside its loop. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#define CASE(name, setup, insn) \
    void name(uint64_t *, uint64_t, uint64_t, uint64_t); \
    __asm__(".text\n.p2align 2\n.globl _" #name "\n_" #name ":\n" \
            "mov x10, sp\nsub sp, sp, #64\nstp x1, x2, [sp, #16]\n" \
            "mov x8, x1\nmvn x9, x2\nmsr nzcv, x3\n" setup "\n" insn "\n" \
            "mrs x11, nzcv\nmov x12, sp\nsub x12, x10, x12\n" \
            "stp x8, x9, [x0]\nstp x11, x12, [x0, #16]\nmov sp, x10\nret\n");
CASE(offset, "", "ldp x8, x9, [sp, #16]")
CASE(reverse, "", "ldp x9, x8, [sp, #16]")
CASE(zero_low, "", "ldp xzr, x9, [sp, #16]")
CASE(zero_high, "", "ldp x8, xzr, [sp, #16]")
CASE(pre, "", "ldp x8, x9, [sp, #16]!")
CASE(negative, "add sp, sp, #32", "ldp x8, x9, [sp, #-16]!")
CASE(post, "add sp, sp, #16", "ldp x8, x9, [sp], #16")
CASE(unaligned_offset, "add sp, sp, #16\nsub sp, sp, #16\nstp x1, x2, [sp, #8]", "ldp x8, x9, [sp, #8]")
uint64_t bench(uint64_t);
__asm__(".text\n.p2align 2\n.globl _bench\n_bench:\n"
        "sub sp, sp, #32\nstp x0, xzr, [sp]\nstp xzr, x0, [sp, #16]\n"
        "1: ldp x8, x9, [sp]\nldp x8, x9, [sp, #16]\n"
        "ldp x8, x9, [sp]\nldp x8, x9, [sp, #16]\n"
        "subs x0, x0, #1\nb.ne 1b\nmov x0, x9\nadd sp, sp, #32\nret\n");
static uint64_t mix(uint64_t a, uint64_t b) { return (a ^ b) * 0x100000001b3ull; }
int main(int argc, char **argv)
{
    if (argc > 1) { unsigned long n = strtoul(argv[1], 0, 0); if (!n) return 2; printf("bench %llu\n", (unsigned long long)bench(n)); return 0; }
    void (*f[])(uint64_t *, uint64_t, uint64_t, uint64_t) = {offset,reverse,zero_low,zero_high,pre,negative,post,unaligned_offset};
    const char *names[] = {"offset","reverse","zero-low","zero-high","pre","negative","post","unaligned-offset"};
    uint64_t seed = 7;
    for (unsigned k = 0; k < sizeof f / sizeof *f; k++) {
        uint64_t h = 0;
        for (unsigned j = 0; j < 1024; j++) {
            seed ^= seed << 13; seed ^= seed >> 7; seed ^= seed << 17;
            uint64_t a = j < 2 ? j - 1ull : seed, b = ~seed;
            for (unsigned nzcv = 0; nzcv < 16; nzcv++) {
                uint64_t out[4]; f[k](out, a, b, (uint64_t)nzcv << 28);
                uint64_t lo = k == 1 ? b : a, hi = k == 1 ? a : k == 3 ? ~b : b;
                uint64_t sp = k == 4 || k == 5 ? 48 : k == 6 ? 32 : 64;
                if (out[0] != lo || out[1] != hi || out[2] != (uint64_t)nzcv << 28 || out[3] != sp) return 1;
                for (unsigned n = 0; n < 4; n++) h = mix(h, out[n]);
            }
        }
        printf("%s %016llx\n", names[k], (unsigned long long)h);
    }
    return 0;
}
