# golden-gate-metal-libraries

Installs Golden Gate's own MPSImage, MPSNeuralNetwork, RenderBox, MetalFX, CoreRE,
Tungsten, VectorKit (with its AlloyCommon library), VFX and SceneKit (macOS and iOSSupport) shader libraries, repaired for the HD 4000 compiler, plus an extended Intel
shader runtime. Every exported Apple function is preserved. This is a partial
compatibility repair, not full Metal 4.1 support.

## Why

macOS 27 ships shader libraries compiled for a newer AIR than OCLP's legacy Intel
Metal stack understands, and its frameworks expect those exact libraries:

- **Synchronization ABI.** 27.0 AIR adds explicit order and scope operands to
  barriers and an extra memory-fence operand to atomics. The legacy runtime declares
  the old signatures; linking produces bitcast calls that crash IGIL's uniform
  analysis. The repair restores the old signatures for sequentially consistent
  barriers and relaxed atomics (including compare-exchange), keeping both memory
  orders, values, scope and volatility.
- **Library/framework pairing.** OCLP keeps Tahoe's RenderBox and Tungsten
  libraries, but the 27.0 frameworks use different layouts. RenderBox 27.0 has 109
  exports (Tahoe's has 82) and moves `_shader_state` bits; Tungsten 27.0 inserts
  `color_conversion_available` at function-constant index 3, shifting the later
  constants. With the Tahoe libraries, pipelines compile but draw wrong results
  (for example NaN color in Photos thumbnails). OCLP's 26.0 VectorKit library lacks
  functions 27.2's VectorKit asks for (`Icon::shadow_vertex`, so Maps logs "ShadowShader
  has nil functions" and draws icons without drop shadows; `Flyover::*`;
  `Textured::texture_blend*`), and its VFX library is the 26.0 one. This patch installs
  the libraries of the build being made (26A428 or 26B131).
- **Visible-function references.** The 31001 downgrader resolves
  `air.visible_function_references` before removing RenderBox's unused
  custom-blend path, so ordinary pipelines fail with `unresolved visible function
  reference: custom_blend`. The repair drops the eager registration and inlines the
  internal call paths; real custom blending still links the supplied helper.
- **Missing runtime helpers.** MPS and MetalFX kernels call SIMD and quad helpers
  (quad shuffle-down, quad XOR and broadcast overloads, collective reductions,
  vector sums and extrema, 64-bit ballot) that the legacy runtime lacks. The
  `metal_quad_runtime_golden_gate` input adds them to OCLP's split runtime using the
  existing Intel lane-ID and shuffle intrinsics, keeping every original helper block,
  and repairs the compiler's split-SIMD16 active-mask emission in `iCBE.dylib`.
- **Unsupported instructions.** Winograd convolutions use Apple GPU matrix
  instructions, and several MetalFX and Winograd kernels pass dynamic offsets to a
  texture pass that requires constants. Matrix operations become ordered float/half
  FMAs over the existing shared tiles; bounded dynamic offsets become selections
  among constant-offset samples, keeping the requested pixel and residency status.
- **Tile memory.** Eight VectorKit fragment functions take an imageblock when their
  `useFV2BlendLayer` constant is true. The HD 4000 has none, and the compiler service
  crashes on the argument. 27.2.1's VectorKit never sets that constant for a route's
  draw-in animation, so Maps passed stack contents: no route line, and the main thread
  waited 10 s for each restart of the service. The repaired functions read it as false.

Recipes, source and limits are in [src/cache/metallib/README.md](../../src/cache/metallib/README.md).

## Inputs

- `metallib_repairs_golden_gate`: a System-rooted tree of repaired `*.metallib`
  files, made from the build's own System by `src/cache/metallib/metallib` with
  `profiles/metallib-repairs-golden-gate.txt`. Its `SOURCES` lists the sha256 of each
  System library a repair was made from, `build.json` the build (`system_build`).
  The recipe's `requires` names the OS builds it is for; when the library a file replaces is not the one the
  materialiser saw, the overlay installer records a warning (it replaces whole files, it does not refuse them).
- `metal_quad_runtime_golden_gate`: the extended `runtime.igil64.split` and
  `iCBE.dylib`, made by `src/cache/metallib/metallib runtime-build`.

`patch.json` `files` declares every installed file as a whole file from its row (no in-place edit, so no
`metallib.rewrite` entry): the libraries from `metallib_repairs_golden_gate`, and `runtime.igil64.split` and
`iCBE.dylib` from `metal_quad_runtime_golden_gate`. `pipeline/materialize.py` puts them in the overlays on the build
Mac, and the image build installs them from the overlays at the recipe's turn in set order (after
`golden-gate-userspace`), checked by sha256, with the declared mode, owner and flags. `tests/test_edits.py` checks the
list, `compiler_mask.py`'s path among the runtime files, and the real artifacts.

Shader-pack records keyed to the old libraries must be re-keyed from captured requests before an image uses this
patch.

### Deliberate supersede of OCLP's Metal libraries

OCLP's hardware overlay (a base layer) writes Tahoe's RenderBox, Tungsten, VectorKit
(`default.metallib`, `metal_libraries/AlloyCommonLibrary.metallib`) and VFX libraries
(patch sets "Metal 3802 .metallibs Tahoe" and "Tahoe Graphics" in
`src/host-tools/oclp-hardware/profiles/mbp92.json`); this recipe then replaces those its
artifact holds with the OS build's own libraries, repaired (26B131: all five). The
overlay is not trimmed: its installer is the frozen copy inside the `oclp_hardware`
artifact and has no per-destination skip, and its profile is generated from OCLP and
not edited by hand. The extra writes are cheap,
and the overlay's record (`OpenCore-Legacy-Patcher.plist`) still lists them.

## Limitations

Texture atomics, imageblocks (other than the constants above), texture block reads, rasterization-rate mapping and
CoreRE indirect calls are not implemented. 27.2 VectorKit's nine new `Flyover::*`
functions (tile and bindless paths) and `DaVinci::resetLM` still crash the 3802
compiler, as do VFX's ray-tracing, layered and simdgroup kernels and `vfx_ssao_trace`
(derivatives in a kernel). Constant-offset sample lowering costs
extra samples per call. Floating-point reduction order is preserved, but general
floating association and GPU performance are not measured.

## Verify

- `python3.14 -I pipeline/patches.py check`, the `src/cache/metallib` host tests and
  `python3.14 -I -m unittest discover -s patches/golden-gate-metal-libraries/tests`
  (`METALLIB_REPAIRS_ROW`, `METALLIB_RUNTIME_ROW`, `METALLIB_ICBE_SOURCE` add the real-artifact checks).
- Compare the installed files with the input artifacts' `SHA256SUMS`, and the export
  lists with the original libraries.
- On an Apple GPU: `python3.14 -I src/cache/metallib/metallib winograd-check NEW_OUTPUT` and
  `quad-check NEW_OUTPUT` compare the generated replacements with the originals.
- On the target: open Photos, the Dock's Apps grid, the Setup Location and
  Analytics panes, and Maps (no "nil functions" from `VectorKit.GeoGL`, icon drop
  shadows, satellite/Flyover); check for correct pixels and no new MTLCompilerService crash
  reports.

## Validation

Laptop 2026-11-22, a MacBookPro9,2 (HD 4000) on the dev-beta image c3c0a5b with this revision's eleven LLVM-built metallibs swapped in (row metallib_repairs_golden_gate, byte-checked on the laptop) and the Metal caches cleared: Maps draws its vector tiles (VectorKit, AlloyCommon), Chess draws its lit, textured 3D board with reflections (SceneKit), Weather renders fully; no crash report and no Metal library error in the log.

Laptop 2026-12-07, a MacBookPro9,2 with VectorKit's library 5841ee94 swapped in (the only one of the eleven metallibs that changed) and Maps' Metal caches cleared: driving directions in Paris and San Francisco and walking directions in New York draw the route and its alternatives, with no MTLCompilerService crash report. With the library before it (ca8dbf24) the same requests drew no route, gave 13 reports and stalled Maps' main thread eight times for 10 s. On the host compiler the eight changed fragments give the same code with the constant on or off as the old library gives with it off.

## Revisions
- r26 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r25 2026-11-22 Validated r24 on hardware (Validation). Nothing it installs changes.
- r24 2026-11-22 Pin the portable LLVM 15.0.7 output for 26B131; the builder uses release tools without Xcode.
- r23 2026-11-17 `requires`: os 26A428/26B131, donor 25G332/25G342, gpu intel-ivb (the HD 4000), cpu and firmware any; replaces `applies`. status product: it ships in the release profiles (what it installs is unchanged; `validated` stays false until the re-cut's laptop boots prove it).
- r22 2026-11-16 Declares its pack (metal-3802): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r21 2026-11-14 Input rows `metallib_repairs_golden_gate` and `metal_quad_runtime_golden_gate` now hash their payload only (`# hash: without build.json ...` in the row: the build record's dates and paths and the quad runtime's build/ intermediates are left out, pipeline/lock.py without()), so a remake of the same payload on a user's Mac matches; their sha256 changed, the artifacts did not, so what this recipe installs is unchanged.
- r20 2026-11-13 Input rows record their content sha256 (folder rows sealed with `lock.py seal`); the same artifacts at the same paths, so what this recipe installs is unchanged.
- r19 2026-11-12 Declare the installed files in patch.json `files` (whole-file origins) and test them in tests/test_edits.py; the hook is unchanged.
- r18 2026-11-12 26B131 artifact from src/cache/metallib r56: cube and 1D sampler-form reads converted, which changes SceneKit (both), VFX and CoreRE; the other six libraries are byte-identical. SceneKit renders on the laptop (test scene with a cube-map environment, shadows, SSAO; the r55 library crashes it), and Weather renders with the new VFX and CoreRE libraries.
- r17 2026-11-12 26B131 artifact adds SceneKit (macOS and iOSSupport, src/cache/metallib r55); the other nine libraries are byte-identical.
- r16 2026-11-11 26B131 artifact adds VectorKit, AlloyCommon and VFX (src/cache/metallib r54), superseding OCLP's 26.0 copies; VFX `particle_fill_grid` atomic exchange repaired.
- r15 2026-11-11 README: runs in set order after golden-gate-userspace (which no longer replaces System); documents that replacing OCLP's RenderBox and Tungsten libraries is a deliberate supersede. Recipe unchanged.
- r14 2026-11-11 Installs a repaired library only over the System library it was made from (`SOURCES`), or over OCLP's copy on the build it was made from; 26B131 libraries.

- r13 2026-11-10 Initial public release.
