// The stand-in's second route (included by standin.c): devices whose compiler plugin is not a 3802 one compile with
// macOS 27's own MTLCompiler, as OCLP runs them on the OS's own compiler (its Skylake, Broadwell, Polaris, Vega and
// Navi patch sets install no compiler). 27's own MTLCompiler is replaced by the stand-in at Versions/3202x, so it is
// carried at a path of its own (NATIVE_PATH: cut from the build's own dyld cache, install name set to that path).
//
// Decided per compiler service, by its plugin (MTLCodeGenServiceSetPluginPath), never by process: a plugin built for
// MTLCompiler 3802 links GPUCompiler.framework/Versions/3802 (OCLP's HD 4000 and Haswell libMTLIntelCompilerPlugin,
// read from the plugin file's load commands, nothing loaded) and keeps the 3802 route; any other plugin (12.5's IGC
// plugin for Broadwell and Skylake, AMDShared) gets a service of 27's own compiler, which then takes that service's
// requests, plugin-bound and plugin-less, unchanged (27's AIR as it is). A plugin file that cannot be read, or 27's
// own compiler missing, keeps the 3802 route. Plugin-less requests a service sends before it names its plugin (a
// library from source) take the 3802 route's 31001. Where OCLP's 3802 compiler is not installed (a 12.5 Intel/AMD
// pack), MTLCodeGenServiceCreate makes a service of 27's own compiler at once, and every request goes there.
//   HAO_MTLCOMPILER_NATIVE   27's own MTLCompiler (default NATIVE_PATH for the stand-in's own version)
//   HAO_STANDIN_NATIVE=0     every service keeps the 3802 route (A/B)
#define NATIVE_PATH "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/%s/Libraries/MTLCompilerOS.dylib"

#include <libkern/OSByteOrder.h>
#include <mach-o/fat.h>
typedef void *(*create_t1)(void *);
static pthread_mutex_t gNative = PTHREAD_MUTEX_INITIALIZER;  // the table, loading, and one compile at a time
static void *gNativeH;
static int gNativeSeq;
// h: the handle 27's Metal holds (a 3802 service, or a native one when own); n: its native service; name: a copy of
// the process name 27's Metal gave MTLCodeGenServiceCreate (a std::string), for a native service made later
#define NSVC 64
static struct nsvc { void *h, *n; int own; void *name; } gNS[NSVC];

static int native_off(void) { const char *v = getenv("HAO_STANDIN_NATIVE"); return v && !strcmp(v, "0"); }

// The stand-in's own MTLCompiler version (32023 or 32024), from where it was loaded
static const char *native_version(void) {
  Dl_info i;
  if (dladdr((void *)native_version, &i) && i.dli_fname && strstr(i.dli_fname, "/Versions/32024/")) return "32024";
  return "32023";
}
static void *native_sym(const char *s) {
  if (!gNativeH) {
    char def[256]; snprintf(def, sizeof def, NATIVE_PATH, native_version());
    const char *p = env("HAO_MTLCOMPILER_NATIVE", def);
    gNativeH = dlopen(p, RTLD_NOW | RTLD_LOCAL);
    if (!gNativeH) { const char *e = dlerror(); note("27's own MTLCompiler %s not loaded: %s", p, e ? e : "-"); return NULL; }
    say("[standin] 27's own MTLCompiler %s\n", p);
  }
  void *f = dlsym(gNativeH, s);
  if (!f) note("27's own MTLCompiler has no %s", s);
  return f;
}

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

static struct nsvc *native_of(void *h) {
  for (int k = 0; k < NSVC; k++) if (gNS[k].h == h && h) return &gNS[k];
  return NULL;
}
static struct nsvc *native_slot(void *h) {
  struct nsvc *e = native_of(h);
  for (int k = 0; !e && k < NSVC; k++) if (!gNS[k].h) e = &gNS[k];
  if (e) e->h = h;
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
  pthread_mutex_lock(&gNative);
  struct nsvc *e = native_slot(h);
  if (e && !e->name) e->name = name_copy(processName);
  pthread_mutex_unlock(&gNative);
}
// MTLCodeGenServiceCreate: a native service when OCLP's 3802 compiler is not there (NULL: the 3802 route as before)
static void *native_create(void *processName) {
  struct stat st;
  if (native_off() || !stat(env("HAO_MTLCOMPILER_3802", P3802), &st)) return NULL;
  pthread_mutex_lock(&gNative);
  create_t1 c = (create_t1)native_sym("MTLCodeGenServiceCreate");
  void *n = c ? c(processName) : NULL;
  struct nsvc *e = n ? native_slot(n) : NULL;
  if (e) { e->n = n; e->own = 1; }
  pthread_mutex_unlock(&gNative);
  say("[standin] no 3802 compiler: 27's own service %p\n", n);
  if (!n) fatal("no 3802 compiler and 27's own MTLCompiler not usable");
  return n;
}

// MTLCodeGenServiceSetPluginPath: 1 and *R when the service compiles natively (its plugin is not a 3802 one, or the
// service is native), 0 for the 3802 route (also when 27's own compiler cannot be loaded: the 3802 route then answers
// as it did before this route existed)
static int native_set_plugin(void *h, const char *p, const void *td, size_t tds, int *r) {
  if (native_off()) return 0;
  pthread_mutex_lock(&gNative);
  struct nsvc *e = native_of(h);
  int links = p ? plugin_links_3802(p) : -1, own = e && e->own;
  if (!own && links != 0) { pthread_mutex_unlock(&gNative); return 0; }
  if (!own && e && !e->n) {
    create_t1 c = (create_t1)native_sym("MTLCodeGenServiceCreate");
    e->n = c ? c(e->name) : NULL;
  }
  if (!e || !e->n) {
    pthread_mutex_unlock(&gNative);
    note("plugin %s (no GPUCompiler 3802 link): 27's own compiler not available, the 3802 route keeps it", p);
    return 0;
  }
  setpath_t f = (setpath_t)native_sym("MTLCodeGenServiceSetPluginPath");
  *r = f ? f(e->n, p, td, tds) : -1;
  void *n = e->n;
  pthread_mutex_unlock(&gNative);
  if (own && links == 1) note("plugin %s is built for MTLCompiler 3802, which is not installed: 27's own compiler gets it, "
                              "SetPluginPath -> %d", p, *r);
  else note("plugin %s (no GPUCompiler 3802 link): 27's own compiler, service %p -> %p, SetPluginPath -> %d", p, h, n, *r);
  return 1;
}

// MTLCodeGenServiceBuildRequest: 1 when the service compiles natively (the request went to 27's own compiler)
static int native_build(void *h, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  pthread_mutex_lock(&gNative);
  struct nsvc *e = native_of(h);
  void *n = e ? e->n : NULL;
  build_t f = n ? (build_t)native_sym("MTLCodeGenServiceBuildRequest") : NULL;
  if (!f) { pthread_mutex_unlock(&gNative); return 0; }
  int i = __atomic_add_fetch(&gNativeSeq, 1, __ATOMIC_RELAXED);
  say("[standin] native #%d type %u plugin %d size %zu -> 27's own compiler\n", i, type, (int)plugin, sz);
  char tag[40]; snprintf(tag, sizeof tag, "native-req%u", type); dump(tag, i, d, sz);
  __block unsigned got = ~0u;
  f(n, plugin, type, d, sz, ^(unsigned st, const void *r, size_t rs, const char *err) {
    got = st;
    say("[standin] native #%d reply status %u, %zu B%s%s\n", i, st, rs, err ? ": " : "", err ? err : "");
    char t2[40]; snprintf(t2, sizeof t2, "native-reply%u", type); dump(t2, i, r, rs);
    cb(st, r, rs, err);
  });
  pthread_mutex_unlock(&gNative);
  dumplog(i, "native #%d type=%u plugin=%d status=%d\n", i, type, (int)plugin, got == ~0u ? -1 : (int)got);
  return 1;
}

// MTLCodeGenServiceDestroy: the native service goes too; 1 when H was native only (no 3802 service to destroy)
static int native_destroy(void *h) {
  pthread_mutex_lock(&gNative);
  struct nsvc *e = native_of(h);
  int own = e && e->own;
  if (e && e->n) { void (*f)(void *) = (void (*)(void *))native_sym("MTLCodeGenServiceDestroy"); if (f) f(e->n); }
  if (e) memset(e, 0, sizeof *e);   // the name copy is left (a few bytes per service)
  pthread_mutex_unlock(&gNative);
  return own;
}
