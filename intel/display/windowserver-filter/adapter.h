// Golden Gate x86_64 SkyLight passes a render context, not CA::WindowServer::Display.
// Keep its QuartzCore API entries and provide Display::actual_inverse_color at the
// build's vtable slot for colorInvertDisplayAware. Apple's x86_64 default returns false.
// The build-specific values come from profiles.h.
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <string.h>

typedef void (*render_fn)(void *, void *, const void *, void *, unsigned);

// The largest inverse slot the stack table supports; larger profiles never adapt.
#define FILTER_TABLE_MAX 256u

// The software tile traversal promises no later backdrop clipping pass. Complete
// the deferred pass here, before it dispatches concurrent rendering workers.
// The caller enables this only for the identified SkyLight/QuartzCore pair;
// flags_offset is that QuartzCore's Update byte holding the two bits below.
static inline bool filter_finish_backdrops(void (*added)(void *),
                                          void (*clip)(void *, void *),
                                          bool software_caller, size_t flags_offset, void *update)
{
    added(update);
    if (!software_caller || !update || !flags_offset) return false;
    unsigned char flags = ((const unsigned char *)update)[flags_offset];
    // will_clip_backdrops (1), backdrop_invalidations_finalized (4).
    if ((flags & 5) != 1) return false;
    // NULL is QuartzCore's infinite clip region: keep all invalidations and
    // let its own implementation build the array and finalize the update.
    clip(update, NULL);
    return true;
}
struct filter_identity {
    const void *api_table;
    const void *display_callbacks;
    unsigned api_count;      // entries WSInitialize fills in api_table
    unsigned inverse_slot;   // CA::WindowServer::Display::actual_inverse_color
};

static bool filter_not_inverted(const void *context)
{
    (void)context;
    return false;
}

static bool filter_render(render_fn render, struct filter_identity identity,
                          void *renderer, void *update, const void *callbacks,
                          void *info, unsigned options)
{
    const void **original = NULL;
    if (info) memcpy(&original, info, sizeof original);
    bool adapt = identity.api_table && identity.display_callbacks &&
                 identity.api_count <= identity.inverse_slot &&
                 identity.inverse_slot < FILTER_TABLE_MAX &&
                 callbacks == identity.display_callbacks &&
                 original == identity.api_table;
    if (!adapt) {
        render(renderer, update, callbacks, info, options);
        return false;
    }
    const void *extended[FILTER_TABLE_MAX] = {0};
    memcpy(extended, original, identity.api_count * sizeof(void *));
    extended[identity.inverse_slot] = (const void *)filter_not_inverted;
    const void **table = extended;
    memcpy(info, &table, sizeof table);
    // info itself must retain its identity: the callbacks mutate its fields.
    // It and VTableDisplay already live on the synchronous caller's stack.
    render(renderer, update, callbacks, info, options);
    memcpy(info, &original, sizeof original);
    return true;
}

// prepare_layer_image sends a backdrop-aware vibrantColorMatrix to the generic filter
// path when the context cannot capture in-place backdrops (every legacy Intel GPU). That
// path is right for everything a layer draws except its shadow, which it draws unfiltered
// and without the opacity inherited from a non-group parent. The plain route (the same
// filter without inputBackdropAware) draws the shadow right, but it blends with the surface
// the layer is drawn into: inside an isolated group that is still empty, the layer vanishes.
// So only a layer that is nothing but a shadow takes the plain route.
struct filter_layer_fields {
    size_t render, ext, shadow_opacity;   // CA::OGL::Layer -> CA::Render::Layer -> its extension -> float
    size_t contents, background_alpha;    // in CA::Render::Layer: pointer, float
};

static inline bool filter_shadow_only(const void *layer, struct filter_layer_fields f)
{
    const char *render, *ext;
    const void *contents;
    float shadow, background;
    memcpy(&render, (const char *)layer + f.render, sizeof render);
    if (!render) return false;
    memcpy(&ext, render + f.ext, sizeof ext);
    if (!ext) return false;
    memcpy(&shadow, ext + f.shadow_opacity, sizeof shadow);
    memcpy(&contents, render + f.contents, sizeof contents);
    memcpy(&background, render + f.background_alpha, sizeof background);
    return shadow > 0 && !contents && !(background > 0);
}

// The instruction that sets a Metal context's wait interval: movl $0x80, FIELD(%r15). With 0 there,
// set_surface never calls finish() in the middle of a frame. What limits the work in flight stays:
// the same function still submits the command buffer, without waiting, every 64 passes.
#define FILTER_PASS_WAIT_SIZE 11u
#define FILTER_PASS_WAIT_VALUE 7u   // offset of the 32-bit immediate
static inline bool filter_pass_wait(const unsigned char site[FILTER_PASS_WAIT_SIZE], uint32_t field)
{
    unsigned char expect[FILTER_PASS_WAIT_SIZE] = {0x41, 0xc7, 0x87, 0, 0, 0, 0, 0x80, 0, 0, 0};
    if (!field) return false;
    memcpy(expect + 3, &field, 4);
    return !memcmp(site, expect, sizeof expect);
}

// The site: je GENERIC; movq 0x10(%r15), %rdx; cmpq $0x0, 0x80(%rdx). The last two run only
// with in-place backdrops; the stub repeats them, so the detour may cover them.
#define FILTER_SITE_SIZE 18u
#define FILTER_DETOUR_SIZE 14u

// Writes `jmp *0(%rip); .quad stub` into out and returns true only if site, at address `at`,
// is exactly the code above with GENERIC as its target.
static inline bool filter_vibrant_detour(const unsigned char site[FILTER_SITE_SIZE], uintptr_t at, uintptr_t generic,
                                         uintptr_t plain, uintptr_t stub, unsigned char out[FILTER_DETOUR_SIZE])
{
    if (!at || !generic || !plain || !stub) return false;
    int64_t distance = (int64_t)generic - ((int64_t)at + 6);
    int32_t rel = (int32_t)distance;
    if (distance != rel) return false;
    unsigned char expect[FILTER_SITE_SIZE] = {0x0f, 0x84, 0, 0, 0, 0, 0x49, 0x8b, 0x57, 0x10,
                                              0x48, 0x83, 0xba, 0x80, 0, 0, 0, 0};
    memcpy(expect + 2, &rel, 4);
    if (memcmp(site, expect, sizeof expect)) return false;
    const unsigned char jump[6] = {0xff, 0x25, 0, 0, 0, 0};
    memcpy(out, jump, sizeof jump);
    memcpy(out + sizeof jump, &stub, sizeof stub);
    return true;
}
