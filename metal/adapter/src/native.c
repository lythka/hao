// The stand-in's second route (included by standin.c): devices whose compiler plugin is not a 3802 one compile with
// macOS 27's own MTLCompiler, as OCLP runs them on the OS's own compiler (its Skylake, Broadwell, Polaris, Vega and
// Navi patch sets install no compiler). 27's own MTLCompiler is replaced by the stand-in at Versions/3202x, so it is
// carried at a path of its own (NATIVE_PATH: cut from the build's own dyld cache, install name set to that path).
//
// Decided per compiler service, by its plugin (MTLCodeGenServiceSetPluginPath), never by process: a plugin built for
// MTLCompiler 3802 links GPUCompiler.framework/Versions/3802 (OCLP's HD 4000 and Haswell libMTLIntelCompilerPlugin,
// read from the plugin file's load commands, nothing loaded) and keeps the 3802 route; any other plugin (12.5's IGC
// plugin for Broadwell and Skylake, AMDShared) gets a service of 27's own compiler, which then takes that service's
// requests, plugin-bound and plugin-less, unchanged (27's AIR as it is). A plugin file that cannot be read keeps the
// 3802 route (whose SetPluginPath then answers for it); a plugin for 27's own compiler when that compiler cannot be
// loaded fails SetPluginPath and the service's requests (never sent to another compiler). Plugin-less requests a
// service sends before it names its plugin (a library from source) take the 3802 route's 31001. Where OCLP's 3802
// compiler is not installed (a 12.5 Intel/AMD pack), MTLCodeGenServiceCreate makes a service of 27's own compiler at
// once, and every request goes there. Native requests are not serialized by the stand-in (27's Metal calls 27's own
// compiler as it does without it).
//   HAO_MTLCOMPILER_NATIVE   27's own MTLCompiler (default NATIVE_PATH for the stand-in's own version)
//   HAO_STANDIN_NATIVE=0     every service keeps the 3802 route (A/B)
#define NATIVE_PATH "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/%s/Libraries/MTLCompilerOS.dylib"

#include <Block.h>
#include <libkern/OSByteOrder.h>
#include <mach-o/fat.h>
typedef void *(*create_t1)(void *);
// 27's own compiler: loaded once (gNativeOnce); its four entry points, all or none
static pthread_once_t gNativeOnce = PTHREAD_ONCE_INIT;
static void *gNativeH;
static struct { create_t1 create; void (*destroy)(void *); setpath_t setpath; build_t build; } gNF;
static int gNativeSeq;

// The services the stand-in knows (a list: no capacity). gNative guards the list and the requests in flight, and is
// held only to find, add, mark or unlink an entry: never across a call into a compiler or a reply handler.
// Every call that uses an entry's native service holds a reference (refs); Destroy retires the entry (no longer found
// by its handle) and the native service is destroyed when the last reference goes, after the work in flight.
//   h: the handle 27's Metal holds (a 3802 service, or the native service itself when own); n: its native service;
//   name: a copy of the process name 27's Metal gave MTLCodeGenServiceCreate (a std::string), for a native service
//   made later; refused: its plugin is for 27's own compiler, which could not take it: its requests fail (no other
//   compiler gets them)
static pthread_mutex_t gNative = PTHREAD_MUTEX_INITIALIZER;
struct nsvc { struct nsvc *next; void *h, *n, *name; int own, refused, refs, retired; };
static struct nsvc *gNS;
// a native request in flight: its first reply goes to 27's handler, any other is dropped; it holds its service until
// the compiler returned and replied
struct nreq { struct nreq *next; uint64_t id; struct nsvc *e; reply_t cb; int refs, delivered; unsigned st; };
static struct nreq *gNR;
static uint64_t gNRId;

static int native_off(void) { const char *v = getenv("HAO_STANDIN_NATIVE"); return v && !strcmp(v, "0"); }

// The stand-in's own MTLCompiler version (32023 or 32024), from where it was loaded
static const char *native_version(void) {
  Dl_info i;
  if (dladdr((void *)native_version, &i) && i.dli_fname && strstr(i.dli_fname, "/Versions/32024/")) return "32024";
  return "32023";
}
static void native_load_once(void) {
  char def[256]; snprintf(def, sizeof def, NATIVE_PATH, native_version());
  const char *p = env("HAO_MTLCOMPILER_NATIVE", def);
  void *h = dlopen(p, RTLD_NOW | RTLD_LOCAL);
  if (!h) { const char *e = dlerror(); note("27's own MTLCompiler %s not loaded: %s", p, e ? e : "-"); return; }
  static const char *const names[] = {"MTLCodeGenServiceCreate", "MTLCodeGenServiceDestroy",
                                      "MTLCodeGenServiceSetPluginPath", "MTLCodeGenServiceBuildRequest"};
  void *f[4];
  for (int k = 0; k < 4; k++) if (!(f[k] = dlsym(h, names[k]))) { note("27's own MTLCompiler has no %s", names[k]); return; }
  gNF.create = (create_t1)f[0]; gNF.destroy = (void (*)(void *))f[1]; gNF.setpath = (setpath_t)f[2]; gNF.build = (build_t)f[3];
  gNativeH = h;
  say("[standin] 27's own MTLCompiler %s\n", p);
}
static int native_load(void) { pthread_once(&gNativeOnce, native_load_once); return gNativeH != NULL; }

// 1 when the plugin file at PATH links GPUCompiler 3802 (an x86_64 Mach-O, thin or fat, read from its load commands);
// 0 when it does not; -1 when it cannot be read
static int plugin_links_3802(const char *path) {
  int fd = open(path, O_RDONLY);
  if (fd < 0) return -1;
  uint8_t *b = malloc(1 << 16); ssize_t n = b ? pread(fd, b, 1 << 16, 0) : -1;
  int r = -1; off_t base = 0;
  if (n >= 8 && OSSwapBigToHostInt32(*(uint32_t *)b) == FAT_MAGIC) {  // fat: the x86_64 slice
    uint32_t k = OSSwapBigToHostInt32(((uint32_t *)b)[1]);
    for (uint32_t j = 0; j < k && 8 + (j + 1) * sizeof(struct fat_arch) <= (size_t)n; j++) {
      const struct fat_arch *a = (const void *)(b + 8 + j * sizeof(struct fat_arch));
      if ((cpu_type_t)OSSwapBigToHostInt32((uint32_t)a->cputype) == CPU_TYPE_X86_64) base = OSSwapBigToHostInt32(a->offset);
    }
    n = base ? pread(fd, b, 1 << 16, base) : -1;
  }
  const struct mach_header_64 *mh = (const void *)b;
  if (n >= (ssize_t)sizeof *mh && mh->magic == MH_MAGIC_64 && sizeof *mh + mh->sizeofcmds <= (size_t)n) {
    r = 0;
    const struct load_command *lc = (const void *)(mh + 1);
    for (uint32_t i = 0; i < mh->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
      if (lc->cmdsize < sizeof *lc || (const uint8_t *)lc + lc->cmdsize > b + n) { r = -1; break; }
      if (lc->cmd != LC_LOAD_DYLIB && lc->cmd != LC_LOAD_WEAK_DYLIB && lc->cmd != LC_REEXPORT_DYLIB) continue;
      const struct dylib_command *dc = (const void *)lc;
      if (dc->dylib.name.offset >= lc->cmdsize) continue;
      const char *nm = (const char *)lc + dc->dylib.name.offset;
      if (strnstr(nm, "/GPUCompiler.framework/Versions/3802/", lc->cmdsize - dc->dylib.name.offset)) { r = 1; break; }
    }
  }
  free(b); close(fd);
  return r;
}

// The live entry of H with a reference taken (release it), or NULL
static struct nsvc *native_acquire(void *h) {
  pthread_mutex_lock(&gNative);
  struct nsvc *e = gNS;
  while (e && (e->h != h || e->retired || !h)) e = e->next;
  if (e) e->refs++;
  pthread_mutex_unlock(&gNative);
  return e;
}
static void native_free(struct nsvc *e) {  // unlinked, no reference left: its native service and name go
  static void (*dtor)(void *);
  if (e->n) gNF.destroy(e->n);
  if (e->name) {
    if (!dtor) dtor = (void (*)(void *))dlsym(RTLD_DEFAULT, "_ZNSt3__112basic_stringIcNS_11char_traitsIcEENS_9allocatorIcEEED1Ev");
    if (dtor) { dtor(e->name); free(e->name); }   // without libc++'s destructor the copy is left
  }
  free(e);
}
static void native_unlink(struct nsvc *e) {  // gNative held
  for (struct nsvc **p = &gNS; *p; p = &(*p)->next) if (*p == e) { *p = e->next; return; }
}
static void native_release(struct nsvc *e) {
  pthread_mutex_lock(&gNative);
  int last = --e->refs == 0 && e->retired;
  if (last) native_unlink(e);
  pthread_mutex_unlock(&gNative);
  if (last) native_free(e);
}
static struct nsvc *native_add(void *h, void *n, void *name, int own) {
  struct nsvc *e = calloc(1, sizeof *e);
  if (!e) fatal("no memory for the compiler service table");
  e->h = h; e->n = n; e->name = name; e->own = own;
  pthread_mutex_lock(&gNative);
  e->next = gNS; gNS = e;
  pthread_mutex_unlock(&gNative);
  return e;
}

// A copy of 27's std::string argument (libc++'s own copy constructor), kept for the service's lifetime
static void *name_copy(const void *name) {
  static void (*copy)(void *, const void *);
  if (!copy) copy = (void (*)(void *, const void *))dlsym(RTLD_DEFAULT, "_ZNSt3__112basic_stringIcNS_11char_traitsIcEENS_9allocatorIcEEEC1ERKS5_");
  void *c = name && copy ? calloc(1, 64) : NULL;
  if (c) copy(c, name);
  return c;
}
// MTLCodeGenServiceCreate of the 3802 route: the process name, for a native service its plugin may ask for
static void native_remember(void *h, const void *processName) {
  if (native_off() || !h) return;
  native_add(h, NULL, name_copy(processName), 0);
}
// MTLCodeGenServiceCreate: a native service when OCLP's 3802 compiler is not there (NULL: the 3802 route as before)
static void *native_create(void *processName) {
  struct stat st;
  if (native_off() || !stat(env("HAO_MTLCOMPILER_3802", P3802), &st)) return NULL;
  void *n = native_load() ? gNF.create(processName) : NULL;
  say("[standin] no 3802 compiler: 27's own service %p\n", n);
  if (!n) fatal("no 3802 compiler and 27's own MTLCompiler not usable");
  native_add(n, n, NULL, 1);
  return n;
}

// MTLCodeGenServiceSetPluginPath: 1 and *R when the service compiles natively (its plugin is not a 3802 one, or the
// service is native), 0 for the 3802 route. A plugin for 27's own compiler that it cannot take (the compiler not
// loaded, or no service made) gets *R = -1, and the service's requests fail: they never go to another compiler.
static int native_set_plugin(void *h, const char *p, const void *td, size_t tds, int *r) {
  if (native_off()) return 0;
  int links = p ? plugin_links_3802(p) : -1;
  struct nsvc *e = native_acquire(h);
  int own = e && e->own;
  if (!own && links != 0) { if (e) native_release(e); return 0; }
  if (!e) { e = native_add(h, NULL, NULL, 0); pthread_mutex_lock(&gNative); e->refs++; pthread_mutex_unlock(&gNative); }
  pthread_mutex_lock(&gNative);
  int make = !e->n && !e->refused;
  pthread_mutex_unlock(&gNative);
  if (make) {
    void *n = native_load() ? gNF.create(e->name) : NULL;
    pthread_mutex_lock(&gNative);
    if (!e->n && n) { e->n = n; n = NULL; }
    else if (!e->n) e->refused = 1;
    pthread_mutex_unlock(&gNative);
    if (n) gNF.destroy(n);  // another SetPluginPath of this service made one first
  }
  pthread_mutex_lock(&gNative);
  void *n = e->n;
  pthread_mutex_unlock(&gNative);
  if (!n) {
    native_release(e);
    note("plugin %s (no GPUCompiler 3802 link): 27's own compiler not available; SetPluginPath fails and the "
         "service's requests fail", p);
    *r = -1;
    return 1;
  }
  *r = gNF.setpath(n, p, td, tds);
  native_release(e);
  if (own && links == 1) note("plugin %s is built for MTLCompiler 3802, which is not installed: 27's own compiler gets it, "
                              "SetPluginPath -> %d", p, *r);
  else note("plugin %s (no GPUCompiler 3802 link): 27's own compiler, service %p -> %p, SetPluginPath -> %d", p, h, n, *r);
  return 1;
}

static struct nreq *native_req(uint64_t id) {  // gNative held
  struct nreq *q = gNR;
  while (q && q->id != id) q = q->next;
  return q;
}
static void native_req_free(void *v) {
  struct nreq *q = v;
  native_release(q->e);
  _Block_release(q->cb);
  free(q);
}
// The last put frees the request and releases its service: from inside a reply (the compiler replied after its
// BuildRequest returned) on another thread, so a service destroyed meanwhile goes after the compiler's reply call
static void native_req_put(struct nreq *q, int in_reply) {
  pthread_mutex_lock(&gNative);
  int last = --q->refs == 0;
  if (last) for (struct nreq **p = &gNR; *p; p = &(*p)->next) if (*p == q) { *p = q->next; break; }
  pthread_mutex_unlock(&gNative);
  if (!last) return;
  if (in_reply) dispatch_async_f(dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), q, native_req_free);
  else native_req_free(q);
}
// MTLCodeGenServiceBuildRequest: 1 when the service compiles natively (the request went to 27's own compiler, or was
// refused). Nothing is held while 27's compiler runs or 27's handler is called: the handler may compile again, make or
// destroy a service, on this thread or another. The handler gets the first reply only; the service stays until the
// compiler returned and replied (a reply may come after BuildRequest returned).
static int native_build(void *h, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  struct nsvc *e = native_acquire(h);
  if (!e) return 0;
  pthread_mutex_lock(&gNative);
  void *n = e->n; int refused = e->refused;
  pthread_mutex_unlock(&gNative);
  if (!n && !refused) { native_release(e); return 0; }  // the 3802 route
  int i = __atomic_add_fetch(&gNativeSeq, 1, __ATOMIC_RELAXED);
  if (!n) {
    native_release(e);
    say("[standin] native #%d type %u: refused (27's own compiler could not take the service's plugin)\n", i, type);
    cb(1, NULL, 0, "27's own Metal compiler could not take this GPU's compiler plugin");
    return 1;
  }
  struct nreq *q = calloc(1, sizeof *q);
  if (!q) fatal("no memory for a compile request");
  q->e = e; q->cb = (reply_t)_Block_copy(cb); q->refs = 2;
  pthread_mutex_lock(&gNative);
  uint64_t id = q->id = ++gNRId;
  q->next = gNR; gNR = q;
  pthread_mutex_unlock(&gNative);
  say("[standin] native #%d type %u plugin %d size %zu -> 27's own compiler\n", i, type, (int)plugin, sz);
  char tag[40]; snprintf(tag, sizeof tag, "native-req%u", type); dump(tag, i, d, sz);
  gNF.build(n, plugin, type, d, sz, ^(unsigned st, const void *r, size_t rs, const char *err) {
    pthread_mutex_lock(&gNative);
    struct nreq *x = native_req(id);
    int first = x && !x->delivered;
    if (first) { x->delivered = 1; x->st = st; }
    reply_t to = first ? x->cb : NULL;
    pthread_mutex_unlock(&gNative);
    if (!first) { say("[standin] native #%d: a second reply, dropped\n", i); dumplog(i, "native #%d second reply dropped\n", i); return; }
    say("[standin] native #%d reply status %u, %zu B%s%s\n", i, st, rs, err ? ": " : "", err ? err : "");
    char t2[40]; snprintf(t2, sizeof t2, "native-reply%u", type); dump(t2, i, r, rs);
    to(st, r, rs, err);
    native_req_put(x, 1);
  });
  pthread_mutex_lock(&gNative);
  int got = q->delivered ? (int)q->st : -1;
  pthread_mutex_unlock(&gNative);
  dumplog(i, "native #%d type=%u plugin=%d status=%d\n", i, type, (int)plugin, got);
  if (got < 0) say("[standin] native #%d: no reply yet when the compiler returned\n", i);
  native_req_put(q, 0);
  return 1;
}

// MTLCodeGenServiceDestroy: the native service goes too, once no call uses it; 1 when H was native only (no 3802
// service to destroy)
static int native_destroy(void *h) {
  pthread_mutex_lock(&gNative);
  struct nsvc *e = gNS;
  while (e && (e->h != h || e->retired || !h)) e = e->next;
  int own = e && e->own, now = e && !e->refs;
  if (e) e->retired = 1;
  if (now) native_unlink(e);
  pthread_mutex_unlock(&gNative);
  if (now) native_free(e);
  else if (e) say("[standin] service %p: destroyed when its work in flight is done\n", h);
  return own;
}
