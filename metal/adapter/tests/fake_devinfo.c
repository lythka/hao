// Host replay add-on for OCLP's 12.5 Intel drivers (tests/test_replay_12_5.py): the device-info struct
// (IOConnectCallStructMethod selector 11) that src/cache/shaders' replay interposer fills only the first 12 bytes of
// (steppings, PCI ID). RP_DEVINFO="off=value,..." (u32 values) sets the fields a 12.5 driver tests; the call goes
// through the replay interposer (ip.dylib) first.
#include <IOKit/IOKitLib.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
typedef struct { const void *r, *o; } interpose_t;
static kern_return_t my(mach_port_t c, uint32_t sel, const void *in, size_t inSz, void *out, size_t *outSz) {
  kern_return_t k = IOConnectCallStructMethod(c, sel, in, inSz, out, outSz);
  const char *e = getenv("RP_DEVINFO");
  if (sel == 0xb && out && outSz && *outSz > 12 && e) {
    char buf[512]; snprintf(buf, sizeof buf, "%s", e);
    for (char *t = strtok(buf, ","); t; t = strtok(NULL, ",")) {
      char *eq = strchr(t, '='); if (!eq) continue;
      unsigned long off = strtoul(t, NULL, 0), v = strtoul(eq + 1, NULL, 0);
      if (off + 4 <= *outSz) { uint32_t u = (uint32_t)v; memcpy((char *)out + off, &u, 4); }
    }
    if (getenv("RP_LOG")) fprintf(stderr, "[devinfo] selector 11: %zu bytes, %s\n", *outSz, e);
  }
  return k;
}
__attribute__((used)) static const interpose_t ip __attribute__((section("__DATA,__interpose"))) = {(const void *)my, (const void *)IOConnectCallStructMethod};
