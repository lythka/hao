/* The runtime's own guest-record code, compiled unchanged into the host
 * fixture (tests/host/swmd_real.c): src/swmd_runtime.c and the graph code it
 * includes. The fixture calls the check admission applies to every guest
 * type argument (graph_fixed_guest_type: the guest mapping checks, the
 * fixed-type rule at launch and singleton readiness in a later pass), with
 * the fixture's compiled Swift library standing in for the guest image.
 * Only the runtime services that code calls outside these checks are stubbed. */
#include "../../src/swmd_runtime.c"
#include <pthread.h>
#include <stdarg.h>

int hao_verbose;
void hao_log_line(const char *fmt, ...)
{
    if (!getenv("SWMD_REAL_TRACE")) return;
    va_list ap;
    va_start(ap, fmt); vfprintf(stderr, fmt, ap); va_end(ap);
}
bool hao_aot_generation(uint8_t out[16]) { memset(out, 0, 16); return true; }
int hao_aot_current_dirs(hao_aot_dir *dirs) { (void)dirs; return 0; }
int hao_aot_open_trusted(const hao_aot_dir *d, const char *name, struct stat *st, char *why, size_t n)
{
    (void)d; (void)name; (void)st; (void)why; (void)n;
    return -1;
}
void hao_metacount_prebuilt(uint64_t metadata) { (void)metadata; }
uint64_t hao_thunk_target(uint64_t thunk) { (void)thunk; return 0; }
uint64_t hao_sig_thunk_target(uint64_t thunk) { (void)thunk; return 0; }
uint64_t hao_swiftmeta_island_target(uint64_t entry) { (void)entry; return 0; }

/* graph_fixed_guest_type for an argument of the image whose Mach-O header is
 * at IMAGE, at launch (late false) or in a later pass. Passes run one at a
 * time, as on the target's serial queue. */
__attribute__((visibility("default"))) bool swmd_real_guest_ready(uintptr_t image, uintptr_t address, bool late)
{
    static pthread_mutex_t one = PTHREAD_MUTEX_INITIALIZER;
    pthread_mutex_lock(&one);
    static hao_image guest;
    guest.base = image;
    context c = {.guest = &guest};
    graph_late = late;
    bool ready = graph_fixed_guest_type(&c, address);
    graph_late = false;
    pthread_mutex_unlock(&one);
    return ready;
}
