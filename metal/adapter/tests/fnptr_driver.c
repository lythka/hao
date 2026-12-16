// Native driver for src/fnptr.c (test_fnptr.py): its lowering on a 27 type-1 request file, with this host's 32023
// libLLVM, as standin.c runs it before the AIR translation and the downgrade.
//   fnptr_driver lower REQ OUT   exit 0 translated (OUT: the module; OUT.names: the reply's names, NUL-separated),
//                                3 nothing to do, 1 not translated, 5 refused (the reason on stdout)
//   fnptr_driver reply REPLY OUT NAME...   the names' trailer added to REPLY's driver section (exit 0), as fnptr_reply
#include <dlfcn.h>
#include <limits.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
static void say(const char *f, ...) { va_list a; va_start(a, f); vfprintf(stderr, f, a); va_end(a); }
static const char *env(const char *k, const char *d) { const char *v = getenv(k); return v && *v ? v : d; }
static uint8_t *readfile(const char *p, size_t *len) {
  FILE *f = fopen(p, "rb"); if (!f) return NULL;
  fseek(f, 0, SEEK_END); long l = ftell(f); fseek(f, 0, SEEK_SET);
  uint8_t *b = malloc(l ? l : 1); if (fread(b, 1, l, f) != (size_t)l) { fclose(f); free(b); return NULL; }
  fclose(f); *len = l; return b;
}
static void writefile(const char *p, const void *d, size_t n) { FILE *f = fopen(p, "wb"); fwrite(d, 1, n, f); fclose(f); }
#define P32023LIBS "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/"
enum { W_HEADER = 2, W27_VISIBLE = 36, W27_LINKED = 40, HDR27 = 0x128 };  // standin.c's names for 27's header
#include "../src/airpass.c"
#include "../src/fnptr.c"
int main(int argc, char **argv) {
  if (argc < 4) return 2;
  size_t n; uint8_t *d = readfile(argv[2], &n);
  if (!d) return 2;
  if (!strcmp(argv[1], "lower")) {
    const uint32_t *w = (const uint32_t *)d;
    if (n < HDR27 || (size_t)w[24] + w[25] > n) return 2;
    uint8_t *o; size_t on;
    int r = fnptr_lower(0, d, n, d + w[24], w[25], &o, &on);
    if (r == AIR_REFUSED) { char *why = air_refusal(); printf("%s\n", why ? why : ""); return 5; }
    if (r <= 0) return r == 0 ? 3 : 1;
    writefile(argv[3], o, on);
    char p[PATH_MAX]; snprintf(p, sizeof p, "%s.names", argv[3]);
    writefile(p, gFpNames ? gFpNames : "", gFpNamesLen);
    return 0;
  }
  if (!strcmp(argv[1], "reply")) {
    size_t len = 0; for (int k = 4; k < argc; k++) len += strlen(argv[k]) + 1;
    gFpNames = malloc(len + 1); gFpNamesLen = len; gFpCount = (unsigned)(argc - 4);
    for (int k = 4, p = 0; k < argc; k++) { size_t l = strlen(argv[k]) + 1; memcpy(gFpNames + p, argv[k], l); p += (int)l; }
    size_t os; uint8_t *o = fnptr_reply(0, d, n, &os);
    if (!o) return 1;
    writefile(argv[3], o, os);
    return 0;
  }
  return 2;
}
