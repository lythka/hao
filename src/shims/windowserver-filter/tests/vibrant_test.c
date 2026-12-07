// The vibrant route: the site is accepted only as Apple's exact code, only a shadow-only layer takes
// the plain route, and the stub reaches each of its three exits with the registers they need.
#include <assert.h>
#include "../filter_shim.c"

static void je(unsigned char out[6], uintptr_t at, uintptr_t target)
{
    int32_t rel = (int32_t)((int64_t)target - (int64_t)(at + 6));
    out[0] = 0x0f; out[1] = 0x84; memcpy(out + 2, &rel, 4);
}

static void test_detour(void)
{
    // 26B131 QuartzCore offsets, at a slid base.
    const uintptr_t base = 0x7ff8257ca250 - 0x1d1250, at = base + 0xa2ce1;
    const uintptr_t generic = base + 0xa22dd, plain = base + 0xa41fe, stub = 0x1122334455667788;
    const unsigned char apple[FILTER_SITE_SIZE] = {0x0f, 0x84, 0xf6, 0xf5, 0xff, 0xff, 0x49, 0x8b, 0x57, 0x10,
                                                   0x48, 0x83, 0xba, 0x80, 0, 0, 0, 0};
    unsigned char site[FILTER_SITE_SIZE], out[FILTER_DETOUR_SIZE];
    memcpy(site, apple, sizeof site);
    assert(filter_vibrant_detour(site, at, generic, plain, stub, out));
    const unsigned char want[FILTER_DETOUR_SIZE] = {0xff, 0x25, 0, 0, 0, 0, 0x88, 0x77, 0x66, 0x55, 0x44, 0x33, 0x22, 0x11};
    assert(!memcmp(out, want, sizeof want));
    // Already detoured, r12's redirect, another target, and any other byte in the covered code: refused.
    memcpy(site, out, sizeof out);
    assert(!filter_vibrant_detour(site, at, generic, plain, stub, out));
    memcpy(site, apple, sizeof site); je(site, at, plain);
    assert(!filter_vibrant_detour(site, at, generic, plain, stub, out));
    for (unsigned i = 0; i < FILTER_SITE_SIZE; ++i) {
        memcpy(site, apple, sizeof site); site[i] ^= 1;
        assert(!filter_vibrant_detour(site, at, generic, plain, stub, out));
    }
    // Missing profile values or an unreachable generic target: refused.
    memcpy(site, apple, sizeof site);
    assert(!filter_vibrant_detour(site, 0, generic, plain, stub, out));
    assert(!filter_vibrant_detour(site, at, 0, plain, stub, out));
    assert(!filter_vibrant_detour(site, at, generic, 0, stub, out));
    assert(!filter_vibrant_detour(site, at, generic, plain, 0, out));
    assert(!filter_vibrant_detour(site, at, at + 0x100000000ull, plain, stub, out));
}

// A CA::OGL::Layer with its render layer and extension, laid out as the profile says.
static struct { char layer[0x200], render[0x200], ext[0x200]; } fake;
static const struct filter_layer_fields fields = {0x18, 0x88, 0xf0, 0x68, 0x1c};

static const void *make(bool ext, float shadow, bool contents, float background)
{
    memset(&fake, 0, sizeof fake);
    const void *render = fake.render, *e = ext ? fake.ext : NULL, *c = contents ? fake.ext : NULL;
    memcpy(fake.layer + fields.render, &render, sizeof render);
    memcpy(fake.render + fields.ext, &e, sizeof e);
    memcpy(fake.ext + fields.shadow_opacity, &shadow, sizeof shadow);
    memcpy(fake.render + fields.contents, &c, sizeof c);
    memcpy(fake.render + fields.background_alpha, &background, sizeof background);
    return fake.layer;
}

static void test_shadow_only(void)
{
    assert(filter_shadow_only(make(true, 1, false, 0), fields));      // Control Center's press glow
    assert(filter_shadow_only(make(true, .25f, false, 0), fields));
    assert(!filter_shadow_only(make(true, 0, true, 0), fields));      // a segmented control's label
    assert(!filter_shadow_only(make(true, 0, false, 1), fields));     // its selection fill
    assert(!filter_shadow_only(make(true, 1, true, 0), fields));      // text with a shadow
    assert(!filter_shadow_only(make(true, 1, false, 1), fields));     // a fill with a shadow
    assert(!filter_shadow_only(make(true, 0, false, 0), fields));
    assert(!filter_shadow_only(make(false, 1, false, 0), fields));    // no extension
    char layer[0x200] = {0};
    assert(!filter_shadow_only(layer, fields));                       // no render layer
}

// Enters the stub as the detour does and returns which exit it took: 1 generic, 2 plain, 3 resume with
// the flags of cmpq $0, 0x80(node) equal, 4 the same not equal. Callee-saved registers must survive.
__attribute__((naked, noinline)) static int enter(const void *layer __attribute__((unused)), int answer __attribute__((unused)))
{
    __asm__("pushq %rbp\n" "movq %rsp, %rbp\n" "pushq %r15\n" "pushq %rbx\n"
            "movq %rdi, %r15\n" "movl %esi, %eax\n" "movq $0x5a5a, %rbx\n"
            "leaq 1f(%rip), %rcx\n" "movq %rcx, _vibrant_to_generic(%rip)\n"
            "leaq 2f(%rip), %rcx\n" "movq %rcx, _vibrant_to_plain(%rip)\n"
            "leaq 3f(%rip), %rcx\n" "movq %rcx, _vibrant_resume(%rip)\n"
            "jmp _vibrant_stub\n"
            "1: movl $1, %eax\n" "jmp 5f\n"
            "2: movl $2, %eax\n" "jmp 5f\n"
            "3: movl $3, %eax\n" "je 5f\n" "movl $4, %eax\n"
            "5: cmpq $0x5a5a, %rbx\n" "je 6f\n" "ud2\n"
            "6: popq %rbx\n" "popq %r15\n" "popq %rbp\n" "retq\n");
}

static void test_stub(void)
{
    vibrant_layer = fields;
    assert(enter(make(true, 1, false, 0), 0) == 2);
    assert(enter(make(true, 0, true, 0), 0) == 1);
    // With in-place backdrops, whatever the layer: the covered instructions run, then Apple's code.
    static char node[0x100];
    const void *n = node;
    make(true, 1, false, 0);
    memcpy(fake.layer + 0x10, &n, sizeof n);
    assert(enter(fake.layer, 1) == 3);
    node[0x80] = 1;
    assert(enter(fake.layer, 1) == 4);
}

int main(void)
{
    test_detour();
    test_shadow_only();
    test_stub();
    puts("PASS: only a shadow-only layer takes the plain route; every other layer and code is left alone");
    return 0;
}
