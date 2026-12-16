// Metal27 compile-reply cache: key derivation, the read-only seed, the writable cache, entry verification.
// Self-contained (CommonCrypto and libc only), so that the in-process stand-in (standin.c) and a compiler service can
// both use it. One cache per process, its calls serialized by the caller. See replycache.c for the key and the
// entry format; src/metal/adapter/replyseed.py builds the seed with the same key on the build host.
#ifndef HAO_REPLYCACHE_H
#define HAO_REPLYCACHE_H
#include <stddef.h>
#include <stdint.h>

#define HAO_RC_FORMAT 3u
// read-only, on the sealed System volume (not /System/Library/Caches: a firmlink to the Data volume)
#define HAO_RC_SEED "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies"
#define HAO_RC_ROOT_SUB "org.hao.metal27/"             // the writable root, under the process's DARWIN_USER_TEMP_DIR
#define HAO_RC_FLAGS "/private/var/db/hao"              // switches: root-owned files named metal27-SWITCH

// The request-independent part of the key, given once per process before any other call:
//   translator    what turns 27's request into the compilers' and their reply into 27's (the stand-in: the SHA-256
//                 of its sources); a different translator never shares a reply
//   template_sha  SHA-256 of the type-7 downgrade template it sends to 31001
//   switches      its settings that change a reply (text)
// Returns 0, or -1 (the cache stays off: every call below misses or does nothing).
int hao_rc_init(const char *translator, const uint8_t template_sha[32], const char *switches);

// The key of one request: PLUGIN_PATH and TARGET_DATA are what SetPluginPath gave the request's service
// (PLUGIN_PATH NULL: a plugin-less request); the plugin file's identity at that path is part of it. 0 and KEY, or -1.
int hao_rc_key(int bound, unsigned type, const char *plugin_path, const void *target_data, size_t target_size,
               const void *request, size_t size, uint8_t key[32]);

// Which folders: bit 1 the seed, bit 2 the process's own cache. System build: both, unless a switch file says
// otherwise (HAO_RC_FLAGS/metal27-replies-off: none, metal27-replies-seed-only, metal27-replies-cache-only); no
// environment variable is read (a compiler service gets none of its client's). Test build: HAO_REPLY_CACHE (unset or
// 1 both, seed, cache, 0 none).
int hao_rc_mode(void);
// A switch: HAO_RC_FLAGS/metal27-NAME exists (a file or folder, not a link) and belongs to root (the test build:
// HAO_REPLY_FLAGS names the folder, owned by the caller).
int hao_rc_flag(const char *name);
// The writable root, with a trailing slash: DARWIN_USER_TEMP_DIR + HAO_RC_ROOT_SUB of whoever runs this; the reply
// cache is its "replies/", the capture build writes "capture/". The installed stand-in runs in 27's
// MTLCompilerService, whose sandbox (com.apple.MTLCompilerService.sb) lets it write and read only its temporary folder
// (DARWIN_USER_TEMP_DIR under the service's user-dir suffix, the profile's _TMPDIR), not DARWIN_USER_CACHE_DIR; one
// such folder serves every instance of the service of one user. Test build: HAO_REPLY_ROOT. NULL: none.
const char *hao_rc_root(void);
// The reply for KEY (malloc'd, *len; *err malloc'd or NULL; *from 1 seed, 2 cache), or NULL: a miss, or an entry that
// does not check.
uint8_t *hao_rc_lookup(const uint8_t key[32], size_t *len, char **err, int *from);
// The same in the folders WHERE allows (bit 1 the seed, bit 2 the process's cache), within hao_rc_mode().
uint8_t *hao_rc_lookup_in(const uint8_t key[32], int where, size_t *len, char **err, int *from);
// Keep a successful reply (status 0) in the process's own cache. 0 kept, -1 not.
int hao_rc_store(const uint8_t key[32], const void *reply, size_t len, const char *err);

// The key's parts as text (format, translator, os, switches, template, Golden Gate's images, every stack component,
// the stack digest, the profile digest), the stack digest and the profile digest (every request-independent part of
// the key); NULL / -1 before a successful hao_rc_init.
const char *hao_rc_describe(void);
int hao_rc_stack(uint8_t digest[32]);
int hao_rc_profile(uint8_t digest[32]);
void hao_rc_hex(const uint8_t *b, size_t n, char *out);

// Diagnostics (printf-like); NULL: silent.
extern void (*hao_rc_log)(const char *fmt, ...);
#endif
