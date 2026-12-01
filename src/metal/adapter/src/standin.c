// MTLCompiler stand-in (x86_64), installed in the bundle as fw/MTLCompiler.framework/Versions/{32023,32024}/MTLCompiler.
// 27's Metal, on its in-process (monolithic) compiler connection, dlopens
// /System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3202x/MTLCompiler; DYLD_FRAMEWORK_PATH=<bundle>/fw
// makes that this file. It exports the four MTLCodeGenService* entry points and routes every request to OCLP's
// compilers, as MetalOld does (from the Q2 host test, q2proxy.c):
//   plugin-bound type 1 (backend): 27's AIR module -> OCLP 31001 downgrade (type 7, 13.2.1 framing, built from a
//     captured MetalOld template with 27's name and module spliced in) -> 27's own request with the downgraded module
//     -> OCLP 3802 + the Intel plugin;
//   plugin-less requests (13 frontend, 15 specialization, ...): to OCLP 31001 as they are (13: options translated).
//     31001 reads 27's AIR in every request type itself (OCLP's libLLVM_helper, fixIr), once its imports are bound
//     to 32023's own LLVM (helper_binds).
// Two builds (make.py): the test bundle's, and the installed one (-DHAO_STANDIN_INSTALLED -DHAO_TEMPLATE_INC=...), which
// is silent by default and carries the template; the routing is the same code.
// Paths (defaults are the OCLP files on a Golden Gate image; env overrides for the host test):
//   HAO_MTLCOMPILER_3802  /System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/MTLCompiler
//   HAO_MTLCOMPILER_31001 /System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/31001/MTLCompiler
//   HAO_LLVM_HELPER_31001 /System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib
//   HAO_31001_CWD         /  (directory for the fallback retry, see open_31001)
//   HAO_GPUCOMPILER_32023 /System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/ (see
//                         helper_binds; the native test's fakes)
//   HAO_DOWNGRADE_TEMPLATE  the type-7 template (required by the test bundle; the installed build carries its own)
//   HAO_STANDIN_LOG=1       installed build only: log to stderr (the test bundle always does)
//   HAO_STANDIN_DUMP        optional directory: every request/reply is written there, and log.txt (one line each)
//   /private/var/db/hao/metal27-dump  without the variable (WindowServer inherits none): when this directory exists,
//                           is owned by root and is not writable by others (unless sticky), the first 200 requests
//                           of each process are written there as PROG-PID-NNN.TAG, with PROG-PID.log (see dumpdir);
//                           a process that may not write there (WindowServer's sandbox) writes to /private/var/tmp
//                           as hao-metal27-PROG-PID-..., and the log lines also go to the unified log
//   HAO_FE_MODULE_CACHE     optional (test harness): directory for the 31001 frontend's module cache (see modcache)
//   HAO_STANDIN_ROUTE=3802  capture only (see passthrough)
//   HAO_STANDIN_REFLECTION=0  A/B: 3802's reflection to 27 unchanged (see reflection27)
//   HAO_METAL_COMPAT       the shader repair library bound into 3802 (see attach_compat); "0" leaves 3802 unbound (A/B)
// Render: 27 sends each stage of a render pipeline (vertex, fragment) as its own plugin-bound type-1 request, the
// same framing as compute, so the same downgrade + splice serves them (host replay, r3).
#include <dlfcn.h>
#include <errno.h>
#include <execinfo.h>
#include <fcntl.h>
#include <mach/mach.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <mach-o/nlist.h>
#include <dispatch/dispatch.h>
#include <CommonCrypto/CommonDigest.h>
#include <dirent.h>
#include <sys/mount.h>
#include <sys/mman.h>
#include <sys/sysctl.h>
#include <mach/mach_vm.h>
#include <sys/stat.h>
#include <time.h>
#include <pthread.h>
#include <unistd.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <stdarg.h>
#ifdef HAO_STANDIN_INSTALLED
#include <os/log.h>
#endif

// Logging. The test bundle (default build) logs every step to stderr. The installed build (-DHAO_STANDIN_INSTALLED,
// make.py installed: every Metal client on the system compiles through it, WindowServer included) is silent unless
// HAO_STANDIN_LOG=1, and sends a fatal error to the unified log too (subsystem org.hao.metal27).
static int verbose(void) {
#ifdef HAO_STANDIN_INSTALLED
  static int v = -1;  // racing first calls compute and store the same value
  if (__atomic_load_n(&v, __ATOMIC_RELAXED) < 0) { const char *e = getenv("HAO_STANDIN_LOG"); __atomic_store_n(&v, e && !strcmp(e, "1"), __ATOMIC_RELAXED); }
  return __atomic_load_n(&v, __ATOMIC_RELAXED);
#else
  return 1;
#endif
}
__attribute__((format(printf, 1, 2))) static void say(const char *fmt, ...) {
  if (!verbose()) return;
  va_list a; va_start(a, fmt); vfprintf(stderr, fmt, a); va_end(a);
}
__attribute__((format(printf, 1, 2), noreturn)) static void fatal(const char *fmt, ...) {
  char m[512]; va_list a; va_start(a, fmt); vsnprintf(m, sizeof m, fmt, a); va_end(a);
  fprintf(stderr, "[standin] FATAL %s\n", m); fflush(stderr);
#ifdef HAO_STANDIN_INSTALLED
  os_log_fault(os_log_create("org.hao.metal27", "standin"), "FATAL %{public}s", m);
#endif
  abort();
}

// The installed build carries its type-7 template (make.py writes HAO_TEMPLATE_INC from the framing in inputs.json:
// static const unsigned char kTemplate[] = {...};); HAO_DOWNGRADE_TEMPLATE still overrides it. The test bundle reads
// it from HAO_DOWNGRADE_TEMPLATE only.
#ifdef HAO_TEMPLATE_INC
#include HAO_TEMPLATE_INC
#endif

typedef void (^reply_t)(unsigned, const void *, size_t, const char *);
typedef void *(*create_t)(void);
typedef int (*setpath_t)(void *, const char *, const void *, size_t);
typedef void (*build_t)(void *, unsigned, unsigned, const void *, size_t, reply_t);

static const char *env(const char *k, const char *d) { const char *v = getenv(k); return v && *v ? v : d; }
#define P3802 "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/MTLCompiler"
#define P31001 "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/31001/MTLCompiler"

#define PHELPER31001 "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib"

// OCLP's 31001 libLLVM.dylib (payload 13.2.1-25) links libLLVM_helper.dylib by a RELATIVE path,
// "System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib" (no leading
// slash), and that is also the helper's install name. dyld resolves a relative load path against the current
// directory. MTLCompilerService runs with cwd "/", so it finds the helper; an app whose cwd is anything else gets
// "Library not loaded: System/Library/.../libLLVM_helper.dylib" (laptop run 1, 2026-11-12). Fix: load the helper by
// its absolute path first (its only initializer sets two trace flags, so loading it early changes nothing); dyld then
// binds libLLVM's relative load command to that already-loaded image by install name. Fallback, only if the 31001
// dlopen still fails: retry once with cwd = HAO_31001_CWD ("/", as in the service), then restore the cwd.
static int helper_binds(void *hh);
static void *open_31001(const char *path) {
  const char *hp = env("HAO_LLVM_HELPER_31001", PHELPER31001);
  void *hh = dlopen(hp, RTLD_NOW | RTLD_LOCAL);
  say("[standin] preload 31001 helper %s -> %p %s\n", hp, hh, hh ? "" : dlerror());
  void *h = dlopen(path, RTLD_NOW | RTLD_LOCAL);
  say("[standin] dlopen 31001 %s -> %p %s\n", path, h, h ? "" : dlerror());
  if (!h) {
    const char *root = env("HAO_31001_CWD", "/");
    int fd = open(".", O_RDONLY | O_CLOEXEC);
    if (fd >= 0 && chdir(root) == 0) {
      h = dlopen(path, RTLD_NOW | RTLD_LOCAL);
      say("[standin] dlopen 31001 retry with cwd %s -> %p %s\n", root, h, h ? "" : dlerror());
      if (fchdir(fd) != 0) say("[standin] WARNING could not restore the cwd\n");
    } else say("[standin] fallback: cannot chdir to %s\n", root);
    if (fd >= 0) close(fd);
  }
  if (h) helper_binds(hh ? hh : dlopen(hp, RTLD_NOW | RTLD_NOLOAD));
  return h;
}
static void service_plugin(void *s, const char *path, const void *td, size_t tds);
static void *open_or_die(const char *what, const char *path) {
  void *h;
  if (!strcmp(what, "31001")) h = open_31001(path);
  else {
    h = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    say("[standin] dlopen %s %s -> %p %s\n", what, path, h, h ? "" : dlerror());
  }
  if (!h) fatal("cannot load %s", what);
  return h;
}
// Walk every symbol pointer (__got, __la_symbol_ptr) of the image holding ANY: CB gets the symbol's C name from the
// indirect symbol table (no leading underscore; NULL when the image has none for that slot) and the slot's current
// value, and returns the new value, or NULL to leave it. Returns the number of slots written, or -1 when the image's
// tables cannot be read or a slot cannot be written.
typedef void *(*import_cb)(const char *name, void *cur, void *ctx);
static int rebind_imports(const void *any, import_cb cb, void *ctx) {
  Dl_info di;
  if (!dladdr(any, &di) || !di.dli_fbase) return -1;
  const struct mach_header_64 *mh = di.dli_fbase;
  if (mh->magic != MH_MAGIC_64) return -1;
  const struct symtab_command *st = NULL; const struct dysymtab_command *dst = NULL;
  const struct segment_command_64 *text = NULL, *linkedit = NULL;
  const struct load_command *lc = (const void *)(mh + 1);
  for (uint32_t i = 0; i < mh->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
    if (lc->cmd == LC_SYMTAB) st = (const void *)lc;
    else if (lc->cmd == LC_DYSYMTAB) dst = (const void *)lc;
    else if (lc->cmd == LC_SEGMENT_64) {
      const struct segment_command_64 *g = (const void *)lc;
      if (!strcmp(g->segname, SEG_TEXT)) text = g;
      else if (!strcmp(g->segname, SEG_LINKEDIT)) linkedit = g;
    }
  }
  if (!text) return -1;
  intptr_t slide = (intptr_t)mh - (intptr_t)text->vmaddr;
  int named = st && dst && linkedit && dst->nindirectsyms;
  const char *le = named ? (const char *)(linkedit->vmaddr + slide - linkedit->fileoff) : NULL;
  const struct nlist_64 *syms = named ? (const void *)(le + st->symoff) : NULL;
  const char *strs = named ? le + st->stroff : NULL;
  const uint32_t *ind = named ? (const void *)(le + dst->indirectsymoff) : NULL;
  int bound = 0;
  lc = (const void *)(mh + 1);
  for (uint32_t i = 0; i < mh->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
    if (lc->cmd != LC_SEGMENT_64) continue;
    const struct segment_command_64 *g = (const void *)lc;
    const struct section_64 *sec = (const void *)(g + 1);
    for (uint32_t j = 0; j < g->nsects; j++, sec++) {
      uint32_t type = sec->flags & SECTION_TYPE;
      if (type != S_NON_LAZY_SYMBOL_POINTERS && type != S_LAZY_SYMBOL_POINTERS) continue;
      void **slot = (void **)(sec->addr + slide);
      for (uint64_t k = 0; k < sec->size / sizeof(void *); k++) {
        const char *name = NULL;
        if (named && sec->reserved1 + k < dst->nindirectsyms) {
          uint32_t si = ind[sec->reserved1 + k];
          if (!(si & (INDIRECT_SYMBOL_LOCAL | INDIRECT_SYMBOL_ABS)) && si < st->nsyms) {
            const char *sn = strs + syms[si].n_un.n_strx;
            if (sn[0] == '_') name = sn + 1;
          }
        }
        void *to = cb(name, slot[k], ctx);
        if (!to) continue;
        vm_address_t a = (vm_address_t)&slot[k], base = a;
        vm_size_t size = 0; vm_region_basic_info_data_64_t info; mach_msg_type_number_t cnt = VM_REGION_BASIC_INFO_COUNT_64;
        mach_port_t obj = MACH_PORT_NULL;
        if (vm_region_64(mach_task_self(), &base, &size, VM_REGION_BASIC_INFO_64, (vm_region_info_t)&info, &cnt, &obj))
          return -1;
        vm_address_t page = trunc_page(a);
        if (!(info.protection & VM_PROT_WRITE) &&
            vm_protect(mach_task_self(), page, vm_page_size, 0, VM_PROT_READ | VM_PROT_WRITE | VM_PROT_COPY))
          return -1;
        slot[k] = to; bound++;
        if (!(info.protection & VM_PROT_WRITE)) vm_protect(mach_task_self(), page, vm_page_size, 0, info.protection);
      }
    }
  }
  return bound;
}
// Bind every import of symbol NAME in the image holding ANY to TO (the number of slots bound, or -1).
struct one_import { const char *name; void *to; };
static void *one_import_cb(const char *name, void *cur, void *ctx) {
  const struct one_import *o = ctx; (void)cur;
  return !name || strcmp(name, o->name) ? NULL : o->to;
}
static int rebind_import(const void *any, const char *name, void *to) {
  struct one_import o = {name, to};
  return rebind_imports(any, one_import_cb, &o);
}

// OCLP's 31001 libLLVM.dylib hands every module 31001 reads (getLazyBitcodeModule) to its libLLVM_helper's fixIr,
// which parses it with the system's own LLVM (GPUCompiler 32023: libLLVM, libGPUCompilerImpl), repairs it and writes
// it back as 31001 bitcode (32023's llvm::air::WriteBitcode31001ToFile); that is how 31001 reads 27's AIR. dyld binds
// weak definitions by coalescing: the first loaded image that defines the name wins. OCLP's 3802 libLLVM, loaded first
// (the stand-in creates the 3802 service before any request), defines many of the same LLVM names for its own, older
// layout, so the helper's coalesced bindings landed in 3802, among them SymbolTableListTraits<GlobalVariable>::
// addNodeToList (32023 libLLVM's; fixIr calls it when it adds a global, a constant sampler) and Function::
// getFunctionType (the helper's own weak definition, reading 32023's layout); 32023 libGPUCompilerImpl's
// addNodeToList too. fixIr then corrupted the 32023 module and 32023's writer faulted (laptop: WindowServer's first
// pipeline, CoreDisplay's GPUPass, a type-15 request; host replay: fc-coredisplay).
// Fix: after 31001 is loaded, every bound pointer of the helper and of 32023's libLLVM and libGPUCompilerImpl that
// points into an OCLP compiler image (Versions/3802/ or Versions/31001/, the helper excepted) is bound to the
// definition of the same name (the target's, by dladdr) in 32023's libLLVM, else libGPUCompilerImpl, else (the
// helper's pointers) the helper itself. A bound pointer can be in any section of a __DATA* or __AUTH* segment
// (__got, but also __data or __const: chained fixups and bind opcodes alike), so every 4-byte-aligned 8-byte value
// of those segments is read (4: the smallest chained-fixup stride; bind opcodes at other offsets are not covered).
// The count left is an independent re-walk: every value still inside any loaded OCLP image's mapped range.
// HAO_STANDIN_HELPER_BINDS=0 leaves them (A/B).
#define P32023LIBS "/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/"
struct range { uintptr_t lo, hi; int data; };  // data: a __DATA* or __AUTH* segment
struct binds32023 { const char *dir, *helper; void *h[3]; struct range oclp[256]; int noclp, moved, other; };
static int oclp_image(const char *path, const char *helper) {
  return path && strcmp(path, helper) && (strstr(path, "/Versions/3802/") || strstr(path, "/Versions/31001/"));
}
// 0: not in an OCLP image; 1: in one of its other segments (__TEXT...); 2: in one of its data segments
static int in_oclp(const struct binds32023 *b, uintptr_t v) {
  for (int k = 0; k < b->noclp; k++) if (v >= b->oclp[k].lo && v < b->oclp[k].hi) return 1 + b->oclp[k].data;
  return 0;
}
// The mapped segments (but __PAGEZERO) of every loaded OCLP image.
static void oclp_ranges(struct binds32023 *b) {
  b->noclp = 0;
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const struct mach_header_64 *mh = (const void *)_dyld_get_image_header(i);
    if (!mh || mh->magic != MH_MAGIC_64 || !oclp_image(_dyld_get_image_name(i), b->helper)) continue;
    intptr_t slide = _dyld_get_image_vmaddr_slide(i);
    const struct load_command *lc = (const void *)(mh + 1);
    for (uint32_t j = 0; j < mh->ncmds; j++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
      const struct segment_command_64 *g = (const void *)lc;
      if (lc->cmd != LC_SEGMENT_64 || !g->vmsize || !strcmp(g->segname, SEG_PAGEZERO) || b->noclp == 256) continue;
      b->oclp[b->noclp++] = (struct range){(uintptr_t)(g->vmaddr + slide), (uintptr_t)(g->vmaddr + slide + g->vmsize),
                                           !strncmp(g->segname, "__DATA", 6) || !strncmp(g->segname, "__AUTH", 6)};
    }
  }
}
// The 32023 (or helper) definition for a pointer CUR into an OCLP image: the start of a named symbol, or (DATA: CUR is
// in a data segment, e.g. a vtable's address point) a named data symbol plus the same offset. NULL: not a pointer
// that can be moved.
static void *to_32023(struct binds32023 *b, uintptr_t cur, int data) {
  Dl_info was;
  if (!dladdr((void *)cur, &was) || !was.dli_sname || !was.dli_saddr) return NULL;
  uintptr_t addend = cur - (uintptr_t)was.dli_saddr;
  if (addend && !data) return NULL;
  for (int k = 0; k < 3; k++) {
    void *want = b->h[k] ? dlsym(b->h[k], was.dli_sname) : NULL; Dl_info di;
    if (!want || !dladdr(want, &di) || !di.dli_fname) continue;
    const char *home = k < 2 ? b->dir : b->helper;
    if (strncmp(di.dli_fname, home, strlen(home))) continue;  // dlsym found it in a dependency, not this library
    say("[standin] LLVM pointer %s+%#lx: %s -> %s\n", was.dli_sname, (unsigned long)addend, was.dli_fname, di.dli_fname);
    return (char *)want + addend;
  }
  say("[standin] LLVM pointer %s: %s, no 32023 definition\n", was.dli_sname, was.dli_fname);
  return NULL;
}
static int put_word(void *at, void *v) {  // write a pointer-sized value, unaligned, into a possibly read-only page
  vm_address_t lo = trunc_page((vm_address_t)at), hi = round_page((vm_address_t)at + sizeof v);
  vm_address_t base = lo; vm_size_t size = 0; vm_region_basic_info_data_64_t info;
  mach_msg_type_number_t cnt = VM_REGION_BASIC_INFO_COUNT_64; mach_port_t obj = MACH_PORT_NULL;
  if (vm_region_64(mach_task_self(), &base, &size, VM_REGION_BASIC_INFO_64, (vm_region_info_t)&info, &cnt, &obj))
    return -1;
  int ro = !(info.protection & VM_PROT_WRITE) || base + size < hi;
  if (ro && vm_protect(mach_task_self(), lo, hi - lo, 0, VM_PROT_READ | VM_PROT_WRITE | VM_PROT_COPY)) return -1;
  memcpy(at, &v, sizeof v);
  if (ro) vm_protect(mach_task_self(), lo, hi - lo, 0, info.protection);
  return 0;
}
// Every 4-byte-aligned 8-byte value in the __DATA* and __AUTH* segments of image MH that lies in an OCLP image. FIX:
// rebound where to_32023 knows it (moved counted). Returns the count of values left that are pointers: at the start
// of an OCLP symbol, or inside an OCLP data segment; values inside OCLP code that are not a symbol's start (data
// constants that fall in its address range: no binding points into the middle of a function) go to b->other. -1 when a
// write fails.
static int walk_data(struct binds32023 *b, const struct mach_header_64 *mh, intptr_t slide, int fix) {
  int found = 0;
  const struct load_command *lc = (const void *)(mh + 1);
  for (uint32_t i = 0; i < mh->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
    const struct segment_command_64 *g = (const void *)lc;
    if (lc->cmd != LC_SEGMENT_64 || (strncmp(g->segname, "__DATA", 6) && strncmp(g->segname, "__AUTH", 6))) continue;
    const struct section_64 *sec = (const void *)(g + 1);
    for (uint32_t j = 0; j < g->nsects; j++, sec++) {
      uint32_t type = sec->flags & SECTION_TYPE;
      if (type == S_ZEROFILL || type == S_GB_ZEROFILL || type == S_THREAD_LOCAL_ZEROFILL || sec->size < 8) continue;
      uint8_t *p = (uint8_t *)(uintptr_t)(sec->addr + slide), *end = p + sec->size - 8;
      for (p = (uint8_t *)(((uintptr_t)p + 3) & ~(uintptr_t)3); p <= end; p += 4) {
        uintptr_t v; memcpy(&v, p, sizeof v);
        int where = in_oclp(b, v);
        if (!where) continue;
        void *to = fix ? to_32023(b, v, where == 2) : NULL;
        if (!to) {
          Dl_info t;
          if (!fix && where == 1 && !(dladdr((void *)v, &t) && t.dli_saddr && (uintptr_t)t.dli_saddr == v)) {
            b->other++; continue; }
          found++;
          if (!fix && verbose()) {
            Dl_info at, to_; int ka = dladdr(p, &at), kt = dladdr((void *)v, &to_);
            say("[standin] left: %s %s,%s+%#lx = %#lx -> %s %s+%#lx\n", ka && at.dli_fname ? at.dli_fname : "?",
                g->segname, sec->sectname, (unsigned long)((uintptr_t)p - (uintptr_t)(sec->addr + slide)), (unsigned long)v,
                kt && to_.dli_fname ? to_.dli_fname : "?", kt && to_.dli_sname ? to_.dli_sname : "?",
                (unsigned long)(kt && to_.dli_saddr ? v - (uintptr_t)to_.dli_saddr : 0));
          }
          continue;
        }
        if (put_word(p, to)) return -1;
        b->moved++;
      }
    }
  }
  return found;
}
static int helper_binds(void *hh) {
  const char *off = getenv("HAO_STANDIN_HELPER_BINDS");
  if (off && !strcmp(off, "0")) { say("[standin] helper binds: off (HAO_STANDIN_HELPER_BINDS=0)\n"); return 0; }
  void *fix = hh ? dlsym(hh, "_Z5fixIrP6NSData") : NULL;
  Dl_info hi;
  if (!fix || !dladdr(fix, &hi) || !hi.dli_fname) { say("[standin] helper binds: no fixIr in the helper, left as is\n"); return 0; }
  static struct binds32023 b;  // under the lock; too large for the stack of a compiler thread
  memset(&b, 0, sizeof b);
  b.dir = env("HAO_GPUCOMPILER_32023", P32023LIBS); b.helper = hi.dli_fname; b.h[2] = hh;
  char p[1024];
  snprintf(p, sizeof p, "%slibLLVM.dylib", b.dir); b.h[0] = dlopen(p, RTLD_NOW | RTLD_NOLOAD);
  snprintf(p, sizeof p, "%slibGPUCompilerImpl.dylib", b.dir); b.h[1] = dlopen(p, RTLD_NOW | RTLD_NOLOAD);
  oclp_ranges(&b);
  // the images: the helper, and 32023's libLLVM and libGPUCompilerImpl
  const struct mach_header_64 *imgs[3] = {NULL, NULL, NULL}; intptr_t slides[3] = {0, 0, 0};
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const char *nm = _dyld_get_image_name(i); int k = -1;
    if (!nm) continue;
    if (!strcmp(nm, b.helper)) k = 0;
    else if (!strncmp(nm, b.dir, strlen(b.dir)) && !strcmp(nm + strlen(b.dir), "libLLVM.dylib")) k = 1;
    else if (!strncmp(nm, b.dir, strlen(b.dir)) && !strcmp(nm + strlen(b.dir), "libGPUCompilerImpl.dylib")) k = 2;
    if (k >= 0) { imgs[k] = (const void *)_dyld_get_image_header(i); slides[k] = _dyld_get_image_vmaddr_slide(i); }
  }
  int scanned = 0, err = 0, left = 0;
  for (int k = 0; k < 3; k++) if (imgs[k]) { scanned++; if (walk_data(&b, imgs[k], slides[k], 1) < 0) err = 1; }
  for (int k = 0; k < 3; k++) if (imgs[k]) { int n = walk_data(&b, imgs[k], slides[k], 0); if (n < 0) err = 1; else left += n; }
  say("[standin] helper binds: %d image(s) scanned (%d OCLP segments), %d pointer(s) moved to 32023's own "
      "definitions; re-walk: %d value(s) still in OCLP images (%d constant(s) in OCLP code not at a symbol)%s\n",
      scanned, b.noclp, b.moved, left, b.other,
      err ? ", a write failed" : "");
#ifdef HAO_STANDIN_INSTALLED
  if (err || left || scanned < 3) os_log_error(os_log_create("org.hao.metal27", "standin"),
                                  "31001 helper binds: %d images, %d moved, %d left, error %d", scanned, b.moved, left, err);
#endif
  return err ? -1 : b.moved;
}

// Shader repairs (patches/metal-compiler-compat): src/cache/metallib's compat library repairs the AIR of every module
// 3802's Intel plugin compiles (runtime-generated shaders too: MPSGraph and Espresso for Live Text). Its dlsym
// interposer hands 3802 the repaired plugin entry. A library loaded this late does not interpose, so the stand-in
// loads it and binds 3802's own dlsym import to its compat_dlsym, the same code, before 3802 resolves the plugin
// entry. compat keeps its own checks (the plugin and LLVM images it was written for, else the real entry).
#define PCOMPAT "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib"
static void compat_note(const char *m) {
  say("[standin] compat: %s\n", m);
#ifdef HAO_STANDIN_INSTALLED
  os_log_error(os_log_create("org.hao.metal27", "standin"), "compat not attached: %{public}s", m);
#endif
}
static int attach_compat(void *h3802) {
  const char *p = env("HAO_METAL_COMPAT", PCOMPAT);
  if (!strcmp(p, "0")) { say("[standin] compat: off (HAO_METAL_COMPAT=0)\n"); return 0; }
  void *c = dlopen(p, RTLD_NOW | RTLD_LOCAL);
  if (!c) { compat_note(dlerror()); return -1; }
  void *f = dlsym(c, "compat_dlsym");
  void *any = dlsym(h3802, "MTLCodeGenServiceCreate");
  if (!f || !any) { compat_note("compat_dlsym or 3802's MTLCodeGenServiceCreate missing"); return -1; }
  int bound = rebind_import(any, "dlsym", f);
  if (bound <= 0) { compat_note("no dlsym import bound in 3802"); return -1; }
  say("[standin] compat: %s bound to %d dlsym import(s) of 3802\n", p, bound);
  return bound;
}

static void *g3802, *g31001, *gsvc31001;
static void *sym(void **h, const char *what, const char *path, const char *s) {
  if (!*h) { *h = open_or_die(what, path); if (!strcmp(what, "3802")) attach_compat(*h); }
  void *f = dlsym(*h, s);
  if (!f) fatal("%s lacks %s", what, s);
  return f;
}
#define S3802(s) sym(&g3802, "3802", env("HAO_MTLCOMPILER_3802", P3802), s)
#define S31001(s) sym(&g31001, "31001", env("HAO_MTLCOMPILER_31001", P31001), s)

static int n;
// HAO_STANDIN_ROUTE=3802: every request to OCLP's 3802 unchanged, only logged and dumped. For capturing what MetalOld
// itself sends (host control: the r38 replay runtime's MetalOld calls these entry points), never for 27's Metal.
static int passthrough(void) { const char *r = getenv("HAO_STANDIN_ROUTE"); return r && !strcmp(r, "3802"); }
// Where requests are dumped: HAO_STANDIN_DUMP (as before: NNN.TAG, no cap), else the trigger directory TRIGGER
// (PROG-PID-NNN.TAG, the first DUMP_CAP requests). Decided once per process. The trigger directory must be a real
// directory owned by root and not writable by others, or sticky (1777); files are created with O_EXCL|O_NOFOLLOW.
#ifndef TRIGGER
#define TRIGGER "/private/var/db/hao/metal27-dump"
#endif
#ifndef DUMP_FALLBACK
#define DUMP_FALLBACK "/private/var/tmp"  // WindowServer's sandbox lets it write only temporary folders
#endif
#ifndef TRIGGER_UID
#define TRIGGER_UID 0  // root; the native test builds with its own folder and uid
#endif
#define DUMP_CAP 200
static const char *gDumpDir; static int gDumpTrigger, gDumpFellBack; static char gDumpPrefix[256];
static pthread_once_t gDumpOnce = PTHREAD_ONCE_INIT;
static void dump_init(void) {
  const char *o = getenv("HAO_STANDIN_DUMP");
  if (o && *o) { gDumpDir = o; gDumpPrefix[0] = 0; return; }
  struct stat st;
  if (lstat(TRIGGER, &st) || !S_ISDIR(st.st_mode) || st.st_uid != TRIGGER_UID || ((st.st_mode & S_IWOTH) && !(st.st_mode & S_ISVTX)))
    return;
  gDumpDir = TRIGGER; gDumpTrigger = 1;
  snprintf(gDumpPrefix, sizeof gDumpPrefix, "%s-%d-", getprogname(), getpid());
}
static const char *dumpdir(int i) {
  pthread_once(&gDumpOnce, dump_init);
  return gDumpDir && (!gDumpTrigger || i <= DUMP_CAP) ? gDumpDir : NULL;
}
// Open NAME (made by FMT) in the dump folder. The trigger folder may exist and still be closed to this process
// (WindowServer's sandbox: no writes outside temporary folders): then, once per process, everything goes to
// DUMP_FALLBACK with "hao-metal27-" before each name, and the unified log says where.
static int dump_open(int flags, const char *name) {
  char fn[1024]; snprintf(fn, sizeof fn, "%s/%s%s", gDumpDir, gDumpFellBack ? "hao-metal27-" : "", name);
  int fd = open(fn, flags | O_NOFOLLOW | O_CLOEXEC, 0644);
  if (fd < 0 && gDumpTrigger && !gDumpFellBack && (errno == EPERM || errno == EACCES || errno == EROFS)) {
    gDumpFellBack = 1; gDumpDir = DUMP_FALLBACK;
#ifdef HAO_STANDIN_INSTALLED
    os_log_error(os_log_create("org.hao.metal27", "dump"), "dump folder closed to this process; writing to %{public}s",
                 DUMP_FALLBACK);
#endif
    return dump_open(flags, name);
  }
  return fd;
}
static void dump(const char *tag, int i, const void *p, size_t sz) {
  const char *o = dumpdir(i); if (!o || !p) return;
  char nm[512]; snprintf(nm, sizeof nm, "%s%03d.%s", gDumpPrefix, i, tag);
  int fd = dump_open(O_WRONLY | O_CREAT | O_TRUNC | (gDumpTrigger ? O_EXCL : 0), nm);
  if (fd < 0) return;
  for (size_t done = 0; done < sz; ) { ssize_t w = write(fd, (const char *)p + done, sz - done); if (w <= 0) break; done += (size_t)w; }
  close(fd);
}
// One line per request into DIR/log.txt (HAO_STANDIN_DUMP) or DIR/PROG-PID.log (trigger).
__attribute__((format(printf, 2, 3))) static void dumplog(int i, const char *fmt, ...) {
  const char *o = dumpdir(i); if (!o) return;
  char nm[512], line[1024];
  if (gDumpTrigger) snprintf(nm, sizeof nm, "%s-%d.log", getprogname(), getpid());
  else snprintf(nm, sizeof nm, "log.txt");
  va_list a; va_start(a, fmt); int n1 = vsnprintf(line, sizeof line, fmt, a); va_end(a);
  if (n1 < 0) return;
#ifdef HAO_STANDIN_INSTALLED
  if (gDumpTrigger) os_log(os_log_create("org.hao.metal27", "dump"), "%{public}s", line);  // even if no file can be written
#endif
  int fd = dump_open(O_WRONLY | O_CREAT | O_APPEND, nm);
  if (fd < 0) return;
  (void)!write(fd, line, (size_t)n1 < sizeof line ? (size_t)n1 : sizeof line - 1);
  close(fd);
}
static uint64_t now_ns(void) { return clock_gettime_nsec_np(CLOCK_UPTIME_RAW); }
static uint64_t tid(void) { uint64_t t = 0; pthread_threadid_np(NULL, &t); return t; }
static void bt(void) {
  if (!verbose()) return;
  void *a[32]; int k = backtrace(a, 32); char **s = backtrace_symbols(a, k);
  for (int i = 0; i < k; i++) say("[standin]   %s\n", s[i]);
  free(s);
}
static void *svc31001(void) {
  if (!gsvc31001) { gsvc31001 = ((create_t)S31001("MTLCodeGenServiceCreate"))();
    say("[standin] 31001 service %p\n", gsvc31001); }
  return gsvc31001;
}

// One call at a time (requests, and service creation, destruction and plugin path, which load and bind the
// compilers): 27's Metal compiles from several threads (pipeline creation, async completion handlers), and
// OCLP's 3802 and 31001 services were written for MTLCompilerService, which serializes. Recursive, in case a reply
// handler starts another compile on the same thread.
static pthread_mutex_t gLock;
static pthread_once_t gLockOnce = PTHREAD_ONCE_INIT;
static void lock_init(void) {
  pthread_mutexattr_t a; pthread_mutexattr_init(&a); pthread_mutexattr_settype(&a, PTHREAD_MUTEX_RECURSIVE);
  pthread_mutex_init(&gLock, &a); pthread_mutexattr_destroy(&a);
}
static void lock(void) { pthread_once(&gLockOnce, lock_init); pthread_mutex_lock(&gLock); }
static void unlock(void) { pthread_mutex_unlock(&gLock); }

__attribute__((visibility("default"))) void *MTLCodeGenServiceCreate(void *processName) {
  say("[standin] MTLCodeGenServiceCreate(%p) from:\n", processName); bt();
  lock();
  void *r = ((create_t)S3802("MTLCodeGenServiceCreate"))();  // 3802's Create takes no argument
  unlock();
  say("[standin] -> 3802 service %p\n", r);
  return r;
}
__attribute__((visibility("default"))) void MTLCodeGenServiceDestroy(void *s) {
  say("[standin] MTLCodeGenServiceDestroy(%p)\n", s);
  lock();
  ((void (*)(void *))S3802("MTLCodeGenServiceDestroy"))(s);
  unlock();
}
// One line to stderr (test bundle), the dump log and the unified log (installed build, error level: kept).
__attribute__((format(printf, 1, 2))) static void note(const char *fmt, ...) {
  char m[768]; va_list a; va_start(a, fmt); vsnprintf(m, sizeof m, fmt, a); va_end(a);
  say("[standin] %s\n", m);
  dumplog(0, "%s\n", m);
#ifdef HAO_STANDIN_INSTALLED
  os_log_error(os_log_create("org.hao.metal27", "standin"), "%{public}s", m);
#endif
}
#ifdef HAO_STANDIN_IGIL_DIAG
// OCLP's Intel plugin opens libIGIL-Metal in MTLCompilerCreate (MTLIntelCompiler::openIGILLibrary) through
// trusted_dlopen: libsystem_sandbox's gpu_bundle_is_path_trusted(path) must return 0, then dlopen(path, RTLD_LAZY |
// RTLD_GLOBAL); it asserts when both its paths fail. MetalOld ran the plugin in MTLCompilerService; with 27's Metal it
// runs in every process, and Language Chooser aborted there while WindowServer did not (laptop, same files).
// igil_check logs, once per process, what each step gives for the system path (unified log, org.hao.metal27 "igil",
// and the dump log): the file, gpu_bundle_is_path_trusted, rootless_check_trusted_class, and the stand-in's own
// dlopen with dlerror. Then the plugin is loaded by the stand-in first and its gpu_bundle_is_path_trusted import is
// bound to igil_trusted: a path under /System/Library/Extensions/ (libIGIL-Metal, and iCBE the plugin opens the same
// way) counts as trusted when it is a root-owned regular file, writable by no one else, on a read-only (sealed
// system) volume; every other path gets libsystem_sandbox's answer.
// HAO_STANDIN_IGIL=0 leaves the plugin's import alone (A/B). Diagnostic build only (-DHAO_STANDIN_IGIL_DIAG): the
// cause of the failing dlopen is not known yet, and every kernel step it takes succeeds when run by hand.
#define SLE "/System/Library/Extensions/"
#define IGIL_SYSTEM "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/MacOS/libIGIL-Metal.dylib"
typedef int (*trusted_t)(const char *);
static trusted_t real_trusted(void) {
  static trusted_t f; if (!f) f = (trusted_t)dlsym(RTLD_DEFAULT, "gpu_bundle_is_path_trusted"); return f;
}
static int igil_protected(const char *p, char *why, size_t wn) {
  struct stat st; struct statfs fs;
  if (lstat(p, &st)) { snprintf(why, wn, "lstat errno %d", errno); return 0; }
  if (statfs(p, &fs)) { snprintf(why, wn, "statfs errno %d", errno); return 0; }
  snprintf(why, wn, "uid %u mode %o flags %#x on %s (%s)", st.st_uid, st.st_mode & 07777, st.st_flags,
           fs.f_mntonname, fs.f_flags & MNT_RDONLY ? "read-only" : "writable");
  return S_ISREG(st.st_mode) && st.st_uid == 0 && !(st.st_mode & 022) && (fs.f_flags & MNT_RDONLY);
}
static int igil_trusted(const char *p) {
  trusted_t f = real_trusted();
  int r = f ? f(p) : -1, t = r;
  char why[256] = "";
  if (r != 0 && p && !strncmp(p, SLE, sizeof SLE - 1) && !strstr(p, "/../") && igil_protected(p, why, sizeof why)) t = 0;
  note("plugin asks gpu_bundle_is_path_trusted(%s) = %d -> %d %s", p ? p : "-", r, t, why);
  return t;
}
// Diagnostic: dyld's own steps for PATH, one by one (span reservation, F_ADDFILESIGS_RETURN, F_CHECK_LV, mmap of
// __TEXT), each logged with its result.
static void igil_steps(const char *path) {
  int cpu = 0, sub = 0; size_t cl = sizeof cpu, sl = sizeof sub;
  sysctlbyname("sysctl.proc_cputype", &cpu, &cl, NULL, 0); sysctlbyname("sysctl.proc_cpusubtype", &sub, &sl, NULL, 0);
  int fd = open(path, O_RDONLY);
  if (fd < 0) { note("steps %s: open errno %d", path, errno); return; }
  uint8_t hb[16384]; ssize_t got = pread(fd, hb, sizeof hb, 0);
  const struct mach_header_64 *mh = (const void *)hb;
  if (got < (ssize_t)sizeof *mh || mh->magic != MH_MAGIC_64 || sizeof *mh + mh->sizeofcmds > (size_t)got) {
    note("steps %s: not a thin 64-bit Mach-O (read %zd)", path, got); close(fd); return; }
  uint64_t lo = UINT64_MAX, hi = 0, tfo = 0, tfs = 0; uint32_t sigoff = 0, sigsz = 0;
  const struct load_command *lc = (const void *)(mh + 1);
  for (uint32_t i = 0; i < mh->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
    if (lc->cmd == LC_SEGMENT_64) {
      const struct segment_command_64 *g = (const void *)lc;
      if (!strcmp(g->segname, "__PAGEZERO")) continue;
      if (g->vmaddr < lo) lo = g->vmaddr;
      if (g->vmaddr + g->vmsize > hi) hi = g->vmaddr + g->vmsize;
      if (!strcmp(g->segname, SEG_TEXT)) { tfo = g->fileoff; tfs = g->filesize; }
    } else if (lc->cmd == LC_CODE_SIGNATURE) {
      const struct linkedit_data_command *c = (const void *)lc; sigoff = c->dataoff; sigsz = c->datasize;
    }
  }
  mach_vm_address_t a = 0;
  kern_return_t kr = mach_vm_allocate(mach_task_self(), &a, hi - lo, VM_FLAGS_ANYWHERE);
  if (!kr) mach_vm_deallocate(mach_task_self(), a, hi - lo);
  fsignatures_t fs = {.fs_file_start = 0, .fs_blob_start = (void *)(uintptr_t)sigoff, .fs_blob_size = sigsz};
  int ar = fcntl(fd, F_ADDFILESIGS_RETURN, &fs), ae = ar ? errno : 0;
  char msg[512] = "";
  fchecklv_t lv = {.lv_file_start = 0, .lv_error_message_size = sizeof msg, .lv_error_message = msg};
  int vr = fcntl(fd, F_CHECK_LV, &lv), ve = vr ? errno : 0;
  void *m = mmap(NULL, tfs, PROT_READ | PROT_EXEC, MAP_PRIVATE, fd, (off_t)tfo); int me = m == MAP_FAILED ? errno : 0;
  if (m != MAP_FAILED) munmap(m, tfs);
  note("steps %s: proc cputype %#x/%#x; span %#llx (%#llx-%#llx) allocate %d at %#llx; signature %#x+%#x "
           "F_ADDFILESIGS_RETURN %d errno %d end %#llx; F_CHECK_LV %d errno %d '%s'; mmap __TEXT %#llx+%#llx %s errno %d",
           path, cpu, sub, hi - lo, lo, hi, kr, a, sigoff, sigsz, ar, ae, (unsigned long long)fs.fs_file_start, vr, ve,
           msg, tfo, tfs, me ? "FAILED" : "ok", me);
  // as dyld maps an image: reserve the whole span, then every segment with file data MAP_FIXED at its slid address
  // with its initial protection, in load-command order; each result logged
  a = 0;
  if (!mach_vm_allocate(mach_task_self(), &a, hi - lo, VM_FLAGS_ANYWHERE)) {
    char line[700]; size_t at = 0;
    lc = (const void *)(mh + 1);
    for (uint32_t i = 0; i < mh->ncmds; i++, lc = (const void *)((const char *)lc + lc->cmdsize)) {
      if (lc->cmd != LC_SEGMENT_64) continue;
      const struct segment_command_64 *g = (const void *)lc;
      if (!strcmp(g->segname, "__PAGEZERO") || !g->filesize) continue;
      void *want = (void *)(uintptr_t)(a + g->vmaddr - lo);
      void *r = mmap(want, g->filesize, g->initprot & 7, MAP_PRIVATE | MAP_FIXED, fd, (off_t)g->fileoff);
      int e = r == MAP_FAILED ? errno : 0;
      at += (size_t)snprintf(line + at, at < sizeof line ? sizeof line - at : 0, " %s(off %#llx+%#llx prot %d)=%s%s",
                             g->segname, g->fileoff, g->filesize, g->initprot, e ? "errno " : "ok",
                             e ? (e == EPERM ? "EPERM" : e == EACCES ? "EACCES" : e == EINVAL ? "EINVAL" : "?") : "");
    }
    mach_vm_deallocate(mach_task_self(), a, hi - lo);
    note("steps %s: dyld-style map at %#llx:%s", path, a, line);
  }
  close(fd);
}
static void igil_check(const char *plugin) {
  static int done; if (done) return; done = 1;
  igil_steps(IGIL_SYSTEM);
  if (plugin) igil_steps(plugin);
  char why[256]; int prot = igil_protected(IGIL_SYSTEM, why, sizeof why);
  trusted_t f = real_trusted();
  int (*rl)(const char *, const char *) = (int (*)(const char *, const char *))dlsym(RTLD_DEFAULT, "rootless_check_trusted_class");
  void *pre = dlopen(IGIL_SYSTEM, RTLD_NOLOAD);
  note("pid %d uid %d %s: %s protected=%d; gpu_bundle_is_path_trusted = %d; rootless_check_trusted_class = %d; "
           "already loaded = %d", getpid(), getuid(), getprogname(), why, prot, f ? f(IGIL_SYSTEM) : -9,
           rl ? rl(IGIL_SYSTEM, "KernelExtensionManagement") : -9, pre != NULL);
  void *h = dlopen(IGIL_SYSTEM, RTLD_LAZY | RTLD_GLOBAL);
  const char *e = h ? NULL : dlerror();
  note("stand-in dlopen(%s) = %p %s", IGIL_SYSTEM, h, e ? e : "");
  const char *v = getenv("HAO_STANDIN_IGIL");
  if (v && !strcmp(v, "0")) return;
  void *ph = plugin ? dlopen(plugin, RTLD_LAZY | RTLD_LOCAL) : NULL;
  if (!ph) { const char *pe = dlerror(); note("plugin %s not loaded: %s", plugin ? plugin : "-", pe ? pe : "-"); return; }
  void *any = dlsym(ph, "MTLCompilerCreate");
  int n = any ? rebind_import(any, "gpu_bundle_is_path_trusted", (void *)igil_trusted) : -1;
  note("plugin %s: gpu_bundle_is_path_trusted import bound to the stand-in's check (%d slot(s))", plugin, n);
}
#endif
__attribute__((visibility("default"))) int MTLCodeGenServiceSetPluginPath(void *s, const char *p, const void *td, size_t tds) {
  say("[standin] SetPluginPath(%p, %s, targetData %zu B)\n", s, p ? p : "-", tds);
  dump("targetdata", 0, td, tds);
  lock();
#ifdef HAO_STANDIN_IGIL_DIAG
  igil_check(p);
#endif
  int r = ((setpath_t)S3802("MTLCodeGenServiceSetPluginPath"))(s, p, td, tds);
  service_plugin(s, p, td, tds);  // the reply key of its plugin-bound requests (reply cache)
  unlock();
  say("[standin] SetPluginPath -> %d\n", r);
  return r;
}

static uint8_t *readfile(const char *p, size_t *len) {
  FILE *f = fopen(p, "rb"); if (!f) return NULL;
  fseek(f, 0, SEEK_END); long l = ftell(f); fseek(f, 0, SEEK_SET);
  uint8_t *b = malloc(l); if (fread(b, 1, l, f) != (size_t)l) { fclose(f); free(b); return NULL; }
  fclose(f); *len = l; return b;
}
// Replace the name (words 22/23, optional) and module (words 24/25) of request R; shift header words that pointed at
// the old module end or the old total size. Same framing in 13.2.1 and 27: ... name | pad to 8 | module | tail.
static uint8_t *resplice(const uint8_t *r, size_t rsz, const uint8_t *nm, uint32_t nl, const uint8_t *mod, uint32_t ms, size_t *osz) {
  const uint32_t *w = (const uint32_t *)r; uint32_t no = w[22], ol = w[23], mo = w[24], oms = w[25];
  if (!nm) { nm = r + no; nl = ol; }
  if (rsz < 0x68 || mo != ((no + ol + 7) & ~7u) || (size_t)mo + oms > rsz) {
    say("[standin] unexpected layout: name %u+%u module %u+%u size %zu\n", no, ol, mo, oms, rsz); return NULL; }
  uint32_t nmo = (no + nl + 7) & ~7u, tail = (uint32_t)(rsz - mo - oms);
  *osz = nmo + ms + tail; uint8_t *o = calloc(1, *osz);
  memcpy(o, r, no); memcpy(o + no, nm, nl); memcpy(o + nmo, mod, ms); memcpy(o + nmo + ms, r + mo + oms, tail);
  uint32_t *ow = (uint32_t *)o; ow[23] = nl; ow[24] = nmo; ow[25] = ms;
  for (uint32_t k = 0; k < w[2] / 4; k++) { if (k >= 22 && k <= 25) continue;
    if (w[k] == mo + oms) ow[k] = nmo + ms; else if (w[k] == rsz) ow[k] = (uint32_t)*osz; }
  return o;
}
// The type-7 request for 27's type-1 request D: template T with D's function name and module spliced in.
static uint8_t *req7_for(const uint8_t *t, size_t tn, const void *d, size_t *qn) {
  const uint32_t *w = d;
  return resplice(t, tn, (const uint8_t *)d + w[22], w[23], (const uint8_t *)d + w[24], w[25], qn);
}
// The downgraded module in 31001's type-7 reply: u32 length at the offset in reply word 10, then the module.
static uint8_t *reply7_module(const void *r, size_t rs, uint32_t *mn) {
  if (rs < 48) return NULL;
  const uint32_t *rw = r; uint32_t bo = rw[10], bl;
  if ((size_t)bo + 4 > rs) return NULL;
  memcpy(&bl, (const uint8_t *)r + bo, 4);
  if ((size_t)bo + 4 + bl > rs) return NULL;
  uint8_t *m = malloc(bl); memcpy(m, (const uint8_t *)r + bo + 4, bl); *mn = bl;
  return m;
}
static int downgrade(int i, const void *d, size_t sz, uint8_t **mod, uint32_t *ms) {
  const char *tp = getenv("HAO_DOWNGRADE_TEMPLATE");
  if (tp && !*tp) tp = NULL;
  size_t tn; uint8_t *t = tp ? readfile(tp, &tn) : NULL;
#ifdef HAO_TEMPLATE_INC
  if (!t && !tp) { tn = sizeof kTemplate; t = malloc(tn); memcpy(t, kTemplate, tn); }
#endif
  if (!t) { say("[standin] no downgrade template (HAO_DOWNGRADE_TEMPLATE=%s)\n", tp ? tp : "unset"); return -1; }
  const uint32_t *w = d; size_t qn;
  uint8_t *q = req7_for(t, tn, d, &qn);
  free(t); if (!q) return -1;
  dump("req7", i, q, qn);
  say("[standin] #%d downgrade: type 7 to 31001, %zu B, module %u B, name %.*s\n", i, qn, w[25], (int)w[23], (const char *)d + w[22]);
  __block int ok = -1; __block uint8_t *m = NULL; __block uint32_t mn = 0;
  ((build_t)S31001("MTLCodeGenServiceBuildRequest"))(svc31001(), 0xffffffffu, 7, q, qn,
    ^(unsigned st, const void *r, size_t rs, const char *err) {
      say("[standin] #%d downgrade reply status=%u size=%zu err=%s\n", i, st, rs, err ? err : "-");
      dumplog(i, "#%d downgrade type=7 to 31001 size=%zu thread=%#llx status=%u reply=%zu err=%s\n", i, qn,
              (unsigned long long)tid(), st, rs, err ? err : "-");
      dump("reply7", i, r, rs);
      if (st == 0 && (m = reply7_module(r, rs, &mn))) ok = 0; });
  *mod = m; *ms = mn; return ok;  // q is not freed: the compiler may keep it (replies were synchronous on the host)
}

// Test harness only (run.sh sets HAO_FE_MODULE_CACHE): 27 puts -fmodules-cache-path="<user cache>/com.apple.metalfe"
// into a source (type 13) request, and OCLP's 31001 frontend writes its monolithic_metal .pcm there. run.sh's sandbox
// denies that write ("unable to open output file ... monolithic_metal-*.pcm", host replay of the laptop's own req13),
// so the path is moved into the run's own folder. Type-13 framing (27, accepted by 31001 as is): u64 source size,
// u64 options size, source, pad to 8, options (NUL-terminated). Only a request with exactly that layout is rewritten.
static uint8_t *modcache(int i, const uint8_t *r, size_t rsz, size_t *osz) {
  const char *dir = getenv("HAO_FE_MODULE_CACHE"); if (!dir || !*dir || rsz < 16) return NULL;
  uint64_t sl, ol; memcpy(&sl, r, 8); memcpy(&ol, r + 8, 8);
  size_t oo = (16 + sl + 7) & ~(size_t)7;
  if (sl > rsz || ol > rsz || oo + ol != rsz || !ol || r[rsz - 1]) {
    say("[standin] #%d type 13 layout not recognized (%llu/%llu/%zu): module cache left as is\n", i,
            (unsigned long long)sl, (unsigned long long)ol, rsz); return NULL; }
  static const char key[] = "-fmodules-cache-path=\"";
  const char *o = (const char *)r + oo, *k = strstr(o, key);
  if (!k) return NULL;
  const char *v = k + strlen(key), *q = strchr(v, '"'); if (!q) return NULL;
  size_t pre = (size_t)(v - o), dl = strlen(dir), post = ol - (size_t)(q - o);  // post includes the quote and NUL
  size_t nol = pre + dl + post; *osz = oo + nol;
  uint8_t *n = calloc(1, *osz); memcpy(n, r, oo); memcpy(n + 8, &(uint64_t){nol}, 8);
  memcpy(n + oo, o, pre); memcpy(n + oo + pre, dir, dl); memcpy(n + oo + pre + dl, q, post);
  say("[standin] #%d module cache %.*s -> %s (%zu -> %zu B)\n", i, (int)(q - v), v, dir, rsz, *osz);
  return n;
}

// Type 13 (frontend) for OCLP's 31001: 27's options the 13.x frontend rejects, rewritten in place (same length, space
// padded), then the module cache moved (modcache). Returns a new buffer; *osz is its size, *moved whether the module
// cache path was rewritten.
// The language standard: 27 sends the client's version (-std=metal4.1 for its own default; an app may ask for 3.1,
// 3.2, 4.0 ...), and the 13.x frontend knows none above 3.0, so any -std=metalM.N above 3.0 becomes -std=metal3.0
// (same length). Older versions and macos-metal* are left alone.
static void std30(int i, uint8_t *b, size_t sz) {
  static const char key[] = "-std=metal";
  size_t kl = sizeof key - 1;
  for (uint8_t *p = b; (p = memmem(p, sz - (size_t)(p - b), key, kl)); p += kl) {
    uint8_t *v = p + kl;
    if ((size_t)(v - b) + 3 > sz || v[0] < '0' || v[0] > '9' || v[1] != '.' || v[2] < '0' || v[2] > '9') continue;
    if ((size_t)(v - b) + 3 < sz && v[3] >= '0' && v[3] <= '9') continue;    /* not M.N */
    if (v[0] < '3' || (v[0] == '3' && v[2] == '0')) continue;
    say("[standin] #%d option -std=metal%c.%c -> '-std=metal3.0'\n", i, v[0], v[2]);
    v[0] = '3'; v[2] = '0';
  }
}
static uint8_t *translate13(int i, const void *d, size_t sz, size_t *osz, int *moved) {
  static const char *pairs[][2] = {{"-fmetal-math-mode=fast", "-ffast-math           "},
    {"-fmetal-math-fp32-functions=fast", "                                "}};
  uint8_t *copy = malloc(sz); memcpy(copy, d, sz);
  for (int k = 0; k < 2; k++) { uint8_t *hit = memmem(copy, sz, pairs[k][0], strlen(pairs[k][0]));
    if (hit) { memcpy(hit, pairs[k][1], strlen(pairs[k][1])); say("[standin] #%d option %s -> '%s'\n", i, pairs[k][0], pairs[k][1]); } }
  std30(i, copy, sz);
  size_t nsz; uint8_t *m = modcache(i, copy, sz, &nsz);
  *moved = m != NULL;
  if (m) { free(copy); *osz = nsz; return m; }
  *osz = sz; return copy;
}

// Type 15 (specialization) for OCLP's 31001: the specialized name. A request header holds u32 (offset, size) pairs
// into the request. 27 puts MTLFunctionDescriptor.specializedName (NUL-terminated) at the pair at 0xa8; 31001
// (MTLCompilerObject::getReadParametersFromRequest) reads it from the pair at 0x88, which 27 leaves 0. Unmoved,
// 31001 returns the function under its own name, 27's reply handler does not find the specialized name in it, frees
// the function's library object while holding its lock, and aborts ("Unlock of an os_unfair_lock not owned by
// current thread": WindowServer at first boot, QuartzCore's load_shader_function). The pair is copied to 0x88 only
// when 0x88 is empty and the name lies inside the request; returns a new buffer, or NULL when nothing changes.
enum { SPEC27 = 0xa8, SPEC13 = 0x88 };
static const char *spec_name(const uint8_t *d, size_t sz, unsigned at) {
  uint32_t o, l;
  if (sz < SPEC27 + 8) return NULL;
  memcpy(&o, d + at, 4); memcpy(&l, d + at + 4, 4);
  if (!l || o < SPEC27 + 8 || o > sz || l > sz - o || !memchr(d + o, 0, l)) return NULL;
  return (const char *)d + o;
}
static uint8_t *translate15(int i, const uint8_t *d, size_t sz) {
  const char *nm = spec_name(d, sz, SPEC27);
  if (!nm) return NULL;
  static const uint8_t zero[8];
  if (memcmp(d + SPEC13, zero, 8)) {
    say("[standin] #%d type 15: 31001's name slot is in use, specialized name %s not moved\n", i, nm); return NULL; }
  uint8_t *c = malloc(sz); memcpy(c, d, sz); memcpy(c + SPEC13, d + SPEC27, 8);
  say("[standin] #%d type 15: specialized name %s\n", i, nm);
  return c;
}

// Type 14 (function stitching: newLibraryWithStitchedDescriptor, CoreImage's filters) for OCLP's 31001. The request
// is a stream of 4-byte tags (read as little-endian u32) and values: 'dag ' and the graph as NUL-terminated text
// ("DAGS { NAME { NODE(...) : FUNCTION(...), ...; OUTPUT(...) : ...; } }", the grammar src/cache/shaders/lib/
// capture_dag.py reads), then the module count, then per module records ending with its bitcode, then trailing
// records. 31001 (MTLCompilerObject::stitchFunctionDag) reads a module's records as 'lprt' + NUL-terminated string
// (any number) then 'bitc' + u32 size + bytes, and aborts the process on any other tag. 27 puts a 'sahb' record
// (a 32-byte hash) before each module's 'bitc' (Language Chooser's CoreImage abort), and writes the count as 'fmun' +
// u32 (31001 reads a non-'airv' tag as a skipped word and the next u32 as the count: the same bytes work), and after
// the modules 'smun', 'rcsa', 'mftp', 'dira' records, which 31001 does not read (it stitches from the graph text
// and the modules). translate14 drops each 'sahb' record and keeps every other byte. Returns NULL, and the request
// is not sent, unless the whole module section parses: the graph text, 'fmun' or 'airv' + 3 u32 then the count,
// each module's records, every record inside the request.
#define TAG(a, b, c, d) ((uint32_t)(a) | (uint32_t)(b) << 8 | (uint32_t)(c) << 16 | (uint32_t)(d) << 24)
static uint8_t *translate14(int i, const uint8_t *d, size_t sz, size_t *osz) {
  size_t at = 0, n = 0, dropped = 0;
  uint32_t v;
#define U32(x) (at + 4 <= sz ? (memcpy(&(x), d + at, 4), at += 4, 1) : 0)
  if (!U32(v) || v != TAG(' ', 'g', 'a', 'd')) goto bad;
  { const uint8_t *e = memchr(d + at, 0, sz - at); if (!e) goto bad; at = (size_t)(e - d) + 1; }
  if (!U32(v)) goto bad;
  if (v == TAG('v', 'r', 'i', 'a')) { uint32_t x; if (!U32(x) || !U32(x) || !U32(x)) goto bad; }
  else if (v != TAG('f', 'm', 'u', 'n')) goto bad;
  uint32_t count; if (!U32(count) || count > 4096) goto bad;
  uint8_t *o = malloc(sz); size_t on = at; memcpy(o, d, at);
  for (uint32_t m = 0; m < count; m++) {
    for (;;) {
      size_t rec = at; uint32_t tag;
      if (!U32(tag)) { free(o); goto bad; }
      if (tag == TAG('s', 'a', 'h', 'b')) {
        if (sz - at < 32) { free(o); goto bad; }
        at += 32; dropped++; continue;
      }
      if (tag == TAG('l', 'p', 'r', 't')) {
        const uint8_t *e = memchr(d + at, 0, sz - at); if (!e) { free(o); goto bad; }
        at = (size_t)(e - d) + 1;
      } else if (tag == TAG('c', 't', 'i', 'b')) {
        uint32_t bs; if (!U32(bs) || bs > sz - at) { free(o); goto bad; }
        at += bs;
      } else { free(o); goto bad; }
      memcpy(o + on, d + rec, at - rec); on += at - rec;
      if (tag == TAG('c', 't', 'i', 'b')) break;
    }
    n++;
  }
  memcpy(o + on, d + at, sz - at); on += sz - at;
#undef U32
  say("[standin] #%d type 14: %zu module(s), %zu hash record(s) dropped (%zu -> %zu B)\n", i, n, dropped, sz, on);
  *osz = on; return o;
bad:
  say("[standin] #%d type 14: layout not recognised at byte %zu\n", i, at);
  return NULL;
}
// A type-14 request translate14 refused, kept for the host: the dump folder when this process may write there,
// else /private/var/tmp/hao-metal27-PROG-PID-NNN.req14 (WHERE says which, or "not written").
static void keep14(int i, const uint8_t *d, size_t sz, char *where, size_t wn) {
  const char *dirs[] = {"/private/var/db/hao/metal27-dump/", "/private/var/tmp/hao-metal27-"};
  int fd = -1;
  for (int k = 0; k < 2 && fd < 0; k++) {
    snprintf(where, wn, "%s%s-%d-%03d.req14", dirs[k], getprogname(), getpid(), i);
    fd = open(where, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, 0644);
  }
  if (fd < 0) { snprintf(where, wn, "not written"); return; }
  for (size_t w = 0; w < sz; ) { ssize_t r = write(fd, d + w, sz - w); if (r <= 0) break; w += (size_t)r; }
  close(fd);
}

// 3802's reflection, in 27's layout. A plugin-bound (type 1) reply is a list of sections: u64 count, then per
// section u64 type, u64 size, the data, padding to 8. Type 2 is the stage's reflection, "MTLPSBIN" + u32 version,
// which 27's Metal parses only when the pipeline asks for reflection (MTLPipelineOptionArgumentInfo; the image's
// libmetal-framebuffer hook does on every render pipeline). 3802 writes version 0x10001. For a vertex or compute
// function (Metal's input-stage reader) that is: ... arguments, u32, u32 END1, u32 count, stage-input attributes,
// then at END1 a second table: u32 END2, u32 count, count * 36 bytes; then at END2 u32, u32 length, that many bytes,
// and the end. MetalOld 306 reads the second table (when the reader's flag bit 20 is set) or skips it by END2. 27's
// reader (Metal 383) has no second table: after END1 it reads the u32 and the length, and aborts unless that ends the
// blob (laptop r3: every adapter render case aborted there, through the framebuffer hook; compute aborts the same way
// when it asks). The fragment reader is the same in both for version 0x10001. So the second table is cut out of an
// input-stage blob. The blob is recognized by its tail, from the end, and only when the whole structure checks: a
// u32 END1 (> its own position) whose target holds END2 = END1 + 8 + 36 * count, END2 + 8 + length = the blob size,
// and nothing else in the reply changes. Returns NULL when there is nothing to change.
static uint32_t rd32(const uint8_t *p) { uint32_t v; memcpy(&v, p, 4); return v; }
static uint64_t rd64(const uint8_t *p) { uint64_t v; memcpy(&v, p, 8); return v; }
// Input-stage blob B (n bytes): the offset END1 of its second table, its end END2 (*e2), or 0.
static size_t stage_table(const uint8_t *b, size_t n, size_t *e2) {
  if (n < 32 || memcmp(b, "MTLPSBIN", 8) || rd32(b + 8) != 0x10001) return 0;
  size_t found = 0, hits = 0;
  for (size_t q = 16; q + 8 <= n; q++) {
    uint64_t end2 = rd32(b + q), cnt = rd32(b + q + 4);
    if (end2 != q + 8 + 36 * cnt || end2 + 8 > n || end2 + 8 + rd32(b + end2 + 4) != n) continue;
    int pointed = 0;  // END1 itself, stored before the table (u32 END1, u32 count, attributes...)
    for (size_t p = 12; p + 4 <= q && !pointed; p++) pointed = rd32(b + p) == q;
    if (pointed) { found = q; *e2 = end2; hits++; }
  }
  return hits == 1 ? found : 0;
}
static uint8_t *reflection27(int i, const uint8_t *r, size_t rs, size_t *os) {
  if (rs < 8) return NULL;
  uint64_t count = rd64(r); size_t off = 8, cut_at = 0, cut = 0, sec = 0, e2 = 0;
  if (count == 0 || count > 64) return NULL;
  for (uint64_t k = 0; k < count; k++) {
    if (off + 16 > rs) return NULL;
    uint64_t type = rd64(r + off), size = rd64(r + off + 8);
    if (size > rs - off - 16) return NULL;
    size_t q;
    if (type == 2 && !cut && (q = stage_table(r + off + 16, size, &e2))) { sec = off; cut_at = off + 16 + q; cut = e2 - q; }
    off = (off + 16 + size + 7) & ~(size_t)7;
  }
  if (off != ((rs + 7) & ~(size_t)7)) return NULL;  // not this layout: the sections fill the reply
  if (!cut) return NULL;
  uint64_t size = rd64(r + sec + 8), nsize = size - cut;
  size_t old_end = (sec + 16 + size + 7) & ~(size_t)7, new_end = (sec + 16 + nsize + 7) & ~(size_t)7;
  if (old_end > rs) return NULL;
  *os = rs - (old_end - new_end);
  uint8_t *o = calloc(1, *os);
  memcpy(o, r, cut_at);
  memcpy(o + cut_at, r + cut_at + cut, sec + 16 + size - cut_at - cut);
  memcpy(o + sec + 8, &nsize, 8);
  memcpy(o + new_end, r + old_end, rs - old_end);
  say("[standin] #%d reflection: input-stage table at %zu (%zu B) cut for 27's reader, reply %zu -> %zu B\n",
          i, cut_at - sec - 16, cut, rs, *os);
  return o;
}
static int reflection_fix(void) { const char *v = getenv("HAO_STANDIN_REFLECTION"); return !v || strcmp(v, "0"); }

static void build(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb);
// Reply cache, and the capture build. With 27's Metal every compile runs in the calling process, one at a time
// (Metal27's serial compiler queue, the stand-in's lock). A heavy one blocks every other compile of the process:
// QuartzCore's generic fragment shader (CA::OGL FragmentShaderConfig) takes 81 s in OCLP's IGIL on the HD 4000, on
// WindowServer's compile thread, while WindowServer's main thread waits for the queue, and the watchdog ends
// WindowServer (Setup never finishes). MetalOld's requests went to MTLCompilerService and OCLP's on-disk shader
// caches. So every successful reply is kept under a content key, and a request whose key is known is answered from
// it without loading a compiler.
//
// Key: SHA-256 over
//   "hao-metal27-reply-key", REPLY_FORMAT, the stand-in's source (HAO_STANDIN_SOURCE_SHA256: SHA-256 of standin.c,
//   stamped by make.py: every change of what the stand-in sends to a compiler or delivers to 27 is in it), the type-7
//   downgrade template's SHA-256, the OS build (kern.osversion: Golden Gate's own GPUCompiler 32023 LLVM, which
//   31001's fixIr uses), the switches that change a reply (reflection27, stitching, helper binds, compat), the
//   compiler stack's digest (kStack: OCLP's 3802 and 31001 MTLCompiler and GPUCompiler libraries, metal-compiler-
//   compat, the Intel plugin, libIGIL-Metal and iCBE at both paths the plugin tries, the IGIL runtime bitcode; each by
//   ident_file), plugin-bound or not, the request type, for a plugin-bound request the plugin path and the target
//   data 27 gave SetPluginPath, then 27's request bytes.
//   27's bytes, not the translated ones: the translations are a function of 27's bytes, the stand-in's source, the
//   template, the switches and (type 1: the AIR downgrade is a 31001 compile) the stack, all in the key, and a hit
//   must not pay for the downgrade.
// ident_file: SHA-256 of the strongest CodeDirectory of the file's x86_64 Mach-O (its cdhash: the CodeDirectory holds
//   the hash of every page and of Info.plist, so any byte change of the signed file changes it; a patched file must be
//   re-signed to load), else SHA-256 of the whole file (the IGIL bitcode), else "absent". Reading a CodeDirectory is
//   a few hundred KB, so the stack costs one read per process (the bitcode files: 13 MB).
// Value: 27's reply as delivered (after reflection27 and the type-15 name check), only for status 0. An entry file
//   (KEYHEX in the folder): "HAOREPL1", the key, u32 status 0, u32 error length, u64 reply length, SHA-256 of error +
//   reply, the error text, the reply. Anything that does not check (size, magic, key, status, hash) is ignored and the
//   request compiles as before.
// Lookup: (a) the read-only seed /usr/lib/hao/metal27-replies (sealed System volume, readable from every sandbox
//   that reads /usr/lib; made on the build host by replyseed.py from captured requests), (b) the process's own cache,
//   DARWIN_USER_CACHE_DIR/org.hao.metal27/replies (WindowServer's sandbox allows it; an app's is in its container),
//   written atomically (temporary file, rename), at most HAO_STANDIN_REPLY_CACHE_MB (256) MB per folder: no new
//   entry once full.
// Switches: HAO_STANDIN_REPLY_CACHE=0 off, =seed only the seed, =cache only the process's cache (A/B).
//   HAO_STANDIN_REPLY_SEED / HAO_STANDIN_REPLY_CACHE_DIR name the folders (installed build: the seed only "" = none).
//   The installed build turns the cache off when an environment variable moves a compiler input (HAO_MTLCOMPILER_*,
//   HAO_LLVM_HELPER_31001, HAO_GPUCOMPILER_32023, HAO_DOWNGRADE_TEMPLATE, HAO_METAL_COMPAT other than 0,
//   HAO_STANDIN_ROUTE): the stack is measured at its System paths. The test build takes HAO_STANDIN_STACK (the stack
//   digest of the image's files, computed by replyseed.py) or measures kStack under HAO_STANDIN_STACK_ROOT.
// Capture build (-DHAO_STANDIN_CAPTURE, make.py capture): the cache is off and every request of every process is
//   written, with its key, before it compiles: PROG-PID-NNNNN.cap ("HAOCAP01", type, plugin, sequence, pid, key, stack
//   digest, sizes, program, plugin path, target data, 27's request), one line per request in PROG-PID.caplog (key,
//   status, reply size, ms) and the key's other parts in PROG-PID.stack. Folder: /private/var/db/hao/metal27-capture
//   (make it 1777, root-owned), else /private/var/tmp/hao-metal27-capture (WindowServer), else the process's own
//   temporary folder (DARWIN_USER_TEMP_DIR/hao-metal27-capture: app sandboxes).
#define REPLY_FORMAT 1u
#ifndef HAO_STANDIN_SOURCE_SHA256
#define HAO_STANDIN_SOURCE_SHA256 "unstamped"
#endif
#define REPLY_SEED "/usr/lib/hao/metal27-replies"
#define REPLY_CACHE_SUB "org.hao.metal27/replies"
#define REPLY_MAX ((uint64_t)256 << 20)  // one reply (the largest seen: 714 KB)
#ifndef CAPTURE_DIR
#define CAPTURE_DIR "/private/var/db/hao/metal27-capture"
#endif
#define CAPTURE_TMP "/private/var/tmp/hao-metal27-capture"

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
  {"icbe-gpubundles", "/Library/GPUBundles/AppleIntelHD4000GraphicsGLDriver.bundle/Contents/MacOS/iCBE.dylib"},
  {"igil-runtime-split", "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split"},
  {"igil-runtime-split-gpubundles", "/Library/GPUBundles/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split"},
  {"igil-runtime-bc", "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.bc"},
  {"igil-runtime-reduced-bc", "/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime-reduced.igil64.bc"},
};
// REPLY-STACK-END
#define NSTACK (sizeof kStack / sizeof kStack[0])

static uint32_t be32(const uint8_t *p) { return (uint32_t)p[0] << 24 | (uint32_t)p[1] << 16 | (uint32_t)p[2] << 8 | p[3]; }
static int pread_all(int fd, void *b, size_t n, off_t at) {
  for (size_t got = 0; got < n; ) { ssize_t r = pread(fd, (uint8_t *)b + got, n - got, at + (off_t)got); if (r <= 0) return -1; got += (size_t)r; }
  return 0;
}
static int sha_fd(int fd, uint8_t out[32]) {
  CC_SHA256_CTX c; CC_SHA256_Init(&c);
  static uint8_t buf[1 << 20];  // under the lock
  off_t at = 0;
  for (;;) { ssize_t r = pread(fd, buf, sizeof buf, at); if (r < 0) return -1; if (!r) break; CC_SHA256_Update(&c, buf, (CC_LONG)r); at += r; }
  CC_SHA256_Final(out, &c); return 0;
}
// The strongest CodeDirectory of the x86_64 Mach-O in FD (thin, or a slice of a fat file): 1 and its SHA-256, or 0.
static int cd_hash(int fd, off_t size, uint8_t out[32]) {
  uint8_t h[32]; off_t base = 0, slen = size;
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
  uint8_t *lc = malloc(mh.sizeofcmds ? mh.sizeofcmds : 1);
  if (pread_all(fd, lc, mh.sizeofcmds, base + (off_t)sizeof mh)) { free(lc); return 0; }
  uint32_t sigoff = 0, sigsz = 0;
  for (uint32_t k = 0, at = 0; k < mh.ncmds && at + 8 <= mh.sizeofcmds; k++) {
    struct load_command c; memcpy(&c, lc + at, sizeof c);
    if (c.cmdsize < 8 || at + c.cmdsize > mh.sizeofcmds) break;
    if (c.cmd == LC_CODE_SIGNATURE && c.cmdsize >= sizeof(struct linkedit_data_command)) {
      struct linkedit_data_command l; memcpy(&l, lc + at, sizeof l); sigoff = l.dataoff; sigsz = l.datasize; }
    at += c.cmdsize;
  }
  free(lc);
  if (!sigsz || sigsz > (64u << 20) || (off_t)sigoff + sigsz > slen) return 0;
  uint8_t *sb = malloc(sigsz);
  if (pread_all(fd, sb, sigsz, base + sigoff) || sigsz < 12 || be32(sb) != 0xfade0cc0u) { free(sb); return 0; }
  uint32_t count = be32(sb + 8); int best = -1; uint32_t bo = 0, bl = 0;
  for (uint32_t k = 0; k < count && 12 + 8 * (size_t)(k + 1) <= sigsz; k++) {
    uint32_t type = be32(sb + 12 + 8 * k), off = be32(sb + 16 + 8 * k);
    if (!(type == 0 || (type >= 0x1000 && type < 0x1005))) continue;
    if ((size_t)off + 40 > sigsz || be32(sb + off) != 0xfade0c02u) continue;
    uint32_t len = be32(sb + off + 4); if (len < 40 || (size_t)off + len > sigsz) continue;
    int ht = sb[off + 37], rank = ht == 2 ? 100 : ht;  // SHA-256 first, else the highest type
    if (rank > best) { best = rank; bo = off; bl = len; }
  }
  if (best >= 0) CC_SHA256(sb + bo, (CC_LONG)bl, out);
  free(sb);
  return best >= 0;
}
// 0 absent, 1 CodeDirectory, 2 whole file
static int ident_file(const char *path, uint8_t out[32]) {
  memset(out, 0, 32);
  int fd = open(path, O_RDONLY | O_CLOEXEC); if (fd < 0) return 0;
  struct stat st; int kind = 0;
  if (!fstat(fd, &st) && S_ISREG(st.st_mode)) {
    if (cd_hash(fd, st.st_size, out)) kind = 1;
    else if (!sha_fd(fd, out)) kind = 2;
  }
  close(fd);
  return kind;
}
static const char *const kKind[] = {"absent", "cd", "sha256"};
static void hex(const uint8_t *b, size_t n, char *out) { for (size_t k = 0; k < n; k++) snprintf(out + 2 * k, 3, "%02x", b[k]); }
__attribute__((unused)) static int unhex(const char *s, uint8_t *b, size_t n) {
  if (!s || strlen(s) != 2 * n) return -1;
  for (size_t k = 0; k < n; k++) { unsigned v; if (sscanf(s + 2 * k, "%2x", &v) != 1) return -1; b[k] = (uint8_t)v; }
  return 0;
}

// The key's parts that do not depend on the request, once per process (under the lock).
static struct { int done, ok; uint8_t stack[32], tmpl[32]; char os[64], sw[96]; char *text; } gK;
static int set_env(const char *k) { const char *v = getenv(k); return v && *v; }
static int moved_inputs(void) {
#ifdef HAO_STANDIN_INSTALLED
  static const char *const moved[] = {"HAO_MTLCOMPILER_3802", "HAO_MTLCOMPILER_31001", "HAO_LLVM_HELPER_31001",
                                      "HAO_GPUCOMPILER_32023", "HAO_DOWNGRADE_TEMPLATE", "HAO_STANDIN_ROUTE"};
  for (size_t k = 0; k < sizeof moved / sizeof moved[0]; k++) if (set_env(moved[k])) return 1;
  const char *c = getenv("HAO_METAL_COMPAT"); if (c && *c && strcmp(c, "0")) return 1;
#endif
  return 0;
}
static int template_sha(uint8_t out[32]) {
  const char *tp = getenv("HAO_DOWNGRADE_TEMPLATE");
  if (tp && *tp) { size_t tn; uint8_t *t = readfile(tp, &tn); if (!t) return -1; CC_SHA256(t, (CC_LONG)tn, out); free(t); return 0; }
#ifdef HAO_TEMPLATE_INC
  CC_SHA256(kTemplate, (CC_LONG)sizeof kTemplate, out); return 0;
#else
  return -1;
#endif
}
static int env_is(const char *k, const char *v) { const char *e = getenv(k); return e && !strcmp(e, v); }
static void key_parts(void) {
  if (gK.done) return;
  gK.done = 1;
  if (moved_inputs()) { say("[standin] reply cache: a compiler input is moved by the environment; cache off\n"); return; }
  if (template_sha(gK.tmpl)) { say("[standin] reply cache: no downgrade template; cache off\n"); return; }
  size_t on = sizeof gK.os; if (sysctlbyname("kern.osversion", gK.os, &on, NULL, 0)) snprintf(gK.os, sizeof gK.os, "?");
  snprintf(gK.sw, sizeof gK.sw, "reflection=%d stitch=%d binds=%d compat=%d", !env_is("HAO_STANDIN_REFLECTION", "0"),
           !env_is("HAO_STANDIN_STITCH", "1"), !env_is("HAO_STANDIN_HELPER_BINDS", "0"), !env_is("HAO_METAL_COMPAT", "0"));
  size_t tn = 4096 + NSTACK * 200; gK.text = calloc(1, tn); size_t at = 0;
#define ADD(...) at += (size_t)snprintf(gK.text + at, at < tn ? tn - at : 0, __VA_ARGS__)
  ADD("format %u\nsource %s\nos %s\nswitches %s\n", REPLY_FORMAT, HAO_STANDIN_SOURCE_SHA256, gK.os, gK.sw);
  char hx[65]; hex(gK.tmpl, 32, hx); ADD("template %s\n", hx);
#ifndef HAO_STANDIN_INSTALLED
  if (set_env("HAO_STANDIN_STACK")) {
    if (unhex(getenv("HAO_STANDIN_STACK"), gK.stack, 32)) { say("[standin] reply cache: HAO_STANDIN_STACK is not 64 hex digits; cache off\n"); return; }
    ADD("stack %s (given)\n", getenv("HAO_STANDIN_STACK"));
    gK.ok = 1; return;
  }
  const char *root = getenv("HAO_STANDIN_STACK_ROOT"); if (!root) root = "";
#else
  const char *root = "";
#endif
  CC_SHA256_CTX c; CC_SHA256_Init(&c);
  CC_SHA256_Update(&c, "hao-metal27-stack-1", 20);
  uint64_t t0 = now_ns();
  for (size_t k = 0; k < NSTACK; k++) {
    char p[PATH_MAX]; snprintf(p, sizeof p, "%s%s", root, kStack[k][1]);
    uint8_t id[32]; uint8_t kind = (uint8_t)ident_file(p, id);
    CC_SHA256_Update(&c, kStack[k][0], (CC_LONG)strlen(kStack[k][0]) + 1);
    CC_SHA256_Update(&c, &kind, 1); CC_SHA256_Update(&c, id, 32);
    hex(id, 32, hx); ADD("component %s %s %s\n", kStack[k][0], kKind[kind], hx);
  }
  CC_SHA256_Final(gK.stack, &c);
  hex(gK.stack, 32, hx); ADD("stack %s\n", hx);
#undef ADD
  say("[standin] reply cache: stack %s measured in %.1f ms\n", hx, (now_ns() - t0) / 1e6);
  gK.ok = 1;
}

// SetPluginPath per service: its plugin path and target data are part of the key of its plugin-bound requests.
static struct svcplug { void *svc; char *path; uint8_t *td; size_t tds; } gSvc[16];
static void service_plugin(void *s, const char *path, const void *td, size_t tds) {
  int k, free_at = -1;
  for (k = 0; k < 16 && gSvc[k].svc != s; k++) if (!gSvc[k].svc && free_at < 0) free_at = k;
  if (k == 16) k = free_at >= 0 ? free_at : 0;
  free(gSvc[k].path); free(gSvc[k].td);
  gSvc[k].svc = s; gSvc[k].path = strdup(path ? path : ""); gSvc[k].tds = td ? tds : 0;
  gSvc[k].td = malloc(gSvc[k].tds ? gSvc[k].tds : 1); if (gSvc[k].tds) memcpy(gSvc[k].td, td, gSvc[k].tds);
}
static const struct svcplug *service_of(void *s) {
  for (int k = 0; k < 16; k++) if (gSvc[k].svc == s) return &gSvc[k];
  return NULL;
}
// 0 and KEY, or -1 (no key: the cache is not used)
static int reply_key(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, uint8_t key[32]) {
  key_parts();
  if (!gK.ok) return -1;
  uint32_t bound = plugin != 0xffffffffu;
  const struct svcplug *sp = bound ? service_of(s) : NULL;
  if (bound && !sp) return -1;  // a plugin-bound request without SetPluginPath: not keyed
  CC_SHA256_CTX c; CC_SHA256_Init(&c);
  uint32_t fmt = REPLY_FORMAT;
  CC_SHA256_Update(&c, "hao-metal27-reply-key", 22); CC_SHA256_Update(&c, &fmt, 4);
  CC_SHA256_Update(&c, HAO_STANDIN_SOURCE_SHA256, (CC_LONG)strlen(HAO_STANDIN_SOURCE_SHA256) + 1);
  CC_SHA256_Update(&c, gK.tmpl, 32);
  CC_SHA256_Update(&c, gK.os, (CC_LONG)strlen(gK.os) + 1);
  CC_SHA256_Update(&c, gK.sw, (CC_LONG)strlen(gK.sw) + 1);
  CC_SHA256_Update(&c, gK.stack, 32);
  uint32_t bt_[2] = {bound, type}; CC_SHA256_Update(&c, bt_, 8);
  if (bound) {
    uint64_t tl = sp->tds; uint8_t th[32]; CC_SHA256(sp->td, (CC_LONG)sp->tds, th);
    CC_SHA256_Update(&c, sp->path, (CC_LONG)strlen(sp->path) + 1); CC_SHA256_Update(&c, &tl, 8); CC_SHA256_Update(&c, th, 32);
  }
  uint64_t n64 = sz; CC_SHA256_Update(&c, &n64, 8);
  for (size_t at = 0; at < sz; at += 1u << 30)
    CC_SHA256_Update(&c, (const uint8_t *)d + at, (CC_LONG)(sz - at < (1u << 30) ? sz - at : 1u << 30));
  CC_SHA256_Final(key, &c);
  return 0;
}

// Entries.
#define ENTRY_HDR 88
static uint8_t *entry_read(const char *dir, const uint8_t key[32], size_t *len, char **err) {
  char hx[65], p[PATH_MAX]; hex(key, 32, hx); snprintf(p, sizeof p, "%s/%s", dir, hx);
  int fd = open(p, O_RDONLY | O_NOFOLLOW | O_CLOEXEC); if (fd < 0) return NULL;
  struct stat st; uint8_t h[ENTRY_HDR]; uint8_t *b = NULL;
  uint32_t status, el; uint64_t rl;
  if (fstat(fd, &st) || !S_ISREG(st.st_mode) || st.st_size < ENTRY_HDR || pread_all(fd, h, ENTRY_HDR, 0)) goto bad;
  memcpy(&status, h + 40, 4); memcpy(&el, h + 44, 4); memcpy(&rl, h + 48, 8);
  if (memcmp(h, "HAOREPL1", 8) || memcmp(h + 8, key, 32) || status || el > 65536 || rl > REPLY_MAX ||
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
  say("[standin] reply cache: entry %s does not check, ignored\n", p);
  free(b); close(fd); return NULL;
}
static void mkdirs(const char *dir, mode_t mode) {
  char p[PATH_MAX]; snprintf(p, sizeof p, "%s", dir);
  for (char *s = p + 1; *s; s++) if (*s == '/') { *s = 0; mkdir(p, mode); *s = '/'; }
  mkdir(p, mode);
}
static uint64_t cache_cap(void) {
  const char *v = getenv("HAO_STANDIN_REPLY_CACHE_MB");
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
static int entry_write(const char *dir, const uint8_t key[32], const void *r, size_t rs, const char *err) {
  size_t el = err ? strlen(err) : 0; if (el > 65536) el = 65536;
  if (rs > REPLY_MAX) return -1;
  mkdirs(dir, 0700);
  if (gCacheBytes < 0) gCacheBytes = folder_bytes(dir);
  if ((uint64_t)gCacheBytes + ENTRY_HDR + el + rs > cache_cap()) { say("[standin] reply cache: %s is full\n", dir); return -1; }
  char hx[65], p[PATH_MAX], tmp[PATH_MAX]; hex(key, 32, hx);
  snprintf(p, sizeof p, "%s/%s", dir, hx); snprintf(tmp, sizeof tmp, "%s/.%s.%d.%llu", dir, hx, getpid(), (unsigned long long)tid());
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
// bit 1: the seed, bit 2: the process's own cache
static int cache_mode(void) {
#ifdef HAO_STANDIN_CAPTURE
  return 0;
#else
  const char *v = getenv("HAO_STANDIN_REPLY_CACHE");
  if (!v || !*v || !strcmp(v, "1")) return 3;
  if (!strcmp(v, "seed")) return 1;
  if (!strcmp(v, "cache")) return 2;
  return 0;
#endif
}
static const char *seed_dir(void) {
  const char *e = getenv("HAO_STANDIN_REPLY_SEED");
#ifdef HAO_STANDIN_INSTALLED
  return e && !*e ? NULL : REPLY_SEED;  // the environment may only turn the seed off
#else
  return e && *e ? e : NULL;
#endif
}
static const char *cache_dir(void) {
  static char buf[PATH_MAX];
  const char *e = getenv("HAO_STANDIN_REPLY_CACHE_DIR");
  if (e) return *e ? e : NULL;
#ifdef HAO_STANDIN_INSTALLED
  char base[PATH_MAX];
  if (!confstr(_CS_DARWIN_USER_CACHE_DIR, base, sizeof base) || !*base) return NULL;
  snprintf(buf, sizeof buf, "%s%s%s", base, base[strlen(base) - 1] == '/' ? "" : "/", REPLY_CACHE_SUB);
  return buf;
#else
  (void)buf; return NULL;
#endif
}

// Capture (the capture build, or HAO_STANDIN_CAPTURE_DIR in the test build).
static int capture_on(void) {
#ifdef HAO_STANDIN_CAPTURE
  return 1;
#else
  return set_env("HAO_STANDIN_CAPTURE_DIR");
#endif
}
static char gCapDir[PATH_MAX]; static int gCapTried;
static int cap_open(const char *name, int flags) {
  char p[PATH_MAX];
  if (gCapDir[0]) { snprintf(p, sizeof p, "%s/%s", gCapDir, name); int fd = open(p, flags | O_NOFOLLOW | O_CLOEXEC, 0644); if (fd >= 0 || gCapTried > 2) return fd; }
  char cands[3][PATH_MAX]; int nc = 0;
  const char *e = getenv("HAO_STANDIN_CAPTURE_DIR");
  if (e && *e) snprintf(cands[nc++], PATH_MAX, "%s", e);
  else {
    snprintf(cands[nc++], PATH_MAX, "%s", CAPTURE_DIR);
    snprintf(cands[nc++], PATH_MAX, "%s", CAPTURE_TMP);
    char t[PATH_MAX];
    if (confstr(_CS_DARWIN_USER_TEMP_DIR, t, sizeof t) && *t) snprintf(cands[nc++], PATH_MAX, "%s%shao-metal27-capture", t, t[strlen(t) - 1] == '/' ? "" : "/");
  }
  for (int k = gCapTried; k < nc; k++) {
    if (k > 0 || (e && *e)) { if (!mkdir(cands[k], 01777)) chmod(cands[k], 01777); }
    snprintf(p, sizeof p, "%s/%s", cands[k], name);
    int fd = open(p, flags | O_NOFOLLOW | O_CLOEXEC, 0644);
    if (fd >= 0) { snprintf(gCapDir, sizeof gCapDir, "%s", cands[k]); gCapTried = k; return fd; }
  }
  gCapTried = 3;
  return -1;
}
static void cap_write(const char *name, const void *const *parts, const size_t *lens, int n) {
  char tmp[400]; snprintf(tmp, sizeof tmp, ".%s.part", name);
  int fd = cap_open(tmp, O_WRONLY | O_CREAT | O_TRUNC);
  if (fd < 0) return;
  int ok = 1;
  for (int k = 0; k < n && ok; k++)
    for (size_t at = 0; at < lens[k]; ) { ssize_t w = write(fd, (const uint8_t *)parts[k] + at, lens[k] - at); if (w <= 0) { ok = 0; break; } at += (size_t)w; }
  close(fd);
  char a[PATH_MAX], b[PATH_MAX]; snprintf(a, sizeof a, "%s/%s", gCapDir, tmp); snprintf(b, sizeof b, "%s/%s", gCapDir, name);
  if (!ok || rename(a, b)) unlink(a);
}
__attribute__((format(printf, 1, 2))) static void cap_line(const char *fmt, ...) {
  char nm[300], line[600]; snprintf(nm, sizeof nm, "%s-%d.caplog", getprogname(), getpid());
  va_list a; va_start(a, fmt); int n1 = vsnprintf(line, sizeof line, fmt, a); va_end(a);
  int fd = cap_open(nm, O_WRONLY | O_CREAT | O_APPEND); if (fd < 0 || n1 < 0) { if (fd >= 0) close(fd); return; }
  (void)!write(fd, line, (size_t)n1 < sizeof line ? (size_t)n1 : sizeof line - 1); close(fd);
}
static unsigned gCapSeq;
static void capture_request(unsigned seq, void *s, unsigned plugin, unsigned type, const void *d, size_t sz, const uint8_t *key) {
  static int stack_written;
  char nm[300];
  if (!stack_written) {
    stack_written = 1;
    key_parts();
    snprintf(nm, sizeof nm, "%s-%d.stack", getprogname(), getpid());
    const char *t = gK.text ? gK.text : "no key parts\n";
    const void *p1[] = {t}; size_t l1[] = {strlen(t)}; cap_write(nm, p1, l1, 1);
  }
  const struct svcplug *sp = plugin != 0xffffffffu ? service_of(s) : NULL;
  const char *prog = getprogname(), *pp = sp ? sp->path : "";
  uint8_t h[112] = {0}; uint32_t u[4] = {type, plugin, seq, (uint32_t)getpid()};
  uint64_t rq = sz, tl = sp ? sp->tds : 0; uint32_t pl = (uint32_t)strlen(pp), gl = (uint32_t)strlen(prog);
  memcpy(h, "HAOCAP01", 8); memcpy(h + 8, u, 16);
  if (key) memcpy(h + 24, key, 32);
  if (gK.ok) memcpy(h + 56, gK.stack, 32);
  memcpy(h + 88, &rq, 8); memcpy(h + 96, &tl, 8); memcpy(h + 104, &pl, 4); memcpy(h + 108, &gl, 4);
  const void *parts[] = {h, prog, pp, sp ? sp->td : (const void *)"", d};
  size_t lens[] = {sizeof h, gl, pl, (size_t)tl, sz};
  snprintf(nm, sizeof nm, "%s-%d-%05u.cap", prog, getpid(), seq);
  cap_write(nm, parts, lens, 5);
}

__attribute__((visibility("default"))) void MTLCodeGenServiceBuildRequest(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  lock();
  int mode = cache_mode(), cap = capture_on();
  if ((!mode && !cap) || passthrough()) { build(s, plugin, type, d, sz, cb); unlock(); return; }
  uint8_t key[32]; char hx[65] = "-";
  int keyed = !reply_key(s, plugin, type, d, sz, key);
  if (keyed) hex(key, 32, hx);
  unsigned seq = ++gCapSeq;
  if (cap) capture_request(seq, s, plugin, type, d, sz, keyed ? key : NULL);
  uint64_t t0 = now_ns();
  const char *dirs[2] = {keyed && (mode & 1) ? seed_dir() : NULL, keyed && (mode & 2) ? cache_dir() : NULL};
  for (int k = 0; k < 2; k++) {
    size_t rn; char *err = NULL; uint8_t *r = dirs[k] ? entry_read(dirs[k], key, &rn, &err) : NULL;
    if (!r) continue;
    say("[standin] type %u plugin %d: reply %s from the %s (%zu B)\n", type, (int)plugin, hx, k ? "cache" : "seed", rn);
    dumplog(n, "reply cache: type=%u plugin=%d key=%s from=%s reply=%zu\n", type, (int)plugin, hx, k ? "cache" : "seed", rn);
    cb(0, r, rn, err); free(r); free(err);
    if (cap) cap_line("%05u %s type=%u from=%s status=0 reply=%zu ms=%.3f\n", seq, hx, type, k ? "cache" : "seed", rn, (now_ns() - t0) / 1e6);
    unlock(); return;
  }
  __block uint8_t *got = NULL; __block size_t gn = 0; __block unsigned gst = 1; __block char *gerr = NULL;
  __block int seen = 0;
  int keep = dirs[1] != NULL;
  build(s, plugin, type, d, sz, ^(unsigned st, const void *r, size_t rs, const char *err) {
    if (!seen++) { gst = st; gn = rs;  // the first reply (build delivers one)
      if (keep && st == 0) { got = malloc(rs ? rs : 1); if (rs) memcpy(got, r, rs); gerr = err ? strdup(err) : NULL; } }
    cb(st, r, rs, err); });
  double ms = (now_ns() - t0) / 1e6;
  if (got && gst == 0) {
    int w = entry_write(dirs[1], key, got, gn, gerr);
    say("[standin] type %u plugin %d: reply %s %s (%zu B, %.1f ms)\n", type, (int)plugin, hx, w ? "not kept" : "kept", gn, ms);
  }
  if (cap) cap_line("%05u %s type=%u from=compile status=%u reply=%zu ms=%.3f\n", seq, hx, type, gst, gn, ms);
  free(got); free(gerr);
  unlock();
}
// A compiler's reply, copied. OCLP's 3802 and 31001 run each request on a stack of their own (split_stack_call: an 8 MB
// mmap, unmapped on return) and call the reply block there, before their BuildRequest returns. MetalOld got its
// replies over XPC, on its own stack. The stand-in takes the reply with a block of its own, copies it, and calls 27's
// handler itself after the compiler returned, on the calling thread and stack. A reply that arrives later (none seen)
// is waited for. (WindowServer's first-boot abort in 27's handler was the specialized name: see translate15.)
struct reply { unsigned st; uint8_t *r; size_t rs; char *err; int done; dispatch_semaphore_t sem; };
static struct reply *call(build_t f, void *svc, unsigned plugin, unsigned type, const void *d, size_t sz, int i,
                          const char *who) {
  struct reply *rp = calloc(1, sizeof *rp);
  rp->sem = dispatch_semaphore_create(0);
  pthread_t caller = pthread_self();
  uintptr_t top = (uintptr_t)pthread_get_stackaddr_np(caller), bottom = top - pthread_get_stacksize_np(caller);
  uint64_t t0 = now_ns(), caller_tid = tid();
  __block uint64_t reply_tid = 0, t_reply = 0; __block uintptr_t reply_sp = 0;
  f(svc, plugin, type, d, sz, ^(unsigned st, const void *r, size_t rs, const char *err) {
    volatile int here = 0;
    if (!reply_tid) { reply_tid = tid(); reply_sp = (uintptr_t)&here; t_reply = now_ns(); }
    if (__atomic_load_n(&rp->done, __ATOMIC_ACQUIRE)) { say("[standin] #%d %s: a second reply, dropped\n", i, who);
      dumplog(i, "#%d %s second reply dropped\n", i, who); return; }
    rp->st = st; rp->rs = rs; rp->r = malloc(rs ? rs : 1); if (rs) memcpy(rp->r, r, rs);
    rp->err = err ? strdup(err) : NULL;
    if (!pthread_equal(pthread_self(), caller)) say("[standin] #%d %s replied on another thread\n", i, who);
    __atomic_store_n(&rp->done, 1, __ATOMIC_RELEASE);
    dispatch_semaphore_signal(rp->sem); });
  if (!__atomic_load_n(&rp->done, __ATOMIC_ACQUIRE)) {
    say("[standin] #%d %s: no reply on return, waiting\n", i, who);
    dispatch_semaphore_wait(rp->sem, DISPATCH_TIME_FOREVER);
  }
  uint64_t t1 = now_ns();
  say("[standin] #%d %s reply status=%u size=%zu err=%s\n", i, who, rp->st, rp->rs, rp->err ? rp->err : "-");
  dump("reply", i, rp->r, rp->rs);
  dumplog(i, "#%d %s type=%u plugin=%d size=%zu thread=%#llx stack=%#lx-%#lx reply_thread=%#llx reply_sp=%#lx "
          "reply_on_caller_stack=%d status=%u reply=%zu reply_ms=%.3f call_ms=%.3f err=%s\n", i, who, type, (int)plugin, sz,
          (unsigned long long)caller_tid, (unsigned long)bottom, (unsigned long)top, (unsigned long long)reply_tid,
          (unsigned long)reply_sp, reply_sp > bottom && reply_sp < top, rp->st, rp->rs,
          t_reply ? (t_reply - t0) / 1e6 : -1.0, (t1 - t0) / 1e6, rp->err ? rp->err : "-");
  return rp;
}
static void reply_free(struct reply *rp) { free(rp->r); free(rp->err); dispatch_release(rp->sem); free(rp); }

static void build(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  int i = ++n;
  say("[standin] #%d BuildRequest service=%p plugin=%d type=%u size=%zu\n", i, s, (int)plugin, type, sz);
  char tag[32]; snprintf(tag, sizeof tag, "req%u", type); dump(tag, i, d, sz);
  dumplog(i, "#%d start type=%u plugin=%d size=%zu thread=%#llx\n", i, type, (int)plugin, sz, (unsigned long long)tid());
  if (i == 1) { say("[standin] first BuildRequest from:\n"); bt(); }
  struct reply *rp;
  if (passthrough()) {  // capture only: MetalOld's own requests (host control), to 3802 unchanged
    rp = call((build_t)S3802("MTLCodeGenServiceBuildRequest"), s, plugin, type, d, sz, i, "3802 (passthrough)");
    cb(rp->st, rp->r, rp->rs, rp->err); reply_free(rp);
    dumplog(i, "#%d delivered to 27 (type %u)\n", i, type);
    return;
  }
  if (plugin == 0xffffffffu) {  // plugin-less: frontend 13, specialization 15, ... -> 31001 as MetalOld does
    // Type 14 (function stitching, CoreImage's filters): 27's per-module 'sahb' records dropped for 31001
    // (translate14). A request whose layout is not recognised is kept (keep14) and answered as a failed compile:
    // 31001 aborts the process on an unknown record. HAO_STANDIN_STITCH=1 sends 27's request as it is (A/B).
    int stitch_raw = getenv("HAO_STANDIN_STITCH") && !strcmp(getenv("HAO_STANDIN_STITCH"), "1");
    if (type == 14 && !stitch_raw) {
      size_t nsz; uint8_t *t = translate14(i, d, sz, &nsz);
      if (!t) {
        char where[600]; keep14(i, d, sz, where, sizeof where);
        note("#%d type 14 (function stitching, %zu B) not recognised, answered as a failed compile; request %s",
                 i, sz, where);
        cb(1, NULL, 0, "function stitching request not recognised by the legacy compiler adapter");
        dumplog(i, "#%d delivered to 27 (type 14, failed)\n", i);
        return;
      }
      d = t; sz = nsz; dump("sent", i, d, sz);
    }
    if (type == 13) { size_t nsz; int mv; d = translate13(i, d, sz, &nsz, &mv); sz = nsz; if (mv) dump("sent", i, d, sz); }
    const char *spec = NULL;  // type 15: the specialized name, moved to 31001's slot (translate15)
    if (type == 15) { uint8_t *t = translate15(i, d, sz); if (t) { d = t; dump("sent", i, d, sz); spec = spec_name(d, sz, SPEC13); } }
    say("[standin] #%d type %u to 31001\n", i, type);
    rp = call((build_t)S31001("MTLCodeGenServiceBuildRequest"), svc31001(), plugin, type, d, sz, i, "31001");
    // 27's handler aborts on a reply without the specialized name: report that as a failed compile instead
    if (spec && rp->st == 0 && !memmem(rp->r, rp->rs, spec, strlen(spec) + 1)) {
      say("[standin] #%d type 15: %s not in 31001's reply, reported as an error\n", i, spec);
      dumplog(i, "#%d type 15: specialized name not in the reply, reported as an error\n", i);
      free(rp->err); rp->err = strdup("specialized function name not in the compiler's reply"); rp->st = 1;
    }
    cb(rp->st, rp->r, rp->rs, rp->err); reply_free(rp);
    dumplog(i, "#%d delivered to 27 (type %u)\n", i, type);
    return;
  }
  uint8_t *sent = NULL;
  if (type == 1) {
    uint8_t *m; uint32_t mn;
    if (downgrade(i, d, sz, &m, &mn)) say("[standin] #%d downgrade FAILED, sending 27's module as is\n", i);
    else { size_t on; sent = resplice(d, sz, NULL, 0, m, mn, &on); free(m);
      if (sent) { say("[standin] #%d 27 request %zu -> %zu B with the downgraded module (%u B)\n", i, sz, on, mn);
        d = sent; sz = on; dump("sent", i, d, sz); } }
  }
  rp = call((build_t)S3802("MTLCodeGenServiceBuildRequest"), s, plugin, type, d, sz, i, "3802");
  size_t ns; uint8_t *fixed = rp->st == 0 && type == 1 && reflection_fix() ? reflection27(i, rp->r, rp->rs, &ns) : NULL;
  if (fixed) { dump("reply27", i, fixed, ns); cb(rp->st, fixed, ns, rp->err); free(fixed); }
  else cb(rp->st, rp->r, rp->rs, rp->err);
  reply_free(rp);  // like the compilers' own buffers, valid only during the reply: 27 copies what it keeps
  dumplog(i, "#%d delivered to 27 (type %u)\n", i, type);
  say("[standin] #%d BuildRequest returned\n", i);
}
