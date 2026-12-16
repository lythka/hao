// Metal27 compile-reply cache (replycache.h). With 27's Metal a heavy compile blocks every other compile of its
// process: QuartzCore's generic fragment shader (CA::OGL FragmentShaderConfig) takes 81 s in OCLP's IGIL on the
// HD 4000, on WindowServer's compile thread, while WindowServer's main thread waits for the compiler queue, and the
// watchdog ends WindowServer (Setup never finishes). MetalOld's requests went to MTLCompilerService and OCLP's on-disk
// shader caches. So every successful reply is kept under a content key, and a request whose key is known is answered
// without loading a compiler.
//
// Profile (format 3): SHA-256 over "hao-metal27-profile-3", HAO_RC_FORMAT, the translator, the template's SHA-256, the
//   OS build (kern.osversion), the identity of Golden Gate's own Metal and GPUCompiler 32023 LLVM and Impl (kApple:
//   their LC_UUIDs, apple_uuid), the switches, the compiler stack's digest. Every request-independent input of a
//   reply, once per process; hao_rc_describe prints its parts and the digest ("profile HEX").
// Key: SHA-256 over "hao-metal27-reply-key-3", the profile, plugin-bound or not, the request type, for a plugin-bound
//   request its plugin path, the plugin file's identity (kind and identity as a stack component: the plugin a
//   service names compiles the request, whatever its path) and target data (length, SHA-256), then the request's
//   length and bytes. The stand-in keys 27's bytes, not the translated ones: the translations are a function of 27's
//   bytes, the translator, the template, the switches and (type 1: the AIR downgrade is a 31001 compile) the stack,
//   all in the key, and a hit must not pay for the downgrade.
// Stack digest: SHA-256 over "hao-metal27-stack-2" and, per kStack row, its label, the kind (0 absent, 1 code,
//   2 sha256) and the identity: the code identity of a signed x86_64 Mach-O (code_ident: its load commands and its
//   signature's page hashes, but the signature's own size; a patched file must be re-signed to load), else the
//   SHA-256 of the whole file (the IGIL bitcode). Measured once per process at the System paths: the headers and
//   CodeDirectories, and 13 MB of bitcode. A file that is not on disk but in the dyld shared cache (an image whose
//   shared-cache fold took it) counts with the identity the seed's stack.txt records for it (folded_ident).
// Entry (the file KEYHEX in a folder): "HAOREPL1", the key, u32 status (0), u32 error length, u64 reply length,
//   SHA-256 of error + reply, the error text, the reply. Anything that does not check (type, size, magic, key, status,
//   hash) is ignored: the caller compiles as before. Only status-0 replies are kept.
// Folders: (1) the seed HAO_RC_SEED, read-only (sealed System volume, readable from every sandbox that reads
//   /System; made on the build host by replyseed.py), (2) the process's own cache hao_rc_root() + "replies"
//   (DARWIN_USER_TEMP_DIR/org.hao.metal27/replies: the one folder 27's compiler-service sandbox lets the service read
//   and write), written atomically (temporary file named by pid and thread, rename: the service instances of one
//   user share it), at most 256 MB: no new entry once full.
// Switches (system build): root-owned files in HAO_RC_FLAGS (hao_rc_mode); no environment variable is read. The
//   test build reads HAO_REPLY_CACHE, HAO_REPLY_SEED, HAO_REPLY_CACHE_DIR, HAO_REPLY_ROOT, HAO_REPLY_CACHE_MB,
//   HAO_REPLY_FLAGS, and derives the profile of an image other than the running system, as that image's own
//   compiler service would (replyseed.py): HAO_REPLY_STACK_ROOT, the image's root, under which the stack, the plugin
//   and Golden Gate's on-disk images are measured; HAO_REPLY_OS, its OS build; HAO_REPLY_APPLE
//   ("NAME=UUIDHEX,..."), the shared-cache identity of a kApple image the image does not have on disk (its build's
//   own dyld cache). HAO_REPLY_STACK (64 hex digits) gives the stack digest instead of measuring it.
#include "replycache.h"
#include <CommonCrypto/CommonDigest.h>
#include <dirent.h>
#include <dlfcn.h>
#include <fcntl.h>
#include <limits.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <pthread.h>
#include <stdarg.h>
#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/sysctl.h>
#include <time.h>
#include <unistd.h>

void (*hao_rc_log)(const char *fmt, ...);
#define LOG(...) do { if (hao_rc_log) hao_rc_log(__VA_ARGS__); } while (0)
#define RC_REPLY_MAX ((uint64_t)256 << 20)

// The compiler stack (replyseed.py reads this table: one {label, System path} per line between the markers).
// REPLY-STACK-BEGIN
static const char *const kStack[][2] = {
  {"mtlcompiler-3802", "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/MTLCompiler"},
  {"mtlcompiler-3802-helper", "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/Libraries/libMTLCompilerHelper.dylib"},
  {"mtlcompiler-31001", "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/31001/MTLCompiler"},
  {"mtlcompiler-31001-helper", "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/31001/Libraries/libMTLCompilerHelper.dylib"},
  {"mtlcompiler-31001-systemshim", "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/31001/Libraries/LibSystemShim.dylib"},
  {"gpucompiler-3802-llvm", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libLLVM.dylib"},
  {"gpucompiler-3802", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libGPUCompiler.dylib"},
  {"gpucompiler-3802-impl", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libGPUCompilerImpl.dylib"},
  {"gpucompiler-3802-impllazy", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libGPUCompilerImplLazy.dylib"},
  {"gpucompiler-3802-composefilters", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libComposeFilters.dylib"},
  {"gpucompiler-31001-llvm", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libLLVM.dylib"},
  {"gpucompiler-31001-llvm-real", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_real.dylib"},
  {"gpucompiler-31001-llvm-helper", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib"},
  {"gpucompiler-31001", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libGPUCompiler.dylib"},
  {"gpucompiler-31001-impl", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libGPUCompilerImpl.dylib"},
  {"gpucompiler-31001-impllazy", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libGPUCompilerImplLazy.dylib"},
  {"gpucompiler-31001-utils", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libGPUCompilerUtils.dylib"},
  {"gpucompiler-31001-flatbuffers", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libllvm-flatbuffers.dylib"},
  {"gpucompiler-31001-lmdb", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libllvm-lmdb.dylib"},
  {"gpucompiler-31001-composefilters", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libComposeFilters.dylib"},
  {"compat", "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib"},
  {"plugin", "/System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/libMTLIntelCompilerPlugin.dylib"},
  {"igil", "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/MacOS/libIGIL-Metal.dylib"},
  {"igil-gpubundles", "/Library/GPUBundles/AppleIntelGraphicsShared.bundle/Contents/MacOS/libIGIL-Metal.dylib"},
  {"icbe", "/System/Library/Extensions/AppleIntelHD4000GraphicsGLDriver.bundle/Contents/MacOS/iCBE.dylib"},
  {"icbe-real", "/System/Library/Extensions/AppleIntelHD4000GraphicsGLDriver.bundle/Contents/MacOS/iCBE-real.dylib"},
  {"icbe-gpubundles", "/Library/GPUBundles/AppleIntelHD4000GraphicsGLDriver.bundle/Contents/MacOS/iCBE.dylib"},
  {"igil-runtime-split", "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split"},
  {"igil-runtime-split-gpubundles", "/Library/GPUBundles/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split"},
  {"igil-runtime-bc", "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.bc"},
  {"igil-runtime-reduced-bc", "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime-reduced.igil64.bc"},
};
// REPLY-STACK-END
#define NSTACK (sizeof kStack / sizeof kStack[0])

// Golden Gate's own images a reply depends on: Metal (27's reply handlers read every reply) and GPUCompiler 32023's
// LLVM and Impl (31001's fixIr reads 27's AIR with them). Each counts with its LC_UUID, as the process would load it:
// (1) the image loaded at exactly that path; else (3) the Mach-O on disk at that path, which dyld loads in place of
// the shared cache's copy (an image's Metal27: the pack's file, LC_UUID the cut's, 0A0F6749-... for 26B131,
// 0C728E18-... for 26C62, not Apple's 48F171CD-... / 12AD39CE-...); else (2) the one the process's dyld shared cache
// records for that path (dyld_shared_cache_iterate_text: nothing is loaded); else absent. A compiler service that has
// not loaded Metal yet and a client that has derive the same identity. 26B131's and 26C62's Metal and 32023 differ,
// so a reply is never served to a Metal or a 32023 other than the one it was made with, whatever kern.osversion says.
static const char *const kApple[][2] = {
  {"metal", "/System/Library/Frameworks/Metal.framework/Versions/A/Metal"},
  {"gpucompiler-32023-llvm", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/libLLVM.dylib"},
  {"gpucompiler-32023-impl", "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/libGPUCompilerImpl.dylib"},
};
#define NAPPLE (sizeof kApple / sizeof kApple[0])
static int header_uuid(const struct mach_header_64 *mh, uint8_t out[16]) {
  if (!mh || mh->magic != MH_MAGIC_64) return -1;
  const struct load_command *lc = (const void *)(mh + 1);
  for (uint32_t i = 0; i < mh->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize))
    if (lc->cmd == LC_UUID) { memcpy(out, ((const struct uuid_command *)lc)->uuid, 16); return 0; }
  return -1;
}
static uint32_t be32(const uint8_t *p);
static int pread_all(int fd, void *b, size_t n, off_t at);
// The LC_UUID of the x86_64 Mach-O at PATH (thin, or the slice of a fat file), read from its load commands: 0, or -1.
static int file_uuid(const char *path, uint8_t out[16]) {
  int fd = open(path, O_RDONLY | O_CLOEXEC); if (fd < 0) return -1;
  uint8_t h[8]; off_t base = 0; int r = -1;
  if (pread_all(fd, h, 8, 0)) goto done;
  if (be32(h) == 0xcafebabeu) {
    uint32_t nf = be32(h + 4); int found = 0;
    for (uint32_t k = 0; k < nf && k < 64 && !found; k++) {
      uint8_t a[20]; if (pread_all(fd, a, 20, 8 + 20 * (off_t)k)) goto done;
      if (be32(a) == 0x01000007u) { base = be32(a + 8); found = 1; }
    }
    if (!found) goto done;
  }
  struct mach_header_64 mh;
  if (pread_all(fd, &mh, sizeof mh, base) || mh.magic != MH_MAGIC_64 || mh.sizeofcmds > (1u << 24)) goto done;
  uint8_t *b = malloc(sizeof mh + mh.sizeofcmds);
  if (b && !pread_all(fd, b, sizeof mh + mh.sizeofcmds, base)) {
    const uint8_t *end = b + sizeof mh + mh.sizeofcmds, *at = b + sizeof mh;
    for (uint32_t i = 0; i < mh.ncmds && at + 8 <= end; i++) {
      struct load_command lc; memcpy(&lc, at, sizeof lc);
      if (lc.cmdsize < 8 || at + lc.cmdsize > end) break;
      if (lc.cmd == LC_UUID && lc.cmdsize >= sizeof(struct uuid_command)) { memcpy(out, at + 8, 16); r = 0; break; }
      at += lc.cmdsize;
    }
  }
  free(b);
done:
  close(fd);
  return r;
}
struct dsc_text_info { uint64_t version, load_unslid, text_size; uint8_t uuid[16]; const char *path; };
static int cache_uuid(uint8_t cache[16]) {
  int (*get)(uint8_t[16]) = (int (*)(uint8_t[16]))dlsym(RTLD_DEFAULT, "_dyld_get_shared_cache_uuid");
  return get && (get(cache) & 1) ? 0 : -1;
}
// 1 loaded, 3 on disk, 2 shared cache, 4 given (test build: HAO_REPLY_APPLE), 0 absent. ROOT (test build): the
// image's root; the running process's own images are not the image's then, so nothing loaded counts.
static int apple_uuid(const char *name, const char *path, const char *root, uint8_t out[16]) {
#ifndef HAO_RC_SYSTEM
  const char *given = getenv("HAO_REPLY_APPLE");
  size_t nl = strlen(name);
  for (const char *g = given; g && *g; ) {
    const char *e = strchr(g, ','); size_t n = e ? (size_t)(e - g) : strlen(g);
    if (n == nl + 33 && !strncmp(g, name, nl) && g[nl] == '=') {
      int ok = 1;
      for (int k = 0; k < 16 && ok; k++) { unsigned v; if (sscanf(g + nl + 1 + 2 * k, "%2x", &v) != 1) ok = 0; else out[k] = (uint8_t)v; }
      if (ok) return 4;
    }
    g = e ? e + 1 : NULL;
  }
#endif
  if (!*root)
    for (uint32_t i = 0; i < _dyld_image_count(); i++) {
      const char *nm = _dyld_get_image_name(i);
      if (nm && !strcmp(nm, path) && !header_uuid((const void *)_dyld_get_image_header(i), out)) return 1;
    }
  char p[PATH_MAX]; snprintf(p, sizeof p, "%s%s", root, path);
  if (!file_uuid(p, out)) return 3;
  int (*iter)(const uint8_t[16], void (^)(const struct dsc_text_info *)) =
    (int (*)(const uint8_t[16], void (^)(const struct dsc_text_info *)))dlsym(RTLD_DEFAULT, "dyld_shared_cache_iterate_text");
  uint8_t cache[16];
  if (!iter || cache_uuid(cache)) return 0;
  __block int found = 0;
  iter(cache, ^(const struct dsc_text_info *t) { if (!found && t->path && !strcmp(t->path, path)) { memcpy(out, t->uuid, 16); found = 2; } });
  return found;
}

void hao_rc_hex(const uint8_t *b, size_t n, char *out) { for (size_t k = 0; k < n; k++) snprintf(out + 2 * k, 3, "%02x", b[k]); }
static uint32_t be32(const uint8_t *p) { return (uint32_t)p[0] << 24 | (uint32_t)p[1] << 16 | (uint32_t)p[2] << 8 | p[3]; }
static int pread_all(int fd, void *b, size_t n, off_t at) {
  for (size_t got = 0; got < n; ) { ssize_t r = pread(fd, (uint8_t *)b + got, n - got, at + (off_t)got); if (r <= 0) return -1; got += (size_t)r; }
  return 0;
}
static int sha_fd(int fd, uint8_t out[32]) {
  CC_SHA256_CTX c; CC_SHA256_Init(&c);
  uint8_t *buf = malloc(1 << 20); off_t at = 0;
  for (;;) { ssize_t r = pread(fd, buf, 1 << 20, at); if (r < 0) { free(buf); return -1; } if (!r) break; CC_SHA256_Update(&c, buf, (CC_LONG)r); at += r; }
  free(buf); CC_SHA256_Final(out, &c); return 0;
}
// The code identity of the x86_64 Mach-O in FD (thin, or a slice of a fat file): 1 and the identity, or 0 (not a
// Mach-O with a SHA-256 CodeDirectory). SHA-256 over "hao-code-1", the slice's header and load commands with the
// signature's size zeroed (LC_CODE_SIGNATURE datasize, __LINKEDIT filesize and vmsize), the rest of its first code
// page, the CodeDirectory's code limit, page size and slot count, and its hashes of every other code page. That is
// every byte the signature covers but the signature's own size: the builder VM's codesign reserves more space than
// the host's (pipeline/materialize.py), so a file signed in either place has one identity, and any other change of
// its bytes changes it.
static int code_ident(int fd, off_t size, uint8_t out[32]) {
  uint8_t h[8]; off_t base = 0, slen = size;
  if (size < 32 || pread_all(fd, h, 8, 0)) return 0;
  if (be32(h) == 0xcafebabeu) {  // fat
    uint32_t nf = be32(h + 4); int found = 0;
    if (nf > 64) return 0;
    for (uint32_t k = 0; k < nf && !found; k++) {
      uint8_t a[20]; if (pread_all(fd, a, 20, 8 + 20 * (off_t)k)) return 0;
      if (be32(a) == 0x01000007u) { base = be32(a + 8); slen = be32(a + 12); found = 1; }
    }
    if (!found || base + slen > size) return 0;
  }
  struct mach_header_64 mh;
  if (slen < (off_t)sizeof mh || pread_all(fd, &mh, sizeof mh, base) || mh.magic != MH_MAGIC_64 ||
      mh.sizeofcmds > (1u << 24) || (off_t)(sizeof mh + mh.sizeofcmds) > slen) return 0;
  size_t hn = sizeof mh + mh.sizeofcmds;
  uint8_t *hd = malloc(hn), *sb = NULL; int ok = 0;
  if (pread_all(fd, hd, hn, base)) goto done;
  uint32_t sigoff = 0, sigsz = 0;
  for (uint32_t k = 0, at = sizeof mh; k < mh.ncmds && at + 8 <= hn; k++) {
    struct load_command c; memcpy(&c, hd + at, sizeof c);
    if (c.cmdsize < 8 || at + c.cmdsize > hn) break;
    if (c.cmd == LC_CODE_SIGNATURE && c.cmdsize >= sizeof(struct linkedit_data_command)) {
      struct linkedit_data_command l; memcpy(&l, hd + at, sizeof l); sigoff = l.dataoff; sigsz = l.datasize;
      memset(hd + at + offsetof(struct linkedit_data_command, datasize), 0, 4);
    } else if (c.cmd == LC_SEGMENT_64 && c.cmdsize >= sizeof(struct segment_command_64)) {
      struct segment_command_64 g; memcpy(&g, hd + at, sizeof g);
      if (!strncmp(g.segname, SEG_LINKEDIT, 16)) {
        memset(hd + at + offsetof(struct segment_command_64, vmsize), 0, 8);
        memset(hd + at + offsetof(struct segment_command_64, filesize), 0, 8);
      }
    }
    at += c.cmdsize;
  }
  if (!sigsz || sigsz > (64u << 20) || (off_t)sigoff + sigsz > slen) goto done;
  sb = malloc(sigsz);
  if (pread_all(fd, sb, sigsz, base + sigoff) || sigsz < 12 || be32(sb) != 0xfade0cc0u) goto done;
  uint32_t count = be32(sb + 8), cd = 0;
  for (uint32_t k = 0; k < count && 12 + 8 * (size_t)(k + 1) <= sigsz && !cd; k++) {
    uint32_t type = be32(sb + 12 + 8 * k), off = be32(sb + 16 + 8 * k);
    if (!(type == 0 || (type >= 0x1000 && type < 0x1005))) continue;
    if ((size_t)off + 44 > sigsz || be32(sb + off) != 0xfade0c02u) continue;
    uint32_t len = be32(sb + off + 4);
    if (len >= 44 && (size_t)off + len <= sigsz && sb[off + 37] == 2 && sb[off + 36] == 32) cd = off;  // SHA-256
  }
  if (!cd) goto done;
  uint32_t len = be32(sb + cd + 4), hoff = be32(sb + cd + 16), nslots = be32(sb + cd + 28), limit = be32(sb + cd + 32);
  unsigned pshift = sb[cd + 39];
  if (pshift < 12 || pshift > 16 || !nslots || (uint64_t)hoff + 32ull * nslots > len || limit > sigoff) goto done;
  size_t page = (size_t)1 << pshift, first = limit < page ? limit : page;
  if (first < hn) goto done;
  uint8_t *rest = malloc(first - hn + 1);
  if (pread_all(fd, rest, first - hn, base + (off_t)hn)) { free(rest); goto done; }
  CC_SHA256_CTX c; CC_SHA256_Init(&c);
  CC_SHA256_Update(&c, "hao-code-1", 11);
  CC_SHA256_Update(&c, hd, (CC_LONG)hn); CC_SHA256_Update(&c, rest, (CC_LONG)(first - hn)); free(rest);
  uint32_t lp[3] = {limit, (uint32_t)page, nslots}; CC_SHA256_Update(&c, lp, 12);
  CC_SHA256_Update(&c, sb + cd + hoff + 32, (CC_LONG)(32 * (nslots - 1)));
  CC_SHA256_Final(out, &c);
  ok = 1;
done:
  free(hd); free(sb);
  return ok;
}
// 0 absent, 1 code identity, 2 whole file
static int ident_file(const char *path, uint8_t out[32]) {
  memset(out, 0, 32);
  int fd = open(path, O_RDONLY | O_CLOEXEC); if (fd < 0) return 0;
  struct stat st; int kind = 0;
  if (!fstat(fd, &st) && S_ISREG(st.st_mode)) {
    if (code_ident(fd, st.st_size, out)) kind = 1;
    else if (!sha_fd(fd, out)) kind = 2;
  }
  close(fd);
  return kind;
}
static const char *const kKind[] = {"absent", "code", "sha256"};
static int set_env(const char *k) { const char *v = getenv(k); return v && *v; }
#ifndef HAO_RC_SYSTEM
static int unhex(const char *s, uint8_t *b, size_t n) {
  if (!s || strlen(s) != 2 * n) return -1;
  for (size_t k = 0; k < n; k++) { unsigned v; if (sscanf(s + 2 * k, "%2x", &v) != 1) return -1; b[k] = (uint8_t)v; }
  return 0;
}
#endif

static const char *seed_dir(void);
// A stack file folded into the dyld shared cache (the image's shared-cache fold removes its providers from System):
// its identity as the seed recorded it, SEED/stack.txt ("LABEL code HEX" per line, replyseed.py). The seed sits on
// the sealed System volume, golden-gate-metal27-replies checked those identities against the image's files before the
// fold, and the fold checks the bytes it folds. 0, or -1 (not recorded: the component counts as absent).
static int folded_ident(const char *label, uint8_t out[32]) {
  const char *dir = seed_dir(); if (!dir) return -1;
  char p[PATH_MAX]; snprintf(p, sizeof p, "%s/stack.txt", dir);
  FILE *f = fopen(p, "r"); if (!f) return -1;
  char line[256], l[128], kind[16], hx[80]; int found = -1;
  while (found && fgets(line, sizeof line, f))
    if (sscanf(line, "%127s %15s %79s", l, kind, hx) == 3 && !strcmp(l, label) && !strcmp(kind, "code") &&
        strlen(hx) == 64) {
      found = 0;
      for (int k = 0; k < 32 && !found; k++) { unsigned v; if (sscanf(hx + 2 * k, "%2x", &v) != 1) found = -1; else out[k] = (uint8_t)v; }
    }
  fclose(f);
  return found;
}

static struct { int ok; uint8_t stack[32], tmpl[32], apple[32], profile[32]; char os[64], root[PATH_MAX], *translator, *sw, *text; } gK;

static const char *image_root(void) {
#ifndef HAO_RC_SYSTEM
  const char *r = getenv("HAO_REPLY_STACK_ROOT"); if (r) return r;
#endif
  return "";
}
static void profile_digest(void) {
  CC_SHA256_CTX c; CC_SHA256_Init(&c);
  uint32_t fmt = HAO_RC_FORMAT;
  CC_SHA256_Update(&c, "hao-metal27-profile-3", 22); CC_SHA256_Update(&c, &fmt, 4);
  CC_SHA256_Update(&c, gK.translator, (CC_LONG)strlen(gK.translator) + 1);
  CC_SHA256_Update(&c, gK.tmpl, 32);
  CC_SHA256_Update(&c, gK.os, (CC_LONG)strlen(gK.os) + 1);
  CC_SHA256_Update(&c, gK.apple, 32);
  CC_SHA256_Update(&c, gK.sw, (CC_LONG)strlen(gK.sw) + 1);
  CC_SHA256_Update(&c, gK.stack, 32);
  CC_SHA256_Final(gK.profile, &c);
}

int hao_rc_init(const char *translator, const uint8_t template_sha[32], const char *switches) {
  if (gK.ok) return 0;
  if (!translator || !template_sha || !switches) return -1;
  gK.translator = strdup(translator); gK.sw = strdup(switches); memcpy(gK.tmpl, template_sha, 32);
  snprintf(gK.root, sizeof gK.root, "%s", image_root());
  const char *root = gK.root;
  size_t on = sizeof gK.os; if (sysctlbyname("kern.osversion", gK.os, &on, NULL, 0)) snprintf(gK.os, sizeof gK.os, "?");
#ifndef HAO_RC_SYSTEM
  if (set_env("HAO_REPLY_OS")) snprintf(gK.os, sizeof gK.os, "%s", getenv("HAO_REPLY_OS"));
#endif
  size_t tn = 4096 + NSTACK * 200 + strlen(translator) + strlen(switches); gK.text = calloc(1, tn); size_t at = 0; char hx[65];
#define ADD(...) at += (size_t)snprintf(gK.text + at, at < tn ? tn - at : 0, __VA_ARGS__)
  hao_rc_hex(gK.tmpl, 32, hx);
  ADD("format %u\ntranslator %s\nos %s\nswitches %s\ntemplate %s\n", HAO_RC_FORMAT, translator, gK.os, switches, hx);
  {
    uint8_t cu[16]; char ch[33] = "none"; if (!cache_uuid(cu)) hao_rc_hex(cu, 16, ch);
    ADD("process-cache %s\n", ch);   // the running process's dyld shared cache: not a key part
  }
  {
    static const char *const how[] = {"absent", "loaded", "cache", "disk", "given"};
    CC_SHA256_CTX a; CC_SHA256_Init(&a); CC_SHA256_Update(&a, "hao-metal27-apple-1", 20);
    for (size_t k = 0; k < NAPPLE; k++) {
      uint8_t u[16] = {0}; int w = apple_uuid(kApple[k][0], kApple[k][1], root, u);
      CC_SHA256_Update(&a, kApple[k][0], (CC_LONG)strlen(kApple[k][0]) + 1); CC_SHA256_Update(&a, u, 16);
      char uh[33]; hao_rc_hex(u, 16, uh); ADD("apple %s %s %s\n", kApple[k][0], w ? uh : "absent", how[w]);
    }
    CC_SHA256_Final(gK.apple, &a);
  }
  int given = 0;
#ifndef HAO_RC_SYSTEM
  if (set_env("HAO_REPLY_STACK")) {
    if (unhex(getenv("HAO_REPLY_STACK"), gK.stack, 32)) { LOG("[replycache] HAO_REPLY_STACK is not 64 hex digits; cache off\n"); return -1; }
    ADD("stack %s (given)\n", getenv("HAO_REPLY_STACK"));
    given = 1;
  }
#endif
  if (!given) {
    struct timespec t0, t1; clock_gettime(CLOCK_MONOTONIC, &t0);
    CC_SHA256_CTX c; CC_SHA256_Init(&c);
    CC_SHA256_Update(&c, "hao-metal27-stack-2", 20);
    for (size_t k = 0; k < NSTACK; k++) {
      char p[PATH_MAX]; snprintf(p, sizeof p, "%s%s", root, kStack[k][1]);
      uint8_t id[32]; uint8_t kind = (uint8_t)ident_file(p, id); int folded = 0;
      if (!kind && !*root && _dyld_shared_cache_contains_path(kStack[k][1]) && !folded_ident(kStack[k][0], id)) {
        kind = 1; folded = 1;
      }
      CC_SHA256_Update(&c, kStack[k][0], (CC_LONG)strlen(kStack[k][0]) + 1);
      CC_SHA256_Update(&c, &kind, 1); CC_SHA256_Update(&c, id, 32);
      hao_rc_hex(id, 32, hx); ADD("component %s %s %s%s\n", kStack[k][0], kKind[kind], hx, folded ? " folded" : "");
    }
    CC_SHA256_Final(gK.stack, &c);
    hao_rc_hex(gK.stack, 32, hx); ADD("stack %s\n", hx);
    clock_gettime(CLOCK_MONOTONIC, &t1);
    LOG("[replycache] stack %s measured in %.1f ms\n", hx, (t1.tv_sec - t0.tv_sec) * 1e3 + (t1.tv_nsec - t0.tv_nsec) / 1e6);
  }
  profile_digest();
  hao_rc_hex(gK.profile, 32, hx); ADD("profile %s\n", hx);
#undef ADD
  gK.ok = 1;
  return 0;
}
const char *hao_rc_describe(void) { return gK.ok ? gK.text : NULL; }
int hao_rc_stack(uint8_t digest[32]) { if (!gK.ok) return -1; memcpy(digest, gK.stack, 32); return 0; }
int hao_rc_profile(uint8_t digest[32]) { if (!gK.ok) return -1; memcpy(digest, gK.profile, 32); return 0; }

// The plugin file a service names, as a stack component (kind, identity), measured once per path.
static struct { char *path; uint8_t kind, id[32]; } gPlug[8];
static void plugin_ident(const char *path, uint8_t *kind, uint8_t id[32]) {
  int k;
  for (k = 0; k < 8 && gPlug[k].path; k++)
    if (!strcmp(gPlug[k].path, path)) { *kind = gPlug[k].kind; memcpy(id, gPlug[k].id, 32); return; }
  char p[PATH_MAX]; snprintf(p, sizeof p, "%s%s", gK.root, path);
  *kind = (uint8_t)ident_file(p, id);
  if (k == 8) { k = 7; free(gPlug[k].path); }
  gPlug[k].path = strdup(path); gPlug[k].kind = *kind; memcpy(gPlug[k].id, id, 32);
}

int hao_rc_key(int bound, unsigned type, const char *plugin_path, const void *td, size_t tds, const void *d, size_t sz,
               uint8_t key[32]) {
  if (!gK.ok || (bound && !plugin_path)) return -1;
  CC_SHA256_CTX c; CC_SHA256_Init(&c);
  uint32_t bt[2] = {bound ? 1u : 0u, type};
  CC_SHA256_Update(&c, "hao-metal27-reply-key-3", 24); CC_SHA256_Update(&c, gK.profile, 32);
  CC_SHA256_Update(&c, bt, 8);
  if (bound) {
    uint64_t tl = td ? tds : 0; uint8_t th[32], pk, pid[32]; CC_SHA256(td ? td : "", (CC_LONG)tl, th);
    plugin_ident(plugin_path, &pk, pid);
    CC_SHA256_Update(&c, plugin_path, (CC_LONG)strlen(plugin_path) + 1);
    CC_SHA256_Update(&c, &pk, 1); CC_SHA256_Update(&c, pid, 32);
    CC_SHA256_Update(&c, &tl, 8); CC_SHA256_Update(&c, th, 32);
  }
  uint64_t n64 = sz; CC_SHA256_Update(&c, &n64, 8);
  for (size_t at = 0; at < sz; at += 1u << 30)
    CC_SHA256_Update(&c, (const uint8_t *)d + at, (CC_LONG)(sz - at < (1u << 30) ? sz - at : 1u << 30));
  CC_SHA256_Final(key, &c);
  return 0;
}

int hao_rc_flag(const char *name) {
#ifdef HAO_RC_SYSTEM
  const char *dir = HAO_RC_FLAGS; uid_t owner = 0;
#else
  const char *dir = getenv("HAO_REPLY_FLAGS"); uid_t owner = getuid();
  if (!dir || !*dir) return 0;
#endif
  char p[PATH_MAX]; struct stat st;
  snprintf(p, sizeof p, "%s/metal27-%s", dir, name);
  return !lstat(p, &st) && (S_ISREG(st.st_mode) || S_ISDIR(st.st_mode)) && st.st_uid == owner;
}
int hao_rc_mode(void) {
  if (hao_rc_flag("replies-off")) return 0;
  if (hao_rc_flag("replies-seed-only")) return 1;
  if (hao_rc_flag("replies-cache-only")) return 2;
#ifdef HAO_RC_SYSTEM
  return 3;
#else
  const char *v = getenv("HAO_REPLY_CACHE");
  if (!v || !*v || !strcmp(v, "1")) return 3;
  if (!strcmp(v, "seed")) return 1;
  if (!strcmp(v, "cache")) return 2;
  return 0;
#endif
}
static const char *seed_dir(void) {
#ifdef HAO_RC_SYSTEM
  return HAO_RC_SEED;
#else
  const char *e = getenv("HAO_REPLY_SEED");
  return e && *e ? e : NULL;
#endif
}
const char *hao_rc_root(void) {
  static char buf[PATH_MAX];
#ifdef HAO_RC_SYSTEM
  char base[PATH_MAX];
  if (!confstr(_CS_DARWIN_USER_TEMP_DIR, base, sizeof base) || !*base) return NULL;
  snprintf(buf, sizeof buf, "%s%s%s", base, base[strlen(base) - 1] == '/' ? "" : "/", HAO_RC_ROOT_SUB);
  return buf;
#else
  const char *e = getenv("HAO_REPLY_ROOT");
  if (!e || !*e) return NULL;
  snprintf(buf, sizeof buf, "%s%s", e, e[strlen(e) - 1] == '/' ? "" : "/");
  return buf;
#endif
}
static const char *cache_dir(void) {
  static char buf[PATH_MAX];
#ifndef HAO_RC_SYSTEM
  const char *e = getenv("HAO_REPLY_CACHE_DIR");
  if (e) return *e ? e : NULL;
#endif
  const char *r = hao_rc_root(); if (!r) return NULL;
  snprintf(buf, sizeof buf, "%sreplies", r);
  return buf;
}

#define ENTRY_HDR 88
static uint8_t *entry_read(const char *dir, const uint8_t key[32], size_t *len, char **err) {
  char hx[65], p[PATH_MAX]; hao_rc_hex(key, 32, hx); snprintf(p, sizeof p, "%s/%s", dir, hx);
  int fd = open(p, O_RDONLY | O_NOFOLLOW | O_CLOEXEC); if (fd < 0) return NULL;
  struct stat st; uint8_t h[ENTRY_HDR]; uint8_t *b = NULL;
  uint32_t status, el; uint64_t rl;
  if (fstat(fd, &st) || !S_ISREG(st.st_mode) || st.st_size < ENTRY_HDR || pread_all(fd, h, ENTRY_HDR, 0)) goto bad;
  memcpy(&status, h + 40, 4); memcpy(&el, h + 44, 4); memcpy(&rl, h + 48, 8);
  if (memcmp(h, "HAOREPL1", 8) || memcmp(h + 8, key, 32) || status || el > 65536 || rl > RC_REPLY_MAX ||
      (uint64_t)st.st_size != ENTRY_HDR + el + rl) goto bad;
  b = malloc(el + rl + 1);
  if (pread_all(fd, b, el + rl, ENTRY_HDR)) goto bad;
  uint8_t sum[32]; CC_SHA256(b, (CC_LONG)(el + rl), sum);
  if (memcmp(sum, h + 56, 32)) goto bad;
  close(fd);
  *err = el ? strndup((char *)b, el) : NULL;
  memmove(b, b + el, rl); *len = rl;
  return b;
bad:
  LOG("[replycache] entry %s does not check, ignored\n", p);
  free(b); close(fd); return NULL;
}
uint8_t *hao_rc_lookup(const uint8_t key[32], size_t *len, char **err, int *from) {
  return hao_rc_lookup_in(key, 3, len, err, from);
}
uint8_t *hao_rc_lookup_in(const uint8_t key[32], int where, size_t *len, char **err, int *from) {
  if (!gK.ok) return NULL;
  int mode = hao_rc_mode() & where;
  const char *dirs[2] = {mode & 1 ? seed_dir() : NULL, mode & 2 ? cache_dir() : NULL};
  for (int k = 0; k < 2; k++) {
    uint8_t *r = dirs[k] ? entry_read(dirs[k], key, len, err) : NULL;
    if (r) { if (from) *from = k + 1; return r; }
  }
  return NULL;
}

static void mkdirs(const char *dir, mode_t mode) {
  char p[PATH_MAX]; snprintf(p, sizeof p, "%s", dir);
  for (char *s = p + 1; *s; s++) if (*s == '/') { *s = 0; mkdir(p, mode); *s = '/'; }
  mkdir(p, mode);
}
static uint64_t cache_cap(void) {
#ifdef HAO_RC_SYSTEM
  const char *v = NULL;
#else
  const char *v = getenv("HAO_REPLY_CACHE_MB");
#endif
  long mb = v && *v ? strtol(v, NULL, 10) : 256; if (mb < 0) mb = 0;
  return (uint64_t)mb << 20;
}
static int64_t gCacheBytes = -1;  // the writable folder's size, counted once per process
static int64_t folder_bytes(const char *dir) {
  DIR *dd = opendir(dir); if (!dd) return 0;
  int64_t sum = 0; struct dirent *e;
  while ((e = readdir(dd))) {
    if (e->d_name[0] == '.') continue;
    char p[PATH_MAX]; struct stat st; snprintf(p, sizeof p, "%s/%s", dir, e->d_name);
    if (!lstat(p, &st) && S_ISREG(st.st_mode)) sum += st.st_size;
  }
  closedir(dd); return sum;
}
int hao_rc_store(const uint8_t key[32], const void *r, size_t rs, const char *err) {
  const char *dir = gK.ok && (hao_rc_mode() & 2) ? cache_dir() : NULL;
  if (!dir) return -1;
  size_t el = err ? strlen(err) : 0; if (el > 65536) el = 65536;
  if (rs > RC_REPLY_MAX) return -1;
  mkdirs(dir, 0700);
  if (gCacheBytes < 0) gCacheBytes = folder_bytes(dir);
  if ((uint64_t)gCacheBytes + ENTRY_HDR + el + rs > cache_cap()) { LOG("[replycache] %s is full\n", dir); return -1; }
  char hx[65], p[PATH_MAX], tmp[PATH_MAX]; hao_rc_hex(key, 32, hx);
  uint64_t t = 0; pthread_threadid_np(NULL, &t);
  snprintf(p, sizeof p, "%s/%s", dir, hx); snprintf(tmp, sizeof tmp, "%s/.%s.%d.%llu", dir, hx, getpid(), (unsigned long long)t);
  int fd = open(tmp, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0600); if (fd < 0) return -1;
  uint8_t h[ENTRY_HDR] = {0}; uint32_t z = 0, el32 = (uint32_t)el; uint64_t n64 = rs;
  memcpy(h, "HAOREPL1", 8); memcpy(h + 8, key, 32); memcpy(h + 40, &z, 4); memcpy(h + 44, &el32, 4); memcpy(h + 48, &n64, 8);
  CC_SHA256_CTX c; CC_SHA256_Init(&c); if (el) CC_SHA256_Update(&c, err, (CC_LONG)el); CC_SHA256_Update(&c, r, (CC_LONG)rs);
  CC_SHA256_Final(h + 56, &c);
  int ok = write(fd, h, ENTRY_HDR) == ENTRY_HDR;
  for (size_t at = 0; ok && at < el; ) { ssize_t w = write(fd, err + at, el - at); if (w <= 0) ok = 0; else at += (size_t)w; }
  for (size_t at = 0; ok && at < rs; ) { ssize_t w = write(fd, (const uint8_t *)r + at, rs - at); if (w <= 0) ok = 0; else at += (size_t)w; }
  if (close(fd)) ok = 0;
  if (!ok || rename(tmp, p)) { unlink(tmp); return -1; }
  gCacheBytes += (int64_t)(ENTRY_HDR + el + rs);
  return 0;
}
