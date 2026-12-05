// filter_vibrant_branch: only `je generic` at the site is accepted, and it becomes `je plain`.
#include <assert.h>
#include <stdint.h>
#include <stdio.h>
#include "../src/adapter.h"

static void je(unsigned char out[6], uintptr_t at, uintptr_t target)
{
    int32_t rel = (int32_t)((int64_t)target - (int64_t)(at + 6));
    out[0] = 0x0f; out[1] = 0x84; memcpy(out + 2, &rel, 4);
}

int main(void)
{
    // 26B131 QuartzCore offsets, at a slid base.
    const uintptr_t base = 0x7ff8257ca250 - 0x1d1250, at = base + 0xa2ce1;
    const uintptr_t generic = base + 0xa22dd, plain = base + 0xa41fe;
    unsigned char site[6], out[6], want[6];
    je(site, at, generic);
    // Apple's bytes for this site: 0f 84 f6 f5 ff ff (je -0xa0a).
    const unsigned char apple[6] = {0x0f, 0x84, 0xf6, 0xf5, 0xff, 0xff};
    assert(!memcmp(site, apple, 6));
    assert(filter_vibrant_branch(site, at, generic, plain, out));
    je(want, at, plain);
    const unsigned char redirected[6] = {0x0f, 0x84, 0x17, 0x15, 0x00, 0x00};
    assert(!memcmp(out, want, 6) && !memcmp(out, redirected, 6));
    // Already redirected, another target, a short je, other code: refused.
    assert(!filter_vibrant_branch(out, at, generic, plain, want));
    je(site, at, generic + 1);
    assert(!filter_vibrant_branch(site, at, generic, plain, out));
    unsigned char short_je[6] = {0x74, 0x10, 0x90, 0x90, 0x90, 0x90};
    assert(!filter_vibrant_branch(short_je, at, generic, plain, out));
    unsigned char call[6] = {0xe8, 0, 0, 0, 0, 0x90};
    assert(!filter_vibrant_branch(call, at, generic, plain, out));
    // Missing profile values or an unreachable target: refused.
    je(site, at, generic);
    assert(!filter_vibrant_branch(site, 0, generic, plain, out));
    assert(!filter_vibrant_branch(site, at, 0, plain, out));
    assert(!filter_vibrant_branch(site, at, generic, 0, out));
    assert(!filter_vibrant_branch(site, at, generic, at + 0x100000000ull, out));
    puts("PASS: vibrant branch accepted only as je generic, redirected to the plain route");
    return 0;
}
