# golden-gate-windowserver-filter

Adapts four native WindowServer rendering paths on Golden Gate (x86_64): the display-inversion query made while
preparing the Siri bubble's color filter, deferred backdrop clipping before software rendering, the route of a
backdrop-aware vibrant color matrix on GPUs without in-place backdrop capture, and the wait for the GPU in the
middle of a frame on GPUs outside Apple's families. The adapter
library loads through the display-state shim installed by `golden-gate-userspace` and acts only in WindowServer
with an x86_64 SkyLight and QuartzCore listed in `src/shims/windowserver-filter/profiles.h` (26A428 and 26B131).

## Root cause

**Display inversion.** QuartzCore's `prepare_one_filter` handles the `colorInvertDisplayAware` filter atom by
asking the render context's `OGL::Display` adapter for its native display and calling
`CA::WindowServer::Display::actual_inverse_color() const` (vtable slot 124 in 26A428, 126 in 26B131). Apple's x86_64 base and
VirtualDisplay implementations return false. SkyLight's legacy render path, however, passes its stack-allocated
Metal render context to `CARenderOGLRenderDisplayWithOptions`, and that context's first pointer is
`quartzcore_vtable`: a 14-entry C API table filled by `WSInitialize`, not a C++ display vtable. The slot reads
past its end into adjacent globals, which are zero, so WindowServer calls address zero and crashes. The type
confusion is in Apple's x86_64 code (unchanged from 26A428 to 26B131); it is not an OCLP MetalOld or hao fault.

**Deferred backdrops.** SkyLight's software `layer_tile_traverse` calls `CARenderUpdateAddedAllContexts` before
dispatching drawing workers. When the update's will-clip-backdrops flag is set, QuartzCore defers completion of
backdrop invalidations, and the software path reaches drawing without completing that pass. WindowServer then
aborts in `CA::OGL::prepare_layers_roi` with the finalized bit clear and a null invalidation array.

**Backdrop-aware vibrancy.** `prepare_layer_image` sends a `vibrantColorMatrix` filter with
`inputBackdropAware` to an in-place backdrop path only when the render context reports in-place backdrop capture
(`MetalContext::get` property 0x1b, which needs `supportsMemorylessRenderTargets`). Every legacy Intel GPU answers no
(the HD 4000's `MTLIGAccelDevice` in MetalOld returns NO), so the filter falls to the generic filter-node path. That
path matches the in-place one for contents, backgrounds and borders, but it draws a layer's shadow without the filter
and without the opacity inherited from a non-group parent. SwiftUI's Liquid Glass press glow (`FlexInteraction`) is
only a shadow: in Control Center a pressed slider shows a pale-white halo (the glow at full opacity, unfiltered) that
disappears once the pointer moves, because SwiftUI then puts the opacity on
the glow itself. Measured in an offscreen `CARenderer` on the HD 4000 (same QuartzCore, no WindowServer): container
opacity 0.0375 over the glow gives +31 grey levels with `inputBackdropAware`, +3.1 without; the M4 host gives +3.1
either way. The x86_64 and arm64 QuartzCore code is the same; only the capability answer differs.

The plain route (the same filter without `inputBackdropAware`) draws the glow right, but it blends with the surface the
layer is drawn into. Inside an isolated group that surface is still empty and the layer vanishes. The first version of
this adapter sent every backdrop-aware layer there, and toolbar segmented controls lost their unselected labels
(Activity Monitor's CPU / Memory / Energy / Disk / Network): AppKit draws those labels in a group with a `destOut`
layer that cuts out the selected segment. The selected label is drawn outside that group and stayed.

**Render pass wait.** `new_metal_context` sets a Metal context's wait interval to 128 unless the context's priority is
above 3 or the device supports `MTLGPUFamilyApple3`, so for every Intel and AMD GPU. `MetalContext::set_surface` divides
the pass count by it and, when nothing is left, calls `MetalContext::finish`, which submits the command buffer and waits
until the GPU has finished it. A window with more than 128 passes (Weather: about 160) stops WindowServer once per frame:
12 to 15 ms of a 46 ms update on the HD 4000, whose GPU was about 35% busy. The same function submits without waiting
every 64 passes; that limit stays. Why Apple added the wait is not known.

## How it works

`src/shims/windowserver-filter/filter_shim.c` interposes `CARenderOGLRenderDisplayWithOptions` and `CARenderUpdateAddedAllContexts`. In
the WindowServer process (`__SLSERVER,__slserver` marker) it reads the loaded SkyLight and QuartzCore UUIDs and
looks each up in `src/shims/windowserver-filter/profiles.h`. Without a match the adapters stay off and the unified log names what is
missing (`windowserver-filter: MISSING: x86_64 SkyLight image` or `windowserver-filter: unsupported: no profile
for SkyLight UUID ...`); with one it logs `windowserver-filter: adapters enabled for SkyLight BUILD, QuartzCore
BUILD`. Every other process and caller passes through.

- Inversion: when the context carries SkyLight's exact display-callback and API-table pointers, the shim
  substitutes, for that call only, a stack table with the original API entries and a false-returning function at
  the profile's inverse slot, calls Apple's render function synchronously and restores the pointer. The context
  is otherwise unchanged, so callback writes survive. This supplies Apple's default non-inverted answer; the
  filter's own color matrix and `inputReversed` handling are kept, and Siri and color effects stay enabled.
- Backdrops: for the identified software caller, after the original call and only if completion is still
  deferred, the shim calls `CARenderUpdateClipBackdropInvalidations(update, NULL)`. QuartzCore treats null as an
  infinite clip region, keeps all invalidations, builds the array and publishes completion itself. The shim does
  not set the finalized bit, suppress the assertion or touch the drawing workers.

- Vibrant route: at load, in WindowServer only, for a QuartzCore UUID with a route in `profiles.h`, the constructor
  checks that the profile's site is exactly Apple's code (`filter_vibrant_detour`: the `je` to the generic path and the
  two instructions after it) and puts a jump to `vibrant_stub` there. A layer that has a shadow and neither contents
  nor a background (`filter_shadow_only`) takes the route the same filter takes without `inputBackdropAware`
  (`vibrantColorMatrixSourceOver`, drawn in place with the layer's opacity); every other layer takes the generic path,
  as in Apple's code. With in-place backdrops the stub repeats the two covered instructions and Apple's code goes on.
  A layer with contents or a background and its own shadow keeps the generic path's unfiltered shadow. It writes QuartzCore's text in
  WindowServer's own copy of the page (`VM_PROT_COPY`) before rendering starts, and only when code pages are not
  enforced (no `CS_ENFORCEMENT` in the process, `vm.cs_process_enforcement` 0: the image's
  `amfi_get_out_of_my_way=1`); otherwise it logs `adapter off` and changes nothing. Logs:
  `windowserver-filter: vibrant backdrop route adapted for shadow-only layers, QuartzCore BUILD`.

- Render pass wait: at load, in WindowServer only, the constructor checks that the profile's site is exactly
  `movl $0x80, FIELD(%r15)` (`filter_pass_wait`) and writes 0 over its value, the same way and under the same conditions
  as the vibrant route. Contexts made later read 0 and never wait. Logs: `windowserver-filter: render pass wait dropped,
  QuartzCore BUILD`, or the reason with `adapter off`.

The inversion and backdrop adapters modify no executable pages or global tables; the vibrant route modifies 14
bytes and the render pass wait 4 in WindowServer's private copy of QuartzCore's text.

### Profiles

Each build's values are image-relative and valid only for its UUIDs. `src/derive.py` finds them by symbol name in
that build's x86_64 SkyLight and QuartzCore (local symbols survive `ipsw dyld macho -x` extraction) and checks
each against the instruction that uses it, so a new build needs no hand-read offsets:

```sh
python3.14 -I patches/golden-gate-windowserver-filter/src/derive.py --build BUILD --dsc /path/dyld_shared_cache_x86_64
```

It prints the two lines to add to `src/shims/windowserver-filter/profiles.h`, or stops with `MISSING: <what>`.

| Value | Found as | 26A428 | 26B131 |
|---|---|---|---|
| API table | `_quartzcore_vtable`; entry count from `WSInitialize`'s `cmpq $0x70` fill loop | `0x398e4a40`, 14 | `0x3ddcb470`, 14 |
| Display callbacks | `metal_core_animation_display_vtable`, passed in `%rdx` to the render call in `__MetalCompositeLayer_block_invoke` | `0x398d85b0` | `0x3ddbb848` |
| Software caller | return address of `layer_tile_traverse`'s only `CARenderUpdateAddedAllContexts` call | `0x361271` (+0x59) | `0x366e9b` (+0x59) |
| Inverse slot | index of `Display::actual_inverse_color` in `CA::WindowServer::Display`'s vtable; `prepare_one_filter` calls it | 124 (`*0x3e0`) | 126 (`*0x3f0`) |
| Update flags | `testb $0x1, OFF` before `finalize_backdrop_invalidations` in `CARenderUpdateClipBackdropInvalidations2`; `prepare_layers_roi` tests `$0x4, OFF` | `0x543` | `0x553` |
| Vibrant route | in `prepare_layer_image` after `cmpl $0x30b`: the `je` after `get_int_key($0x158)` (plain route, starts `movl $0x30c`) and the `je` after the context property `$0x1b` query (branch, generic target) | 0, 0, 0 (off: not derived) | `0xa2ce1`, `0xa22dd`, `0xa41fe` |
| Shadow-only test | layer, extension and shadow opacity from `render_shadow_path`'s first loads; contents from `Render::Layer::set_contents`; background alpha from `LayerNode::retain_surface` | 0 (off) | `0x18`, `0x88`, `0xf0`, `0x68`, `0x1c` |
| Render pass wait | `set_surface`: the field it divides the pass count by before calling `MetalContext::finish`; the only `movl $0x80, FIELD(%r15)` in QuartzCore | 0 (off) | `0x279064`, field `0xe90` |

From 26A428 to 26B131 (SkyLight 953.5.5 to 957.8.8, QuartzCore 1223.2.3 to 1223.10.17) the code of both paths
is unchanged in shape; in QuartzCore `actual_inverse_color` moved two vtable slots and the `CA::Render::Update`
flag word moved 0x10 bytes (0x540 to 0x550; bits 0 and 2 of its fourth byte keep their meaning).

### Installation

The WindowServer launcher's 48 bytes of load-command padding are already used by `dss_shim.dylib`, so
the recipe adds a dependency on `/usr/lib/windowserver_filter.dylib` to **that dylib**, re-signs it and installs the
filter library. Existing display-state interposition and launcher entitlements are preserved. The edit is declared in
`edits/dss-shim.json` (one required `LC_LOAD_DYLIB`, timestamp 2, versions 1.0.0, then an ad-hoc signature with the
shim's own identifier) and the installed library in `patch.json` `files`. `pipeline/materialize.py` makes both on the
build Mac, and the image build installs them from the overlays at the recipe's turn in set order, checked by sha256,
with the declared mode, owner and flags; the installer refuses the edit if the shim it finds differs from the one the
materialiser started from. `tests/test_edits.py` proves the engine writes the same bytes as `src/load_shim.py`, which
other tools still use. `src/install_dss.py` installs the display-state shim;
`golden-gate-userspace` uses it through input row `display_install_helper`. Run this patch after `golden-gate-userspace`.

## Build

`src/build windowserver-filter --artifact PARENT` builds the shim into a new artifact folder
(`windowserver-filter-DATE-HASH12/`, with the x86_64 ad-hoc-signed dylib and the driver's `build.json`); point
input row `windowserver_filter_shim` at the dylib. One library serves every build in `src/shims/windowserver-filter/profiles.h`. The
[display-fixes](../../tools/display-fixes/README.md) tool builds this library together with the display-state shim
and can prepare and install both outside the image pipeline.

```sh
python3.14 -I src/build windowserver-filter --artifact /path/to/artifacts
```

Needs Xcode clang/SDK and codesign. Compiler or linker changes can change the output bytes.

## Verify

```sh
python3.14 -I -m unittest discover -s patches/golden-gate-windowserver-filter/tests
# WINDOWSERVER_FILTER_DSS_SHIM=PATH (26B131 dss_shim.dylib): the edit spec also runs on the real shim
```

The native x86_64 harness reproduces the out-of-bounds read without the adapter at slots 124 and 126, then checks
the false answer, all fourteen callbacks, context writes, restoration, reentry and passthrough with it. The
backdrop test covers every flag value at both flag offsets with matching and unmatched callers. Gate tests cover
the profile table (26A428 keeps its validated values), architecture mismatch and a non-WindowServer process. The
vibrant test accepts only Apple's 18 bytes at the site, refuses any changed byte, checks which layers count as
shadow-only, and runs the stub to each of its three exits. With
`WINDOWSERVER_FILTER_DSC="26A428=/path/cache 26B131=/path/cache"` (needs `ipsw`) the profile test re-derives
every listed build from its own shared cache and requires the lines in `src/shims/windowserver-filter/profiles.h`.

On a built image, `otool -L /usr/lib/dss_shim.dylib` lists `/usr/lib/windowserver_filter.dylib` and
`codesign --verify --strict` succeeds for both dylibs. On the running system, the unified log contains
`windowserver-filter: adapters enabled for SkyLight BUILD, QuartzCore BUILD` and
`windowserver-filter: first legacy render completed with inversion adapter`, and WindowServer keeps its PID through
Setup and login with no new crash report at `prepare_one_filter` or `prepare_layers_roi`.

## Validation
Render pass wait, laptop 2026-12-07 (26B131, library 7c43ca4e and metal-framebuffer 3feb88cf in the system snapshot, one
boot): WindowServer logs `render pass wait dropped`. With Weather's animated page open an update takes 24 ms (46 ms
before, 12 to 15 of them in `waitUntilCompleted`; 34 ms with only the wait off) and there are 30 a second (20 before).
Control Center, Activity Monitor, Finder, a menu, Spotlight and Weather draw; WindowServer kept its PID for an hour, no
crash report. Weather's own sky layers went from about 19 to 15 frames a second in that setup; the cause is open.

Shadow-only route, M4 host 2026-12-07 (26B131 x86_64 QuartzCore, device answering no memoryless render targets, which
reproduces the HD 4000's glow numbers exactly; offscreen `CARenderer`, the library's source with only the process check
stubbed): AppKit's own five-segment toolbar control draws all its labels (blank with the first version), the Control
Center glow measures +3.13 (stock +3.13, unadapted +30.97), and text, fills and borders match stock QuartzCore in
nine direct, isolated, masked and translucent group structures.

Shadow-only route, laptop 2026-12-07 (26B131, library 473df04d in the system snapshot, one boot): WindowServer logs
`vibrant backdrop route adapted for shadow-only layers`. Activity Monitor's and Calendar's toolbars draw every segment
label; with the first version, minutes earlier on the same image, only the selected one. Finder, System Settings, Font
Book, Weather, Spotlight and menus draw. Control Center's Sound and Display sliders held under the pointer show only the
knob's glass lens: the module's mean brightness changes by -1.1 (the halo was about +23).

First vibrant route (every layer), laptop 2026-12-05 (26B131, library a30f8e06 written into the system snapshot, one boot): WindowServer logs
`vibrant backdrop route adapted for QuartzCore 26B131` and keeps its PID through login. A native SwiftUI Liquid Glass
window with Control Center's press glow measures +1.9 (press) and +2.2 (drag) over the module; before the fix +38.4
and +1.6, on the M4 host +2.0 and +2.3. Control Center's Sound and Display sliders held under the pointer show only
the knob's own press response (no halo) and settle within 0.25 s. The Siri bubble, menus, Spotlight and the Control
Center panel draw. An offscreen CARenderer on the HD 4000 gives +3.1 (was +31), pixel-identical to the plain filter.
Laptop 2026-11-11, image 4d1c48c (26B131): desktop, menus, Dock, Liquid Glass, login window and the Spotlight panel draw correctly.
Earlier: Host tests pass, and in QEMU WindowServer stays on its first launch with the backdrop adapter
installed (26A428, r4). r5: the 26A428 profile reproduces r4's values exactly; the 26B131 profile is derived and
checked statically only: no 26B131 image has run it (OPEN). Correct rendering on the HD 4000, the Siri bubble and display inversion under accessibility settings
are not yet proven; restart rendering artifacts after a WindowServer crash are outside this patch.

## Revisions
- r12 2026-12-05 Vibrant route adapter: a backdrop-aware `vibrantColorMatrix` takes the plain in-place route
  when the context cannot capture in-place backdrops (Control Center slider halo). Profiles gain three derived
  offsets (26B131; 26A428 off). The inversion and backdrop adapters are unchanged.
- r11 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r10 2026-11-17 Status product (was experiment): it ships in the release profiles. Declaration only; `validated` stays false until a boot proves the re-cut. Nothing it installs changes.
- r9 2026-11-17 Declares its scope (`requires`, docs/requires.md): profiles for 26A428 and 26B131 in src/profiles.h. `proven_on` records the laptop boot of 2026-11-11. Nothing it installs changes.
- r8 2026-11-16 Declares its pack (base): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r7 2026-11-12 Declare install attributes in patch.json `files` (root:wheel 0755 and `restricted` on both libraries), as the hook sets them, so overlays carry them; the hook is unchanged. Keeps r5's validation: what it installs is unchanged (validated_digest).
- r6 2026-11-12 Declare the display-state shim's load command and the installed library in edits/dss-shim.json and patch.json files; the hook is unchanged. Keeps r5's validation: what it installs is unchanged (validated_digest).
- r5 2026-11-11 Per-UUID profiles (`src/profiles.h`) derived by symbol (`src/derive.py`) replace the pinned 26A428
  offsets; adds 26B131. r4 was silently inert there (UUID gate), and its slot 124 and flag byte 0x543 would be wrong:
  26B131 QuartzCore calls `actual_inverse_color` at slot 126 and keeps the flags at 0x553. A missing image or
  unlisted UUID is now logged.
- r4 2026-11-10 Initial public release.
