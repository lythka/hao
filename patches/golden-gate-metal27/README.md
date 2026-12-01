# golden-gate-metal27

The Metal of every HD 4000 image (pack `metal-3802`, status product, in every set of an HD 4000 profile; owner
2026-11-30: one Metal path): every process, WindowServer included, uses macOS 27.2.1's own x86_64 Metal (383.1) on
the Intel HD 4000 instead of OCLP's wrapper over MetalOld (13.2.1, 306). The pieces are
[src/metal/adapter](../../src/metal/adapter/README.md)'s, which ran compute, render and reflection on the HD 4000 in one
test process (r4). Every fix that hooked OCLP's wrapper or its `MTLCompilerService` now attaches to these pieces, once:

| Fix | Attaches through |
|---|---|
| [metal-compiler-compat](../metal-compiler-compat/README.md)'s AIR repairs (runtime-generated shaders: MPSGraph, Espresso, Live Text) | the stand-in binds 3802's `dlsym` import to the library's `compat_dlsym` before 3802 resolves its plugin entry (`standin.c` `attach_compat`; `HAO_METAL_COMPAT=0` turns it off) |
| [golden-gate-live-text-shared](../golden-gate-live-text-shared/README.md)'s runtime | the shim's `LC_LOAD_WEAK_DYLIB /usr/lib/hao-live-text/LiveText.dylib` (in each Metal client's initial closure, so its interposers apply) |
| hello's repaired shader | [golden-gate-metal-libraries](../golden-gate-metal-libraries/README.md) (moved from golden-gate-hello) |
| metalold-selectors, metal-framebuffer, metal-argbuf, hd4000-planes | unchanged: weak dylibs of the HD 4000 driver, which the stand-in's 3802 path loads |

Retired with the wrapper: [golden-gate-hello](../golden-gate-hello/README.md) (27's Metal does not skip hello;
`libhelloblur` is loaded by nothing), compat's edited service, live-text-shared's `libhelloblur` edit, and
[golden-gate-shader-caches](../golden-gate-shader-caches/README.md) (MetalOld's records; 27's Metal keys its own).
Moraea's per-app swizzles in the wrapper (`_coreimageSetup`, `_webglSetup`, `_glassSetup`, ...) are dropped: 27's
Metal has the methods they replaced, the 22 `addImp` selectors natively.

## What it installs

| File on System | What | Replaces |
|---|---|---|
| `System/Library/Frameworks/Metal.framework/Versions/A/Metal` | Metal27: 27.2.1's Metal cut from the 26B131 x86_64 cache (pinned `dbb5e8e8…`), plus `LC_REEXPORT_DYLIB /usr/lib/libHaoMetalShim.dylib`, ad hoc signed (the adapter test bundle's file names `@loader_path` instead, `e0d38ca0…`) | OCLP's wrapper, with [golden-gate-hello](../golden-gate-hello/README.md)'s edits |
| `…/Metal.framework/Versions/A/libHaoMetalShim.dylib` | the shim, installed build: the ivar offsets OCLP's driver and 31001 bind, the three descriptor structs in MetalOld's layout for the driver, the in-process compiler switch (off: only with `HAO_METAL27_INTERNAL=1`), the weak load of the Live Text runtime | new |
| `System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/MTLCompiler`, `…/32024/MTLCompiler` | the stand-in, installed build, loaded by 27's `MTLCompilerService` (below): 27's compiles routed to OCLP's 31001 (AIR downgrade, frontend) and 3802 + the Intel plugin with compat's repairs bound in, 3802's reflection in 27's layout | new (cache images only) |
| `…/Metal.framework/Versions/A/XPCServices/MTLCompilerService.xpc/Contents/` `MacOS/MTLCompilerService`, `Info.plist`, `version.plist`, `_CodeSignature/CodeResources` | Golden Gate's own service (383.1, with its x86_64 slice), as it ships: origin `{"kind": "apple", "system": true, "sha256"}`, read from the build's Golden Gate system and pinned | OCLP's 12.5 service (263.8), which knows only 3802 and 31001 |

The first four come from row `metal27_installed`, a `src/metal/adapter/make.py installed` result whose `build.json`
names every file's hash, the commit and the inputs. All are root:wheel 0755 `restricted`, as Apple's. A release
publishes the shim and the stand-ins (and the cut's check record); Metal27 is Apple's, so the user's Mac makes it from
its own 26B131 download with `src/metal/adapter/on-mac` (Python and codesign; `pipeline/make-on-mac`).

**How a cache image gets replaced.** Metal and both MTLCompiler paths are images of the x86_64 dyld cache.
dyld loads the file at such a path instead of the cache's copy because it counts as an internal install
([golden-gate-dyld-internal](../golden-gate-dyld-internal/README.md); before hao-opencore r52 the `ic_csr_internal=1`
boot argument did this for every process); OCLP's wrapper is loaded the same way today. Metal27 exports what the cache's Metal exports (it is that image), so every cache image
bound to Metal binds to it; nothing in the cache links MTLCompiler 32023/32024 (27's Metal `dlopen`s them).

**The compiler, for every process: out of process, as Apple ships it.** 27's Metal sends every compile over XPC
to `MTLCompilerService` (a dictionary with `requestType`, the request bytes as `data`, `llvmVersion`, `pluginPath`,
`targetData`, sandbox extensions for its cache folders). 27.2.1's own service (x86_64 slice, platform binary) picks
its compiler by that LLVM version (32023 → `MTLCompiler.framework/Versions/32023/MTLCompiler`, 32024 → `32024`,
anything else aborts), `dlopen`s it, and calls `MTLCodeGenServiceCreate`, `SetPluginPath` and `BuildRequest` with
the bytes it received: the stand-in, which then loads OCLP's 31001, 3802, the Intel plugin and libIGIL-Metal in the
service's process, not in the app (in process, WindowServer's compile thread held Metal's
`com.apple.MTLCompilerConnectionQueue` for an 81 s QuartzCore shader while its main thread waited on it, and watchdogd
killed it, 2026-12-01). Without a hang timer (`MTL_HANG_TIMER_LENGTH_IN_SECONDS` is read only on internal builds; os_variant
stays non-internal, [golden-gate-dyld-internal](../golden-gate-dyld-internal/README.md)) a long compile is not
killed. The service applies `/System/Library/Sandbox/Profiles/com.apple.MTLCompilerService.sb`; on the image that is
OCLP's (`(allow default)`, the profile MetalOld's service ran under), so OCLP's 2022 compilers load and run as they
did. OCLP's 12.5 service could not serve 27's Metal (`xpc-*` in the adapter's target run 2), which is why earlier
builds compiled in process; `HAO_METAL27_INTERNAL=1` in a process's environment still does that there.

Both installed builds are silent (`HAO_SHIM_LOG=1`, `HAO_STANDIN_LOG=1` print to stderr). A shim refusal (another
Metal, MetalOld loaded, the flip's instruction pattern not where it should be) goes to the unified log, subsystem
`org.hao.metal27`, and leaves the process alone instead of ending it.

## What stays from OCLP's stack

| Piece | Under 27's Metal |
|---|---|
| OCLP 3802 MTLCompiler + `AppleIntelHD4000GraphicsMTLDriver` and its plugin chain | used as they are; the stand-in calls 3802 in process |
| OCLP 31001 MTLCompiler and GPUCompiler (AIR downgrade, frontend) | used as they are (helper preloaded by absolute path) |
| the driver's weak dylibs (metalold-selectors, metal-framebuffer, metal-argbuf, hd4000-planes) | unchanged; selectors and framebuffer loaded with the driver in the adapter's r4 test, render passed through the framebuffer hook |
| golden-gate-metal-libraries' metallibs, `runtime.igil64.split`, `iCBE.dylib` | unchanged: the same 31001 → 3802 path compiles them |
| `MetalOld.dylib` | stays on disk from the OCLP overlay; nothing loads it (no longer a fold provider) |
| OCLP's `MTLCompilerService` | replaced by Golden Gate's own (above); OCLP's sandbox profile stays |

## Trying it on a running image (`hao patch`)

The A/B on the laptop needs the cache to let dyld load these files from disk. On an image whose cache was folded
(golden-gate-shared-cache-install: every v0.0.1 image) Metal's cached loader is marked not overridable (the fold
cleared the bit because the on-disk wrapper was the cache's image), so a live `hao patch` of these files does not
change the Metal processes load; build the image instead. On an image with Apple's stock cache, materialise the four
files and apply them live:

```sh
python3.14 -I pipeline/materialize.py pipeline/sets/dev-beta-v0.0.1.txt pipeline/targets/mbp92.json 25G342 \
    --out OUT --packs auto --golden 26B131 --only System/Library/Frameworks/Metal.framework/Versions/A/Metal \
    --only usr/lib/libHaoMetalShim.dylib --only System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/MTLCompiler \
    --only System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32024/MTLCompiler
hao patch --probe                                         # csr must include 0x10 (e.g. 0x813) and 0x802
hao patch OUT/metal-3802 --live --dry-run                 # 4 to write, nothing listed as "later"
hao patch OUT/metal-3802 --live --i-have-a-backup && reboot
hao patch --revert --live --i-have-a-backup && reboot     # back to the snapshot from before
```

After the reboot: `vmmap $(pgrep -n WindowServer) | grep -E 'Metal.framework/Versions/A/Metal|libHaoMetalShim'`
names the on-disk files; `log show --last boot --predicate 'subsystem == "org.hao.metal27"'` has no refusal and no
`compat not attached`; no new WindowServer or MTLCompiler crash report; Finder, Dock, Control Center, Safari, Maps (3D)
and Photos draw.

## Verify

```sh
python3.14 -I -B -m unittest discover -s patches/golden-gate-metal27/tests
GOLDEN_GATE_METAL27_ARTIFACT=ROW_FOLDER python3.14 -I -B -m unittest discover -s patches/golden-gate-metal27/tests
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests     # METAL_ADAPTER_INSTALLED=ROW_FOLDER adds the payload
```

The declaration (four whole files from the row, root:wheel 0755 `restricted`, no target step), the opt-in pack and
that no default set selects it; with the row, `build.json` against its files and the bundle's Metal; with OCLP's
wrapper, that it is the file golden-gate-hello's spec edits.

## Validation

NEEDS VALIDATION: never booted as the system's Metal; the A/B against the OCLP-wrapper image is pending on the laptop. The pieces passed on the HD 4000 in one test process
(src/metal/adapter r4); the installed builds passed the host replay (same requests as r4, silent).

## Revisions
- r9 2026-11-30 Row metal27-installed-20261130-79c6ecb5d700: the published `work/Metal27.check.json` counts check.py's decoding artifacts instead of listing their disassembly (Apple's code); the installed files are unchanged.
- r8 2026-11-30 The one Metal path: pack metal-3802 (detected), status product, in every HD 4000 set after golden-gate-live-text-shared. The shim is `/usr/lib/libHaoMetalShim.dylib` (absolute, for the shared-cache fold) and weakly loads the Live Text runtime; the stand-ins bind compat's repairs into 3802; precondition: compat's library. Row metal27-installed-20261130-3a3ceebc38a5 (Metal27 now re-exports the shim by that path). Pack metal27-trial, set dev-metal27 and its assembly are gone.
- r7 2026-11-27 The hook, `src/install.py` and `src/bases.json` are gone; the four files install from the overlays (the materialiser makes `build.json`'s hashes). The installer's refusals go with it: the overlay installer checks each file's sha256, and the OCLP 3802/31001 stack it required comes with the gpu this recipe requires (intel-ivb).
- r6 2026-11-17 `requires`: os 26B131, donor 25G342, gpu intel-ivb (the HD 4000), cpu and firmware any; replaces `applies`.
- r5 2026-11-16 Declares its pack (metal27-trial): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r4 2026-11-15 README: how to try it on a running image, at the level of commands; no file change.
- r3 2026-11-13 Input rows record their content sha256 (folder rows sealed with `lock.py seal`); the same artifacts at the same paths, so what this recipe installs is unchanged.
- r2 2026-11-13 README: dyld loads cache roots because golden-gate-dyld-internal makes it an internal install (no ic_csr_internal boot argument since hao-opencore r52). No file change.
- r1 2026-11-13 New dev-only trial: 27.2.1's own Metal for every process (Metal27, the installed shim and stand-in from src/metal/adapter d399c6f3), pack metal27-trial, set dev-metal27.
