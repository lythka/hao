// sandbox_probe: the installed reply cache (replycache.c with HAO_RC_SYSTEM) inside macOS 27's own MTLCompilerService
// sandbox, entered as the service enters it (MTLCompilerService<…>::initializeSandbox: user-dir suffix
// "com.apple.MTLCompilerService", _TMPDIR = realpath of DARWIN_USER_TEMP_DIR, the named profile
// com.apple.MTLCompilerService). Prints one line per step; stores one entry under a key made from TAG, reads it back,
// and removes it again (nothing is left behind). Then, for each PATH, what the service can do with that file:
// "load PATH: open ok|<error>, cache yes|no, dlopen loaded|<dlerror>" (cache: the path is an image of the process's
// dyld shared cache, so dlopen opens no file).
//   sandbox_probe TAG [PATH...]
// Exit 0: every step as expected; 1: a step failed; 2: the sandbox could not be entered.
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>
#include "../src/replycache.h"

extern int _set_user_dir_suffix(const char *);
extern bool _dyld_shared_cache_contains_path(const char *);
extern int sandbox_init_with_parameters(const char *profile, uint64_t flags, const char *const parameters[], char **err);
#define SANDBOX_NAMED 1

int main(int argc, char **argv) {
  if (argc < 2) return 2;
  char tmp[PATH_MAX], real[PATH_MAX], cache[PATH_MAX], p[PATH_MAX + 64];
  if (!_set_user_dir_suffix("com.apple.MTLCompilerService") || !confstr(_CS_DARWIN_USER_TEMP_DIR, tmp, sizeof tmp)) return 2;
  if ((mkdir(tmp, 0700) && errno != EEXIST) || !realpath(tmp, real)) return 2;
  const char *params[] = {"_TMPDIR", real, NULL}; char *err = NULL;
  if (sandbox_init_with_parameters("com.apple.MTLCompilerService", SANDBOX_NAMED, params, &err)) {
    printf("sandbox: %s\n", err ? err : "?"); return 2;
  }
  int bad = 0;
  // where the cache used to live: DARWIN_USER_CACHE_DIR (under the same suffix) is closed to the service
  if (confstr(_CS_DARWIN_USER_CACHE_DIR, cache, sizeof cache) > 1) {
    snprintf(p, sizeof p, "%sorg.hao.metal27", cache);
    int denied = mkdir(p, 0700) && errno == EPERM;
    printf("cache-dir-write %s\n", denied ? "denied" : "allowed");
    if (!denied) rmdir(p);
  } else printf("cache-dir-write denied\n");
  const char *root = hao_rc_root();
  printf("root %s\n", root ? root : "-");
  if (!root || strncmp(root, tmp, strlen(tmp))) bad = 1;
  uint8_t tsha[32] = {0}, key[32];
  if (hao_rc_init(argv[1], tsha, "sandbox-probe") || hao_rc_key(0, 15, NULL, NULL, 0, argv[1], strlen(argv[1]), key)) {
    printf("init failed\n"); return 1;
  }
  int stored = hao_rc_store(key, "reply", 5, NULL);
  printf("store %s\n", stored ? "failed" : "ok");
  size_t n = 0; char *e = NULL; int from = 0;
  uint8_t *r = hao_rc_lookup(key, &n, &e, &from);
  printf("lookup %s\n", r && n == 5 && !memcmp(r, "reply", 5) && from == 2 ? "hit" : "miss");
  if (stored || !r || from != 2) bad = 1;
  char hx[65]; hao_rc_hex(key, 32, hx);
  snprintf(p, sizeof p, "%sreplies/%s", root, hx);
  int removed = !unlink(p);
  snprintf(p, sizeof p, "%sreplies", root); rmdir(p);
  snprintf(p, sizeof p, "%s", root); rmdir(p);
  printf("remove %s\n", removed ? "ok" : strerror(errno));
  for (int a = 2; a < argc; a++) {
    int fd = open(argv[a], O_RDONLY | O_CLOEXEC), was = errno;
    if (fd >= 0) close(fd);
    void *h = dlopen(argv[a], RTLD_NOW | RTLD_LOCAL);
    printf("load %s: open %s, cache %s, dlopen %s\n", argv[a], fd >= 0 ? "ok" : strerror(was),
           _dyld_shared_cache_contains_path(argv[a]) ? "yes" : "no", h ? "loaded" : dlerror());
  }
  return bad || !removed;
}
