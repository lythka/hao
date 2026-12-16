// libHaoMetalShim.dylib (installed: Metal.framework/Versions/A/libHaoMetal.dylib; x86_64): what OCLP's MTL drivers
// need from macOS 27's Metal besides what it exports. Metal27
// (27's own x86_64 Metal, cut from a pinned build's cache: 27.2.1 26B131 or 27.3 26C62) re-exports this dylib
// (LC_REEXPORT_DYLIB), so OCLP's driver, which links /System/.../Metal, resolves through it unchanged.
//   - the ivar offsets the pinned drivers and OCLP's 31001 MTLCompiler bind (ivars.inc, generated from their binds:
//     make.py ivars). 27's Metal exports every one of them itself, and its own symbol wins; the shim's copy, filled
//     at load from the Objective-C runtime, is there for a Metal that does not. A managed driver's first device is
//     admitted only when the facts about it hold (hao_device_admission: Metal, ivars, superclasses, donor tables,
//     plugin UUID, bound offsets, weak libraries); otherwise it gets no device at all (selectors.m device_init).
//   - copyAndNullifyRefsInDescriptor: bound (never called) by the 31001 cut; 27 does not export it.
//   - the private descriptor structs a driver reads by the offsets of the Metal it was built for (its donor: MetalOld
//     306 for the HD 4000, Metal 263.8 for OCLP's 12.5 drivers), handed to it in that layout (layouts.inc: one table
//     set per donor, picked by the calling driver's image; see install_layouts).
//   - selectors.m: the Metal selectors 27's Metal sends to the driver's objects that the driver does not answer, added
//     to the driver's classes when its first device is made (HAO_METAL27_SELECTORS=0 turns it off).
//   - HAO_METAL27_INTERNAL=1: make MTLEnvVarAggregator::isInternalBuild(false) return true in this process, so
//     MTL_MONOLITHIC_COMPILER=1 selects the in-process compiler connection. A data write (the function's cached
//     answer), located by its instruction pattern in the loaded Metal27, which must match exactly once; anything else
//     refuses (exit 70), nothing is guessed.
// Also refuses (exit 70) unless the process's only Metal is a pinned build's Metal27 (UUID) and MetalOld is not loaded.
// Installed build (-DHAO_METAL27_INSTALLED, make.py installed; every process that loads Metal on the system): Metal
// compiles the way Apple ships it, out of process through 27's own MTLCompilerService (which dlopens the stand-in
// at MTLCompiler.framework/Versions/32023); the flip happens only with HAO_METAL27_INTERNAL=1. Nothing is printed
// unless HAO_SHIM_LOG=1, and a refusal never ends the process: it goes to the unified log (subsystem
// org.hao.metal27) and the shim does nothing more in that process but refuse a managed driver's devices.
#include <CoreFoundation/CoreFoundation.h>
#include <dlfcn.h>
#include <objc/runtime.h>
#include <mach-o/dyld.h>
#include <mach-o/getsect.h>
#include <mach-o/loader.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <stdarg.h>
#include <os/lock.h>
#ifdef HAO_METAL27_INSTALLED
#include <os/log.h>
#endif

#if !defined(METAL27_UUIDS) && defined(METAL27_UUID)
#define METAL27_UUIDS METAL27_UUID
#endif
#ifndef METAL27_UUIDS
#error "build with -DMETAL27_UUIDS=\"<uuid of each pinned build's Metal27, comma-separated>\""
#endif

// ivars.inc: IMPORTER(bit, match, label, donor), IVAR(i, class, ivar, symbol, importers), SUPER(class, importers),
// PLUGIN(bit, uuid). HAO_IVARS_INC names another table (host tests: fake importers).
#ifndef HAO_IVARS_INC
#define HAO_IVARS_INC "ivars.inc"
#endif
#define IMPORTER(bit, match, label, donor)
#define SUPER(cls, mask)
#define PLUGIN(bit, uuid)
#define IVAR(i, cls, ivar, sym, mask) __attribute__((visibility("default"))) ptrdiff_t hao_ivar_##i __asm__(sym) = -1;
#include HAO_IVARS_INC
#undef IVAR
static const struct { const char *cls, *ivar, *sym; ptrdiff_t *slot; uint32_t mask; } table[] = {
#define IVAR(i, cls, ivar, sym, mask) {#cls, #ivar, sym, &hao_ivar_##i, mask},
#include HAO_IVARS_INC
#undef IVAR
};
static const struct { const char *cls; uint32_t mask; } supers[] = {
#undef SUPER
#define SUPER(cls, mask) {#cls, mask},
#define IVAR(...)
#include HAO_IVARS_INC
#undef IVAR
#undef SUPER
};
static const struct { const char *match, *label, *donor; } importers[] = {
#undef IMPORTER
#define IMPORTER(bit, match, label, donor) [bit] = {match, label, donor},
#define IVAR(...)
#define SUPER(...)
#include HAO_IVARS_INC
#undef IVAR
#undef SUPER
#undef IMPORTER
};
#define NIMPORTERS (sizeof importers / sizeof *importers)
_Static_assert(NIMPORTERS <= 32, "importer masks are 32-bit");
// The image each importer's facts were taken from (LC_UUID): another image at its path is another plugin.
static const char *const plugin_uuid[NIMPORTERS] = {
#undef PLUGIN
#define IMPORTER(...)
#define IVAR(...)
#define SUPER(...)
#define PLUGIN(bit, uuid) [bit] = uuid,
#include HAO_IVARS_INC
#undef IMPORTER
#undef IVAR
#undef SUPER
#undef PLUGIN
};

// OCLP's 31001 MTLCompiler (13.6-25) is cut from a shared cache: its GOT binds 146 Metal symbols, among them this
// function and 31 ivar offsets, but its code reads 8 of those slots (none of these). dyld must still resolve every
// bind to load it, and 27's Metal does not export this one: a stub that is never called.
__attribute__((visibility("default"))) void copyAndNullifyRefsInDescriptor(void) {
  fprintf(stderr, "[shim] copyAndNullifyRefsInDescriptor called: a stub for a GOT slot of OCLP's 31001 cut\n");
  abort();
}

static int verbose(void) {
#ifdef HAO_METAL27_INSTALLED
  const char *e = getenv("HAO_SHIM_LOG");
  return e && !strcmp(e, "1");
#else
  return 1;
#endif
}
__attribute__((format(printf, 1, 2))) static void say(const char *fmt, ...) {
  if (!verbose()) return;
  va_list a; va_start(a, fmt); vfprintf(stderr, fmt, a); va_end(a);
}
#ifdef HAO_METAL27_INSTALLED
static os_log_t olog(void) {
  static os_log_t l;
  if (!l) l = os_log_create("org.hao.metal27", "shim");
  return l;
}
#endif
// Returns -1 (installed build: logged, and the caller stops) or ends the process with 70 (test bundle).
static int refuse(const char *why) {
  say("[shim] REFUSE: %s\n", why);
#ifdef HAO_METAL27_INSTALLED
  os_log_error(olog(), "refused in %{public}s (pid %d): %{public}s", getprogname(), getpid(), why);
  return -1;
#else
  fflush(stderr);
  _exit(70);
#endif
}

static void uuid_of(const struct mach_header_64 *h, char out[37]) {
  const uint8_t *p = (const uint8_t *)(h + 1);
  out[0] = 0;
  for (uint32_t i = 0; i < h->ncmds; i++) {
    const struct load_command *lc = (const void *)p;
    if (lc->cmd == LC_UUID) {
      const uint8_t *u = ((const struct uuid_command *)lc)->uuid;
      snprintf(out, 37, "%02X%02X%02X%02X-%02X%02X-%02X%02X-%02X%02X-%02X%02X%02X%02X%02X%02X", u[0], u[1], u[2], u[3],
               u[4], u[5], u[6], u[7], u[8], u[9], u[10], u[11], u[12], u[13], u[14], u[15]);
      return;
    }
    p += lc->cmdsize;
  }
}

static const struct mach_header_64 *gMetal;
// Why this process's Metal cannot serve a managed driver (check_metal), or NULL: every managed device is refused.
static const char *gProcessWhy;

static int uuid_pinned(const char *u) {
  const char *l = METAL27_UUIDS;
  size_t n = strlen(u);
  for (const char *p = l; (p = strstr(p, u)); p += n)
    if ((p == l || p[-1] == ',') && (p[n] == ',' || !p[n])) return n == 36;
  return 0;
}

static int check_metal(void) {
  int metals = 0, old = 0;
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const char *n = _dyld_get_image_name(i);
    if (!n) continue;
    if (strstr(n, "MetalOld")) { old++; say("[shim] loaded: %s\n", n); }
    size_t l = strlen(n), k = strlen("/Metal.framework/Versions/A/Metal");
    if (l >= k && !strcmp(n + l - k, "/Metal.framework/Versions/A/Metal")) {
      char u[37]; uuid_of((const struct mach_header_64 *)_dyld_get_image_header(i), u);
      say("[shim] Metal image: %s uuid %s\n", n, u);
      metals++;
      if (uuid_pinned(u)) gMetal = (const struct mach_header_64 *)_dyld_get_image_header(i);
    }
  }
  if (!gMetal) gProcessWhy = "the loaded Metal is not a pinned build's Metal27 (uuid " METAL27_UUIDS ")";
  else if (metals != 1) gProcessWhy = "more than one Metal image is loaded";
  else if (old) gProcessWhy = "MetalOld is loaded next to Metal27";
  return gProcessWhy ? refuse(gProcessWhy) : 0;
}

// The importers (ivars.inc) that bind an ivar or subclass a class this Metal lacks, or whose descriptor structs this
// shim cannot hand them in their layout: refused at their first device, with the first reason found.
static uint32_t gBadImporters;
static const char *gBadWhy[32];
static void mark_bad(uint32_t mask, const char *why) {
  for (size_t b = 0; b < 32; b++)
    if ((mask >> b & 1) && !(gBadImporters >> b & 1)) gBadWhy[b] = why;
  gBadImporters |= mask;
}

static void fill_ivars(void) {
  unsigned missing = 0;
  for (size_t i = 0; i < sizeof table / sizeof *table; i++) {
    Class c = objc_getClass(table[i].cls);
    Ivar v = c ? class_getInstanceVariable(c, table[i].ivar) : NULL;
    if (!v) {
      say("[shim] MISSING ivar %s.%s (importers %#x)\n", table[i].cls, table[i].ivar, table[i].mask);
      mark_bad(table[i].mask, "binds ivars or subclasses classes this Metal lacks");
      missing++;
      continue;
    }
    *table[i].slot = ivar_getOffset(v);
    if (getenv("HAO_SHIM_LOG")) say("[shim] %s.%s = %td\n", table[i].cls, table[i].ivar, *table[i].slot);
  }
  for (size_t i = 0; i < sizeof supers / sizeof *supers; i++)
    if (!objc_getClass(supers[i].cls)) {
      say("[shim] MISSING class %s (importers %#x)\n", supers[i].cls, supers[i].mask);
      mark_bad(supers[i].mask, "binds ivars or subclasses classes this Metal lacks");
      missing++;
    }
  say("[shim] %zu ivar offsets filled, %zu superclasses checked, %u missing\n", sizeof table / sizeof *table,
      sizeof supers / sizeof *supers, missing);
  for (size_t b = 0; b < NIMPORTERS; b++)
    if (gBadImporters >> b & 1) say("[shim] %s: lacks what it binds from this Metal\n", importers[b].label);
}

// Called (selectors.m) at the first device of a driver image PATH: 0 refuses it (test build: exit 70) when it is an
// importer this Metal lacks something for. An image that is no importer of ivars.inc is let through.
__attribute__((visibility("default"))) int hao_driver_abi_ok(const char *path) {
  for (size_t b = 0; b < NIMPORTERS; b++) {
    if (!path || !strstr(path, importers[b].match) || !(gBadImporters >> b & 1)) continue;
    char why[512];
    snprintf(why, sizeof why, "%s %s", importers[b].label, gBadWhy[b] ? gBadWhy[b] : "cannot be served");
    refuse(why);
    return 0;
  }
  return 1;
}

// ---- device admission. A managed driver (an importer of ivars.inc whose image is at its path) gets a device only when
// everything the shim's facts about it rest on holds at that device's creation; otherwise the device is not made (a
// nil from its initializer, selectors.m) and nothing of the shim is attached to the driver. Checked, first failure
// wins:
//   - this process's Metal is a pinned build's Metal27, alone, without MetalOld (check_metal);
//   - every ivar and Metal superclass the importer binds exists, and its descriptor tables are in this shim (fill_ivars,
//     install_layouts);
//   - the image is the one the facts were taken from (PLUGIN: its LC_UUID);
//   - every ivar offset the image binds (the symbol as it resolves from Metal: 27's own, else the shim's copy) is the
//     runtime's offset of that ivar now;
//   - every library the image loads weakly is loaded (OCLP's drivers load none weakly: each is one a pack added, a
//     device-side shim the driver is incomplete without).
// An image at no importer's path (27's own classes, Apple's drivers, anything else) is not managed: -1, left alone.
static const struct mach_header_64 *image_header(const char *path) {
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const char *n = _dyld_get_image_name(i);
    if (n && !strcmp(n, path)) return (const struct mach_header_64 *)_dyld_get_image_header(i);
  }
  return NULL;
}
static void *metal_handle(void) {
  static void *h;
  Dl_info i;
  if (!h && gMetal && dladdr(gMetal, &i) && i.dli_fname) h = dlopen(i.dli_fname, RTLD_NOLOAD | RTLD_LAZY);
  return h;
}
static int admission(size_t b, const char *path, char *why, size_t n) {
  if (gProcessWhy) { snprintf(why, n, "%s", gProcessWhy); return 0; }
  if (gBadImporters >> b & 1) { snprintf(why, n, "%s", gBadWhy[b] ? gBadWhy[b] : "cannot be served"); return 0; }
  const struct mach_header_64 *h = image_header(path);
  if (!h) { snprintf(why, n, "its image is not loaded under its path"); return 0; }
  if (plugin_uuid[b]) {
    char u[37]; uuid_of(h, u);
    if (strcmp(u, plugin_uuid[b])) { snprintf(why, n, "is not the pinned plugin (uuid %s, pinned %s)", u[0] ? u : "none", plugin_uuid[b]); return 0; }
  }
  void *mh = metal_handle();
  for (size_t i = 0; i < sizeof table / sizeof *table; i++) {
    if (!(table[i].mask >> b & 1)) continue;
    const ptrdiff_t *bound = mh ? dlsym(mh, table[i].sym + 1) : NULL;
    if (!bound) bound = table[i].slot;
    Class c = objc_getClass(table[i].cls);
    Ivar v = c ? class_getInstanceVariable(c, table[i].ivar) : NULL;
    if (!v || *bound != ivar_getOffset(v)) {
      snprintf(why, n, "binds ivar %s.%s at offset %td, the runtime's is %td", table[i].cls, table[i].ivar, *bound,
               v ? ivar_getOffset(v) : (ptrdiff_t)-1);
      return 0;
    }
  }
  const uint8_t *p = (const uint8_t *)(h + 1);
  for (uint32_t i = 0; i < h->ncmds; i++, p += ((const struct load_command *)p)->cmdsize) {
    const struct dylib_command *d = (const void *)p;
    if (d->cmd != LC_LOAD_WEAK_DYLIB) continue;
    const char *name = (const char *)p + d->dylib.name.offset;
    void *l = dlopen(name, RTLD_NOLOAD | RTLD_LAZY);
    if (!l) { snprintf(why, n, "weakly loads %s, which is not loaded", name); return 0; }
    dlclose(l);
  }
  return 1;
}
// Exported for selectors.m and the host tests: 1 a managed image admitted, 0 refused (one diagnostic: the unified log,
// stderr with HAO_SHIM_LOG=1; test build: the process ends with 70), -1 not managed.
__attribute__((visibility("default"))) int hao_device_admission(const char *path) {
  for (size_t b = 0; b < NIMPORTERS; b++) {
    if (!path || !importers[b].match || !strstr(path, importers[b].match)) continue;
    char why[512], msg[768];
    if (admission(b, path, why, sizeof why)) return 1;
    snprintf(msg, sizeof msg, "no device of %s (%s): %s", importers[b].label, path, why);
    refuse(msg);
    return 0;
  }
  return -1;
}

// MTLEnvVarAggregator::isInternalBuild(bool), x86_64: the same code in 27.2 and 27.2.1 (Metal 383.1, 26B123 and 26B131,
// at +0x1a72d8) and 27.3 (Metal 384.7, 26C62, at +0x1a7304), found by this pattern alone, which must match once:
//   55 48 89 e5 53 50       push rbp; mov rbp,rsp; push rbx; push rax
//   b0 01 85 ff 75 10       mov al,1; test edi,edi; jne +0x10        (argument true -> return 1)
//   8a 05 <guard rel32>     mov al,[rip+guard]                       (function-local static: guard byte)
//   84 c0 74 ..             test al,al; je <init>
//   8a 05 <value rel32>     mov al,[rip+value]                       (cached answer)
static const uint8_t kHead[] = {0x55, 0x48, 0x89, 0xe5, 0x53, 0x50, 0xb0, 0x01, 0x85, 0xff, 0x75, 0x10, 0x8a, 0x05};

static int matches(const uint8_t *f) {
  return !memcmp(f, kHead, sizeof kHead) && f[0x12] == 0x84 && f[0x13] == 0xc0 && f[0x14] == 0x74 && f[0x16] == 0x8a &&
         f[0x17] == 0x05;
}

static int flip_internal(void) {
  unsigned long tsize = 0, dsize = 0;
  const uint8_t *text = getsectiondata(gMetal, "__TEXT", "__text", &tsize);
  const uint8_t *dirty = getsegmentdata(gMetal, "__DATA_DIRTY", &dsize);
  if (!text || !dirty) return refuse("Metal27 has no __TEXT,__text or __DATA_DIRTY");
  const uint8_t *hit = NULL; int count = 0;
  for (unsigned long i = 0; i + 0x1c <= tsize; i++)
    if (text[i] == 0x55 && matches(text + i)) { hit = text + i; count++; }
  say("[shim] isInternalBuild pattern: %d match(es) in Metal27 __text\n", count);
  if (count != 1) return refuse("isInternalBuild instruction pattern not found exactly once");
  long off = (long)(hit - (const uint8_t *)gMetal);
  int32_t dg, dv; memcpy(&dg, hit + 0x0e, 4); memcpy(&dv, hit + 0x18, 4);
  volatile uint8_t *guard = (uint8_t *)(hit + 0x12 + dg), *value = (uint8_t *)(hit + 0x1c + dv);
  if ((const uint8_t *)guard < dirty || (const uint8_t *)guard >= dirty + dsize ||
      (const uint8_t *)value < dirty || (const uint8_t *)value >= dirty + dsize)
    return refuse("isInternalBuild static is not in Metal27 __DATA_DIRTY");
  say("[shim] isInternalBuild fn=+%#lx guard=%p (was %u) value=%p (was %u)\n", off, guard, *guard, value, *value);
  *value = 1; *guard = 1;
  setenv("MTL_MONOLITHIC_COMPILER", "1", 0);
  say("[shim] isInternalBuild forced to true; MTL_MONOLITHIC_COMPILER=%s\n", getenv("MTL_MONOLITHIC_COMPILER"));
  return 0;
}

int hao_selectors_install(const void *stub, void (*say)(const char *, ...));   // selectors.m
int hao_selectors_guard(const void *metal, void (*say)(const char *, ...));     // selectors.m

// ---- private descriptor structs. A driver asks a descriptor for its private struct (-_descriptorPrivate /
// -descriptorPrivate) and reads fields at the offsets of the Metal it was built for (its donor, ivars.inc IMPORTER).
// 27 inserted fields and widened bitfields in several of them (layouts.inc, generated by abi.py from the binaries' ObjC
// metadata: one table set per donor). Each class with a table gets one trampoline; for a caller inside an importer's
// image it returns a copy in that importer's donor layout, kept alive with the descriptor (an associated object per
// table, made once under a lock) and translated again only when 27's struct changed since the last translation, so two
// threads reading one descriptor never see it half written. A caller in no importer, or whose donor has no table for
// the class (the struct kept its place), gets 27's own struct. A class whose 27 encoding of _private is not the one in
// a table is left untranslated, and the importers of that table's donor are refused at their first device; so is an
// importer whose donor has no DONOR row (a shim built without that donor's Metal). HAO_METAL27_LAYOUTS=0 turns it all
// off (A/B). The drivers only read these structs (every function of the HD 4000 driver that takes one takes it const;
// no store through the returned pointer at its 26 call sites): a write into the copy is reported (once per table) and
// is not carried back to 27's struct.
typedef struct { const char *name; int oo, os, ob, ow, no, ns, nb, nw, cv; } hao_field;
typedef struct {
  const char *cls, *sel, *sname; size_t osize, nsize; const char *nenc, *donor; const hao_field *f; size_t n;
  int slot, active, wrote;
} hao_layout;
#define DONOR(name)
#define LAYOUT_BEGIN(k, c, s, st, os, ns, enc, oenc, donor) static const hao_field fields_##k[] = {
#define FIELD(n, oo, os, ob, ow, no, ns, nb, nw, cv) {n, oo, os, ob, ow, no, ns, nb, nw, cv},
#define LAYOUT_END(k) };
#include "layouts.inc"
#undef LAYOUT_BEGIN
#undef FIELD
#undef LAYOUT_END
#define LAYOUT_BEGIN(k, c, s, st, os, ns, enc, oenc, donor) \
  [k] = {#c, #s, #st, os, ns, enc, donor, fields_##k, sizeof fields_##k / sizeof *fields_##k, -1, 0, 0},
#define FIELD(...)
#define LAYOUT_END(k)
static hao_layout layouts[] = {
#include "layouts.inc"
};
#undef LAYOUT_BEGIN
#undef FIELD
#undef LAYOUT_END
#undef DONOR
#define NLAYOUTS (sizeof layouts / sizeof *layouts)
static const char *const donors[] = {
#define DONOR(name) name,
#define LAYOUT_BEGIN(...)
#define FIELD(...)
#define LAYOUT_END(k)
#include "layouts.inc"
#undef DONOR
#undef LAYOUT_BEGIN
#undef FIELD
#undef LAYOUT_END
};
#define NDONORS (sizeof donors / sizeof *donors)

// A class with a table (one per class and selector): its 27 method and, per donor, the table to use (-1: none).
#define MAXSLOTS 8
static struct { const char *cls, *sel; IMP orig; int table[NDONORS]; } slots[MAXSLOTS];
static size_t nslots;
static int importer_donor[NIMPORTERS];       // index into donors, or -1

static uint64_t getbits(const uint8_t *p, int bit, int bits) {
  uint64_t v = 0; memcpy(&v, p + bit / 8, (size_t)((bit % 8 + bits + 7) / 8));
  return (v >> (bit % 8)) & (bits == 64 ? ~0ull : (1ull << bits) - 1);
}
static void putbits(uint8_t *p, int bit, int bits, uint64_t val) {
  size_t n = (size_t)((bit % 8 + bits + 7) / 8); uint64_t v = 0, m = (bits == 64 ? ~0ull : (1ull << bits) - 1) << (bit % 8);
  memcpy(&v, p + bit / 8, n); v = (v & ~m) | ((val << (bit % 8)) & m); memcpy(p + bit / 8, &v, n);
}
// exported for the host test (tests/test_shim.py): translate struct SRC (27 layout) of layout K into DST (its donor's)
__attribute__((visibility("default"))) void hao_translate(size_t k, const void *src, void *dst) {
  const hao_layout *L = &layouts[k]; const uint8_t *s = src; uint8_t *d = dst;
  memset(d, 0, L->osize);
  for (size_t i = 0; i < L->n; i++) {
    const hao_field *f = &L->f[i];
    if (f->no < 0) continue;
    if (f->os) { memcpy(d + f->oo, s + f->no, (size_t)(f->os < f->ns ? f->os : f->ns)); continue; }
    uint64_t v = getbits(s + f->no, f->nb, f->nw);
    if (f->cv == 1) v = v != 0; else if (f->cv == 2) v = v == 1;
    putbits(d + f->oo, f->ob, f->ow, v);
  }
}
__attribute__((visibility("default"))) size_t hao_layout_count(void) { return NLAYOUTS; }
__attribute__((visibility("default"))) const char *hao_layout_name(size_t k, size_t *osize, size_t *nsize) {
  if (osize) *osize = layouts[k].osize;
  if (nsize) *nsize = layouts[k].nsize;
  return layouts[k].sname;
}
__attribute__((visibility("default"))) const char *hao_layout_donor(size_t k) { return layouts[k].donor; }

// The importer (ivars.inc) whose image holds code address RA, or -1.
static int importer_of(const void *ra) {
  Dl_info i;
  if (!ra || !dladdr(ra, &i) || !i.dli_fname) return -1;
  for (size_t b = 0; b < NIMPORTERS; b++)
    if (strstr(i.dli_fname, importers[b].match)) return (int)b;
  return -1;
}
static os_unfair_lock gPrivLock = OS_UNFAIR_LOCK_INIT;
static void report_write(hao_layout *L) {
  if (__atomic_exchange_n(&L->wrote, 1, __ATOMIC_RELAXED)) return;
  say("[shim] layouts: the driver wrote into its copy of %s (%s layout; not carried back to 27's struct)\n", L->sname,
      L->donor);
#ifdef HAO_METAL27_INSTALLED
  os_log_fault(olog(), "the driver wrote into its %{public}s-layout copy of %{public}s in %{public}s", L->donor, L->sname,
               getprogname());
#endif
}
// One block per descriptor and table: [0, osize) the copy the driver gets, [osize, 2 osize) the copy as translated
// (a difference is a driver write), [2 osize, 2 osize + nsize) 27's struct as last translated.
static void *private_for(size_t slot, id self, SEL cmd, const void *ra) {
  void *p = ((void *(*)(id, SEL))slots[slot].orig)(self, cmd);
  int imp = p ? importer_of(ra) : -1;
  int k = imp >= 0 && importer_donor[imp] >= 0 ? slots[slot].table[importer_donor[imp]] : -1;
  if (k < 0) return p;
  hao_layout *L = &layouts[k];
  os_unfair_lock_lock(&gPrivLock);
  CFMutableDataRef d = (CFMutableDataRef)objc_getAssociatedObject(self, L);
  int fresh = !d;
  if (fresh) {
    d = CFDataCreateMutable(NULL, 0);
    CFDataSetLength(d, (CFIndex)(2 * L->osize + L->nsize));      // zero-filled
    objc_setAssociatedObject(self, L, (id)(void *)d, OBJC_ASSOCIATION_RETAIN);
    CFRelease(d);
  }
  uint8_t *o = CFDataGetMutableBytePtr(d), *as = o + L->osize, *was = as + L->osize;
  if (!fresh && memcmp(o, as, L->osize)) report_write(L);
  if (fresh || memcmp(was, p, L->nsize)) {
    hao_translate((size_t)k, p, o);
    memcpy(as, o, L->osize);
    memcpy(was, p, L->nsize);
  }
  os_unfair_lock_unlock(&gPrivLock);
  return o;
}
#define TRAMP(k) static void *tramp##k(id self, SEL cmd) { return private_for(k, self, cmd, __builtin_return_address(0)); }
TRAMP(0) TRAMP(1) TRAMP(2) TRAMP(3) TRAMP(4) TRAMP(5) TRAMP(6) TRAMP(7)
static void *(*const tramps[])(id, SEL) = {tramp0, tramp1, tramp2, tramp3, tramp4, tramp5, tramp6, tramp7};
_Static_assert(MAXSLOTS == sizeof tramps / sizeof *tramps, "one trampoline per slot");

static int donor_index(const char *name) {
  for (size_t d = 0; d < NDONORS; d++)
    if (!strcmp(donors[d], name)) return (int)d;
  return -1;
}
static void refuse_donor(int d, const char *why) {
  for (size_t b = 0; b < NIMPORTERS; b++)
    if (importer_donor[b] == d && !(gBadImporters >> b & 1)) {
      say("[shim] layouts: %s: %s\n", importers[b].label, why);
      mark_bad(1u << b, why);
    }
}

static void install_layouts(void) {
  const char *off = getenv("HAO_METAL27_LAYOUTS");
  for (size_t b = 0; b < NIMPORTERS; b++) {
    importer_donor[b] = donor_index(importers[b].donor);
    if (importer_donor[b] < 0 && !(off && !strcmp(off, "0"))) {
      say("[shim] layouts: %s: no descriptor tables for its Metal %s in this shim\n", importers[b].label, importers[b].donor);
      mark_bad(1u << b, "is built against a Metal whose descriptor tables this shim lacks");
    }
  }
  if (off && !strcmp(off, "0")) { say("[shim] layouts: off (HAO_METAL27_LAYOUTS=0)\n"); return; }
  for (size_t k = 0; k < NLAYOUTS; k++) {
    hao_layout *L = &layouts[k];
    int d = donor_index(L->donor);
    Class c = objc_getClass(L->cls);
    Ivar v = c ? class_getInstanceVariable(c, "_private") : NULL;
    Method m = c ? class_getInstanceMethod(c, sel_registerName(L->sel)) : NULL;
    const char *enc = v ? ivar_getTypeEncoding(v) : NULL;
    if (!m || !enc || strcmp(enc, L->nenc)) {
      say("[shim] layouts: %s.%s not as expected (%s); left untranslated\n", L->cls, L->sel,
          !m ? "no method" : !enc ? "no _private" : "encoding differs");
      refuse_donor(d, "reads a descriptor struct this shim cannot translate");
      continue;
    }
    size_t s = 0;
    while (s < nslots && (strcmp(slots[s].cls, L->cls) || strcmp(slots[s].sel, L->sel))) s++;
    if (s == nslots) {
      if (nslots == MAXSLOTS) { say("[shim] layouts: more classes than trampolines\n"); refuse_donor(d, "reads a descriptor struct this shim cannot translate"); continue; }
      slots[s].cls = L->cls; slots[s].sel = L->sel;
      for (size_t i = 0; i < NDONORS; i++) slots[s].table[i] = -1;
      slots[s].orig = method_setImplementation(m, (IMP)tramps[s]);
      nslots++;
    }
    slots[s].table[d] = (int)k;
    L->slot = (int)s;
    L->active = 1;
    say("[shim] layouts: -[%s %s] -> %s in %s layout for its drivers (%zu -> %zu B, %zu fields)\n",
        L->cls, L->sel, L->sname, L->donor, L->nsize, L->osize, L->n);
  }
}

// The in-process compiler, only when asked (HAO_METAL27_INTERNAL=1): the test bundle and the host replay. Otherwise
// 27's Metal sends every compile to MTLCompilerService over XPC; the image installs 27.2.1's own service, which
// loads the stand-in in its own process (patches/golden-gate-metal27).
static int want_internal(void) {
  const char *e = getenv("HAO_METAL27_INTERNAL");
  return e && !strcmp(e, "1");
}

// Any Metal image loaded (the refused process's), for the admission hook.
static const struct mach_header_64 *any_metal(void) {
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const char *n = _dyld_get_image_name(i);
    size_t l = n ? strlen(n) : 0, k = strlen("/Metal.framework/Versions/A/Metal");
    if (l >= k && !strcmp(n + l - k, "/Metal.framework/Versions/A/Metal")) return (const struct mach_header_64 *)_dyld_get_image_header(i);
  }
  return NULL;
}

__attribute__((constructor)) static void shim_init(void) {
  say("[shim] libHaoMetalShim loaded (pid %d)\n", getpid());
  if (check_metal()) {
    // installed build: nothing else of the shim here, but a managed driver's devices are refused (admission)
    hao_selectors_guard(any_metal(), say);
    return;
  }
  fill_ivars();
  install_layouts();
  hao_selectors_install(gMetal, say);
  if (want_internal()) flip_internal();
  else say("[shim] isInternalBuild left alone (HAO_METAL27_INTERNAL): XPC compiler path\n");
}
