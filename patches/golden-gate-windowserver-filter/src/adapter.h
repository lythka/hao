// Golden Gate x86_64 SkyLight passes a render context, not CA::WindowServer::Display.
// Keep its QuartzCore API entries and provide Display::actual_inverse_color at the
// build's vtable slot for colorInvertDisplayAware. Apple's x86_64 default returns false.
// The build-specific values come from src/profiles.h.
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
// path renders the layer's source without the filter and without the opacity inherited
// from a non-group parent. Redirect that one je to the route the same filter takes without
// inputBackdropAware. site is the je at address `at`; generic and plain are absolute
// targets. Writes the replacement into out and returns true only if site is exactly
// `je generic` (0f 84 rel32) and plain is reachable with a rel32.
static inline bool filter_vibrant_branch(const unsigned char site[6], uintptr_t at,
                                         uintptr_t generic, uintptr_t plain, unsigned char out[6])
{
    if (!at || !generic || !plain) return false;
    int64_t from = (int64_t)at + 6;
    int64_t old = (int64_t)generic - from, new_ = (int64_t)plain - from;
    if (old != (int32_t)old || new_ != (int32_t)new_) return false;
    int32_t rel = (int32_t)old;
    unsigned char expect[6] = {0x0f, 0x84};
    memcpy(expect + 2, &rel, 4);
    if (memcmp(site, expect, 6)) return false;
    rel = (int32_t)new_;
    out[0] = 0x0f; out[1] = 0x84;
    memcpy(out + 2, &rel, 4);
    return true;
}
