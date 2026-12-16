// MTLCompiler stand-in (x86_64), installed in the bundle as fw/MTLCompiler.framework/Versions/{32023,32024}/MTLCompiler.
// 27's Metal, on its in-process (monolithic) compiler connection, dlopens
// /System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3202x/MTLCompiler; DYLD_FRAMEWORK_PATH=<bundle>/fw
// makes that this file. It exports the four MTLCodeGenService* entry points and routes every request to OCLP's
// compilers, as MetalOld does (from the Q2 host test, q2proxy.c):
//   plugin-bound type 1 (backend): 27's AIR module -> OCLP 31001 downgrade (type 7, 13.2.1 framing, built from a
//     captured MetalOld template with 27's name and module spliced in) -> 27's own request with the downgraded module
//     -> OCLP 3802 + the Intel plugin;
//   plugin-less requests (3/13 source, 14 stitching, 15 specialization): to OCLP 31001, each translated by class
//     (translate13, translate14, translate15); any other request type is answered as a failed compile (served).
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
#include "replycache.h"

// Logging. The test bundle (default build) logs every step to stderr. The installed build (-DHAO_STANDIN_INSTALLED,
// make.py installed: every Metal client on the system compiles through it, WindowServer included) is silent unless
// HAO_STANDIN_LOG=1 or the switch file /private/var/db/hao/metal27-log is there (root-owned: a compiler service gets
// none of its client's environment), and sends a fatal error to the unified log too (subsystem org.hao.metal27).
static int verbose(void) {
#ifdef HAO_STANDIN_INSTALLED
  static int v = -1;  // racing first calls compute and store the same value
  if (__atomic_load_n(&v, __ATOMIC_RELAXED) < 0) { const char *e = getenv("HAO_STANDIN_LOG");
    __atomic_store_n(&v, (e && !strcmp(e, "1")) || hao_rc_flag("log"), __ATOMIC_RELAXED); }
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
// Loading a compiler, and the service calls other than BuildRequest (Create, Destroy, SetPluginPath, the service
// table), take gLoad, not the compile lock: in 27's MTLCompilerService a long compile otherwise held every new
// connection's MTLCodeGenServiceCreate (laptop, Setup after hello). Compiles stay serialized by the compile lock.
static pthread_mutex_t gLoad = PTHREAD_RECURSIVE_MUTEX_INITIALIZER;
static void *sym(void **h, const char *what, const char *path, const char *s) {
  if (!__atomic_load_n(h, __ATOMIC_ACQUIRE)) {
    pthread_mutex_lock(&gLoad);
    if (!*h) { void *o = open_or_die(what, path); if (!strcmp(what, "3802")) attach_compat(o); __atomic_store_n(h, o, __ATOMIC_RELEASE); }
    pthread_mutex_unlock(&gLoad);
  }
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
#ifndef DUMP_USER_TEMP
#define DUMP_USER_TEMP 1  // the process's DARWIN_USER_TEMP_DIR first (MTLCompilerService's sandbox: its only writable folder)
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
// The folders a dump falls back to, in order: the process's own temporary folder (MTLCompilerService's sandbox allows
// no other), then DUMP_FALLBACK.
static char gDumpTemp[PATH_MAX];
static const char *dump_fallback(int k) {
  if (DUMP_USER_TEMP && k == 1) {
    if (!gDumpTemp[0] && confstr(_CS_DARWIN_USER_TEMP_DIR, gDumpTemp, sizeof gDumpTemp) > 1) {
      size_t n = strlen(gDumpTemp); if (n > 1 && gDumpTemp[n - 1] == '/') gDumpTemp[n - 1] = 0; }
    return gDumpTemp[0] ? gDumpTemp : dump_fallback(2);
  }
  return k <= 2 ? DUMP_FALLBACK : NULL;
}
// Open NAME (made by FMT) in the dump folder. The trigger folder may exist and still be closed to this process (a
// sandbox: MTLCompilerService writes only its temporary folder, WindowServer only temporary folders): then, once per
// process, everything goes to the next folder of dump_fallback with "hao-metal27-" before each name, and the unified
// log says where.
static int dump_open(int flags, const char *name) {
  char fn[1024]; snprintf(fn, sizeof fn, "%s/%s%s", gDumpDir, gDumpFellBack ? "hao-metal27-" : "", name);
  int fd = open(fn, flags | O_NOFOLLOW | O_CLOEXEC, 0644);
  const char *next = fd < 0 && gDumpTrigger && (errno == EPERM || errno == EACCES || errno == EROFS) ? dump_fallback(gDumpFellBack + 1) : NULL;
  if (next && strcmp(next, gDumpDir)) {
    gDumpFellBack++; gDumpDir = next;
#ifdef HAO_STANDIN_INSTALLED
    os_log_error(os_log_create("org.hao.metal27", "dump"), "dump folder closed to this process; writing to %{public}s",
                 next);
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

static void note(const char *fmt, ...);
#include "native.c"  // the route to 27's own compiler, for devices whose plugin is not a 3802 one
__attribute__((visibility("default"))) void *MTLCodeGenServiceCreate(void *processName) {
  say("[standin] MTLCodeGenServiceCreate(%p) from:\n", processName); bt();
  void *nat = native_create(processName);
  if (nat) return nat;
  pthread_mutex_lock(&gLoad);
  void *r = ((create_t)S3802("MTLCodeGenServiceCreate"))();  // 3802's Create takes no argument
  pthread_mutex_unlock(&gLoad);
  say("[standin] -> 3802 service %p\n", r);
  native_remember(r, processName);
  return r;
}
__attribute__((visibility("default"))) void MTLCodeGenServiceDestroy(void *s) {
  say("[standin] MTLCodeGenServiceDestroy(%p)\n", s);
  if (native_destroy(s)) return;
  pthread_mutex_lock(&gLoad);
  ((void (*)(void *))S3802("MTLCodeGenServiceDestroy"))(s);
  pthread_mutex_unlock(&gLoad);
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
  int nr;
  if (native_set_plugin(s, p, td, tds, &nr)) return nr;
  pthread_mutex_lock(&gLoad);
#ifdef HAO_STANDIN_IGIL_DIAG
  igil_check(p);
#endif
  int r = ((setpath_t)S3802("MTLCodeGenServiceSetPluginPath"))(s, p, td, tds);
  service_plugin(s, p, td, tds);  // the reply key of its plugin-bound requests (reply cache)
  pthread_mutex_unlock(&gLoad);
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
// 27's binary request header (0x128 bytes; types 1 and 10) and OCLP 31001's (13.x, 0xd8 bytes; the type-7 template),
// as their compilers read them (32023's and 31001's MTLCompilerObject::invokeFunctionLoader and
// downgradeAndLoadModuleRequest): the same fields, 27's eight words later from word 28 on.
//   word 0, bit 26: the compiler links the request's functions into the module (the function loader); a type-10
//     request (one function compiled alone: a stitchable or visible function) comes without it
//   27 words 36/37 (13.x 28/29): count and table offset of the pipeline's visible functions (function pointers)
//   27 words 40/41 (13.x 32/33): count and table offset of its linked ("private") functions, bound by name
//   27 word 55 (13.x 47): what the module is for: 1 a pipeline stage, 10 a function compiled alone
// A table is one record per function: {name offset, name size, bitcode offset, bitcode size, end, 0}, 24 bytes in
// 13.x; 27 adds a 32-byte hash (56 bytes). Names are NUL-terminated and counted with the NUL.
enum { W_FLAGS = 0, FLAG_LOADER = 1u << 26, W_HEADER = 2, W27_VISIBLE = 36, W27_LINKED = 40, W27_KIND = 55, HDR27 = 0x128,
       W13_LINKED = 32, W13_KIND = 47, W13_SIZE = 52, HDR13 = 0xd8, REC27 = 56, REC13 = 24, MAX_LINKED = 1024 };

// The linked functions of 27's request D, appended to the type-7 request Q in 13.x framing: OCLP's 31001 links them
// into the module while it downgrades it (3802 has no loader), so 3802 then compiles one module with no unresolved
// name. MPS binds its kernels' helpers this way (MPSNDArray's convolution: custom_fn, and ten functions for
// ndArrayConvolution2D); without them 31001 answers "unresolved visible function reference". Returns Q (grown), or
// NULL when D's table does not check (Q is freed).
static uint8_t *req7_link(uint8_t *q, size_t *qn, const uint8_t *d, size_t dsz) {
  const uint32_t *w = (const uint32_t *)d;
  uint32_t n = w[W27_LINKED], at = w[W27_LINKED + 1];
  uint32_t *qw = (uint32_t *)q;
  if (n > MAX_LINKED || (uint64_t)at + (uint64_t)n * REC27 > dsz || qw[W_HEADER] != HDR13 || *qn < HDR13 ||
      qw[W13_SIZE] != *qn || qw[W13_LINKED]) { free(q); return NULL; }
  size_t table = (*qn + 7) & ~(size_t)7, total = table + (size_t)n * REC13;
  for (uint32_t k = 0; k < n; k++) {
    uint32_t r[6]; memcpy(r, d + at + (size_t)k * REC27, sizeof r);
    if (!r[1] || (uint64_t)r[0] + r[1] > dsz || (uint64_t)r[2] + r[3] > dsz || d[r[0] + r[1] - 1]) { free(q); return NULL; }
    total += r[3] + ((r[1] + 7) & ~7u);
  }
  if (total > 0x7fffffff) { free(q); return NULL; }
  uint8_t *o = calloc(1, total); memcpy(o, q, *qn); free(q);
  size_t pos = table + (size_t)n * REC13;
  for (uint32_t k = 0; k < n; k++) {
    uint32_t r[6]; memcpy(r, d + at + (size_t)k * REC27, sizeof r);
    uint32_t rec[6] = {(uint32_t)(pos + r[3]), r[1], (uint32_t)pos, r[3], (uint32_t)(pos + r[3]), 0};
    memcpy(o + table + (size_t)k * REC13, rec, sizeof rec);
    memcpy(o + pos, d + r[2], r[3]); memcpy(o + pos + r[3], d + r[0], r[1]);
    pos += r[3] + ((r[1] + 7) & ~7u);
  }
  uint32_t *ow = (uint32_t *)o; ow[W13_LINKED] = n; ow[W13_LINKED + 1] = (uint32_t)table; ow[W13_SIZE] = (uint32_t)total;
  *qn = total;
  return o;
}
#include "airpass.c"
#include "fnptr.c"  // function pointers: linked functions linked in, indirect calls to switches
// Linked functions are handed to the downgrade only when asked for: HAO_STANDIN_LINK=1, or the switch file
// /private/var/db/hao/metal27-link-functions (root-owned, as the reply cache's switches). With them a kernel that
// failed cleanly ("unresolved visible function reference") reaches 3802 and the Intel backend, and what the backend
// cannot select ends the process: of the two kernels captured on the HD 4000, MPSNDArray's custom_fn kernel then
// compiles, and ndArrayConvolution2D links, downgrades and aborts in the backend ("LLVM ERROR: Cannot select" on a
// 64-bit load from a buffer). Off, both get the failed compile they got before.
static int link_functions(void) {
  static int v = -1;  // racing first calls compute and store the same value
  if (__atomic_load_n(&v, __ATOMIC_RELAXED) < 0) { const char *e = getenv("HAO_STANDIN_LINK");
    __atomic_store_n(&v, (e && !strcmp(e, "1")) || hao_rc_flag("link-functions"), __ATOMIC_RELAXED); }
  return __atomic_load_n(&v, __ATOMIC_RELAXED);
}
// The type-7 request for 27's type-1 or type-10 request D: template T with D's function name and module spliced in,
// D's kind, the loader only when D asks for it, and (link_functions) D's linked functions. A request that names
// visible functions (function pointers: the HD 4000 has none) gets no table for them: 31001 then answers what is
// unresolved.
static uint8_t *req7_for(const uint8_t *t, size_t tn, const void *d, size_t dsz, size_t *qn) {
  const uint32_t *w = d;
  const uint8_t *m = (const uint8_t *)d + w[24]; size_t mn = w[25];
  uint8_t *fm = NULL; size_t fmn = 0;  // fnptr.c: the linked functions linked in, function pointers lowered
  int fp = (size_t)w[24] + w[25] <= dsz ? fnptr_lower(n, d, dsz, m, mn, &fm, &fmn) : 0;
  if (fp == AIR_REFUSED) return NULL;
  if (fp > 0) { m = fm; mn = fmn; }
  uint8_t *am = NULL; size_t an = 0;  // airpass.c: 27's AIR forms 31001 cannot take, translated
  int air = (size_t)w[24] + w[25] <= dsz ? air_rewrite(n, m, mn, &am, &an) : 0;
  if (air == AIR_REFUSED) { free(fm); return NULL; }
  air = air > 0;
  uint8_t *q = resplice(t, tn, (const uint8_t *)d + w[22], w[23], air ? am : m, air ? (uint32_t)an : (uint32_t)mn, qn);
  free(am); free(fm);
  if (!q || dsz < HDR27 || w[W_HEADER] != HDR27 || *qn < HDR13) return q;  // another layout: the plain request, as before
  uint32_t *qw = (uint32_t *)q;
  if (qw[W_HEADER] != HDR13) return q;
  if (w[W27_KIND] == 1 || w[W27_KIND] == 10) qw[W13_KIND] = w[W27_KIND];
  if (!(w[W_FLAGS] & FLAG_LOADER)) qw[W_FLAGS] &= ~FLAG_LOADER;
  if (w[W27_LINKED] && (w[W_FLAGS] & FLAG_LOADER) && link_functions() && !gFpLinked) q = req7_link(q, qn, d, dsz);
  return q;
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
static int downgrade(int i, const void *d, size_t sz, uint8_t **mod, uint32_t *ms, char **why) {
  const char *tp = getenv("HAO_DOWNGRADE_TEMPLATE");
  if (tp && !*tp) tp = NULL;
  size_t tn; uint8_t *t = tp ? readfile(tp, &tn) : NULL;
#ifdef HAO_TEMPLATE_INC
  if (!t && !tp) { tn = sizeof kTemplate; t = malloc(tn); memcpy(t, kTemplate, tn); }
#endif
  if (!t) { say("[standin] no downgrade template (HAO_DOWNGRADE_TEMPLATE=%s)\n", tp ? tp : "unset"); return -1; }
  const uint32_t *w = d; size_t qn;
  uint8_t *q = req7_for(t, tn, d, sz, &qn);
  free(t);
  if (!q) { if (why) *why = air_refusal() ?: strdup("the request's layout or its linked-function table does not check"); return -1; }
  dump("req7", i, q, qn);
  say("[standin] #%d downgrade: type 7 to 31001, %zu B, module %u B, name %.*s, %u linked function(s)\n", i, qn, w[25],
      (int)w[23], (const char *)d + w[22], qn >= HDR13 ? ((const uint32_t *)q)[W13_LINKED] : 0);
  __block int ok = -1; __block uint8_t *m = NULL; __block uint32_t mn = 0; __block char *e7 = NULL;
  ((build_t)S31001("MTLCodeGenServiceBuildRequest"))(svc31001(), 0xffffffffu, 7, q, qn,
    ^(unsigned st, const void *r, size_t rs, const char *err) {
      say("[standin] #%d downgrade reply status=%u size=%zu err=%s\n", i, st, rs, err ? err : "-");
      dumplog(i, "#%d downgrade type=7 to 31001 size=%zu thread=%#llx status=%u reply=%zu err=%s\n", i, qn,
              (unsigned long long)tid(), st, rs, err ? err : "-");
      dump("reply7", i, r, rs);
      if (st == 0 && (m = reply7_module(r, rs, &mn))) ok = 0;
      else if (!e7) e7 = strdup(err && *err ? err : "the AIR downgrade gave no module"); });
  if (!ok && air_unresolved(i, m, mn, &e7)) { free(m); m = NULL; mn = 0; ok = -1; }  // airpass.c
  *mod = m; *ms = mn; if (why) *why = e7; else free(e7); return ok;  // q is not freed: the compiler may keep it (replies were synchronous on the host)
}

// Type 13 (frontend; type 3 has the same layout) for OCLP's 31001. Framing (27, accepted by 31001 as is): u64 source
// size, u64 options size (the low 32 bits; 27 sets flags in the high ones, Photo Booth: 2, which are kept), source
// (NUL-terminated, the NUL counted), padding to 4, the options (NUL-terminated). 27 pads to 4 (32 of 32 captured
// requests where 4 and 8 differ) and 31001 reads the options there; a request padded to 8 is read too. Only a
// request with exactly that layout is rewritten; another goes as it is.
// The options are read as 31001's driver reads them (arguments split at blanks, "..." quoting, \ escapes) and each
// argument is translated by class:
//   1. kOpt27: 27's options 31001's frontend does not know (each one answered "error: unknown argument" by 31001 on
//      the host) and what 13.x's Metal (OCLP's MetalOld 13.2.1) sent for the same MTLCompileOptions property.
//      -fmetal-math-fp32-functions=precise (mathFloatingPointFunctions precise) has no 13.x spelling; 13.x's fp32
//      functions are precise only without fast math, so the compile goes with -fno-fast-math in its place and
//      -fmetal-math-mode is dropped, in either order: at least the precision asked for, at the cost of speed.
//   2. The language standard: 27 sends the client's version (-std=metal4.1 for its own default; an app may ask for 3.1,
//      3.2, 4.0 ...); 31001's frontend knows none above 3.0, so any -std=metalM.N above 3.0 becomes -std=metal3.0.
//      Older versions and macos-metal* are left alone. A compile that then fails says so (std_note).
//   3. The module cache: 27 puts -fmodules-cache-path="<user cache>/com.apple.metalfe" in, where OCLP's 31001
//      frontend writes its monolithic_metal .pcm. The compiler service may write there (the client's sandbox token
//      for that folder); run.sh's sandbox may not, so the test harness moves it to HAO_FE_MODULE_CACHE.
//   4. Every other option must be one of 31001's own (options31001.inc: 31001's clang OptTable, generated by
//      options31001.py, and the options its Metal driver reads before clang). One that is not would end the compile
//      ("unknown argument"), so it is dropped, and the unified log says which. An option's own arguments (-x metal,
//      -working-directory "DIR", -include FILE) are not options.
static void mkdirs(const char *dir, mode_t mode);
#include "options31001.inc"
// LOST: what the compile no longer does as asked when the option is dropped; such a drop is named in the unified log
static const struct { const char *from, *to, *lost; } kOpt27[] = {
  {"-fmetal-math-mode=fast", "-ffast-math", NULL},       // MetalOld: fastMathEnabled YES
  {"-fmetal-math-mode=relaxed", "-frelaxed-math", NULL}, // MetalOld's relaxed math
  {"-fmetal-math-mode=safe", "-fno-fast-math", NULL},    // MetalOld: fastMathEnabled NO
  {"-fmetal-math-fp32-functions=fast", "", NULL},        // 13.x: the functions follow the math mode
  {"-fmetal-math-fp32-functions=precise", "-fno-fast-math", NULL},  // see 1. above: precise_fp32 in translate13
  {"-fimplicit-invariant-position", "", NULL},           // 27 sends it with -fpreserve-invariance, which 31001 knows
  {"-fmetal-enable-logging", "", "no shader logging (13.x has none)"},   // enableLogging (MSL 3.2)
  {"-fmetal-rtz-fp-conversion", "", "float conversions round as 13.x does (no spelling for round to zero)"},
};
static int opt_cmp(const char *t, size_t n, const char *name) {
  int c = strncmp(t, name, n);
  return c ? c : name[n] ? -1 : 0;
}
static const struct opt31001 *opt31001_find(const char *t, size_t n) {
  size_t lo = 0, hi = sizeof kOpt31001 / sizeof kOpt31001[0];
  while (lo < hi) {
    size_t mid = (lo + hi) / 2; int c = opt_cmp(t, n, kOpt31001[mid].name);
    if (!c) return &kOpt31001[mid];
    if (c < 0) hi = mid; else lo = mid + 1;
  }
  return NULL;
}
// 1 when argument T (N bytes) is an option of 31001's; *ARGS: the arguments that follow it as its own
static int opt31001_known(const char *t, size_t n, int *args) {
  *args = 0;
  const struct opt31001 *e = opt31001_find(t, n);
  if (e) { *args = e->args; return 1; }
  for (size_t l = n - 1; l >= 2; l--) if ((e = opt31001_find(t, l)) && e->prefix) return 1;
  return 0;
}
// The next argument of O (N bytes) from *AT: its start and length, or 0 at the end
static int next_arg(const char *o, size_t n, size_t *at, size_t *len) {
  size_t p = *at;
  while (p < n && (o[p] == ' ' || o[p] == '\t' || o[p] == '\n' || o[p] == '\r')) p++;
  if (p >= n) { *at = p; return 0; }
  size_t s = p; int q = 0;
  for (; p < n; p++) {
    if (o[p] == '\\' && p + 1 < n) { p++; continue; }
    if (o[p] == '"') q = !q;
    else if (!q && (o[p] == ' ' || o[p] == '\t' || o[p] == '\n' || o[p] == '\r')) break;
  }
  *at = s; *len = p - s;
  return 1;
}
// -std=metalM.N above 3.0 (single digits): 1, and the requested version in FROM ("metal4.1")
static int std_above_30(const char *t, size_t n, char *from, size_t fn) {
  static const char key[] = "-std=metal";
  size_t kl = sizeof key - 1;
  if (n != kl + 3 || memcmp(t, key, kl)) return 0;
  const char *v = t + kl;
  if (v[0] < '0' || v[0] > '9' || v[1] != '.' || v[2] < '0' || v[2] > '9') return 0;
  if (v[0] < '3' || (v[0] == '3' && v[2] == '0')) return 0;
  if (from) snprintf(from, fn, "metal%c.%c", v[0], v[2]);
  return 1;
}
// Appends to the growing buffer *B (*BN used, *BC capacity)
static void put_bytes(char **b, size_t *bn, size_t *bc, const void *p, size_t n) {
  if (*bn + n + 1 > *bc) { *bc = (*bn + n + 1) * 2; *b = realloc(*b, *bc); }
  memcpy(*b + *bn, p, n); *bn += n;
}
// The module cache 31001's frontend writes, when it moves (HAO_FE_MODULE_CACHE, the test harness). Installed, 27's
// own path stays: its Metal puts the client's MTLGetModulesCachePath in the request's sandboxTokens, and
// MTLCompilerService's sandbox (com.apple.MTLCompilerService.sb) allows a folder such a token opens and no other
// folder of the user's but its own temporary one.
static const char *module_cache_dir(void) {
  const char *dir = getenv("HAO_FE_MODULE_CACHE");
  return dir && *dir ? dir : NULL;
}
// Returns a new buffer (a copy when nothing changes); *osz its size, *changed whether the options changed, STD_FROM
// (24 bytes, or NULL) the language version the source asked for when it was lowered to 3.0, else "".
static uint8_t *translate13(int i, const void *d, size_t sz, size_t *osz, int *changed, char *std_from) {
  const uint8_t *r = d;
  *changed = 0; if (std_from) std_from[0] = 0;
  uint64_t sl = 0, ol = 0;
  if (sz >= 16) { memcpy(&sl, r, 8); memcpy(&ol, r + 8, 8); }
  uint64_t ohi = ol & 0xffffffff00000000ull; ol &= 0xffffffffull;
  size_t oo = (16 + sl + 7) & ~(size_t)7;
  if (sz >= 16 && sl <= sz && ol <= sz && oo + ol != sz && ((16 + sl + 3) & ~(size_t)3) + ol == sz) oo = (16 + sl + 3) & ~(size_t)3;
  if (sz < 16 || sl > sz || ol > sz || oo + ol != sz || !ol || r[sz - 1]) {
    say("[standin] #%d type 13 layout not recognized (%llu/%llu/%zu): options left as they are\n", i,
        (unsigned long long)sl, (unsigned long long)ol, sz);
    uint8_t *c = malloc(sz ? sz : 1); memcpy(c, d, sz); *osz = sz; return c;
  }
  const char *o = (const char *)r + oo, *dir = module_cache_dir();
  size_t on = ol - 1, at = 0, len, last = 0, bn = 0, bc = ol + 64;  // on: without the NUL
  char *b = malloc(bc);
  int skip = 0;  // arguments of the previous option
  static const char mc[] = "-fmodules-cache-path=\"";
  int precise_fp32 = 0;  // -fmetal-math-fp32-functions=precise: fast math off for the whole compile (1. above)
  for (size_t pa = 0, pl; next_arg(o, on, &pa, &pl); pa += pl)
    if (!opt_cmp(o + pa, pl, "-fmetal-math-fp32-functions=precise")) precise_fp32 = 1;
  if (precise_fp32)
    note("#%d option -fmetal-math-fp32-functions=precise: compiled with -fno-fast-math (13.x has no spelling for "
         "precise fp32 functions alone)", i);
  while (next_arg(o, on, &at, &len)) {
    const char *t = o + at, *to = t; size_t tn = len; char rep[1100];
    if (skip) skip--;
    else if (t[0] == '-') {
      int args = 0, hit = 0, noted = 0;
      static const char mm[] = "-fmetal-math-mode=";
      if (precise_fp32 && len >= sizeof mm - 1 && !memcmp(t, mm, sizeof mm - 1)) { to = ""; tn = 0; hit = 1; }
      for (size_t k = 0; k < sizeof kOpt27 / sizeof kOpt27[0] && !hit; k++)
        if (!opt_cmp(t, len, kOpt27[k].from)) {
          to = kOpt27[k].to; tn = strlen(to); hit = 1;
          if (kOpt27[k].lost) { note("#%d option %s dropped: %s", i, kOpt27[k].from, kOpt27[k].lost); noted = 1; }
        }
      if (!hit && std_above_30(t, len, std_from, 24)) {
        snprintf(rep, sizeof rep, "-std=metal3.0"); to = rep; tn = strlen(rep); hit = 1; }
      if (!hit && dir && len > sizeof mc && !memcmp(t, mc, sizeof mc - 1) && t[len - 1] == '"' && strlen(dir) < 1000) {
        snprintf(rep, sizeof rep, "%s%s\"", mc, dir); to = rep; tn = strlen(rep); hit = 1;
        say("[standin] #%d module cache %.*s -> %s\n", i, (int)(len - sizeof mc), t + sizeof mc - 1, dir);
      }
      if (hit && !tn && !noted) say("[standin] #%d option %.*s dropped\n", i, (int)len, t);
      else if (hit) say("[standin] #%d option %.*s -> '%.*s'\n", i, (int)len, t, (int)tn, to);
      if (tn && !opt31001_known(to, tn, &args)) {
        note("#%d option %.*s is not one of 31001's options: dropped", i, (int)tn, to);
        tn = 0; hit = 1;
      }
      skip = args;
      if (hit) *changed = 1;
    }
    if (to != t || !tn) {
      put_bytes(&b, &bn, &bc, o + last, at - last);  // the blanks before it
      if (tn) put_bytes(&b, &bn, &bc, to, tn);
      else while (at + len < on && (o[at + len] == ' ' || o[at + len] == '\t')) len++;  // and a dropped one's after it
      last = at + len;
    }
    at += len;
  }
  put_bytes(&b, &bn, &bc, o + last, on - last);
  b[bn++] = 0;
  if (!*changed) { free(b); uint8_t *c = malloc(sz); memcpy(c, d, sz); *osz = sz; return c; }
  *osz = oo + bn;
  uint8_t *n = calloc(1, *osz); memcpy(n, r, oo); memcpy(n + 8, &(uint64_t){bn | ohi}, 8); memcpy(n + oo, b, bn);
  free(b);
  say("[standin] #%d type 13 options %llu -> %zu B\n", i, (unsigned long long)ol, bn);
  return n;
}
// A failed compile of a source whose language version was lowered says so, through the reply's error text.
static char *std_note(const char *err, const char *from) {
  const char *e = err && *err ? err : "the compile failed";
  size_t n = strlen(e) + strlen(from) + 200; char *m = malloc(n);
  snprintf(m, n, "%s\nnote: the legacy Metal compiler of this GPU knows the Metal language up to version 3.0; this "
           "source asked for %s and was compiled as metal3.0", e, from);
  return m;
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
  // the dump trigger folder when there is one, the process's temporary folder (the only one MTLCompilerService may
  // write), /private/var/tmp
  char temp[PATH_MAX] = "", tp[PATH_MAX + 16] = ""; struct stat st;
  if (confstr(_CS_DARWIN_USER_TEMP_DIR, temp, sizeof temp) > 1) snprintf(tp, sizeof tp, "%s%shao-metal27-", temp,
                                                                         temp[strlen(temp) - 1] == '/' ? "" : "/");
  const char *dirs[] = {lstat(TRIGGER, &st) || !S_ISDIR(st.st_mode) ? "" : TRIGGER "/", tp, "/private/var/tmp/hao-metal27-"};
  int fd = -1;
  for (int k = 0; k < 3 && fd < 0; k++) {
    if (!dirs[k][0]) continue;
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
// The serialized vertex descriptor (a post-tessellation vertex function's) or stage-input descriptor (a kernel's) of
// a plugin-bound request, in record header words 6/7 (offset, size): u32, u32, u32 flags, [u64], then the descriptor:
// u16 size, u16 counts (layouts in bits 6-10, attributes from bit 11), u16 layouts' offset (8), u16 attributes'
// offset; attributes 8 bytes each. 3802 (validateSerializedVertexDescriptor, addVertexFetchingToModule) reads 12-byte
// layouts, u32 buffer index (bits 0-4) and step function (bits 5-), u32 step rate, u32 stride, as MetalOld 306
// writes them (host control: the same pipelines, byte for byte otherwise). 27's Metal writes 16 bytes per layout, a
// fourth u32 after the stride, so 3802 read a second layout's stride from its step rate ("Vertex buffer stride is not
// a multiple of 4 bytes": CoreRE's vsRealityPbrOpenSubdiv, control points and per-patch data in two buffers; a kernel
// with two stage-input buffers alike); one layout read right by chance (the attributes are found by their offset).
// Each layout becomes 13.x's 12 bytes, the attributes and the rest of the record move up and the record shrinks; the
// bytes after it stay where they are (every record is found by its header offset). The fourth word is 0 on every
// request seen; another value (the stride's upper half, or a field 13.x has not) is refused (*WHY). The descriptor is
// at +12, or +20 when the flags say the u64 is there (vertex: bit 2 descriptor, bit 20 u64; kernel: bit 0, bit 5), and
// taken only when its own offsets and sizes check in 27's form. 1: rewritten, 0: nothing to do, -1: refused.
// HAO_STANDIN_LAYOUTS=0 sends 27's form (A/B).
static int layouts13(int i, uint8_t *q, size_t qn, char *why, size_t wn) {
  const char *v = getenv("HAO_STANDIN_LAYOUTS");
  if ((v && !strcmp(v, "0")) || qn < HDR27 || rd32(q + 8) != HDR27) return 0;
  uint32_t ro = rd32(q + 24), rn = rd32(q + 28);
  if (rn < 20 || (uint64_t)ro + rn > qn) return 0;
  uint8_t *r = q + ro; uint32_t fl = rd32(r + 8);
  size_t cand[2] = {fl & 4 ? 12 + ((fl >> 20) & 1) * 8 : 0, fl & 1 ? 12 + ((fl >> 5) & 1) * 8 : 0}, at = 0;
  for (int k = 0; k < 2; k++) {
    size_t o = cand[k]; if (!o || o + 8 > rn) continue;
    uint16_t h[4]; memcpy(h, r + o, 8);
    unsigned nl = (h[1] >> 6) & 31, na = h[1] >> 11;
    if (nl && h[2] == 8 && h[3] == 8 + 16 * nl && h[0] == h[3] + 8 * na && o + h[0] <= rn) at = o;
  }
  if (!at) return 0;
  uint16_t h[4]; memcpy(h, r + at, 8);
  unsigned nl = (h[1] >> 6) & 31, na = h[1] >> 11;
  for (unsigned k = 0; k < nl; k++) {
    uint32_t w4 = rd32(r + at + 8 + 16 * k + 12);
    if (w4) { snprintf(why, wn, "vertex buffer layout %u (buffer %u) has a field the legacy compiler's 12-byte layout "
                       "cannot carry (fourth word %#x, after stride %u)", k, rd32(r + at + 8 + 16 * k) & 31, w4,
                       rd32(r + at + 8 + 16 * k + 8)); return -1; }
  }
  uint8_t *s = r + at;
  for (unsigned k = 1; k < nl; k++) memmove(s + 8 + 12 * k, s + 8 + 16 * k, 12);
  memmove(s + 8 + 12 * nl, s + 8 + 16 * nl, rn - at - 8 - 16 * nl);  // attributes, then the rest of the record
  memset(r + rn - 4 * nl, 0, 4 * nl);
  uint16_t nh[2] = {(uint16_t)(h[0] - 4 * nl), (uint16_t)(8 + 12 * nl)};
  memcpy(s, &nh[0], 2); memcpy(s + 6, &nh[1], 2);
  uint32_t nrn = rn - 4 * nl; memcpy(q + 28, &nrn, 4);
  say("[standin] #%d vertex descriptor: %u layout(s), %u attribute(s) in 13.x's 12-byte layouts, record %u -> %u B\n",
      i, nl, na, rn, nrn);
  return 1;
}

static void build(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb);
// Reply cache (replycache.c: key, seed, the process's own cache, checks) and the capture build. Every request is
// keyed by the stand-in's own identity (HAO_STANDIN_SOURCE_SHA256: SHA-256 of standin.c, replycache.c and
// replycache.h, stamped by make.py), its template, its switches, then replycache's parts (OS build, compiler stack,
// plugin path and target data, 27's request). A hit goes to 27 without loading a compiler; a status-0 reply is kept.
// The installed build turns the cache off when an environment variable moves a compiler input (HAO_MTLCOMPILER_*,
// HAO_LLVM_HELPER_31001, HAO_GPUCOMPILER_32023, HAO_DOWNGRADE_TEMPLATE, HAO_METAL_COMPAT other than 0,
// HAO_STANDIN_ROUTE, HAO_STANDIN_RUNTIME, HAO_MTLCOMPILER_NATIVE): replycache measures the stack at its System paths. Switches: replycache.c (HAO_REPLY_*).
// Capture build (-DHAO_STANDIN_CAPTURE, make.py capture; or HAO_STANDIN_CAPTURE_DIR in the test build): the cache is
//   off and every request of every process is written, with its key, before it compiles: PROG-PID-NNNNN.cap
//   ("HAOCAP01", u32 type, plugin, sequence, pid, the key, the stack digest, u64 request and target-data sizes, u32
//   plugin-path and program lengths, then program, plugin path, target data, 27's request), one line per request in
//   PROG-PID.caplog (key, status, reply size, ms) and the key's parts in PROG-PID.stack. Folder:
//   /private/var/db/hao/metal27-capture (make it 1777, root-owned), else hao_rc_root()'s capture/
//   (DARWIN_USER_TEMP_DIR/org.hao.metal27/capture: in MTLCompilerService the only one its sandbox lets it write). In
//   a compiler service PROG-PID is the service instance's, not the client's (the request does not name it).
#ifdef HAO_STANDIN_INSTALLED
#define HAO_RC_SYSTEM 1
#endif
#include "replycache.c"
#include "frontend27.c"  // source requests through 27's own frontend (HAO_STANDIN_FRONTEND27)
#ifndef HAO_STANDIN_SOURCE_SHA256
#define HAO_STANDIN_SOURCE_SHA256 "unstamped"
#endif
#ifndef CAPTURE_DIR
#define CAPTURE_DIR "/private/var/db/hao/metal27-capture"
#endif

static int moved_inputs(void) {
#ifdef HAO_STANDIN_INSTALLED
  static const char *const moved[] = {"HAO_MTLCOMPILER_3802", "HAO_MTLCOMPILER_31001", "HAO_LLVM_HELPER_31001",
                                      "HAO_GPUCOMPILER_32023", "HAO_DOWNGRADE_TEMPLATE", "HAO_STANDIN_ROUTE",
                                      "HAO_STANDIN_RUNTIME", "HAO_MTLCOMPILER_NATIVE"};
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
// Every switch that changes what the stand-in sends a compiler or answers 27, as the code reads it (1: the default),
// in the key: a reply made with any other setting is a miss. Logging, dumps, capture and the module-cache folder
// change no reply; the compilers' and the runtime's paths are the stack (the installed build turns the cache off when
// the environment moves one: moved_inputs).
//   reflection  HAO_STANDIN_REFLECTION=0: 3802's reflection to 27 unchanged (reflection_fix)
//   stitch      HAO_STANDIN_STITCH=1: type 14 sent as 27 framed it (0 here)
//   binds       HAO_STANDIN_HELPER_BINDS=0: 31001's imports left in OCLP's LLVM
//   compat      HAO_METAL_COMPAT=0: 3802 without the shader repair library
//   layouts     HAO_STANDIN_LAYOUTS=0: 27's vertex and stage-input layouts sent as they are (layouts13)
//   fnptr       HAO_STANDIN_FNPTR=0: function pointers not lowered (fnptr_on)
//   air         HAO_STANDIN_AIR=0: no AIR translation (air_on)
//   types       HAO_STANDIN_TYPES=1: request types the legacy compilers do not serve sent to them (1 here)
//   link        HAO_STANDIN_LINK=1 or the switch file metal27-link-functions: linked functions to the downgrade
//   native      HAO_STANDIN_NATIVE=0: every service keeps the 3802 route (native_off)
//   frontend27  HAO_STANDIN_FRONTEND27=1|all or the switch file metal27-frontend27: source requests through 27's own
//               frontend (frontend27_on); HAO_STANDIN_FRONTEND27_BINDS=0: its weak binds left (frontend27_stamp:
//               named only when set, so the default key is the one before frontend27.c)
static void key_switches(char *sw, size_t n) {
  snprintf(sw, n, "reflection=%d stitch=%d binds=%d compat=%d layouts=%d fnptr=%d air=%d types=%d link=%d native=%d",
           reflection_fix(), !env_is("HAO_STANDIN_STITCH", "1"), !env_is("HAO_STANDIN_HELPER_BINDS", "0"),
           !env_is("HAO_METAL_COMPAT", "0"), !env_is("HAO_STANDIN_LAYOUTS", "0"), fnptr_on(), air_on(),
           env_is("HAO_STANDIN_TYPES", "1"), link_functions(), !native_off());
  frontend27_stamp(sw, n);
}
// The stand-in's part of the key, once per process (under the lock): 1 when the cache can key requests.
static int rc_ready(void) {
  static int tried, on;
  if (tried) return on;
  tried = 1;
  hao_rc_log = say;
  uint8_t t[32];
  if (moved_inputs()) { say("[standin] reply cache: a compiler input is moved by the environment; cache off\n"); return 0; }
  if (template_sha(t)) { say("[standin] reply cache: no downgrade template; cache off\n"); return 0; }
  char sw[160];
  key_switches(sw, sizeof sw);
  on = !hao_rc_init(HAO_STANDIN_SOURCE_SHA256, t, sw);
  return on;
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
// 0 and KEY, or -1 (not keyed: the cache is not used for it)
static int reply_key(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, uint8_t key[32]) {
  if (!rc_ready()) return -1;
  int bound = plugin != 0xffffffffu;
  pthread_mutex_lock(&gLoad);  // the service table
  const struct svcplug *sp = bound ? service_of(s) : NULL;
  int r = bound && !sp ? -1  // a plugin-bound request without SetPluginPath
        : hao_rc_key(bound, type, sp ? sp->path : NULL, sp ? sp->td : NULL, sp ? sp->tds : 0, d, sz, key);
  pthread_mutex_unlock(&gLoad);
  return r;
}

// The capture build always captures (its cache off); the installed product build captures while it serves when the
// root-owned switch file /private/var/db/hao/metal27-capture is there (hits and misses alike); the test build with
// HAO_STANDIN_CAPTURE_DIR.
// Family key (v5). A render pipeline stage's request (plugin-bound type 1) carries, besides the function's AIR, Metal27's
// 32-byte descriptor hash (bytes 0x38-0x57), the color attachment's pixel format twice (the u16 at header block
// [w4] + 16 holds format << 4; the AIRP pipeline record after the module holds it as a byte after kFmtTag) and flag
// bits. QuartzCore's FragmentShaderConfig variants differ only there, and only the flag bits change what the HD 4000
// compiler makes (host: formats 70/80/115 and a zeroed hash give one reply, apart from 3802's heap pointers and
// compile time). The family key is the reply key of the request with the hash and both format fields zeroed. It is
// looked up in the seed only, after the exact key: the seed builder writes a family entry only after compiling the
// family with other formats and another hash and finding the same reply (replyseed.py). A request of another shape
// has no family key.
#define FAMILY_TYPE 0x80000000u
static const uint8_t kFmtTag[12] = {6, 0, 8, 0, 6, 0, 6, 0, 0, 0, 0, 0};
static uint8_t *family_bytes(unsigned plugin, unsigned type, const uint8_t *d, size_t sz) {
  if (plugin == 0xffffffffu || type != 1 || sz < 0x68) return NULL;
  uint32_t w[26]; memcpy(w, d, sizeof w);
  size_t bo = w[4], bl = w[7], mo = w[24], ms = w[25];
  if (bl < 18 || bo < 88 || bo + 18 > sz || mo + ms > sz) return NULL;
  uint16_t f16; memcpy(&f16, d + bo + 16, 2);
  unsigned fmt = f16 >> 4;
  if (!fmt || fmt > 255) return NULL;
  size_t at = 0, hits = 0;
  for (size_t i = mo + ms + 12; i < sz; i++)
    if (d[i] == fmt && !memcmp(d + i - 12, kFmtTag, 12)) { at = i; hits++; }
  if (hits != 1) return NULL;
  uint8_t *c = malloc(sz); memcpy(c, d, sz);
  memset(c + 56, 0, 32);
  uint16_t low = f16 & 0xf; memcpy(c + bo + 16, &low, 2);
  c[at] = 0;
  return c;
}
static int family_key(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, uint8_t key[32]) {
  uint8_t *f = family_bytes(plugin, type, d, sz);
  int r = f ? reply_key(s, plugin, type | FAMILY_TYPE, f, sz, key) : -1;
  free(f);
  return r;
}

static int capture_on(void) {
#if defined(HAO_STANDIN_CAPTURE)
  return 1;
#elif defined(HAO_STANDIN_INSTALLED)
  static int on = -1;
  if (on < 0) on = hao_rc_flag("capture");
  return on;
#else
  return set_env("HAO_STANDIN_CAPTURE_DIR");
#endif
}
static int cache_mode(void) {
#ifdef HAO_STANDIN_CAPTURE
  return 0;
#else
  return hao_rc_mode();
#endif
}
static char gCapDir[PATH_MAX]; static int gCapTried;
static int cap_open(const char *name, int flags) {
  char p[PATH_MAX];
  if (gCapDir[0]) { snprintf(p, sizeof p, "%s/%s", gCapDir, name); int fd = open(p, flags | O_NOFOLLOW | O_CLOEXEC, 0644); if (fd >= 0 || gCapTried > 1) return fd; }
  char cands[2][PATH_MAX]; int nc = 0;
#ifdef HAO_STANDIN_INSTALLED
  const char *e = NULL;
#else
  const char *e = getenv("HAO_STANDIN_CAPTURE_DIR");
#endif
  if (e && *e) snprintf(cands[nc++], PATH_MAX, "%s", e);
  else {
    snprintf(cands[nc++], PATH_MAX, "%s", CAPTURE_DIR);
    const char *root = hao_rc_root();
    if (root) snprintf(cands[nc++], PATH_MAX, "%scapture", root);
  }
  for (int k = gCapTried; k < nc; k++) {
    if (k > 0) mkdirs(cands[k], 0700);
    else if (e && *e && !mkdir(cands[k], 01777)) chmod(cands[k], 01777);
    snprintf(p, sizeof p, "%s/%s", cands[k], name);
    int fd = open(p, flags | O_NOFOLLOW | O_CLOEXEC, 0644);
    if (fd >= 0) { snprintf(gCapDir, sizeof gCapDir, "%s", cands[k]); gCapTried = k; return fd; }
  }
  gCapTried = 2;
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
    rc_ready();
    snprintf(nm, sizeof nm, "%s-%d.stack", getprogname(), getpid());
    const char *t = hao_rc_describe(); if (!t) t = "no key parts\n";
    const void *p1[] = {t}; size_t l1[] = {strlen(t)}; cap_write(nm, p1, l1, 1);
  }
  pthread_mutex_lock(&gLoad);  // the service table
  const struct svcplug *sp = plugin != 0xffffffffu ? service_of(s) : NULL;
  const char *prog = getprogname(), *pp = sp ? sp->path : "";
  uint8_t h[112] = {0}; uint32_t u[4] = {type, plugin, seq, (uint32_t)getpid()};
  uint64_t rq = sz, tl = sp ? sp->tds : 0; uint32_t pl = (uint32_t)strlen(pp), gl = (uint32_t)strlen(prog);
  memcpy(h, "HAOCAP01", 8); memcpy(h + 8, u, 16);
  if (key) memcpy(h + 24, key, 32);
  hao_rc_stack(h + 56);
  memcpy(h + 88, &rq, 8); memcpy(h + 96, &tl, 8); memcpy(h + 104, &pl, 4); memcpy(h + 108, &gl, 4);
  const void *parts[] = {h, prog, pp, sp ? sp->td : (const void *)"", d};
  size_t lens[] = {sizeof h, gl, pl, (size_t)tl, sz};
  snprintf(nm, sizeof nm, "%s-%d-%05u.cap", prog, getpid(), seq);
  cap_write(nm, parts, lens, 5);
  pthread_mutex_unlock(&gLoad);
}

// One info line per request in the unified log (installed build: org.hao.metal27 "replies"): this process's pid (in a
// compiler service, the instance's: the request does not name its client), the type, the key, where the reply came
// from and how long it took.
static void request_log(unsigned type, const char *key, const char *from, double ms) {
#ifdef HAO_STANDIN_INSTALLED
  static os_log_t log; if (!log) log = os_log_create("org.hao.metal27", "replies");
  os_log_info(log, "pid %d type %u key %{public}s %{public}s %.1f ms", getpid(), type, key, from, ms);
#else
  (void)type; (void)key; (void)from; (void)ms;
#endif
}
// 27's reply handler is called after the stand-in's lock is released, never under it. In 27's MTLCompilerService
// the handler takes the service's own lock, which another of its threads holds while it calls into the stand-in
// (MTLCodeGenServiceCreate): a handler called under the stand-in's lock deadlocked the service, and WindowServer
// waiting on it (laptop, out-of-process boot, the capture build). Only the compilers' calls are serialized.
struct held { unsigned st; uint8_t *r; size_t rs; char *err; int seen; };
static void deliver(struct held *h, reply_t cb) {
  if (h->seen) cb(h->st, h->r, h->rs, h->err);
  else cb(1, NULL, 0, "no reply from the legacy compiler adapter");
  free(h->r); free(h->err);
}
__attribute__((visibility("default"))) void MTLCodeGenServiceBuildRequest(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  if (native_build(s, plugin, type, d, sz, cb)) return;
  __block struct held h = {0};
  reply_t keep_reply = ^(unsigned st, const void *rp, size_t rs, const char *e) {
    if (h.seen++) return;  // the first reply (build delivers one)
    h.st = st; h.rs = rs; h.r = malloc(rs ? rs : 1); if (rs) memcpy(h.r, rp, rs); h.err = e ? strdup(e) : NULL; };
  lock();
  int mode = cache_mode(), cap = capture_on();
  if ((!mode && !cap) || passthrough()) { build(s, plugin, type, d, sz, keep_reply); unlock(); deliver(&h, cb); return; }
  uint8_t key[32]; char hx[65] = "-";
  int keyed = !reply_key(s, plugin, type, d, sz, key);
  if (keyed) hao_rc_hex(key, 32, hx);
  unsigned seq = ++gCapSeq;
  if (cap) capture_request(seq, s, plugin, type, d, sz, keyed ? key : NULL);
  uint64_t t0 = now_ns();
  int from = 0; const char *fw = NULL;
  h.r = keyed && mode ? hao_rc_lookup(key, &h.rs, &h.err, &from) : NULL;
  if (h.r) fw = from == 1 ? "seed" : "cache";
  else if (keyed && (mode & 1)) {  // the seed's validated family entry
    uint8_t fk[32];
    if (!family_key(s, plugin, type, d, sz, fk) && (h.r = hao_rc_lookup_in(fk, 1, &h.rs, &h.err, &from))) fw = "family";
  }
  if (h.r) {
    h.seen = 1; h.st = 0;
    double ms = (now_ns() - t0) / 1e6;
    say("[standin] type %u plugin %d: reply %s from the %s (%zu B)\n", type, (int)plugin, hx, fw, h.rs);
    dumplog(n, "reply cache: type=%u plugin=%d key=%s from=%s reply=%zu\n", type, (int)plugin, hx, fw, h.rs);
    request_log(type, hx, fw, ms);
    if (cap) cap_line("%05u %s type=%u from=%s status=0 reply=%zu ms=%.3f\n", seq, hx, type, fw, h.rs, ms);
    unlock(); deliver(&h, cb); return;
  }
  build(s, plugin, type, d, sz, keep_reply);
  double ms = (now_ns() - t0) / 1e6;
  if (h.seen && h.st == 0 && keyed && (mode & 2)) {
    int w = hao_rc_store(key, h.r, h.rs, h.err);
    say("[standin] type %u plugin %d: reply %s %s (%zu B, %.1f ms)\n", type, (int)plugin, hx, w ? "not kept" : "kept", h.rs, ms);
  }
  request_log(type, hx, !h.seen || h.st ? "compiled, failed" : "compiled", ms);
  if (cap) cap_line("%05u %s type=%u from=compiled status=%u reply=%zu ms=%.3f\n", seq, hx, type, h.seen ? h.st : 1, h.rs, ms);
  unlock();
  deliver(&h, cb);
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

// What the legacy compilers serve, by request type (27's MTLBuildRequestType: MTLCompiler 32023's
// MTLBuildRequestTypeToString and buildRequest, the same in 26B131 and 26C62) and binding:
//   plugin-bound 1 MTLBuildFunctions (a pipeline stage) and 10 in its reflection-only form (reflect10): the AIR
//     downgrade (31001), then 3802 and the Intel plugin
//   plugin-less 3 MTLBuildLibraryFromSource, 13 ...ToArchive (source: translate13), 14 MTLStitchFunctionDagToArchive
//     (translate14), 15 MTLSpecializeFunctionToArchive (translate15): 31001
// Every other request is answered as a failed compile (status 2: 32023 answers 2, 9, 12, 18 and above 19 so) and
// sent to no compiler: 3802 and 31001 know no 19 and not 27's layouts of the others, and on a module or record they
// cannot read they end the process (their fatal diagnostic handler). 6 MTLSpecializeFunction and 11
// MTLStitchFunctionDagRequest get 27's own answer ("request type is deprecated, use ...ToArchive": 27's Metal sends
// 15 and 14); 10 in its other forms makes binary functions and dynamic libraries, which the HD 4000 driver does not
// have (supportsFunctionPointers and supportsDynamicLibraries NO). Measured scope: 5,011 captured requests of 27.2.1
// (first boot, apps) are types 1 and 10 (plugin-bound), 13, 14 and 15 (plugin-less), all served.
// HAO_STANDIN_TYPES=1 sends the others as before (A/B); a plugin-bound one that carries an AIR module still gets
// the downgrade (air_module).
// Type 10, reflection only (header word 1, bit 1: the compiler stops after its framework passes and answers the
// bare reflection): what -[_MTLFunctionInternal returnType] and -arguments ask for a [[stitchable]] function, as
// CoreImage's CIKernelReflection does for every kernel made from a source string (Photo Booth's effects). 27's
// completion block for that request releases the reflection without testing it, so a failed answer ends the client
// (dispatch_release(NULL)). It is plugin-bound and has type 1's header: the module is downgraded like type 1's
// (without the loader: one function, no entry point) and 3802 answers the request, as it does for MetalOld.
enum { W_OPTIONS = 1, OPT_REFLECTION_ONLY = 2 };
static int reflect10(unsigned plugin, unsigned type, const void *d, size_t sz) {
  const uint32_t *w = d;
  return type == 10 && plugin != 0xffffffffu && sz >= HDR27 && w[W_HEADER] == HDR27 && (w[W_OPTIONS] & OPT_REFLECTION_ONLY) &&
         w[W27_KIND] == 10 && !(w[W_FLAGS] & FLAG_LOADER) && !w[W27_VISIBLE] && !w[W27_LINKED];
}
// A request that carries an AIR module, by its record (the one resplice reads): the function name (header words
// 22/23) then the module (words 24/25) 8-aligned after it, inside the request, and the module an LLVM bitcode
// wrapper (0x0B17C0DE: every captured 27 module) or bare bitcode ('BC' 0xC0DE). Every such plugin-bound request is
// downgraded before 3802 reads it: 3802's LLVM cannot read 27's AIR.
static int air_module(const void *d, size_t sz) {
  const uint32_t *w = d;
  if (sz < 0x68) return 0;
  uint32_t no = w[22], nl = w[23], mo = w[24], ms = w[25];
  if ((uint64_t)no + nl > sz || mo != ((no + nl + 7) & ~7u) || ms < 8 || (uint64_t)mo + ms > sz) return 0;
  const uint8_t *m = (const uint8_t *)d + mo;
  return !memcmp(m, "\xde\xc0\x17\x0b", 4) || !memcmp(m, "BC\xc0\xde", 4);
}
static int served(unsigned plugin, unsigned type, const void *d, size_t sz) {
  if (plugin != 0xffffffffu) return type == 1 || reflect10(plugin, type, d, sz);
  return type == 3 || type == 13 || type == 14 || type == 15;
}
static const char *const kTypeName[20] = {"MTLInvalidRequest", "MTLBuildFunctions", NULL, "MTLBuildLibraryFromSource",
  "MTLBuildOpaqueRequest", "MTLBuildCISPIRequestToArchive", "MTLSpecializeFunction", "MTLDowngradeModule",
  "MTLLogCompilerFailureRequest", "MTLCompilerPingRequest", "MTLStatelessBackendCompileRequest",
  "MTLStitchFunctionDagRequest", NULL, "MTLBuildLibraryFromSourceToArchive", "MTLStitchFunctionDagToArchive",
  "MTLSpecializeFunctionToArchive", "MTLGenerateMachO", "MTLGenerateBinaryArchiveID", NULL,
  "MTLBuildOpaqueRequestWithAIRNT"};
// The failed compile's text for a request served() refuses (WHY: room for it)
static const char *refused_type(unsigned plugin, unsigned type, char *why, size_t wn) {
  if (type == 6) return "MTLSpecializeFunction request type is deprecated, use MTLSpecializeFunctionToArchive";
  if (type == 11) return "MTLStitchFunctionDagRequest request type is deprecated, use MTLStitchFunctionDagToArchive";
  if (type == 10) return "MTLStatelessBackendCompileRequest is served for reflection only by the legacy compiler adapter";
  const char *nm = type < 20 && kTypeName[type] ? kTypeName[type] : NULL;
  int listed = type == 1 || type == 3 || type == 13 || type == 14 || type == 15;  // served with the other binding
  char t[48]; snprintf(t, sizeof t, "request type %u", type);
  snprintf(why, wn, "%s%s is not supported by the legacy compiler adapter", nm ? nm : t,
           !listed ? "" : plugin != 0xffffffffu ? " with a compiler plugin" : " without a compiler plugin");
  return why;
}

static void build(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  int i = ++n;
  fnptr_reset();  // fnptr.c: names only for this request's reply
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
  char whyb[160];
  const char *why = served(plugin, type, d, sz) ? NULL : refused_type(plugin, type, whyb, sizeof whyb);
  if (why && !(getenv("HAO_STANDIN_TYPES") && !strcmp(getenv("HAO_STANDIN_TYPES"), "1"))) {
    note("#%d type %u (%zu B) not sent to the legacy compilers: %s", i, type, sz, why);
    cb(2, NULL, 0, why);
    dumplog(i, "#%d delivered to 27 (type %u, refused)\n", i, type);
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
    // type 3 (MTLBuildLibraryFromSource) is type 13's request without the archive: one handler in 32023, one layout
    char std_from[24] = "";  // type 3 and 13: the language version the source asked for, when lowered to 3.0
    if ((type == 13 || type == 3) && frontend27_build(i, type, d, sz, cb)) {  // frontend27.c: 27's own frontend
      dumplog(i, "#%d delivered to 27 (type %u, frontend27)\n", i, type);
      return;
    }
    if (type == 13 || type == 3) {
      size_t nsz; int ch; d = translate13(i, d, sz, &nsz, &ch, std_from); sz = nsz; if (ch) dump("sent", i, d, sz); }
    char *nogo = NULL;  // type 15 of a module 31001 cannot read (airpass.c): a failed compile
    if (type == 15 && air_module(d, sz) && air_specialize_refused(i, (const uint8_t *)d + ((const uint32_t *)d)[24],
                                                                  ((const uint32_t *)d)[25], &nogo)) {
      char msg[600]; snprintf(msg, sizeof msg, "the legacy compiler cannot read this function: %s", nogo ? nogo : "");
      free(nogo); cb(2, NULL, 0, msg);
      dumplog(i, "#%d delivered to 27 (type 15, refused)\n", i);
      return;
    }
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
    if (std_from[0] && rp->st != 0) {  // a source lowered to Metal 3.0 that 31001 did not compile: say so
      char *m = std_note(rp->err, std_from); free(rp->err); rp->err = m;
      dumplog(i, "#%d source asked for %s, compiled as metal3.0: failed\n", i, std_from);
    }
    cb(rp->st, rp->r, rp->rs, rp->err); reply_free(rp);
    dumplog(i, "#%d delivered to 27 (type %u)\n", i, type);
    return;
  }
  // A plugin-bound request: 3802's LLVM cannot read 27's AIR, and on a module it cannot parse its default diagnostic handler aborts
  // the process (27's MTLCompilerService: 25 crashes in an app sweep, MPSNDArray's ndArrayConvolution2D and another
  // kernel that call visible functions, which the type-7 downgrade cannot resolve: "unresolved visible function
  // reference"). So a request whose module was not downgraded is never sent: 27 gets a failed compile with 31001's
  // reason (status 2, as 27's own compiler answers a request it cannot serve).
  // A request whose linked functions the downgrade linked into the module (req7_link) names none when it goes to
  // 3802 (3802 reads 13.x's words, which are 0 in 27's header; 27's own count is cleared too).
  uint8_t *sent = NULL;
  int air = air_module(d, sz);
  if (!air && served(plugin, type, d, sz)) {  // type 1 and 10 always carry one: a request without is not 27's
    note("#%d type %u (%zu B) not sent to 3802: no AIR module record in it", i, type, sz);
    cb(2, NULL, 0, "the legacy compiler adapter found no AIR module in this request");
    dumplog(i, "#%d delivered to 27 (type %u, no module)\n", i, type);
    return;
  }
  if (air) {  // by its record, whatever the type (HAO_STANDIN_TYPES=1 sends others too)
    uint8_t *m = NULL; uint32_t mn = 0; char *why = NULL; size_t on = 0;
    if (!downgrade(i, d, sz, &m, &mn, &why)) { sent = resplice(d, sz, NULL, 0, m, mn, &on); free(m); }
    if (!sent) {
      note("#%d type %u (%zu B) not sent to 3802: its AIR could not be downgraded: %.300s", i, type, sz,
           why ? why : "the downgraded module could not be spliced in");
      char msg[600]; snprintf(msg, sizeof msg, "the legacy compiler cannot read this function: %s",
                              why ? why : "the downgraded module could not be spliced in");
      free(why);
      cb(2, NULL, 0, msg);
      dumplog(i, "#%d delivered to 27 (type %u, not downgraded)\n", i, type);
      return;
    }
    free(why);
    if (link_functions() && on >= HDR27 && ((uint32_t *)sent)[W_HEADER] == HDR27) ((uint32_t *)sent)[W27_LINKED] = 0;
    if (gFpLinked && on >= HDR27 && ((uint32_t *)sent)[W_HEADER] == HDR27)  // fnptr.c linked both lists into the module
      ((uint32_t *)sent)[W27_VISIBLE] = ((uint32_t *)sent)[W27_LINKED] = 0;
    say("[standin] #%d 27 request %zu -> %zu B with the downgraded module (%u B)\n", i, sz, on, mn);
    char lw[200];
    if (layouts13(i, sent, on, lw, sizeof lw) < 0) {  // 27's vertex buffer layouts in 3802's form
      note("#%d type %u not sent to 3802: %s", i, type, lw);
      char msg[300]; snprintf(msg, sizeof msg, "the legacy compiler cannot read this pipeline: %s", lw);
      free(sent); cb(2, NULL, 0, msg);
      dumplog(i, "#%d delivered to 27 (type %u, vertex descriptor refused)\n", i, type);
      return;
    }
    d = sent; sz = on; dump("sent", i, d, sz);
  }
  rp = call((build_t)S3802("MTLCodeGenServiceBuildRequest"), s, plugin, type, d, sz, i, "3802");
  char *mw = NULL;  // airpass.c: a simdgroup_matrix kernel 3802 built narrower than 32 lanes is a failed compile
  if (rp->st == 0 && type == 1 && air && air_matrix_refused(i, rp->r, rp->rs, &mw)) {
    note("#%d type %u: %s", i, type, mw ? mw : "simdgroup_matrix needs a 32-lane SIMD-group");
    cb(2, NULL, 0, mw ? mw : "simdgroup_matrix needs a 32-lane SIMD-group");
    free(mw); reply_free(rp);
    dumplog(i, "#%d delivered to 27 (type %u, simdgroup_matrix width)\n", i, type);
    return;
  }
  size_t ns; uint8_t *fixed = rp->st == 0 && type == 1 && reflection_fix() ? reflection27(i, rp->r, rp->rs, &ns) : NULL;
  size_t fs; uint8_t *fnr = rp->st == 0 && type == 1 && air ? fnptr_reply(i, fixed ?: rp->r, fixed ? ns : rp->rs, &fs) : NULL;
  if (fnr) { free(fixed); fixed = fnr; ns = fs; }  // fnptr.c: the visible functions' names for the client's handles
  size_t ls; uint8_t *lim = rp->st == 0 && type == 1 && air ? air_limit_reply(i, fixed ?: rp->r, fixed ? ns : rp->rs, &ls) : NULL;
  if (lim) { free(fixed); fixed = lim; ns = ls; }  // airpass.c: the kernel's threadgroup limit for the client
  if (fixed) { dump("reply27", i, fixed, ns); cb(rp->st, fixed, ns, rp->err); free(fixed); }
  else cb(rp->st, rp->r, rp->rs, rp->err);
  reply_free(rp);  // like the compilers' own buffers, valid only during the reply: 27 copies what it keeps
  dumplog(i, "#%d delivered to 27 (type %u)\n", i, type);
  say("[standin] #%d BuildRequest returned\n", i);
}
