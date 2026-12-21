#include <Headers/kern_mach.hpp>
#include <Headers/kern_util.hpp>
#include <IOKit/IOLocks.h>
#include <kern/thread.h>
#include <libkern/c++/OSData.h>
#include <Headers/kern_api.hpp>
#include <Headers/kern_patcher.hpp>
#include <Headers/kern_util.hpp>
#include <Headers/plugin_start.hpp>
#include <IOKit/IOLib.h>
#include <IOKit/IOService.h>
#include <libkern/c++/OSBoolean.h>
#include <libkern/c++/OSDictionary.h>
#include <libkern/c++/OSObject.h>
#include <libkern/c++/OSString.h>
#include <string.h>
#include <sys/sysctl.h>

static constexpr size_t kRootSlots = 0x900 / sizeof(uintptr_t);
static constexpr size_t kSurfSlots = 0x380 / sizeof(uintptr_t);

static uintptr_t sRootVtable[2 + kRootSlots] = {};
static uintptr_t sSurfVtable[2 + kSurfSlots] = {};
static bool sRootVtableReady = false;
static bool sSurfVtableReady = false;
static mach_vm_address_t sSymGRoot = 0;

using RootStartFn      = bool (*)(void *, void *);
using SurfInit4Fn      = bool (*)(void *, void *, void *, void *, void *);
using CopyValueCStrFn  = OSObject *(*)(const void *self, const char *key, uint32_t *flags);
using SurfBoolGetterFn = bool (*)(const void *self);

static RootStartFn      origRootStart     = nullptr;
static SurfInit4Fn      origSurfInit4     = nullptr;
static CopyValueCStrFn  origCopyValueCStr = nullptr;
static SurfBoolGetterFn fnIsDisplayable   = nullptr;
static SurfBoolGetterFn fnIsPixelCasting  = nullptr;

static const char *sKeyCreationProps = nullptr;
static const char *sKeyIsDisplayable = nullptr;
static const char *sKeyPixelCasting  = nullptr;

static int sErrRootStart  = -1;
static int sErrSurfInit4  = -1;
static int sErrSetPurg    = -1;
static int sErrFlushPC    = -1;
static int sErrCopyVal    = -1;
static int sErrDispCast   = -1;
static int sErrIoaPlane1  = -1;
static int sErrIoaPlane2  = -1;
static int sErrIoaShared1 = -1;
static int sErrIoaShared2 = -1;
static int sErrIoaMemD1   = -1;
static int sErrIoaMemD2     = -1;
static int sErrIoaSurfID1   = -1;
static int sErrIoaSurfID2   = -1;
static int sErrIoaSurfID3   = -1;
static int sErrIoaCacheCtrl = -1;
static int sErrAmd1         = -1;
static int sErrAmd2         = -1;
static int sErrUpdLim       = -1;
static int sErrSurfRel      = -1;
static int sErrHdMemD1      = -1;
static int sErrHdMemD2      = -1;
static int sErrHdPlane1     = -1;
static int sErrHdDCC        = -1;
static int sErrSurfPDU      = -1;
static int sErrDevCachePDU  = -1;
static int sErrSnbBootDisp  = -1;
static int sErrSnbPipeGuard = -1;
static int sReentPduHits    = 0;
static int sDualLinkReady   = 0;
static bool sEnableIGPUDemux = false;
static bool sGmuxBlanked     = false;
static int sGmuxDemuxRuns    = 0;
static int sVtablePwrSlot    = -1;
static uint32_t sSavedGmuxBL = 0;

using FlushProcCachesFn = void (*)(void *);
static FlushProcCachesFn origFlushProcCaches = nullptr;

struct ActiveDCCSlot {
  thread_t tid;
  void *surf;
};
static ActiveDCCSlot sActiveDCC[32] = {};

static int enterDeviceCacheCallback(void *surf) {
  if (!surf) return -1;
  thread_t me = current_thread();
  for (int i = 0; i < 32; i++) {
    thread_t expected = nullptr;
    if (__atomic_compare_exchange_n(&sActiveDCC[i].tid, &expected, me, false, __ATOMIC_ACQ_REL, __ATOMIC_RELAXED)) {
      __atomic_store_n(&sActiveDCC[i].surf, surf, __ATOMIC_RELEASE);
      return i;
    }
  }
  return -1;
}

static void leaveDeviceCacheCallback(int slot) {
  if (slot < 0 || slot >= 32) return;
  __atomic_store_n(&sActiveDCC[slot].surf, nullptr, __ATOMIC_RELEASE);
  __atomic_store_n(&sActiveDCC[slot].tid, nullptr, __ATOMIC_RELEASE);
}

static bool isInDeviceCacheCallback(void *surf) {
  if (!surf) return false;
  thread_t me = current_thread();
  for (int i = 0; i < 32; i++) {
    if (__atomic_load_n(&sActiveDCC[i].tid, __ATOMIC_ACQUIRE) == me &&
        __atomic_load_n(&sActiveDCC[i].surf, __ATOMIC_ACQUIRE) == surf) {
      return true;
    }
  }
  return false;
}

static uint32_t hookedSurfProcessorDataUpdated(void *surf, bool arg1, bool incSeed) {
  if (!surf) return 0;
  auto *base = static_cast<uint8_t *>(surf);
  IOLock *lck = *reinterpret_cast<IOLock **>(base + 0x50);
  bool didLock = false;
  if (lck) {
    if (isInDeviceCacheCallback(surf)) {
      if (IOLockTryLock(lck)) {
        didLock = true;
      } else {
        __atomic_add_fetch(&sReentPduHits, 1, __ATOMIC_RELAXED);
      }
    } else {
      IOLockLock(lck);
      didLock = true;
    }
  }
  uint32_t seed = 0;
  uint8_t *sharedRW = *reinterpret_cast<uint8_t **>(base + 0x178);
  if (sharedRW) {
    auto *seedPtr = reinterpret_cast<uint32_t *>(sharedRW + 0x0c);
    if (incSeed) {
      seed = __atomic_add_fetch(seedPtr, 1U, __ATOMIC_SEQ_CST);
    } else {
      seed = __atomic_load_n(seedPtr, __ATOMIC_SEQ_CST);
    }
  }
  auto *flagsPtr = reinterpret_cast<uint32_t *>(base + 0x3d8);
  const uint32_t mask = (static_cast<uint32_t>(arg1 ? 1U : 0U) << 4) | 0x0CU;
  __atomic_or_fetch(flagsPtr, mask, __ATOMIC_SEQ_CST);
  if (didLock) {
    IOLockUnlock(lck);
  }
  return seed;
}

static void hookedDevCacheProcessorDataUpdated(void *cache, bool requireFlush) {
  if (!cache) return;
  void *surf = *reinterpret_cast<void **>(static_cast<uint8_t *>(cache) + 0x10);
  if (!surf) return;
  (void)hookedSurfProcessorDataUpdated(surf, requireFlush, false);
  if (requireFlush && origFlushProcCaches && !isInDeviceCacheCallback(surf)) {
    origFlushProcCaches(surf);
  }
}

static bool hasExactPrologue(mach_vm_address_t addr, const uint8_t *expected, size_t len) {
  if (addr < 0xffffff0000000000ULL) return false;
  const uint8_t *p = reinterpret_cast<const uint8_t *>(addr);
  for (size_t i = 0; i < len; i++) {
    if (p[i] != expected[i]) return false;
  }
  return true;
}

static inline void gmuxOutB(uint16_t port, uint8_t val) {
  __asm__ volatile("outb %0, %1" : : "a"(val), "Nd"(port));
}
static inline uint8_t gmuxInB(uint16_t port) {
  uint8_t val;
  __asm__ volatile("inb %1, %0" : "=a"(val) : "Nd"(port));
  return val;
}
static inline void gmuxPost() {
  (void)gmuxInB(0x704);
  (void)gmuxInB(0x704);
}
static inline bool gmuxPresent() {
  uint8_t v0 = gmuxInB(0x704);
  uint8_t v1 = gmuxInB(0x705);
  uint8_t v2 = gmuxInB(0x706);
  return !(v0 == 0xFF && v1 == 0xFF && v2 == 0xFF);
}
static inline uint32_t gmuxRead24(uint16_t basePort) {
  uint32_t b0 = gmuxInB(basePort);
  uint32_t b1 = gmuxInB(basePort + 1);
  uint32_t b2 = gmuxInB(basePort + 2);
  (void)gmuxInB(basePort + 3);
  return (b0 | (b1 << 8) | (b2 << 16)) & 0x00FFFFFFU;
}
static inline void gmuxWriteBrightness24(uint32_t br) {
  br &= 0x00FFFFFFU;
  gmuxOutB(0x774, static_cast<uint8_t>(br & 0xFFU));
  gmuxOutB(0x775, static_cast<uint8_t>((br >> 8) & 0xFFU));
  gmuxOutB(0x776, static_cast<uint8_t>((br >> 16) & 0xFFU));
  gmuxOutB(0x777, 0x00);
  gmuxPost();
}
static void gmuxCaptureBrightness() {
  if (!gmuxPresent()) return;
  uint32_t cur = gmuxRead24(0x774);
  uint32_t maxB = gmuxRead24(0x770);
  if (!sGmuxBlanked && cur != 0 && cur != 0x00FFFFFFU) {
    sSavedGmuxBL = cur;
  } else if (sSavedGmuxBL == 0) {
    sSavedGmuxBL = (maxB != 0 && maxB != 0x00FFFFFFU) ? ((maxB * 3U) / 4U) : 0x0007FFU;
    if (sSavedGmuxBL == 0) sSavedGmuxBL = 0x0007FFU;
  }
}
static void gmuxBlankBacklight(const char *stage) {
  if (!sEnableIGPUDemux || !gmuxPresent()) return;
  gmuxCaptureBrightness();
  gmuxWriteBrightness24(0);
  sGmuxBlanked = true;
  IOLog("nonmetal-accel: gmux backlight OFF (%s) saved=0x%x\n", stage, sSavedGmuxBL);
}
static void gmuxRouteDDCOnly(const char *stage) {
  if (!sEnableIGPUDemux || !gmuxPresent()) return;
  gmuxCaptureBrightness();
  gmuxOutB(0x728, 0x01);
  gmuxPost();
  IOLog("nonmetal-accel: gmux DDC->IGD (%s) ddc=%u disp=%u bl=0x%x/0x%x\n",
        stage, gmuxInB(0x728), gmuxInB(0x710), gmuxRead24(0x774), gmuxRead24(0x770));
}
static void gmuxRouteDisplayToIGD(const char *stage, bool forceUnblank) {
  if (!sEnableIGPUDemux || !gmuxPresent()) return;
  gmuxCaptureBrightness();
  gmuxOutB(0x728, 0x01);
  gmuxPost();
  gmuxOutB(0x710, 0x02);
  gmuxPost();
  gmuxOutB(0x740, 0x02);
  gmuxPost();
  uint32_t nowBL = gmuxRead24(0x774);
  if ((forceUnblank || sGmuxBlanked || nowBL == 0 || nowBL == 0x00FFFFFFU) && sSavedGmuxBL != 0) {
    gmuxWriteBrightness24(sSavedGmuxBL);
    sGmuxBlanked = false;
  }
  sGmuxDemuxRuns++;
  IOLog("nonmetal-accel: gmux Display->IGD (%s) ddc=%u disp=%u bl=0x%x slot=%d runs=%d\n",
        stage, gmuxInB(0x728), gmuxInB(0x710), gmuxRead24(0x774), sVtablePwrSlot, sGmuxDemuxRuns);
}

static int sUnmappedRootHits = 0;
static int sUnmappedSurfHits = 0;
static int sCopyValCalls     = 0;
static int sCopyValOrigHit   = 0;
static int sSynthPropsHits   = 0;
static int sSynthDispTrue    = 0;
static int sLastUnmappedRoot = 0;
static int sLastUnmappedSurf = 0;
static bool sSysctlRegistered = false;

SYSCTL_INT(_debug, OID_AUTO, nmaccel_unmap_root,       CTLFLAG_RD | CTLFLAG_LOCKED, &sUnmappedRootHits, 0, "");
SYSCTL_INT(_debug, OID_AUTO, nmaccel_last_unmap_root,  CTLFLAG_RD | CTLFLAG_LOCKED, &sLastUnmappedRoot, 0, "");
SYSCTL_INT(_debug, OID_AUTO, nmaccel_unmap_surf,       CTLFLAG_RD | CTLFLAG_LOCKED, &sUnmappedSurfHits, 0, "");
SYSCTL_INT(_debug, OID_AUTO, nmaccel_last_unmap_surf,  CTLFLAG_RD | CTLFLAG_LOCKED, &sLastUnmappedSurf, 0, "");
SYSCTL_INT(_debug, OID_AUTO, nmaccel_copyval_calls,    CTLFLAG_RD | CTLFLAG_LOCKED, &sCopyValCalls,     0, "");
SYSCTL_INT(_debug, OID_AUTO, nmaccel_copyval_orig_hit, CTLFLAG_RD | CTLFLAG_LOCKED, &sCopyValOrigHit,   0, "");
SYSCTL_INT(_debug, OID_AUTO, nmaccel_synth_hits,       CTLFLAG_RD | CTLFLAG_LOCKED, &sSynthPropsHits,   0, "");
SYSCTL_INT(_debug, OID_AUTO, nmaccel_synth_disp1,      CTLFLAG_RD | CTLFLAG_LOCKED, &sSynthDispTrue,    0, "");

static void registerSysctls() {
  if (sSysctlRegistered) return;
  sysctl_register_oid(&sysctl__debug_nmaccel_unmap_root);
  sysctl_register_oid(&sysctl__debug_nmaccel_last_unmap_root);
  sysctl_register_oid(&sysctl__debug_nmaccel_unmap_surf);
  sysctl_register_oid(&sysctl__debug_nmaccel_last_unmap_surf);
  sysctl_register_oid(&sysctl__debug_nmaccel_copyval_calls);
  sysctl_register_oid(&sysctl__debug_nmaccel_copyval_orig_hit);
  sysctl_register_oid(&sysctl__debug_nmaccel_synth_hits);
  sysctl_register_oid(&sysctl__debug_nmaccel_synth_disp1);
  sSysctlRegistered = true;
}

static void publishStatus() {
  if (!IOService::getResourceService()) return;
  char buf[512];
  snprintf(buf, sizeof(buf),
           "NonMetalAccelFix v1.0.14 rootVT=%d surfVT=%d setPurg=%d flushPC=%d copyVal=%d dispCast=%d "
           "rStart=%d sInit=%d ioaP1=%d ioaP2=%d ioaS1=%d ioaS2=%d ioaMD1=%d ioaMD2=%d "
           "id1=%d id2=%d id3=%d dcc=%d amd1=%d amd2=%d hdMD1=%d hdMD2=%d hdP1=%d hdDCC=%d pdu=%d/%d snbBD=%d snbPG=%d dl=%d updLim=%d surfRel=%d sysctlReg=%d "
           "synth=%d reent=%d gmux=%d vt=%d unmapR=%d(0x%x) unmapS=%d(0x%x)",
           sRootVtableReady ? 1 : 0,
           sSurfVtableReady ? 1 : 0,
           sErrSetPurg, sErrFlushPC, sErrCopyVal, sErrDispCast,
           sErrRootStart, sErrSurfInit4,
           sErrIoaPlane1, sErrIoaPlane2,
           sErrIoaShared1, sErrIoaShared2,
           sErrIoaMemD1, sErrIoaMemD2,
           sErrIoaSurfID1, sErrIoaSurfID2, sErrIoaSurfID3, sErrIoaCacheCtrl,
           sErrAmd1, sErrAmd2, sErrHdMemD1, sErrHdMemD2, sErrHdPlane1, sErrHdDCC, sErrSurfPDU, sErrDevCachePDU, sErrSnbBootDisp, sErrSnbPipeGuard, sDualLinkReady, sErrUpdLim, sErrSurfRel,
           sSysctlRegistered ? 1 : 0,
           sSynthPropsHits,
           sReentPduHits,
           sGmuxDemuxRuns,
           sVtablePwrSlot,
           sUnmappedRootHits, static_cast<unsigned>(sLastUnmappedRoot),
           sUnmappedSurfHits, static_cast<unsigned>(sLastUnmappedSurf));
  if (auto *s = OSString::withCString(buf)) {
    IOService::publishResource("NonMetalAccelFixStatus", s);
    s->release();
  }
}

template <size_t Off>
static uint64_t rootFallback(void *self) {
  __atomic_store_n(&sLastUnmappedRoot, static_cast<int>(Off), __ATOMIC_RELAXED);
  int hits = __atomic_add_fetch(&sUnmappedRootHits, 1, __ATOMIC_RELAXED);
  if (hits <= 16) {
    IOLog("nonmetal-accel: UNMAPPED IOSurfaceRoot slot +0x%zx (self=%p, hit=%d)\n", Off, self, hits);
  }
  return 0;
}

template <size_t Off>
static uint64_t surfFallback(void *self) {
  __atomic_store_n(&sLastUnmappedSurf, static_cast<int>(Off), __ATOMIC_RELAXED);
  int hits = __atomic_add_fetch(&sUnmappedSurfHits, 1, __ATOMIC_RELAXED);
  if (hits <= 16) {
    IOLog("nonmetal-accel: UNMAPPED IOSurface slot +0x%zx (self=%p, hit=%d)\n", Off, self, hits);
  }
  return 0;
}

template <size_t Off, size_t End>
struct FillRootFallback {
  static void apply(uintptr_t *vt) {
    vt[2 + Off / sizeof(uintptr_t)] = reinterpret_cast<uintptr_t>(&rootFallback<Off>);
    FillRootFallback<Off + sizeof(uintptr_t), End>::apply(vt);
  }
};
template <size_t End>
struct FillRootFallback<End, End> {
  static void apply(uintptr_t *) {}
};

template <size_t Off, size_t End>
struct FillSurfFallback {
  static void apply(uintptr_t *vt) {
    vt[2 + Off / sizeof(uintptr_t)] = reinterpret_cast<uintptr_t>(&surfFallback<Off>);
    FillSurfFallback<Off + sizeof(uintptr_t), End>::apply(vt);
  }
};
template <size_t End>
struct FillSurfFallback<End, End> {
  static void apply(uintptr_t *) {}
};

static inline bool isKernelPtr(mach_vm_address_t addr) {
  return addr >= 0xffffff0000000000ULL;
}

static inline void installRootVptr(void *obj) {
  if (obj && sRootVtableReady) {
    *reinterpret_cast<uintptr_t **>(obj) = &sRootVtable[2];
  }
}

static inline void installSurfVptr(void *obj) {
  if (obj && sSurfVtableReady) {
    *reinterpret_cast<uintptr_t **>(obj) = &sSurfVtable[2];
  }
}

static void swapExistingGRoot(const char *where) {
  if (!isKernelPtr(sSymGRoot) || !sRootVtableReady) return;
  void *curRoot = *reinterpret_cast<void **>(sSymGRoot);
  if (curRoot && *reinterpret_cast<uintptr_t **>(curRoot) != &sRootVtable[2]) {
    installRootVptr(curRoot);
    IOLog("nonmetal-accel: swapped gIOSurfaceRoot=%p in %s\n", curRoot, where);
  }
}

static bool hookedRootStart(void *self, void *provider) {
  bool ok = origRootStart ? origRootStart(self, provider) : false;
  if (ok) {
    installRootVptr(self);
    IOLog("nonmetal-accel: swapped IOSurfaceRoot vptr in start (%p)\n", self);
  }
  return ok;
}

static bool hookedSurfInit4(void *self, void *root, void *task, void *props, void *parent) {
  bool ok = origSurfInit4 ? origSurfInit4(self, root, task, props, parent) : false;
  if (ok) {
    installSurfVptr(self);
  }
  return ok;
}

static OSObject *hookedCopyValueCStr(const void *self, const char *key, uint32_t *flags) {
  __atomic_add_fetch(&sCopyValCalls, 1, __ATOMIC_RELAXED);
  bool matchCreation = key && (
      (sKeyCreationProps && (key == sKeyCreationProps || strcmp(key, sKeyCreationProps) == 0)) ||
      (strcmp(key, "IOSurfaceCreationProperties") == 0));

  OSObject *ret = origCopyValueCStr ? origCopyValueCStr(self, key, flags) : nullptr;
  if (ret) {
    if (matchCreation) {
      __atomic_add_fetch(&sCopyValOrigHit, 1, __ATOMIC_RELAXED);
    }
    return ret;
  }
  if (!key) return nullptr;

  if (matchCreation) {
    if (OSDictionary *dict = OSDictionary::withCapacity(2)) {
      bool disp = fnIsDisplayable  ? fnIsDisplayable(self)  : false;
      bool cast = fnIsPixelCasting ? fnIsPixelCasting(self) : false;
      const char *kDisp = sKeyIsDisplayable ? sKeyIsDisplayable : "IOSurfaceIsDisplayable";
      const char *kCast = sKeyPixelCasting  ? sKeyPixelCasting  : "IOSurfacePixelCastingAllowed";
      dict->setObject(kDisp, disp ? kOSBooleanTrue : kOSBooleanFalse);
      dict->setObject(kCast, cast ? kOSBooleanTrue : kOSBooleanFalse);
      int hits = __atomic_add_fetch(&sSynthPropsHits, 1, __ATOMIC_RELAXED);
      if (disp) {
        __atomic_add_fetch(&sSynthDispTrue, 1, __ATOMIC_RELAXED);
      }
      if (hits <= 8) {
        IOLog("nonmetal-accel: synth creationProps disp=%d cast=%d (hit=%d)\n",
              disp ? 1 : 0, cast ? 1 : 0, hits);
      }
      return dict;
    }
  }
  return nullptr;
}

static const char *pathIOSurface[] {
  "/System/Library/Extensions/IOSurface.kext/Contents/MacOS/IOSurface"
};
static const char *pathIOAccel2[] {
  "/System/Library/Extensions/IOAcceleratorFamily2.kext/Contents/MacOS/IOAcceleratorFamily2"
};
static const char *pathAMD3000[] {
  "/System/Library/Extensions/AMDRadeonX3000.kext/Contents/MacOS/AMDRadeonX3000"
};
static const char *pathHD3000[] {
  "/System/Library/Extensions/AppleIntelHD3000Graphics.kext/Contents/MacOS/AppleIntelHD3000Graphics"
};
static const char *pathSNBFB[] {
  "/System/Library/Extensions/AppleIntelSNBGraphicsFB.kext/Contents/MacOS/AppleIntelSNBGraphicsFB"
};

enum KextIdx : size_t {
  kIdxIOSurface = 0,
  kIdxIOAccel2  = 1,
  kIdxAMD3000   = 2,
  kIdxHD3000    = 3,
  kIdxSNBFB     = 4,
};

static KernelPatcher::KextInfo kextList[] {
  { "com.apple.iokit.IOSurface", pathIOSurface, arrsize(pathIOSurface),
    {true}, {}, KernelPatcher::KextInfo::Unloaded },
  { "com.apple.iokit.IOAcceleratorFamily2", pathIOAccel2, arrsize(pathIOAccel2),
    {true}, {}, KernelPatcher::KextInfo::Unloaded },
  { "com.apple.kext.AMDRadeonX3000", pathAMD3000, arrsize(pathAMD3000),
    {true}, {}, KernelPatcher::KextInfo::Unloaded },
  { "com.apple.driver.AppleIntelHD3000Graphics", pathHD3000, arrsize(pathHD3000),
    {true}, {}, KernelPatcher::KextInfo::Unloaded },
  { "com.apple.driver.AppleIntelSNBGraphicsFB", pathSNBFB, arrsize(pathSNBFB),
    {true}, {}, KernelPatcher::KextInfo::Unloaded },
};

static bool sPatchedIOSurface = false;
static bool sPatchedIOAccel2  = false;
static bool sPatchedAMD3000   = false;
static bool sPatchedHD3000    = false;

static mach_vm_address_t resolveOrLog(KernelPatcher &patcher, size_t idx, const char *sym) {
  patcher.clearError();
  mach_vm_address_t addr = patcher.solveSymbol(idx, sym);
  if (!addr) {
    patcher.clearError();
    addr = patcher.solveSymbol(KernelPatcher::KernelID, sym);
  }
  if (!addr) {
    IOLog("nonmetal-accel: missing symbol: %s\n", sym);
    patcher.clearError();
  }
  return addr;
}

static const char *readCStrSym(KernelPatcher &patcher, size_t idx, const char *sym) {
  auto addr = resolveOrLog(patcher, idx, sym);
  if (!isKernelPtr(addr)) return nullptr;
  const char *val = *reinterpret_cast<const char * const *>(addr);
  return isKernelPtr(reinterpret_cast<mach_vm_address_t>(val)) ? val : nullptr;
}

static void patchIOSurface(KernelPatcher &patcher, size_t idx) {
  if (sPatchedIOSurface) return;

  // 1. Extended IOSurfaceRoot shadow vtable (+0x000..+0x848 copied verbatim)
  auto origRootVT = resolveOrLog(patcher, idx, "__ZTV13IOSurfaceRoot");
  auto fnLookup   = resolveOrLog(patcher, idx, "__ZN13IOSurfaceRoot13lookupSurfaceEjP4task");
  auto fnGenID    = resolveOrLog(patcher, idx, "__ZN13IOSurfaceRoot27generateUniqueAcceleratorIDEPv");
  auto fnUpdLim   = resolveOrLog(patcher, idx, "__ZN13IOSurfaceRoot12updateLimitsEjjjjj");
  sErrUpdLim      = isKernelPtr(fnUpdLim) ? 0 : 1;
  auto fnDesc     = resolveOrLog(patcher, idx, "__ZN13IOSurfaceRoot19describeAllocationsEPvPFvS0_P18IOMemoryDescriptorjPiiE");
  auto fnTermDC   = resolveOrLog(patcher, idx, "__ZN13IOSurfaceRoot36terminateDeviceCachesWithAcceleratorEPv");
  auto fnRootStrt = resolveOrLog(patcher, idx, "__ZN13IOSurfaceRoot5startEP9IOService");
  sSymGRoot       = resolveOrLog(patcher, idx, "_gIOSurfaceRoot");

  if (isKernelPtr(origRootVT) && isKernelPtr(fnLookup)) {
    memcpy(sRootVtable, reinterpret_cast<const void *>(origRootVT), (2 + 0x850 / 8) * sizeof(uintptr_t));
    FillRootFallback<0x850, 0x900>::apply(sRootVtable);
    sRootVtable[2 + 0x870 / 8] = static_cast<uintptr_t>(fnLookup);
    if (fnGenID)  sRootVtable[2 + 0x878 / 8] = static_cast<uintptr_t>(fnGenID);
    if (fnUpdLim) sRootVtable[2 + 0x880 / 8] = static_cast<uintptr_t>(fnUpdLim);
    if (fnDesc)   sRootVtable[2 + 0x888 / 8] = static_cast<uintptr_t>(fnDesc);
    if (fnTermDC) sRootVtable[2 + 0x890 / 8] = static_cast<uintptr_t>(fnTermDC);
    sRootVtableReady = true;

    if (isKernelPtr(fnRootStrt) && *reinterpret_cast<const uint8_t *>(fnRootStrt) == 0x55) {
      patcher.clearError();
      origRootStart = reinterpret_cast<RootStartFn>(
        patcher.routeFunctionLong(fnRootStrt, reinterpret_cast<mach_vm_address_t>(hookedRootStart), true, true));
      sErrRootStart = static_cast<int>(patcher.getError());
      patcher.clearError();
    }
    swapExistingGRoot("patchIOSurface");
  }

  // 2. Extended IOSurface shadow vtable (+0x000..+0x118 copied verbatim, 15 mapped slots)
  auto origSurfVT  = resolveOrLog(patcher, idx, "__ZTV9IOSurface");
  auto fnSurfInit4 = resolveOrLog(patcher, idx, "__ZN9IOSurface4initEP13IOSurfaceRootP4taskP12OSDictionaryPS_");
  auto fnSurfRel   = resolveOrLog(patcher, idx, "__ZNK9IOSurface7releaseEv");
  sErrSurfRel      = isKernelPtr(fnSurfRel) ? 0 : 1;
  auto fnSetPurg   = resolveOrLog(patcher, idx, "__ZN9IOSurface12setPurgeableEjPj");
  auto fnMemDesc   = resolveOrLog(patcher, idx, "__ZNK9IOSurface19getMemoryDescriptorEv");
  auto fnPlaneOff  = resolveOrLog(patcher, idx, "__ZNK9IOSurface14getPlaneOffsetEj");
  auto fnPlaneBPR  = resolveOrLog(patcher, idx, "__ZNK9IOSurface19getPlaneBytesPerRowEj");
  auto fnPlaneBPE  = resolveOrLog(patcher, idx, "__ZNK9IOSurface23getPlaneBytesPerElementEj");
  auto fnPlaneEW   = resolveOrLog(patcher, idx, "__ZNK9IOSurface20getPlaneElementWidthEj");
  auto fnPlaneEH   = resolveOrLog(patcher, idx, "__ZNK9IOSurface21getPlaneElementHeightEj");
  auto fnPlaneW    = resolveOrLog(patcher, idx, "__ZNK9IOSurface13getPlaneWidthEj");
  auto fnPlaneH    = resolveOrLog(patcher, idx, "__ZNK9IOSurface14getPlaneHeightEj");
  auto fnPlaneSz   = resolveOrLog(patcher, idx, "__ZNK9IOSurface12getPlaneSizeEj");
  auto fnDevCache  = resolveOrLog(patcher, idx, "__ZN9IOSurface25deviceCacheForAcceleratorEPvjj");
  auto fnFlushPC   = resolveOrLog(patcher, idx, "__ZN9IOSurface20flushProcessorCachesEv");
  auto fnCopyVal   = resolveOrLog(patcher, idx, "__ZNK9IOSurface9copyValueEPKcPj");
  auto fnProtOpts  = resolveOrLog(patcher, idx, "__ZNK9IOSurface20getProtectionOptionsEv");
  auto fnIsDisp    = resolveOrLog(patcher, idx, "__ZNK9IOSurface13isDisplayableEv");
  auto fnIsCast    = resolveOrLog(patcher, idx, "__ZNK9IOSurface21isPixelCastingAllowedEv");

  origCopyValueCStr = isKernelPtr(fnCopyVal) ? reinterpret_cast<CopyValueCStrFn>(fnCopyVal) : nullptr;
  fnIsDisplayable   = isKernelPtr(fnIsDisp)  ? reinterpret_cast<SurfBoolGetterFn>(fnIsDisp)  : nullptr;
  fnIsPixelCasting  = isKernelPtr(fnIsCast)  ? reinterpret_cast<SurfBoolGetterFn>(fnIsCast)  : nullptr;
  sKeyCreationProps = readCStrSym(patcher, idx, "_kIOSurfaceCreationProperties");
  sKeyIsDisplayable = readCStrSym(patcher, idx, "_kIOSurfaceIsDisplayable");
  sKeyPixelCasting  = readCStrSym(patcher, idx, "_kIOSurfacePixelCastingAllowed");

  sErrSetPurg  = isKernelPtr(fnSetPurg) ? 0 : 1;
  sErrFlushPC  = isKernelPtr(fnFlushPC) ? 0 : 1;
  sErrCopyVal  = origCopyValueCStr ? 0 : 1;
  sErrDispCast = (fnIsDisplayable && fnIsPixelCasting && sKeyCreationProps && sKeyIsDisplayable && sKeyPixelCasting) ? 0 : 1;

  if (isKernelPtr(origSurfVT) && isKernelPtr(fnSurfInit4) && isKernelPtr(fnSurfRel) &&
      *reinterpret_cast<const uint8_t *>(fnSurfInit4) == 0x55) {
    memcpy(sSurfVtable, reinterpret_cast<const void *>(origSurfVT), (2 + 0x120 / 8) * sizeof(uintptr_t));
    FillSurfFallback<0x120, 0x380>::apply(sSurfVtable);
    sSurfVtable[2 + 0x120 / 8] = static_cast<uintptr_t>(fnSurfRel);
    if (fnSetPurg)  sSurfVtable[2 + 0x158 / 8] = static_cast<uintptr_t>(fnSetPurg);
    if (fnMemDesc)  sSurfVtable[2 + 0x170 / 8] = static_cast<uintptr_t>(fnMemDesc);
    if (fnPlaneOff) sSurfVtable[2 + 0x180 / 8] = static_cast<uintptr_t>(fnPlaneOff);
    if (fnPlaneBPR) sSurfVtable[2 + 0x188 / 8] = static_cast<uintptr_t>(fnPlaneBPR);
    if (fnPlaneBPE) sSurfVtable[2 + 0x190 / 8] = static_cast<uintptr_t>(fnPlaneBPE);
    if (fnPlaneEW)  sSurfVtable[2 + 0x198 / 8] = static_cast<uintptr_t>(fnPlaneEW);
    if (fnPlaneEH)  sSurfVtable[2 + 0x1a0 / 8] = static_cast<uintptr_t>(fnPlaneEH);
    if (fnPlaneW)   sSurfVtable[2 + 0x1a8 / 8] = static_cast<uintptr_t>(fnPlaneW);
    if (fnPlaneH)   sSurfVtable[2 + 0x1b0 / 8] = static_cast<uintptr_t>(fnPlaneH);
    if (fnPlaneSz)  sSurfVtable[2 + 0x1b8 / 8] = static_cast<uintptr_t>(fnPlaneSz);
    if (fnDevCache) sSurfVtable[2 + 0x220 / 8] = static_cast<uintptr_t>(fnDevCache);
    if (fnFlushPC)  sSurfVtable[2 + 0x290 / 8] = static_cast<uintptr_t>(fnFlushPC);
    if (origCopyValueCStr) sSurfVtable[2 + 0x300 / 8] = reinterpret_cast<uintptr_t>(&hookedCopyValueCStr);
    if (fnProtOpts) sSurfVtable[2 + 0x318 / 8] = static_cast<uintptr_t>(fnProtOpts);
    sSurfVtableReady = true;

    patcher.clearError();
    origSurfInit4 = reinterpret_cast<SurfInit4Fn>(
      patcher.routeFunctionLong(fnSurfInit4, reinterpret_cast<mach_vm_address_t>(hookedSurfInit4), true, true));
    sErrSurfInit4 = static_cast<int>(patcher.getError());
    patcher.clearError();
  }

  origFlushProcCaches = isKernelPtr(fnFlushPC) ? reinterpret_cast<FlushProcCachesFn>(fnFlushPC) : nullptr;
  static const uint8_t kPrologueSurfPDU[16] = { 0x55, 0x48, 0x89, 0xE5, 0x41, 0x57, 0x41, 0x56, 0x53, 0x50, 0x41, 0x89, 0xD7, 0x41, 0x89, 0xF6 };
  static const uint8_t kPrologueDevCachePDU[17] = { 0x55, 0x48, 0x89, 0xE5, 0x41, 0x56, 0x53, 0x41, 0x89, 0xF6, 0x48, 0x89, 0xFB, 0x48, 0x8B, 0x7F, 0x10 };

  auto fnSurfPDU = resolveOrLog(patcher, idx, "__ZN9IOSurface20processorDataUpdatedEbb");
  if (hasExactPrologue(fnSurfPDU, kPrologueSurfPDU, sizeof(kPrologueSurfPDU))) {
    patcher.clearError();
    patcher.routeFunctionLong(fnSurfPDU, reinterpret_cast<mach_vm_address_t>(hookedSurfProcessorDataUpdated), false, true);
    sErrSurfPDU = static_cast<int>(patcher.getError());
    patcher.clearError();
  }

  auto fnDevCachePDU = resolveOrLog(patcher, idx, "__ZN20IOSurfaceDeviceCache20processorDataUpdatedEb");
  if (hasExactPrologue(fnDevCachePDU, kPrologueDevCachePDU, sizeof(kPrologueDevCachePDU))) {
    patcher.clearError();
    patcher.routeFunctionLong(fnDevCachePDU, reinterpret_cast<mach_vm_address_t>(hookedDevCacheProcessorDataUpdated), false, true);
    sErrDevCachePDU = static_cast<int>(patcher.getError());
    patcher.clearError();
  }

  sPatchedIOSurface = true;
  publishStatus();
}

static void patchIOAccel2(KernelPatcher &patcher, size_t) {
  if (sPatchedIOAccel2) return;

  swapExistingGRoot("patchIOAccel2");

  // Patch 1: IOSurface::fPlaneCount (+0xb0 -> +0x98) in IOAccelSharedUserClient2::new_resource
  static const uint8_t findPlane1[] = { 0x8B, 0x88, 0xB0, 0x00, 0x00, 0x00, 0x85, 0xC9, 0x0F, 0x84 };
  static const uint8_t replPlane1[] = { 0x8B, 0x88, 0x98, 0x00, 0x00, 0x00, 0x85, 0xC9, 0x0F, 0x84 };
  KernelPatcher::LookupPatch p1 { &kextList[kIdxIOAccel2], findPlane1, replPlane1, sizeof(findPlane1), 1 };
  patcher.clearError();
  patcher.applyLookupPatch(&p1);
  sErrIoaPlane1 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 2: IOSurface::fPlaneCount (+0xb0 -> +0x98) in IOAccelResource2::initialize+0x1b0
  static const uint8_t findPlane2[] = {
    0x88, 0x83, 0xAC, 0x00, 0x00, 0x00, 0x41, 0x8B, 0x8E, 0xB0, 0x00, 0x00, 0x00, 0x85, 0xC9, 0x74, 0x02
  };
  static const uint8_t replPlane2[] = {
    0x88, 0x83, 0xAC, 0x00, 0x00, 0x00, 0x41, 0x8B, 0x8E, 0x98, 0x00, 0x00, 0x00, 0x85, 0xC9, 0x74, 0x02
  };
  KernelPatcher::LookupPatch p2 { &kextList[kIdxIOAccel2], findPlane2, replPlane2, sizeof(findPlane2), 1 };
  patcher.applyLookupPatch(&p2);
  sErrIoaPlane2 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 3: IOSurface::fSharedRW (+0xc0 -> +0x178) in testIOSurfacePurgeable & unpurge (2 sites)
  static const uint8_t findShared1[] = {
    0x48, 0x8B, 0x40, 0x10, 0x48, 0x8B, 0x80, 0xC0, 0x00, 0x00, 0x00, 0x3B, 0x48, 0x0C
  };
  static const uint8_t replShared1[] = {
    0x48, 0x8B, 0x40, 0x10, 0x48, 0x8B, 0x80, 0x78, 0x01, 0x00, 0x00, 0x3B, 0x48, 0x0C
  };
  KernelPatcher::LookupPatch p3 { &kextList[kIdxIOAccel2], findShared1, replShared1, sizeof(findShared1), 2 };
  patcher.applyLookupPatch(&p3);
  sErrIoaShared1 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 4: IOSurface::fSharedRW (+0xc0 -> +0x178) in setPurgeableIOSurface (2) & unpurge (1) (3 sites)
  static const uint8_t findShared2[] = {
    0x48, 0x8B, 0x48, 0x10, 0x48, 0x8B, 0x89, 0xC0, 0x00, 0x00, 0x00, 0x8B, 0x49, 0x0C
  };
  static const uint8_t replShared2[] = {
    0x48, 0x8B, 0x48, 0x10, 0x48, 0x8B, 0x89, 0x78, 0x01, 0x00, 0x00, 0x8B, 0x49, 0x0C
  };
  KernelPatcher::LookupPatch p4 { &kextList[kIdxIOAccel2], findShared2, replShared2, sizeof(findShared2), 3 };
  patcher.applyLookupPatch(&p4);
  sErrIoaShared2 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 5: IOSurface::fMemoryDescriptor (+0x38 -> +0x30) in IOAccelResource2::dirtyLevel+0x74
  static const uint8_t findMemD1[] = {
    0x49, 0x8B, 0x47, 0x10, 0x48, 0x8B, 0x78, 0x38, 0x48, 0x8B, 0x07, 0x48, 0x8D, 0x55, 0xD4, 0xBE, 0x01, 0x00, 0x00, 0x00
  };
  static const uint8_t replMemD1[] = {
    0x49, 0x8B, 0x47, 0x10, 0x48, 0x8B, 0x78, 0x30, 0x48, 0x8B, 0x07, 0x48, 0x8D, 0x55, 0xD4, 0xBE, 0x01, 0x00, 0x00, 0x00
  };
  KernelPatcher::LookupPatch p5 { &kextList[kIdxIOAccel2], findMemD1, replMemD1, sizeof(findMemD1), 1 };
  patcher.applyLookupPatch(&p5);
  sErrIoaMemD1 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 6: IOSurface::fMemoryDescriptor (+0x38 -> +0x30) in IOAccelResource2::pageoffIfNeeded+0x162
  static const uint8_t findMemD2[] = {
    0x48, 0x8B, 0x40, 0x10, 0x48, 0x8B, 0x78, 0x38, 0x48, 0x8B, 0x07, 0x48, 0x8D, 0x55, 0x90, 0xBE, 0x01, 0x00, 0x00, 0x00
  };
  static const uint8_t replMemD2[] = {
    0x48, 0x8B, 0x40, 0x10, 0x48, 0x8B, 0x78, 0x30, 0x48, 0x8B, 0x07, 0x48, 0x8D, 0x55, 0x90, 0xBE, 0x01, 0x00, 0x00, 0x00
  };
  KernelPatcher::LookupPatch p6 { &kextList[kIdxIOAccel2], findMemD2, replMemD2, sizeof(findMemD2), 1 };
  patcher.applyLookupPatch(&p6);
  sErrIoaMemD2 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 7: IOSurface::fSurfaceID (+0x0c -> +0x10) in IOAccelResource2::dirtyLevel+0x98
  static const uint8_t findSurfID1[] = {
    0x49, 0x8B, 0x47, 0x10, 0x8B, 0x40, 0x0C, 0x89, 0x04, 0x24
  };
  static const uint8_t replSurfID1[] = {
    0x49, 0x8B, 0x47, 0x10, 0x8B, 0x40, 0x10, 0x89, 0x04, 0x24
  };
  KernelPatcher::LookupPatch p7 { &kextList[kIdxIOAccel2], findSurfID1, replSurfID1, sizeof(findSurfID1), 1 };
  patcher.applyLookupPatch(&p7);
  sErrIoaSurfID1 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 8: IOSurface::fSurfaceID (+0x0c -> +0x10) in IOAccelResource2::describeAllocations+0x73
  static const uint8_t findSurfID2[] = {
    0x48, 0x8B, 0x58, 0x10, 0x49, 0x8B, 0xB4, 0x24, 0x80, 0x00, 0x00, 0x00, 0x8B, 0x53, 0x0C
  };
  static const uint8_t replSurfID2[] = {
    0x48, 0x8B, 0x58, 0x10, 0x49, 0x8B, 0xB4, 0x24, 0x80, 0x00, 0x00, 0x00, 0x8B, 0x53, 0x10
  };
  KernelPatcher::LookupPatch p8 { &kextList[kIdxIOAccel2], findSurfID2, replSurfID2, sizeof(findSurfID2), 1 };
  patcher.applyLookupPatch(&p8);
  sErrIoaSurfID2 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 9: IOSurface::fSurfaceID (+0x0c -> +0x10) in IOAccelResource2::describeAllocations+0x8a
  static const uint8_t findSurfID3[] = {
    0x49, 0x8B, 0xB4, 0x24, 0x88, 0x00, 0x00, 0x00, 0x48, 0x85, 0xF6, 0x74, 0x91, 0x8B, 0x53, 0x0C
  };
  static const uint8_t replSurfID3[] = {
    0x49, 0x8B, 0xB4, 0x24, 0x88, 0x00, 0x00, 0x00, 0x48, 0x85, 0xF6, 0x74, 0x91, 0x8B, 0x53, 0x10
  };
  KernelPatcher::LookupPatch p9 { &kextList[kIdxIOAccel2], findSurfID3, replSurfID3, sizeof(findSurfID3), 1 };
  patcher.applyLookupPatch(&p9);
  sErrIoaSurfID3 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 10: IOSurface::fClientRetainCount (+0x32c -> +0x3b8) in IOGraphicsAccelerator2::deviceCacheControl+0x17f
  static const uint8_t findCacheCtrl[] = {
    0x48, 0x8B, 0x43, 0x10, 0x83, 0xB8, 0x2C, 0x03, 0x00, 0x00, 0x00, 0x74, 0x16
  };
  static const uint8_t replCacheCtrl[] = {
    0x48, 0x8B, 0x43, 0x10, 0x83, 0xB8, 0xB8, 0x03, 0x00, 0x00, 0x00, 0x74, 0x16
  };
  KernelPatcher::LookupPatch p10 { &kextList[kIdxIOAccel2], findCacheCtrl, replCacheCtrl, sizeof(findCacheCtrl), 1 };
  patcher.applyLookupPatch(&p10);
  sErrIoaCacheCtrl = static_cast<int>(patcher.getError());
  patcher.clearError();

  registerSysctls();
  sPatchedIOAccel2 = true;
  publishStatus();
}

static void patchAMD3000(KernelPatcher &patcher, size_t) {
  if (sPatchedAMD3000) return;

  // Patch 1: AMDRadeonX3000_AMDAccelResource::initIOSurface+0x044 (mov r14d, [r12+0xb0] -> +0x98)
  static const uint8_t findAmd1[] = {
    0x4C, 0x8B, 0x60, 0x10, 0x45, 0x8B, 0xB4, 0x24, 0xB0, 0x00, 0x00, 0x00, 0xBF, 0x9C
  };
  static const uint8_t replAmd1[] = {
    0x4C, 0x8B, 0x60, 0x10, 0x45, 0x8B, 0xB4, 0x24, 0x98, 0x00, 0x00, 0x00, 0xBF, 0x9C
  };
  KernelPatcher::LookupPatch a1 { &kextList[kIdxAMD3000], findAmd1, replAmd1, sizeof(findAmd1), 1 };
  patcher.clearError();
  patcher.applyLookupPatch(&a1);
  sErrAmd1 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 2: AMDRadeonX3000_AMDAccelResource::initIOSurface+0x5c3 (cmp dword ptr [rbx+0xb0], 0 -> +0x98)
  static const uint8_t findAmd2[] = {
    0x89, 0x45, 0xCC, 0x83, 0xBB, 0xB0, 0x00, 0x00, 0x00, 0x00, 0x4C, 0x89, 0x65, 0x90
  };
  static const uint8_t replAmd2[] = {
    0x89, 0x45, 0xCC, 0x83, 0xBB, 0x98, 0x00, 0x00, 0x00, 0x00, 0x4C, 0x89, 0x65, 0x90
  };
  KernelPatcher::LookupPatch a2 { &kextList[kIdxAMD3000], findAmd2, replAmd2, sizeof(findAmd2), 1 };
  patcher.applyLookupPatch(&a2);
  sErrAmd2 = static_cast<int>(patcher.getError());
  patcher.clearError();

  sPatchedAMD3000 = true;
  publishStatus();
}

using HD3000DeviceCacheControlFn = uint64_t (*)(void *, void *, uint32_t, uint64_t, uint64_t);
static HD3000DeviceCacheControlFn origHD3000DeviceCacheControl = nullptr;

static uint64_t hookedHD3000DeviceCacheControl(void *that, void *cache, uint32_t cmd, uint64_t a1, uint64_t a2) {
  void *surf = cache ? *reinterpret_cast<void **>(static_cast<uint8_t *>(cache) + 0x10) : nullptr;
  int slot = enterDeviceCacheCallback(surf);
  uint64_t ret = origHD3000DeviceCacheControl ? origHD3000DeviceCacheControl(that, cache, cmd, a1, a2) : 0;
  leaveDeviceCacheCallback(slot);
  return ret;
}

static void patchHD3000(KernelPatcher &patcher, size_t idx) {
  if (sPatchedHD3000) return;

  swapExistingGRoot("patchHD3000");

  // Patch 1: IOSurface::fMemoryDescriptor (+0x38 -> +0x30) in IOIntelAccelerator::pageoffDirtyTexture+0x39
  static const uint8_t findHdMemD1[] = {
    0x48, 0x8B, 0x40, 0x10, 0x48, 0x8B, 0x78, 0x38
  };
  static const uint8_t replHdMemD1[] = {
    0x48, 0x8B, 0x40, 0x10, 0x48, 0x8B, 0x78, 0x30
  };
  KernelPatcher::LookupPatch h1 { &kextList[kIdxHD3000], findHdMemD1, replHdMemD1, sizeof(findHdMemD1), 1 };
  patcher.clearError();
  patcher.applyLookupPatch(&h1);
  sErrHdMemD1 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 2: IOSurface::fMemoryDescriptor (+0x38 -> +0x30) in IOGen575GraphicsClient::dirtyTexture+0x68
  static const uint8_t findHdMemD2[] = {
    0x49, 0x8B, 0x44, 0x24, 0x10, 0x48, 0x8B, 0x78, 0x38
  };
  static const uint8_t replHdMemD2[] = {
    0x49, 0x8B, 0x44, 0x24, 0x10, 0x48, 0x8B, 0x78, 0x30
  };
  KernelPatcher::LookupPatch h2 { &kextList[kIdxHD3000], findHdMemD2, replHdMemD2, sizeof(findHdMemD2), 1 };
  patcher.applyLookupPatch(&h2);
  sErrHdMemD2 = static_cast<int>(patcher.getError());
  patcher.clearError();

  // Patch 3: IOSurface::fPlaneCount (+0xb0 -> +0x98) in Gen575Shared::initializeTexture+0x7a
  static const uint8_t findHdPlane1[] = {
    0x4C, 0x8B, 0x78, 0x10, 0x41, 0x8B, 0x87, 0xB0, 0x00, 0x00, 0x00
  };
  static const uint8_t replHdPlane1[] = {
    0x4C, 0x8B, 0x78, 0x10, 0x41, 0x8B, 0x87, 0x98, 0x00, 0x00, 0x00
  };
  KernelPatcher::LookupPatch h3 { &kextList[kIdxHD3000], findHdPlane1, replHdPlane1, sizeof(findHdPlane1), 1 };
  patcher.applyLookupPatch(&h3);
  sErrHdPlane1 = static_cast<int>(patcher.getError());
  patcher.clearError();

  static const uint8_t kPrologueHD3000DCC[14] = { 0x55, 0x48, 0x89, 0xE5, 0x41, 0x57, 0x41, 0x56, 0x41, 0x54, 0x53, 0x4C, 0x89, 0xC3 };
  auto fnHdDCC = resolveOrLog(patcher, idx, "__ZN18IOIntelAccelerator18deviceCacheControlEP20IOSurfaceDeviceCachejyy");
  if (hasExactPrologue(fnHdDCC, kPrologueHD3000DCC, sizeof(kPrologueHD3000DCC))) {
    patcher.clearError();
    origHD3000DeviceCacheControl = reinterpret_cast<HD3000DeviceCacheControlFn>(
      patcher.routeFunctionLong(fnHdDCC, reinterpret_cast<mach_vm_address_t>(hookedHD3000DeviceCacheControl), true, true));
    sErrHdDCC = static_cast<int>(patcher.getError());
    patcher.clearError();
  }

  sPatchedHD3000 = true;
  publishStatus();
}


static bool sPatchedSNBFB = false;
using SNBStartFn          = bool (*)(void *, IOService *);
using SNBLightUpLVDSFn    = IOReturn (*)(void *, int, const void *, void *);
using SNBSetPowerStateFn  = IOReturn (*)(void *, unsigned long, IOService *);
using FBDoSetPowerStateFn = IOReturn (*)(void *, uint32_t);
using SNBHwSetPanelPwrFn  = IOReturn (*)(void *, uint32_t, uint32_t);

static SNBStartFn origSNBFBStart                 = nullptr;
static SNBLightUpLVDSFn origSNBLightUpLVDS       = nullptr;
static SNBStartFn origSNBUserClientStart         = nullptr;
static SNBSetPowerStateFn origSNBSetPowerState   = nullptr;
static FBDoSetPowerStateFn origFBDoSetPowerState = nullptr;
static SNBHwSetPanelPwrFn origSNBHwSetPanelPwr   = nullptr;

static void *safeGetFBFromPipe(void *that, uint32_t pipe) {
  if (!that) return nullptr;
  const auto *base = static_cast<const uint8_t *>(that);
  uint8_t numPipes = base[0x9b1];
  if (numPipes == 0 || numPipes > 4) numPipes = 2;
  if (pipe >= numPipes) return nullptr;
  void * const *pipeArr = *reinterpret_cast<void * const * const *>(base + 0x970);
  return pipeArr ? pipeArr[pipe] : nullptr;
}

static void ensureDualLinkProperty(IOService *provider) {
  if (!provider) return;
  OSData *dlData = OSDynamicCast(OSData, provider->getProperty("AAPL00,DualLink"));
  if (dlData && dlData->getLength() >= 4 && *static_cast<const uint32_t *>(dlData->getBytesNoCopy()) != 0) {
    sDualLinkReady = 1;
    return;
  }
  if (sEnableIGPUDemux) {
    const uint32_t one = 1;
    if (OSData *synth = OSData::withBytes(&one, sizeof(one))) {
      provider->setProperty("AAPL00,DualLink", synth);
      synth->release();
      sDualLinkReady = 2;
      IOLog("nonmetal-accel: synthesized AAPL00,DualLink=1 on IGPU\n");
    }
  }
}

static bool hookedSNBFBStart(void *that, IOService *provider) {
  gmuxRouteDDCOnly("snb-pre-start");
  ensureDualLinkProperty(provider);
  bool ok = origSNBFBStart ? origSNBFBStart(that, provider) : false;
  if (ok) {
    gmuxRouteDDCOnly("snb-post-start");
    publishStatus();
  }
  return ok;
}

static IOReturn hookedSNBLightUpLVDS(void *that, int fbIdx, const void *timing, void *crtcParams) {
  gmuxRouteDDCOnly("lvds-pre");
  IOReturn ret = origSNBLightUpLVDS ? origSNBLightUpLVDS(that, fbIdx, timing, crtcParams) : 0;
  if (that) {
    const auto *base = static_cast<const uint8_t *>(that);
    const uint8_t *mmio = *reinterpret_cast<const uint8_t * const *>(base + 0x1e0);
    uint32_t pchLvds = mmio ? *reinterpret_cast<volatile const uint32_t *>(mmio + 0xe1180) : 0;
    IOLog("nonmetal-accel: LightUpLVDS PCH_LVDS=0x%08x dl=%d\n", pchLvds, sDualLinkReady);
  }
  gmuxRouteDisplayToIGD("lvds-lit", true);
  publishStatus();
  return ret;
}

static bool hookedSNBUserClientStart(void *that, IOService *provider) {
  bool ok = origSNBUserClientStart ? origSNBUserClientStart(that, provider) : false;
  if (ok && !sGmuxBlanked) {
    gmuxRouteDisplayToIGD("ws-userclient", false);
    publishStatus();
  }
  return ok;
}

static IOReturn hookedFBDoSetPowerState(void *fb, uint32_t state) {
  if (sEnableIGPUDemux) {
    if (state < 2) {
      gmuxBlankBacklight("fb-do-sleep");
    } else {
      gmuxRouteDDCOnly("fb-do-wake-pre");
    }
  }
  IOReturn ret = origFBDoSetPowerState ? origFBDoSetPowerState(fb, state) : 0;
  if (sEnableIGPUDemux) {
    if (state < 2) {
      gmuxBlankBacklight("fb-do-off");
    } else {
      gmuxRouteDisplayToIGD("fb-do-on", true);
    }
  }
  return ret;
}

static IOReturn hookedSNBHwSetPanelPower(void *that, uint32_t powerState, uint32_t displayType) {
  if (sEnableIGPUDemux && powerState < 2) {
    gmuxBlankBacklight("panel-pwr-off");
  }
  IOReturn ret = origSNBHwSetPanelPwr ? origSNBHwSetPanelPwr(that, powerState, displayType) : 0;
  if (sEnableIGPUDemux && powerState >= 2) {
    gmuxRouteDisplayToIGD("panel-pwr-on", true);
  }
  return ret;
}

static IOReturn hookedSNBSetPowerState(void *that, unsigned long state, IOService *dev) {
  if (sEnableIGPUDemux && state >= 2) {
    gmuxRouteDDCOnly("snb-pwr-pre");
  }
  IOReturn ret = origSNBSetPowerState ? origSNBSetPowerState(that, state, dev) : 0;
  if (sEnableIGPUDemux) {
    if (state < 2) {
      gmuxBlankBacklight("snb-pwr-off");
    } else {
      gmuxRouteDisplayToIGD("snb-pwr-on", true);
    }
  }
  return ret;
}

static void patchSNBFB(KernelPatcher &patcher, size_t idx) {
  if (sPatchedSNBFB) return;
  sPatchedSNBFB = true;

  static const uint8_t findBootDisp[19] = {
    0x80, 0xBB, 0x6C, 0x03, 0x00, 0x00, 0x01,
    0x75, 0x0A,
    0x41, 0xC6, 0x87, 0x6C, 0x05, 0x00, 0x00, 0x01,
    0xEB, 0x0A
  };
  static const uint8_t replBootDisp[19] = {
    0x80, 0xBB, 0x6C, 0x03, 0x00, 0x00, 0x01,
    0x75, 0x0A,
    0x90, 0x90, 0x90, 0x90, 0x90, 0x90, 0x90, 0x90,
    0xEB, 0x0A
  };
  KernelPatcher::LookupPatch bdPatch { &kextList[kIdxSNBFB], findBootDisp, replBootDisp, sizeof(findBootDisp), 1 };
  patcher.clearError();
  patcher.applyLookupPatch(&bdPatch);
  sErrSnbBootDisp = static_cast<int>(patcher.getError());
  patcher.clearError();

  static const uint8_t kGetFBBytes[20] = {
    0x55, 0x48, 0x89, 0xE5,
    0x48, 0x8B, 0x87, 0x70, 0x09, 0x00, 0x00,
    0x89, 0xF1,
    0x48, 0x8B, 0x04, 0xC8,
    0x5D, 0xC3, 0x90
  };
  auto fnGetFB = patcher.solveSymbol(idx, "__ZN23AppleIntelSNBGraphicsFB13getFBFromPipeEj");
  patcher.clearError();
  if (hasExactPrologue(fnGetFB, kGetFBBytes, sizeof(kGetFBBytes))) {
    patcher.routeFunctionLong(fnGetFB, reinterpret_cast<mach_vm_address_t>(safeGetFBFromPipe), false, true);
    sErrSnbPipeGuard = static_cast<int>(patcher.getError());
    patcher.clearError();
  }

  if (!sEnableIGPUDemux) {
    publishStatus();
    return;
  }

  gmuxRouteDDCOnly("snb-kextload");

  static const uint8_t kPrologueSNBStart[17] = {
    0x55, 0x48, 0x89, 0xE5, 0x41, 0x57, 0x41, 0x56,
    0x41, 0x55, 0x41, 0x54, 0x53, 0x48, 0x83, 0xEC, 0x28
  };
  static const uint8_t kPrologueLightUpLVDS[14] = {
    0x55, 0x48, 0x89, 0xE5, 0x41, 0x57, 0x41, 0x56,
    0x41, 0x54, 0x53, 0x49, 0x89, 0xCE
  };
  static const uint8_t kPrologueUCStart[16] = {
    0x55, 0x48, 0x89, 0xE5, 0x41, 0x57, 0x41, 0x56,
    0x53, 0x50, 0x48, 0x89, 0xF3, 0x49, 0x89, 0xFF
  };
  static const uint8_t kPrologueFBDoSetPwr[15] = { 0x55, 0x48, 0x89, 0xE5, 0x41, 0x57, 0x41, 0x56, 0x41, 0x54, 0x53, 0x48, 0x83, 0xEC, 0x10 };
  static const uint8_t kPrologueHwPanelPwr[16] = { 0x55, 0x48, 0x89, 0xE5, 0x41, 0x57, 0x41, 0x56, 0x53, 0x48, 0x83, 0xEC, 0x18, 0x41, 0x89, 0xD6 };

  auto fnStart = patcher.solveSymbol(idx, "__ZN23AppleIntelSNBGraphicsFB5startEP9IOService");
  patcher.clearError();
  if (hasExactPrologue(fnStart, kPrologueSNBStart, sizeof(kPrologueSNBStart))) {
    origSNBFBStart = reinterpret_cast<SNBStartFn>(
      patcher.routeFunctionLong(fnStart, reinterpret_cast<mach_vm_address_t>(hookedSNBFBStart), true, true));
    patcher.clearError();
  }

  auto fnLVDS = patcher.solveSymbol(
    idx, "__ZN23AppleIntelSNBGraphicsFB11LightUpLVDSEiPK29IODetailedTimingInformationV2PNS_10CRTCParamsE");
  patcher.clearError();
  if (hasExactPrologue(fnLVDS, kPrologueLightUpLVDS, sizeof(kPrologueLightUpLVDS))) {
    origSNBLightUpLVDS = reinterpret_cast<SNBLightUpLVDSFn>(
      patcher.routeFunctionLong(fnLVDS, reinterpret_cast<mach_vm_address_t>(hookedSNBLightUpLVDS), true, true));
    patcher.clearError();
  }

  auto fnUCStart = patcher.solveSymbol(idx, "__ZN20AppleSNBFBUserClient5startEP9IOService");
  patcher.clearError();
  if (hasExactPrologue(fnUCStart, kPrologueUCStart, sizeof(kPrologueUCStart))) {
    origSNBUserClientStart = reinterpret_cast<SNBStartFn>(
      patcher.routeFunctionLong(fnUCStart, reinterpret_cast<mach_vm_address_t>(hookedSNBUserClientStart), true, true));
    patcher.clearError();
  }

  auto fnFbDoPwr = patcher.solveSymbol(idx, "__ZN21AppleIntelFramebuffer15doSetPowerStateEj");
  patcher.clearError();
  if (hasExactPrologue(fnFbDoPwr, kPrologueFBDoSetPwr, sizeof(kPrologueFBDoSetPwr))) {
    origFBDoSetPowerState = reinterpret_cast<FBDoSetPowerStateFn>(
      patcher.routeFunctionLong(fnFbDoPwr, reinterpret_cast<mach_vm_address_t>(hookedFBDoSetPowerState), true, true));
    patcher.clearError();
  }

  auto fnPanelPwr = patcher.solveSymbol(idx, "__ZN23AppleIntelSNBGraphicsFB15hwSetPanelPowerEjj");
  patcher.clearError();
  if (hasExactPrologue(fnPanelPwr, kPrologueHwPanelPwr, sizeof(kPrologueHwPanelPwr))) {
    origSNBHwSetPanelPwr = reinterpret_cast<SNBHwSetPanelPwrFn>(
      patcher.routeFunctionLong(fnPanelPwr, reinterpret_cast<mach_vm_address_t>(hookedSNBHwSetPanelPower), true, true));
    patcher.clearError();
  }

  auto fnCtlPwr = patcher.solveSymbol(idx, "__ZN23AppleIntelSNBGraphicsFB13setPowerStateEmP9IOService");
  patcher.clearError();
  auto symZtv = patcher.solveSymbol(idx, "__ZTV23AppleIntelSNBGraphicsFB");
  patcher.clearError();
  if (isKernelPtr(fnCtlPwr) && isKernelPtr(symZtv)) {
    auto *vt = reinterpret_cast<mach_vm_address_t *>(symZtv);
    for (int i = 2; i < 260; i++) {
      if (vt[i] == fnCtlPwr) {
        origSNBSetPowerState = reinterpret_cast<SNBSetPowerStateFn>(fnCtlPwr);
        if (MachInfo::setKernelWriting(true, KernelPatcher::kernelWriteLock) == KERN_SUCCESS) {
          vt[i] = reinterpret_cast<mach_vm_address_t>(hookedSNBSetPowerState);
          MachInfo::setKernelWriting(false, KernelPatcher::kernelWriteLock);
          sVtablePwrSlot = i;
        }
        break;
      }
    }
  }

  publishStatus();
}

static void onKextLoad(void *, KernelPatcher &patcher, size_t index, mach_vm_address_t, size_t) {
  if (kextList[kIdxIOSurface].loadIndex == index) {
    patchIOSurface(patcher, index);
  } else if (kextList[kIdxIOAccel2].loadIndex == index) {
    patchIOAccel2(patcher, index);
  } else if (kextList[kIdxAMD3000].loadIndex == index) {
    patchAMD3000(patcher, index);
  } else if (kextList[kIdxHD3000].loadIndex == index) {
    patchHD3000(patcher, index);
  } else if (kextList[kIdxSNBFB].loadIndex == index) {
    patchSNBFB(patcher, index);
  }
}

static const char *bootargOff[]   { "-nmacceloff" };
static const char *bootargDebug[] { "-nmacceldbg" };
static const char *bootargBeta[]  { "-nmaccelbeta" };

PluginConfiguration ADDPR(config) {
  xStringify(PRODUCT_NAME),
  parseModuleVersion(xStringify(MODULE_VERSION)),
  LiluAPI::AllowNormal | LiluAPI::AllowInstallerRecovery | LiluAPI::AllowSafeMode,
  bootargOff,   arrsize(bootargOff),
  bootargDebug, arrsize(bootargDebug),
  bootargBeta,  arrsize(bootargBeta),
  KernelVersion::Monterey,
  static_cast<KernelVersion>(30),
  []() {
    sEnableIGPUDemux = checkKernelArgument("-igpudemux");
    IOLog("nonmetal-accel: NonMetalAccelFix v1.0.14 starting (igpudemux=%d)\n", sEnableIGPUDemux ? 1 : 0);
    publishStatus();
    lilu.onKextLoadForce(kextList, arrsize(kextList), onKextLoad, nullptr);
  }
};
