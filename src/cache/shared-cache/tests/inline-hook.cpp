// Native x86_64 regression: redirect entries preserve arguments and fallback.
#include "../tools/inline-hook.h"
#include <cassert>
#include <initializer_list>
using Function = long (*)(long, long);
static Function original;
static long replacement(long a, long b) { return original(a, b) + 17; }
int main() {
  gum_init_embedded();
  auto size = gum_query_page_size();
  auto code = (guint8 *)gum_memory_allocate(nullptr, size, size, GUM_PAGE_RW);
  assert(code);
  std::memset(code, 0x90, size);
  const guint8 body[] = {0x48,0x89,0xf8,0x48,0x01,0xf0};
  std::memcpy(code, body, sizeof body); code[24] = 0xc3;
  auto relative = code + 128;
  relative[0] = 0xe9;
  gint32 delta = (gint32)(code - relative - 5);
  std::memcpy(relative + 1, &delta, 4);
  auto absolute = code + 256; inline_put_jump(absolute, code);
  auto chain = code + 384; inline_put_jump(chain, relative);
  auto cycle = code + 512; inline_put_jump(cycle, cycle);
  guint8 redirects[398]; std::memcpy(redirects, code + 128, sizeof redirects);
  assert(gum_try_mprotect(code, size, GUM_PAGE_RX));
  for (auto entry : {code, relative, absolute, chain}) {
    auto call = (Function)entry;
    assert(call(13, 29) == 42);
    InlineHook hook;
    assert(inline_replace(hook, entry, (gpointer)replacement, (gpointer *)&original));
    assert(call(13, 29) == 59);
    assert(original(-8, 3) == -5);
    assert(!std::memcmp(redirects, code + 128, sizeof redirects));
    inline_revert(hook);
    assert(call(13, 29) == 42);
  }
  InlineHook refused; gpointer unused = nullptr;
  assert(!inline_replace(refused, cycle, (gpointer)replacement, &unused));
  assert(!refused.target && !unused);
  assert(!std::memcmp(redirects, code + 128, sizeof redirects));
  std::puts("PASS: direct, relative, absolute, chained, restore, cyclic refusal");
}
