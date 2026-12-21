#include <CoreFoundation/CoreFoundation.h>
#include <dlfcn.h>
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <os/log.h>
#include <stdatomic.h>
#include <math.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <dispatch/dispatch.h>

#define EXPORT __attribute__((visibility("default")))

typedef struct { double x, y; } SLPoint;
typedef struct { double x, y, w, h; } SLRect;
typedef struct { double m[16]; } SLTransform3D;

/* Reverted client-side workaround: match arm64e SkyLight (Has = false),
   while preserving a clean 128-byte CATransform3DIdentity ABI return. */
EXPORT bool SLEventHasLocalToDesktopTransform(void *event) {
    (void)event;
    return false;
}

EXPORT SLTransform3D SLEventGetLocalToDesktopTransform(void *event) {
    (void)event;
    SLTransform3D t;
    memset(&t, 0, sizeof(t));
    t.m[0]  = 1.0;
    t.m[5]  = 1.0;
    t.m[10] = 1.0;
    t.m[15] = 1.0;
    return t;
}

EXPORT void SLEventSetLocalToDesktopTransform(void *event, SLTransform3D xform) {
    (void)event;
    (void)xform;
}

/* WindowServer-only remote_region::event_routing_location vtable hook */
typedef SLPoint       (*fn_routing_loc_t)(const void *reg, const void *ev);
typedef SLTransform3D (*fn_from_win_xform_t)(const void *reg);
typedef SLRect        (*fn_region_bbox_t)(const void *rgn);
typedef void *        (*fn_ca_ctx_by_id_t)(uint32_t cid);
typedef void          (*fn_ca_ctx_lock_t)(void *ctx);
typedef void          (*fn_ca_ctx_unlock_t)(void *ctx);
typedef void *        (*fn_ca_ctx_copy_bounds_t)(void *ctx);
typedef void          (*fn_ca_release_t)(void *obj);

enum {
    OFF_VT_SLOT_PRIMARY = 0x582260,
    OFF_VT_SLOT_THN32   = 0x5823a0,
    OFF_ORIG_PRIMARY    = 0x3feec8,
    OFF_ORIG_THN32      = 0x3ff3ae,
    OFF_FROM_WIN_XFORM  = 0x3f42a8,
    OFF_REG_LOCAL_SHAPE = 0x80,
    OFF_REG_CONTEXT_ID  = 0x1b8,
    OFF_THN32_DELTA     = 0x20,
};

static fn_routing_loc_t        g_orig_primary       = NULL;
static fn_from_win_xform_t     g_from_win_xform     = NULL;
static fn_region_bbox_t        g_region_bbox        = NULL;
static fn_ca_ctx_by_id_t       g_ca_ctx_by_id       = NULL;
static fn_ca_ctx_lock_t        g_ca_ctx_lock        = NULL;
static fn_ca_ctx_unlock_t      g_ca_ctx_unlock      = NULL;
static fn_ca_ctx_copy_bounds_t g_ca_ctx_copy_bounds = NULL;
static fn_ca_release_t         g_ca_release         = NULL;

static uint32_t g_logged_cids[64];
static int      g_logged_count = 0;

static bool rect_sane(SLRect r) {
    return isfinite(r.x) && isfinite(r.y) && isfinite(r.w) && isfinite(r.h) &&
           r.h > 0.0 && r.h < 32768.0;
}

static void log_once_per_cid(uint32_t cid, double m22, double ty,
                             bool have_lb, SLRect lb,
                             bool have_cb, SLRect cb,
                             const char *src, double axis,
                             double old_y, double new_y) {
    if (g_logged_count >= 64) return;
    for (int i = 0; i < g_logged_count; i++) {
        if (g_logged_cids[i] == cid) return;
    }
    g_logged_cids[g_logged_count++] = cid;
    if (!getenv("HAO_WS_FLIP_DIAG")) return;
    FILE *f = fopen("/tmp/ws_flip_diag.log", "a");
    if (!f) return;
    fprintf(f,
            "cid=0x%x m22=%.2f ty=%.1f lb=%d(%.1f,%.1f,%.1f,%.1f) "
            "cb=%d(%.1f,%.1f,%.1f,%.1f) src=%s axis=%.1f y:%.1f->%.1f\n",
            cid, m22, ty,
            have_lb ? 1 : 0, lb.x, lb.y, lb.w, lb.h,
            have_cb ? 1 : 0, cb.x, cb.y, cb.w, cb.h,
            src, axis, old_y, new_y);
    fclose(f);
}

static SLPoint ws_route_loc_common(const void *reg, const void *ev) {
    SLPoint pt = g_orig_primary(reg, ev);
    if (!reg || !g_from_win_xform || !g_region_bbox) return pt;

    SLTransform3D xf = g_from_win_xform(reg);
    if (xf.m[5] < 0.0) {
        SLRect lb = {0, 0, 0, 0};
        SLRect cb = {0, 0, 0, 0};
        bool have_lb = false;
        bool have_cb = false;

        const void *local_shape = *(const void *const *)((const uint8_t *)reg + OFF_REG_LOCAL_SHAPE);
        if (local_shape) {
            lb = g_region_bbox(local_shape);
            have_lb = rect_sane(lb);
        }

        uint32_t cid = *(const uint32_t *)((const uint8_t *)reg + OFF_REG_CONTEXT_ID);
        if (cid && g_ca_ctx_by_id && g_ca_ctx_lock && g_ca_ctx_unlock &&
            g_ca_ctx_copy_bounds && g_ca_release) {
            void *ctx = g_ca_ctx_by_id(cid);
            if (ctx) {
                g_ca_ctx_lock(ctx);
                void *ctx_rgn = g_ca_ctx_copy_bounds(ctx);
                g_ca_ctx_unlock(ctx);
                g_ca_release(ctx);
                if (ctx_rgn) {
                    cb = g_region_bbox(ctx_rgn);
                    CFRelease(ctx_rgn);
                    have_cb = rect_sane(cb);
                }
            }
        }

        double axis = 0.0;
        const char *src = "none";
        if (have_cb && cb.y >= -1.0) {
            axis = cb.y + cb.h;
            src = "ctx";
        } else if (have_lb) {
            axis = 2.0 * lb.y + lb.h;
            src = "local";
        } else if (have_cb) {
            axis = cb.y + cb.h;
            src = "ctx_neg";
        }

        if (axis > 0.0) {
            double old_y = pt.y;
            pt.y = axis - old_y;
            log_once_per_cid(cid, xf.m[5], xf.m[13], have_lb, lb, have_cb, cb,
                             src, axis, old_y, pt.y);
        }
    }
    return pt;
}

static SLPoint hook_remote_loc_primary(const void *reg, const void *ev) {
    return ws_route_loc_common(reg, ev);
}

static SLPoint hook_remote_loc_thn32(const void *subobj, const void *ev) {
    const void *reg = (const uint8_t *)subobj - OFF_THN32_DELTA;
    return ws_route_loc_common(reg, ev);
}

static void *resolve_sym(void *fallback_handle, const char *name) {
    void *p = dlsym(RTLD_DEFAULT, name);
    if (!p && fallback_handle) p = dlsym(fallback_handle, name);
    return p;
}

static bool find_skylight_original_slide(uintptr_t *out_base) {
    const char *suffix = "/SkyLightOriginal";
    size_t slen = strlen(suffix);
    uint32_t n = _dyld_image_count();
    for (uint32_t i = 0; i < n; i++) {
        const char *name = _dyld_get_image_name(i);
        if (!name) continue;
        size_t len = strlen(name);
        if (len >= slen && strcmp(name + len - slen, suffix) == 0) {
            *out_base = (uintptr_t)_dyld_get_image_vmaddr_slide(i);
            return true;
        }
    }
    return false;
}

static void write_status(const char *msg, uintptr_t a, uintptr_t b, int ca_ok) {
    if (!getenv("HAO_WS_FLIP_DIAG")) return;
    FILE *f = fopen("/tmp/ws_patch_status.txt", "w");
    if (!f) return;
    fprintf(f, "%s a=0x%lx b=0x%lx ca=%d\n", msg, (unsigned long)a, (unsigned long)b, ca_ok);
    fclose(f);
}

__attribute__((constructor))
static void ws_install_remote_region_hook(void) {
    const char *prog = getprogname();
    if (!prog || strcmp(prog, "WindowServer") != 0) return;

    uintptr_t base = 0;
    if (!find_skylight_original_slide(&base)) {
        write_status("err:no_skylight_original", 0, 0, 0);
        return;
    }

    void *cg = dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", RTLD_NOLOAD);
    g_region_bbox = (fn_region_bbox_t)resolve_sym(cg, "CGRegionGetBoundingBox");
    if (!g_region_bbox) {
        write_status("err:no_bbox_sym", base, 0, 0);
        return;
    }

    void *qc = dlopen("/System/Library/Frameworks/QuartzCore.framework/QuartzCore", RTLD_NOLOAD);
    g_ca_ctx_by_id       = (fn_ca_ctx_by_id_t)resolve_sym(qc, "CARenderContextById");
    g_ca_ctx_lock        = (fn_ca_ctx_lock_t)resolve_sym(qc, "CARenderContextLock");
    g_ca_ctx_unlock      = (fn_ca_ctx_unlock_t)resolve_sym(qc, "CARenderContextUnlock");
    g_ca_ctx_copy_bounds = (fn_ca_ctx_copy_bounds_t)resolve_sym(qc, "CARenderContextCopyBoundsRegion");
    g_ca_release         = (fn_ca_release_t)resolve_sym(qc, "CARenderRelease");
    int ca_ok = (g_ca_ctx_by_id && g_ca_ctx_lock && g_ca_ctx_unlock &&
                 g_ca_ctx_copy_bounds && g_ca_release) ? 1 : 0;

    uintptr_t *slot1 = (uintptr_t *)(base + OFF_VT_SLOT_PRIMARY);
    uintptr_t *slot2 = (uintptr_t *)(base + OFF_VT_SLOT_THN32);
    uintptr_t  exp1  = base + OFF_ORIG_PRIMARY;
    uintptr_t  exp2  = base + OFF_ORIG_THN32;

    if (*slot1 != exp1 || *slot2 != exp2) {
        write_status("err:slot_mismatch", *slot1, *slot2, ca_ok);
        return;
    }

    g_orig_primary   = (fn_routing_loc_t)exp1;
    g_from_win_xform = (fn_from_win_xform_t)(base + OFF_FROM_WIN_XFORM);

    mach_vm_address_t page = (mach_vm_address_t)slot1 & ~(mach_vm_address_t)0xfff;
    kern_return_t kr = mach_vm_protect(mach_task_self(), page, 0x1000, FALSE,
                                       VM_PROT_READ | VM_PROT_WRITE);
    if (kr != KERN_SUCCESS) {
        kr = mach_vm_protect(mach_task_self(), page, 0x1000, FALSE,
                             VM_PROT_READ | VM_PROT_WRITE | VM_PROT_COPY);
    }
    if (kr != KERN_SUCCESS) {
        write_status("err:vm_protect", (uintptr_t)kr, (uintptr_t)page, ca_ok);
        return;
    }

    *slot1 = (uintptr_t)&hook_remote_loc_primary;
    *slot2 = (uintptr_t)&hook_remote_loc_thn32;
    write_status("ok:patched", base, (uintptr_t)slot2, ca_ok);
}


/* WindowServer-only CompositorSW NULL-buffer blitter guard (prevents Fast User Switch SIGSEGV) */
static const uint8_t kExpectedSkyLightOriginalUUID[16] = {
    0x03, 0x8f, 0x2e, 0x24, 0x71, 0x02, 0x30, 0x2e,
    0xb9, 0x0f, 0x0a, 0xa2, 0xcc, 0x34, 0x97, 0x17
};

enum {
    SLO_BLIT_TABLE_OFF  = 0x57cd10,
    SLO_BLIT_BYTE_OFF   = 0x174820,
    SLO_BLIT_WORD_OFF   = 0x0860a1,
    SLO_BLIT_FLOAT_OFF  = 0x1a036c,
    LAYER_ENTRY_STRIDE  = 0x90,
    LAYER_FMT_OFF       = 0x08,
    LAYER_PIX_OFF       = 0x28,
    LAYER_SCRATCH_OFF   = 0x48,
    LAYER_FETCH_OFF     = 0x50,
    LAYER_WARP_OFF      = 0x58,
    DEST_PIX_OFF        = 0x30,
};

typedef bool (*fn_blit_prep_t)(const uint8_t *layers, size_t count, void *dest_info);

static fn_blit_prep_t       g_orig_blit_byte  = NULL;
static fn_blit_prep_t       g_orig_blit_word  = NULL;
static fn_blit_prep_t       g_orig_blit_float = NULL;
static atomic_uint_fast64_t g_sw_skip_count   = 0;
static atomic_bool          g_sw_guard_ready  = false;

static bool ws_has_invalid_sw_buffers(const uint8_t *layers, size_t count, const void *dest_info) {
    if (dest_info == NULL) return true;
    uint64_t dst_pix = *(const uint64_t *)((const uint8_t *)dest_info + DEST_PIX_OFF);
    if (dst_pix < 0x1000ULL) return true;
    if (count == 0) return false;
    if (layers == NULL) return true;

    for (size_t i = 0; i < count; i++) {
        const uint8_t *e = layers + (i * LAYER_ENTRY_STRIDE);
        uint64_t fmt = *(const uint64_t *)(e + LAYER_FMT_OFF);
        if ((fmt & 0x0FULL) == 0) {
            /* Solid-color layer: no pixel buffer required */
            continue;
        }
        uint64_t pix     = *(const uint64_t *)(e + LAYER_PIX_OFF);
        uint64_t scratch = *(const uint64_t *)(e + LAYER_SCRATCH_OFF);
        uint64_t fetch   = *(const uint64_t *)(e + LAYER_FETCH_OFF);
        uint64_t warp    = *(const uint64_t *)(e + LAYER_WARP_OFF);
        if (pix < 0x1000ULL && scratch == 0 && fetch == 0 && warp == 0) {
            uint64_t n = atomic_fetch_add(&g_sw_skip_count, 1) + 1;
            if (n <= 10 || (n % 200) == 0) {
                os_log_error(OS_LOG_DEFAULT,
                    "[NonMetalSkyLight] Skipped CompositorSW tile with NULL bitmap buffer (skip=#%llu layer=%zu/%zu fmt=0x%llx)",
                    (unsigned long long)n, i, count, (unsigned long long)fmt);
            }
            return true;
        }
    }
    return false;
}

static bool ws_guarded_blit_byte(const uint8_t *layers, size_t count, void *dest_info) {
    if (ws_has_invalid_sw_buffers(layers, count, dest_info)) return true;
    return g_orig_blit_byte(layers, count, dest_info);
}

static bool ws_guarded_blit_word(const uint8_t *layers, size_t count, void *dest_info) {
    if (ws_has_invalid_sw_buffers(layers, count, dest_info)) return true;
    return g_orig_blit_word(layers, count, dest_info);
}

static bool ws_guarded_blit_float(const uint8_t *layers, size_t count, void *dest_info) {
    if (ws_has_invalid_sw_buffers(layers, count, dest_info)) return true;
    return g_orig_blit_float(layers, count, dest_info);
}

static bool ws_match_slo_uuid(const struct mach_header_64 *mh) {
    if (!mh || mh->magic != MH_MAGIC_64) return false;
    const uint8_t *p = (const uint8_t *)(mh + 1);
    for (uint32_t i = 0; i < mh->ncmds; i++) {
        const struct load_command *lc = (const struct load_command *)p;
        if (lc->cmdsize < sizeof(struct load_command)) break;
        if (lc->cmd == LC_UUID && lc->cmdsize >= sizeof(struct uuid_command)) {
            const struct uuid_command *uc = (const struct uuid_command *)lc;
            return memcmp(uc->uuid, kExpectedSkyLightOriginalUUID, 16) == 0;
        }
        p += lc->cmdsize;
    }
    return false;
}

static void ws_try_patch_sw_blitter(const struct mach_header *mh, intptr_t slide) {
    if (atomic_load(&g_sw_guard_ready)) return;
    if (!ws_match_slo_uuid((const struct mach_header_64 *)mh)) return;

    uintptr_t *table     = (uintptr_t *)((uintptr_t)slide + (uintptr_t)SLO_BLIT_TABLE_OFF);
    uintptr_t  exp_byte  = (uintptr_t)slide + (uintptr_t)SLO_BLIT_BYTE_OFF;
    uintptr_t  exp_word  = (uintptr_t)slide + (uintptr_t)SLO_BLIT_WORD_OFF;
    uintptr_t  exp_float = (uintptr_t)slide + (uintptr_t)SLO_BLIT_FLOAT_OFF;

    if (table[0] != exp_byte || table[2] != exp_byte ||
        table[6] != exp_word || table[10] != exp_word || table[12] != exp_word ||
        table[14] != exp_float || table[16] != exp_float) {
        os_log_error(OS_LOG_DEFAULT, "[NonMetalSkyLight] CompositorSW blit table mismatch; skipping guard");
        return;
    }

    bool expected = false;
    if (!atomic_compare_exchange_strong(&g_sw_guard_ready, &expected, true)) return;

    g_orig_blit_byte  = (fn_blit_prep_t)exp_byte;
    g_orig_blit_word  = (fn_blit_prep_t)exp_word;
    g_orig_blit_float = (fn_blit_prep_t)exp_float;

    mach_vm_address_t page_start = ((mach_vm_address_t)(uintptr_t)table) & ~((mach_vm_address_t)vm_page_size - 1);
    mach_vm_size_t page_len = (((mach_vm_address_t)(uintptr_t)(table + 18) - page_start) +
                               (mach_vm_size_t)vm_page_size - 1) & ~((mach_vm_size_t)vm_page_size - 1);

    kern_return_t kr = mach_vm_protect(mach_task_self(), page_start, page_len, FALSE,
                                       VM_PROT_READ | VM_PROT_WRITE);
    if (kr != KERN_SUCCESS) {
        kr = mach_vm_protect(mach_task_self(), page_start, page_len, FALSE,
                             VM_PROT_READ | VM_PROT_WRITE | VM_PROT_COPY);
    }
    if (kr != KERN_SUCCESS) {
        os_log_error(OS_LOG_DEFAULT, "[NonMetalSkyLight] CompositorSW mach_vm_protect RW failed: %d", kr);
        atomic_store(&g_sw_guard_ready, false);
        return;
    }

    table[0]  = (uintptr_t)&ws_guarded_blit_byte;
    table[2]  = (uintptr_t)&ws_guarded_blit_byte;
    table[6]  = (uintptr_t)&ws_guarded_blit_word;
    table[10] = (uintptr_t)&ws_guarded_blit_word;
    table[12] = (uintptr_t)&ws_guarded_blit_word;
    table[14] = (uintptr_t)&ws_guarded_blit_float;
    table[16] = (uintptr_t)&ws_guarded_blit_float;

    (void)mach_vm_protect(mach_task_self(), page_start, page_len, FALSE, VM_PROT_READ);
    os_log_info(OS_LOG_DEFAULT, "[NonMetalSkyLight] Installed CompositorSW NULL-buffer guard (7 slots)");
}


/* Late-attach watchdog for OCLP SkyLght2 (GL9MSetup) on slow external USB boots.
 * SkyLght2's built-in _InstallAttempt stops after 15 retries (~17s), whereas USB 2.0
 * boots can take 30-60s to load GPU kexts and initialize CompositorSW. */
static const uint8_t kExpectedSkyLght2UUID[16] = {
    0x4B, 0xC0, 0x4F, 0x8C, 0x19, 0x64, 0x38, 0xB0,
    0x8B, 0x05, 0x4A, 0xD4, 0x0F, 0x92, 0x54, 0x88
};

enum {
    SL2_OFF_RECORD_FOR_DEV    = 0x00000b70,
    SL2_OFF_INSTALL_QC_FIXES  = 0x00000da0,
    SL2_OFF_INSTALL_HOOK      = 0x00000f80,
    SL2_OFF_REINITIALIZE      = 0x00001310,
    SL2_OFF_PATCH_DISP_ACCEL  = 0x00004410,
    SL2_OFF_PERM_FAILURE      = 0x00030560,
    SL2_OFF_MGR_BUILT         = 0x00030561,
    SL2_OFF_MGR_CONTEXT       = 0x00030570,
    SL2_OFF_ENGAGED           = 0x00030578,
    SL2_OFF_QC_CGL_READY      = 0x00030579,
    SL2_OFF_SKYLIGHT_BASE     = 0x000305d0,
    SL2_OFF_INSTALLED         = 0x00037a49,
};

typedef void (*fn_sl2_void_t)(void);
typedef bool (*fn_sl2_bool_t)(void);
typedef void (*fn_sl2_patch_disp_t)(const void *slo_base);

static uintptr_t   g_sl2_base            = 0;
static int         g_gl9m_poll_ticks     = 0;
static bool        g_gl9m_disp_patched   = false;
static atomic_bool g_gl9m_watchdog_start = false;

static bool ws_match_uuid16(const struct mach_header_64 *mh, const uint8_t want[16]) {
    if (!mh || mh->magic != MH_MAGIC_64) return false;
    const uint8_t *p = (const uint8_t *)(mh + 1);
    for (uint32_t i = 0; i < mh->ncmds; i++) {
        const struct load_command *lc = (const struct load_command *)p;
        if (lc->cmdsize < sizeof(struct load_command)) break;
        if (lc->cmd == LC_UUID && lc->cmdsize >= sizeof(struct uuid_command)) {
            const struct uuid_command *uc = (const struct uuid_command *)lc;
            return memcmp(uc->uuid, want, 16) == 0;
        }
        p += lc->cmdsize;
    }
    return false;
}

static uintptr_t ws_find_skylght2_base(void) {
    if (g_sl2_base != 0) return g_sl2_base;
    uint32_t count = _dyld_image_count();
    for (uint32_t i = 0; i < count; i++) {
        const struct mach_header_64 *mh = (const struct mach_header_64 *)_dyld_get_image_header(i);
        if (ws_match_uuid16(mh, kExpectedSkyLght2UUID)) {
            uintptr_t cand = (uintptr_t)mh;
            void *sym_rec  = dlsym(RTLD_DEFAULT, "OCLP_GL9M_RecordForDevice");
            void *sym_rein = dlsym(RTLD_DEFAULT, "OCLP_GL9M_Reinitialize");
            if ((uintptr_t)sym_rec == cand + SL2_OFF_RECORD_FOR_DEV &&
                (uintptr_t)sym_rein == cand + SL2_OFF_REINITIALIZE) {
                g_sl2_base = cand;
                return cand;
            }
            os_log_error(OS_LOG_DEFAULT, "[NonMetalSkyLight] SkyLght2 export offset check failed; disabling GL9M watchdog");
            return 0;
        }
    }
    return 0;
}

static void ws_gl9m_poll_tick(void *ctx) {
    (void)ctx;
    g_gl9m_poll_ticks++;
    uintptr_t base = ws_find_skylght2_base();
    if (base == 0) {
        if (g_gl9m_poll_ticks < 30) {
            dispatch_after_f(dispatch_time(DISPATCH_TIME_NOW, 1000000000LL),
                             dispatch_get_global_queue(0, 0), NULL, ws_gl9m_poll_tick);
        }
        return;
    }

    const void *slo_base = *(const void *volatile *)(base + SL2_OFF_SKYLIGHT_BASE);
    if (slo_base != NULL && !g_gl9m_disp_patched) {
        fn_sl2_patch_disp_t patch_disp = (fn_sl2_patch_disp_t)(base + SL2_OFF_PATCH_DISP_ACCEL);
        patch_disp(slo_base);
        g_gl9m_disp_patched = true;
    }

    uint8_t     perm_fail = *(volatile uint8_t *)(base + SL2_OFF_PERM_FAILURE);
    uint8_t     installed = *(volatile uint8_t *)(base + SL2_OFF_INSTALLED);
    uint8_t     engaged   = *(volatile uint8_t *)(base + SL2_OFF_ENGAGED);
    uint8_t     qc_ready  = *(volatile uint8_t *)(base + SL2_OFF_QC_CGL_READY);
    uint8_t     mgr_built = *(volatile uint8_t *)(base + SL2_OFF_MGR_BUILT);
    const void *mgr_ctx   = *(const void *volatile *)(base + SL2_OFF_MGR_CONTEXT);

    if (perm_fail) {
        os_log_error(OS_LOG_DEFAULT,
                     "[NonMetalSkyLight] GL9MSetup reported permanent failure at tick=%d (installed=%u engaged=%u)",
                     g_gl9m_poll_ticks, installed, engaged);
        return;
    }

    if (!installed) {
        fn_sl2_void_t install_qc   = (fn_sl2_void_t)(base + SL2_OFF_INSTALL_QC_FIXES);
        fn_sl2_bool_t install_hook = (fn_sl2_bool_t)(base + SL2_OFF_INSTALL_HOOK);
        install_qc();
        (void)install_hook();
        installed = *(volatile uint8_t *)(base + SL2_OFF_INSTALLED);
        engaged   = *(volatile uint8_t *)(base + SL2_OFF_ENGAGED);
        qc_ready  = *(volatile uint8_t *)(base + SL2_OFF_QC_CGL_READY);
        mgr_built = *(volatile uint8_t *)(base + SL2_OFF_MGR_BUILT);
        mgr_ctx   = *(const void *volatile *)(base + SL2_OFF_MGR_CONTEXT);
        if (installed) {
            os_log_info(OS_LOG_DEFAULT,
                        "[NonMetalSkyLight] GL9MSetup compositor hook installed at tick=%d (engaged=%u mgrBuilt=%u mgrCtx=%d)",
                        g_gl9m_poll_ticks, engaged, mgr_built, mgr_ctx != NULL ? 1 : 0);
        }
    }

    if (installed && engaged && mgr_ctx != NULL) {
        os_log_info(OS_LOG_DEFAULT,
                    "[NonMetalSkyLight] GL9MSetup active at tick=%d (installed=1 engaged=1 qcReady=%u mgrBuilt=%u mgrCtx=1)",
                    g_gl9m_poll_ticks, qc_ready, mgr_built);
        return;
    }

    if (g_gl9m_poll_ticks < 180) {
        dispatch_after_f(dispatch_time(DISPATCH_TIME_NOW, 1000000000LL),
                         dispatch_get_global_queue(0, 0), NULL, ws_gl9m_poll_tick);
    } else {
        os_log_error(OS_LOG_DEFAULT,
                     "[NonMetalSkyLight] GL9MSetup watchdog timed out at 180s (installed=%u engaged=%u qcReady=%u mgrBuilt=%u mgrCtx=%d)",
                     installed, engaged, qc_ready, mgr_built, mgr_ctx != NULL ? 1 : 0);
    }
}

static void ws_start_gl9m_late_attach_watchdog(void) {
    bool expected = false;
    if (!atomic_compare_exchange_strong(&g_gl9m_watchdog_start, &expected, true)) return;
    dispatch_after_f(dispatch_time(DISPATCH_TIME_NOW, 50000000LL),
                     dispatch_get_global_queue(0, 0), NULL, ws_gl9m_poll_tick);
}

__attribute__((constructor))
static void ws_install_compositor_sw_guard(void) {
    const char *prog = getprogname();
    if (getenv("NM_WSGUARD_FORCE") == NULL && (!prog || strcmp(prog, "WindowServer") != 0)) {
        return;
    }
    ws_start_gl9m_late_attach_watchdog();
    _dyld_register_func_for_add_image(ws_try_patch_sw_blitter);
    uint32_t count = _dyld_image_count();
    for (uint32_t i = 0; i < count; i++) {
        ws_try_patch_sw_blitter(_dyld_get_image_header(i), _dyld_get_image_vmaddr_slide(i));
        if (atomic_load(&g_sw_guard_ready)) break;
    }
}

/* Preserved stubs from original SkyLight shim */
EXPORT int SLSIsDisplayModeGenlock(void) { return 0; }
EXPORT int SLSPackagesCancelWindowDrag(void) { return 0; }
EXPORT int SLSTransactionClearWindowCornerRadii(void) { return 0; }
EXPORT int SLSTransactionSetWindowCornerRadii(void) { return 0; }
EXPORT int SLSTransactionSetWindowDirectTouchEventShape(void) { return 0; }
EXPORT int SLSTransactionSetWindowDirectTouchEventShapePath(void) { return 0; }
EXPORT int SLSTransactionSetWindowDirectTouchResizeEventShape(void) { return 0; }
EXPORT void *SLSDisplayCopyCADisplayUniqueID(void) { return NULL; }
EXPORT void *SLSDisplayCopyDisplaySyncSessionUUID(void) { return NULL; }
EXPORT double SLSGetDisplayModeGenlockClockMultiplier(void) { return 0.0; }
EXPORT int SLSGetServerPID(void) { return 0; }
EXPORT int SLSWindowRegisterForSystemGestures(void) { return 0; }

EXPORT void *SLSDisplayGetCornerRadii(void *arg) {
    if (((uintptr_t)arg >> 32) != 0) {
        memset(arg, 0, 32);
        return arg;
    }
    return NULL;
}

EXPORT uint64_t sls_gesture_trait_window_drag(void)
    __asm__("_$s8Gestures12GestureTraitV8SkyLightE10windowDragACvgZ");
EXPORT uint64_t sls_gesture_trait_window_drag(void) { return 0; }

EXPORT uint32_t sls_remote_gesture_encoding_key(uint32_t key)
    __asm__("_$s8SkyLight35SLSRemoteGestureRecognizerContainerV11encodingKey3forSis6UInt32V_tFZ");
EXPORT uint32_t sls_remote_gesture_encoding_key(uint32_t key) { return key; }

EXPORT const CFStringRef kSLSCoordinatedGlassAppearanceSettingsChangeNotificationName =
    CFSTR("kSLSCoordinatedGlassAppearanceSettingsChangeNotificationName");
EXPORT const CFStringRef kSLSAssessmentModeIncludeMenuBarKey =
    CFSTR("kSLSAssessmentModeIncludeMenuBarKey");
EXPORT const CFStringRef kSLSDisplaySyncSessionNotificationInitialized =
    CFSTR("com.apple.SkyLight.DisplaySyncSession.Notification.Initialized");
EXPORT const CFStringRef kSLSDisplaySyncSessionNotificationStarted =
    CFSTR("com.apple.SkyLight.DisplaySyncSession.Notification.Started");
EXPORT const CFStringRef kSLSDisplaySyncSessionUUID =
    CFSTR("com.apple.SkyLight.DisplaySyncSession.UUID");
