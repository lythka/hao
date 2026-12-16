// Native driver for src/airpass.c (test_airpass.py): runs its two steps on files, with this host's 32023 libLLVM.
//   airpass_driver rewrite IN OUT   exit 0 translated (OUT written), 3 nothing to translate, 1 not translated,
//                                   5 refused (the reason on stdout)
//   airpass_driver decls FILE       one line per function: name, declaration flag, parameter count, return type kind
//   airpass_driver check FILE RT    exit 4 and the reason when the guard refuses FILE against runtime RT, else 0
//   airpass_driver specialize FILE  exit 6 and the reason when a specialization request of FILE is refused, else 0
//   airpass_driver width REPLY      the SIMD width read from a 3802 reply (0: unread); exit 7 and the reason when a
//                                   simdgroup_matrix kernel with that reply is refused, else 0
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
#define P32023LIBS "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/"
#include "../src/airpass.c"
int main(int argc, char **argv) {
  if (argc < 3) return 2;
  size_t n; uint8_t *m = readfile(argv[2], &n);
  if (!m) return 2;
  if (!strcmp(argv[1], "rewrite") && argc == 4) {
    uint8_t *o; size_t on; int r = air_rewrite(0, m, n, &o, &on);
    if (r <= 0) { if (r == AIR_REFUSED) { char *w = air_refusal(); printf("%s\n", w ? w : ""); return 5; } return r == 0 ? 3 : 1; }
    FILE *f = fopen(argv[3], "wb"); fwrite(o, 1, on, f); fclose(f); return 0;
  }
  if (!strcmp(argv[1], "decls")) {
    if (air_llvm()) return 1;
    LRef ctx = L.LLVMContextCreate(), mod = air_parse(ctx, m, n);
    if (!mod) return 1;
    for (LRef f = L.LLVMGetFirstFunction(mod); f; f = L.LLVMGetNextFunction(f)) {
      LRef ft = L.LLVMGlobalGetValueType(f);
      printf("%s %d %u %d\n", air_name(f), L.LLVMIsDeclaration(f), L.LLVMCountParamTypes(ft), L.LLVMGetTypeKind(L.LLVMGetReturnType(ft)));
    }
    return 0;
  }
  if (!strcmp(argv[1], "specialize")) {
    char *why = NULL;
    if (air_specialize_refused(0, m, n, &why)) { printf("%s\n", why ? why : ""); return 6; }
    return 0;
  }
  if (!strcmp(argv[1], "width")) {
    char *why = NULL;
    printf("%u\n", air_matrix_width(m, n));
    gAirMatrix = 1;
    if (air_matrix_refused(0, m, n, &why)) { printf("%s\n", why ? why : ""); return 7; }
    return 0;
  }
  if (!strcmp(argv[1], "check") && argc == 4) {
    setenv("HAO_STANDIN_RUNTIME", argv[3], 1);
    char *why = NULL;
    if (air_unresolved(0, m, n, &why)) { printf("%s\n", why ? why : ""); return 4; }
    return 0;
  }
  return 2;
}
