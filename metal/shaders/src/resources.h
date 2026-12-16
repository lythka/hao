// Resource memory for the replay interposer's fake IOAccelerator (included by interpose.c).
//
// The fake shared object is a real IOAccelShared CF instance (IOAccelSharedGetTypeID), so IOAccelerator's own
// IOAccelResourceCreate, ...Release, ...GetDataBytes, ...GetClientShared(Private), ...FinishEvent and ...TestEvent
// run unchanged. What a kernel would answer is faked here, at the IOConnectCallMethod level of the shared connection:
//   selector 0 (create): CPU memory (anonymous, mapped lazily), a GPU virtual address, the per-resource client-shared
//                        block (resource ID at +0x100, private data at +0x108) and the shared block (reference count
//                        at +0x18, sideband at +0x20), all zero filled
//   selector 1 (delete): the CPU memory is unmapped
// Field offsets are those of macOS 27's x86_64 IOAccelerator (26B131, 26C62): IOAccelSharedCreate keeps the device
// at +0x10 and the connection at +0x18; the device keeps its event test at +0x18 and the client-shared private,
// sideband and resource-private sizes at +0x34, +0x38, +0x3c; selector 0's output is GPU VA (+0x0), CPU address
// (+0x8), client shared (+0x10), shared block (+0x18), flags (+0x20), resident size (+0x28), GPU VA length (+0x50),
// then the resource-private bytes (+0x58).
// RP_RESOURCES=0: the old fake (every IOAccelResourceCreate answers NULL). RP_RESOURCE_SIZE: the CPU mapping of a
// resource whose arguments carry no size (textures; default 64 MB, mapped lazily).
#include <sys/mman.h>
#include <dlfcn.h>
#include <pthread.h>

#define RS_MAX 65536
typedef struct { uint32_t id; void* data; size_t size; } rs_entry;
static rs_entry rs_tab[RS_MAX];
static pthread_mutex_t rs_lock = PTHREAD_MUTEX_INITIALIZER;
static void* rs_obj;
static uint32_t rs_next = 1;
static uint64_t rs_gpuva = 0x100000000ull;

static int rs_enabled(void) { const char* e = getenv("RP_RESOURCES"); return !(e && !strcmp(e, "0")); }
static int rs_is_shared(const void* p) { return p && p == rs_obj; }
static int rs_test_event(void* dev, void* event) { (void)dev; (void)event; return 1; }   // every event has passed

// the device fields IOAccelerator's resource functions read (the real device's come from the kernel)
static void rs_device(char* dev) {
  void* fn = (void*)rs_test_event; uint32_t csp = 0x100, side = 0x100, priv = (uint32_t)target_value("RP_RES_PRIVATE");
  memcpy(dev + 0x18, &fn, 8); memcpy(dev + 0x34, &csp, 4); memcpy(dev + 0x38, &side, 4); memcpy(dev + 0x3c, &priv, 4);
}

static void* rs_shared(char* dev, uint32_t conn, void* fallback) {
  if (rs_obj) return rs_obj;
  if (!rs_enabled()) return fallback;
  // by dlsym: the interposer links only IOKit and IOAccelerator (its build lines are shared)
  unsigned long (*tid)(void) = (unsigned long (*)(void))dlsym(RTLD_DEFAULT, "IOAccelSharedGetTypeID");
  void* (*make)(void*, unsigned long, long, void*) = (void* (*)(void*, unsigned long, long, void*))dlsym(RTLD_DEFAULT, "_CFRuntimeCreateInstance");
  void* (*retain)(void*) = (void* (*)(void*))dlsym(RTLD_DEFAULT, "CFRetain");
  if (!tid || !make || !retain) { LOG("resources: no IOAccelSharedGetTypeID/_CFRuntimeCreateInstance, NULL resources"); return fallback; }
  char* o = (char*)make(NULL, tid(), 0x100, NULL);
  if (!o) return fallback;
  memcpy(o + 0x10, &dev, 8); memcpy(o + 0x18, &conn, 4);
  retain(o);                                          // never finalized: its kernel side is this file
  rs_device(dev);
  rs_obj = o;
  LOG("resources: shared object %p (IOAccelShared), device %p", o, dev);
  return o;
}

static int rs_call(uint32_t sel, const uint64_t* in, uint32_t inCnt, const void* inS, size_t inSSz, void* outS, size_t* outSSz) {
  if (sel == 0 && inS && outS && outSSz && *outSSz >= 0x58 && inSSz >= 0x60) {
    const uint8_t* a = inS;
    uint64_t want; memcpy(&want, a + 0x58, 8);
    size_t size = (a[0] & 0xf) == 0 && want ? (size_t)want : (target_value("RP_RESOURCE_SIZE") ? (size_t)target_value("RP_RESOURCE_SIZE") : 64u << 20);
    size = (size + 0xfff) & ~(size_t)0xfff;
    void* data = mmap(NULL, size, PROT_READ | PROT_WRITE, MAP_ANON | MAP_PRIVATE, -1, 0);
    if (data == MAP_FAILED) return 0xe00002bd;       // kIOReturnNoMemory
    char* cs = calloc(1, 0x1000); char* sb = calloc(1, 0x1000);
    pthread_mutex_lock(&rs_lock);
    uint32_t id = rs_next++; uint64_t va = rs_gpuva; rs_gpuva += (size + 0xffff) & ~(uint64_t)0xffff;
    rs_tab[id % RS_MAX] = (rs_entry){id, data, size};
    pthread_mutex_unlock(&rs_lock);
    memcpy(cs + 0x100, &id, 4);
    uint8_t* o = outS; memset(o, 0, *outSSz);
    uint64_t len = size;
    memcpy(o + 0x0, &va, 8); memcpy(o + 0x8, &data, 8); memcpy(o + 0x10, &cs, 8); memcpy(o + 0x18, &sb, 8);
    memcpy(o + 0x28, &len, 8); memcpy(o + 0x50, &len, 8);
    LOG("resources: create #%u type %u size %#llx map %#zx -> cpu %p gpu %#llx", id, a[0] & 0xf, (unsigned long long)want, size,
        data, (unsigned long long)va);
    return 0;
  }
  if (sel == 1 && in && inCnt >= 1) {                 // delete: the client-shared and shared blocks stay (small)
    uint32_t id = (uint32_t)in[0]; rs_entry e = {0};
    pthread_mutex_lock(&rs_lock);
    if (rs_tab[id % RS_MAX].id == id) { e = rs_tab[id % RS_MAX]; rs_tab[id % RS_MAX].id = 0; }
    pthread_mutex_unlock(&rs_lock);
    if (e.data) munmap(e.data, e.size);
    LOG("resources: delete #%u", id);
  }
  return -1;                                          // not handled: the caller zero-fills
}
