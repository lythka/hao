#include <CoreFoundation/CoreFoundation.h>
#include <objc/runtime.h>
#include <stdbool.h>
#include <stdint.h>
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <os/log.h>
#include <stdlib.h>
#include <string.h>

#define EXPORT __attribute__((visibility("default")))

/* Exported macOS 27 QuartzCore trace & hit-test compatibility stubs */
EXPORT uint64_t CAPrepareTrace(void) { return 0; }
EXPORT uint64_t CARenderHitTestTreeGetLayerSeparatedAncestorId(void) { return 0; }
EXPORT uint64_t CARenderHitTestTreeSeparatedBatchHitTest(void) { return 0; }
EXPORT uint64_t CATraceAddTrace(void) { return 0; }
EXPORT uint64_t CATraceDiscoverLateLayer(void) { return 0; }
EXPORT uint64_t CATraceRemoveTrace(void) { return 0; }

/* Exported macOS 27 filter key constants */
EXPORT const CFStringRef kCAFilterInputBlurFillBlurRadius =
    CFSTR("inputBlurFillBlurRadius");
EXPORT const CFStringRef kCAFilterInputBlurFillLightenOpacity =
    CFSTR("inputBlurFillLightenOpacity");
EXPORT const CFStringRef kCAFilterInputBlurFillDarkenOpacity =
    CFSTR("inputBlurFillDarkenOpacity");
EXPORT const CFStringRef kCAFilterInputBlurFillNormalOpacity =
    CFSTR("inputBlurFillNormalOpacity");
EXPORT const CFStringRef kCAFilterClearIconBlendMode =
    CFSTR("clearIconBlendMode");
EXPORT const CFStringRef kCAFilterColorInvertDisplayAware =
    CFSTR("colorInvertDisplayAware");

/* Exported 64-byte zero-initialized CACornerRadiiUnset sentinel */
typedef struct {
    double v[8];
} CACornerRadii_compat;

EXPORT const CACornerRadii_compat CACornerRadiiUnset = {{0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0}};

/* Dynamic Objective-C runtime method stubs for Tahoe 26 QuartzCore classes */
static void stub_void_bool(id self, SEL _cmd, bool v) { (void)self; (void)_cmd; (void)v; }
static void stub_void_char(id self, SEL _cmd, signed char v) { (void)self; (void)_cmd; (void)v; }
static void stub_void_id(id self, SEL _cmd, id v) { (void)self; (void)_cmd; (void)v; }
static void stub_void_double(id self, SEL _cmd, double v) { (void)self; (void)_cmd; (void)v; }
static bool stub_bool_no(id self, SEL _cmd) { (void)self; (void)_cmd; return false; }
static signed char stub_char_no(id self, SEL _cmd) { (void)self; (void)_cmd; return 0; }
static id stub_id_nil(id self, SEL _cmd) { (void)self; (void)_cmd; return nil; }
static double stub_double_zero(id self, SEL _cmd) { (void)self; (void)_cmd; return 0.0; }
static double stub_pixels_per_inch(id self, SEL _cmd) { (void)self; (void)_cmd; return 110.0; }

static void add_compat_method(const char *cls_name, const char *sel_name, IMP imp, const char *types) {
    Class cls = objc_getClass(cls_name);
    if (!cls) return;
    SEL sel = sel_registerName(sel_name);
    class_addMethod(cls, sel, imp, types);
}


static bool qc_match_proc(const char *target_prog, const char *target_substr) {
    const char *prog = getprogname();
    if (prog && strcmp(prog, target_prog) == 0) {
        return true;
    }
    char path[1024];
    uint32_t size = (uint32_t)sizeof(path);
    if (_NSGetExecutablePath(path, &size) == 0 && strstr(path, target_substr) != NULL) {
        return true;
    }
    return false;
}

static void qc_maybe_load_hello_fix(void) {
    if (getenv("NM_HELLO_FORCE") == NULL &&
        !qc_match_proc("Language Chooser", "/Language Chooser") &&
        !qc_match_proc("Setup Assistant", "/Setup Assistant")) {
        return;
    }
    static const char *kHelloFixPath =
        "/System/Library/Frameworks/QuartzCore.framework/Versions/A/libNonMetalHelloFix.dylib";
    void *h = dlopen(kHelloFixPath, RTLD_NOW | RTLD_LOCAL);
    if (!h) {
        const char *err = dlerror();
        os_log_error(OS_LOG_DEFAULT,
                     "[NonMetalQuartzCore] dlopen libNonMetalHelloFix.dylib failed: %{public}s",
                     err ? err : "unknown");
    } else {
        os_log_info(OS_LOG_DEFAULT,
                    "[NonMetalQuartzCore] Loaded libNonMetalHelloFix.dylib");
    }
}

__attribute__((constructor))
static void qc_install_compat_methods(void) {
    add_compat_method("CALayer", "setSystemEffectRoot:", (IMP)stub_void_bool, "v20@0:8B16");
    add_compat_method("CALayer", "systemEffectRoot", (IMP)stub_bool_no, "B16@0:8");
    add_compat_method("CALayer", "isSystemEffectRoot", (IMP)stub_bool_no, "B16@0:8");

    add_compat_method("CADisplay", "pixelsPerInch", (IMP)stub_pixels_per_inch, "d16@0:8");

    add_compat_method("CAContext", "setGesturePayload:", (IMP)stub_void_id, "v24@0:8@16");
    add_compat_method("CAContext", "gesturePayload", (IMP)stub_id_nil, "@16@0:8");

    add_compat_method("CASDFKeyFillHighlightEffect", "setDiffuseHeightScale:", (IMP)stub_void_double, "v24@0:8d16");
    add_compat_method("CASDFKeyFillHighlightEffect", "diffuseHeightScale", (IMP)stub_double_zero, "d16@0:8");
    add_compat_method("CASDFKeyFillHighlightEffect", "diffuseAmountScale", (IMP)stub_double_zero, "d16@0:8");
    add_compat_method("CASDFKeyFillHighlightEffect", "setDiffuseAmountScale:", (IMP)stub_void_double, "v24@0:8d16");
    add_compat_method("CASDFKeyFillHighlightEffect", "diffuseSpreadScale", (IMP)stub_double_zero, "d16@0:8");
    add_compat_method("CASDFKeyFillHighlightEffect", "setDiffuseSpreadScale:", (IMP)stub_void_double, "v24@0:8d16");

    add_compat_method("CASDFLayer", "experimentalCulling", (IMP)stub_char_no, "c16@0:8");
    add_compat_method("CASDFLayer", "setExperimentalCulling:", (IMP)stub_void_char, "v20@0:8c16");

    qc_maybe_load_hello_fix();
}
