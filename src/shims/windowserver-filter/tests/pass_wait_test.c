// The render pass wait: the site is accepted only as Apple's exact instruction, and the rewrite changes only its value.
#include <assert.h>
#include <sys/mman.h>
#include "../filter_shim.c"

int main(void)
{
    const unsigned char apple[FILTER_PASS_WAIT_SIZE] = {0x41, 0xc7, 0x87, 0x90, 0x0e, 0, 0, 0x80, 0, 0, 0};   // 26B131: movl $0x80, 0xe90(%r15)
    unsigned char site[FILTER_PASS_WAIT_SIZE];
    assert(filter_pass_wait(apple, 0xe90));
    assert(!filter_pass_wait(apple, 0) && !filter_pass_wait(apple, 0xe94));
    for (unsigned i = 0; i < FILTER_PASS_WAIT_SIZE; ++i) {
        memcpy(site, apple, sizeof site); site[i] ^= 1;
        assert(!filter_pass_wait(site, 0xe90));
    }
    // Rewrite code across a page boundary: movl $0x80, 0xe90(%r15) in a function that returns the value it stored.
    const size_t page = vm_page_size;
    uint8_t *code = mmap(NULL, 2 * page, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON, -1, 0);
    assert(code != MAP_FAILED);
    uint8_t *f = code + page - 14;
    const unsigned char head[] = {0x41, 0x57, 0x49, 0x89, 0xff}, tail[] = {0x41, 0x8b, 0x87, 0x90, 0x0e, 0, 0, 0x41, 0x5f, 0xc3};
    memcpy(f, head, sizeof head); memcpy(f + sizeof head, apple, sizeof apple); memcpy(f + sizeof head + sizeof apple, tail, sizeof tail);
    assert(!mprotect(code, 2 * page, PROT_READ | PROT_EXEC));
    static unsigned char context[0x1000];
    assert(((unsigned (*)(void *))f)(context) == 0x80);
    const uint32_t never = 0;
    assert(filter_pass_wait(f + sizeof head, 0xe90));
    assert(rewrite_code(f + sizeof head + FILTER_PASS_WAIT_VALUE, &never, sizeof never));
    assert(((unsigned (*)(void *))f)(context) == 0);
    assert(!filter_pass_wait(f + sizeof head, 0xe90));   // a second run finds other code and leaves it
    drop_pass_wait();                                    // no __SLSERVER here: nothing happens
    puts("PASS: render pass wait");
    return 0;
}
