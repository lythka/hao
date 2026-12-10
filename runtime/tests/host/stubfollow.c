/* Host test: hao_wx_stub_follow (jit.c), which a frozen fork child's fault handler uses to run an entry
 * stub written before the fork. Each stub kind hao hands to native code must end at hao_callback_entry
 * with the r11 (guest function) and r10 (0, a callback kind or a signature) the stub itself leaves:
 * a plain thunk, a signature thunk, a Swift thunk (r10 = HAO_CB_SWIFTCC), and Swift island entries in a
 * W^X region of their own (swiftmeta.c emit_entry's two forms: direct, and through a signature thunk).
 * Anything else (a byte that is no stub instruction, an address outside hao's executable memory) is not
 * followed. Prints one line per case; exit 0 only if all pass. tests/host/stubfollow.sh */
#include "hao/runtime.h"
#include <stdio.h>
#include <string.h>
#include <sys/mman.h>

typedef struct hsig hsig;
hsig *hao_sig(const char *enc);   /* abi.c */

static int fails;

static void expect(const char *what, uint64_t pc, bool ok, uint64_t r10, uint64_t r11, bool xor10)
{
    uint64_t a = 0x5555, b = 0x6666;   /* the registers' values before the stub */
    bool x = false;
    bool got = hao_wx_stub_follow(pc, &a, &b, &x);
    bool pass = got == ok && (!ok || (a == r10 && b == r11 && x == xor10));
    if (!pass) fails++;
    printf("%s %-22s followed=%d r10=%#llx r11=%#llx xor=%d\n", pass ? "PASS" : "FAIL", what, got, (unsigned long long)a,
           (unsigned long long)b, x);
}

/* swiftmeta.c emit_entry: movabs r11, guest; mov r10d, HAO_CB_SWIFTCC | xor r10d, r10d; nop; jmp [rip+0]; .quad */
static void island_entry(uint8_t *e, uint64_t guest, uint64_t bridge)
{
    static const uint8_t swiftcc[6] = {0x41, 0xba, HAO_CB_SWIFTCC, 0, 0, 0}, none[6] = {0x45, 0x31, 0xd2, 0x0f, 0x1f, 0x00};
    static const uint8_t jmp[6] = {0xff, 0x25, 0, 0, 0, 0};
    uint64_t cb = bridge ? bridge : (uint64_t)(uintptr_t)hao_callback_entry;
    e[0] = 0x49; e[1] = 0xbb;
    memcpy(e + 2, &guest, 8);
    memcpy(e + 10, bridge ? none : swiftcc, 6);
    memcpy(e + 16, jmp, 6);
    memcpy(e + 22, &cb, 8);
    memset(e + 30, 0xcc, 2);
}

int main(void)
{
    if (!hao_jit_init()) { puts("FAIL no code cache"); return 1; }
    const uint64_t g1 = 0x7000001000ull, g2 = 0x7000002000ull, g3 = 0x7000003000ull, g4 = 0x7000004000ull, g5 = 0x7000005000ull;
    hsig *sig = hao_sig("v@:");
    uint64_t plain = hao_thunk_for(g1), typed = hao_sig_thunk(g2, sig), swift = hao_swift_thunk_for(g3);
    if (plain == g1 || !typed || swift == g3) { puts("FAIL thunks not made"); return 1; }
    expect("plain thunk", plain, true, 0, g1, true);
    expect("signature thunk", typed, true, (uint64_t)(uintptr_t)sig, g2, false);
    expect("swift thunk", swift, true, HAO_CB_SWIFTCC, g3, false);
    uint8_t *isl = mmap(NULL, 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON | MAP_JIT, -1, 0);
    if (isl == MAP_FAILED || !hao_wx_region(isl, 4096)) { puts("FAIL no island region"); return 1; }
    uint8_t b[96];
    island_entry(b, g4, 0);
    island_entry(b + 32, g5, typed);
    memset(b + 64, 0x90, 32);   /* nop: not a stub instruction */
    if (!hao_wx_write(isl, b, sizeof b)) { puts("FAIL island write"); return 1; }
    expect("island entry", (uint64_t)(uintptr_t)isl, true, HAO_CB_SWIFTCC, g4, false);
    /* through the signature thunk: its own loads replace the entry's */
    expect("island via sig thunk", (uint64_t)(uintptr_t)isl + 32, true, (uint64_t)(uintptr_t)sig, g2, false);
    expect("not a stub", (uint64_t)(uintptr_t)isl + 64, false, 0, 0, false);
    expect("outside", (uint64_t)(uintptr_t)&fails, false, 0, 0, false);
    printf("stubfollow: %s\n", fails ? "FAIL" : "PASS");
    return fails != 0;
}
