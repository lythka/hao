# census27

Pushes every function of every metallib of a Golden Gate System through the metal27 route on the host: 27's own
Metal (the adapter bundle's Metal27 and shim) makes each pipeline, and its compiles go through the compiler
stand-in, OCLP's 31001 downgrade and OCLP's 3802 with the Intel plugin, as on the HD 4000. The host replay fakes the
HD 4000's IOAccelerator, so nothing is drawn: a function passes when its pipeline is made. Results are recorded per
library and per failure class; the baselines here are the recorded results.

```sh
python3.14 -I census27.py run SYSTEM NEW_OUT --hostrt HOSTRT --bundle BUNDLE --driver DRIVER --partners PARTNERS [-j N] \
    [--only REGEX] [--overlay REPAIRED_SYSTEM_ROOTED_DIR] [--split 1500 --start K]
python3.14 -I census27.py summary NEW_OUT [--baseline baseline-BUILD.json] [--system SYSTEM]
python3.14 -I census27.py compare baseline-BUILD.json NEW.json      # exit 1 on a function that newly fails
python3.14 -I -B -m unittest discover -s tests                      # parser, classifier, baselines (no Apple files)
```

- `SYSTEM`: a Golden Gate System root (read only), or a folder holding its `*.metallib` files at their System paths
  and `System/Library/CoreServices/SystemVersion.plist`.
- `HOSTRT`: [metal/adapter](../../adapter/README.md) `make.py host-runtime`, with the Intel shader runtime the pack
  installs (`runtime.igil64.split` with the 1,218 helpers and the repaired `iCBE.dylib`: [metallib](../metallib/README.md)
  `runtime-build`, the pack's input `quad`; the stand-in reads the runtime's block names through the replay's `/System`
  redirection, as on the target),
  and `dl/libhaoMetalCompilerCompat.dylib` (the stand-in binds it into 3802 as on the image). The compilers' own
  files at `/System` paths (3802's precompiled headers, `libGPUCompilerImplLazy.dylib`) come from the runtime's `root/`
  through the replay interposer.
- `--overlay`: a [metallib](../metallib/README.md) output; its copy of a library is used, so the census sees the pack's
  repaired libraries. `--split`: a library with more functions is cut into parts run as separate lines (GESS's
  `mlx.metallib` has 12,812 kernels).
- `BUNDLE`: `make.py bundle`'s `metal27-adapter-test` (Metal27, shim, stand-ins, q2log), made from the same build's
  x86_64 cache as `SYSTEM`.
- `DRIVER`: [driver.m](driver.m), x86_64: `xcrun clang -arch x86_64 -mmacosx-version-min=27.0 -O1 -fobjc-arc
  -framework Foundation -framework Metal driver.m -o DRIVER`, ad hoc signed. `PARTNERS`: [partners.metal](partners.metal)
  built with `xcrun metal` and `metallib`.

Each shard is one sandboxed process (writes only into its folder) in the host replay's environment; a process that
crashes, times out (180 s per function) or stops writing is started again after the function it was on. Per library:
`newLibraryWithURL:`; a library with no function is tried as a binary archive (`newBinaryArchiveWithDescriptor:`, then
a compute pipeline with it attached). Per function, constants all 0 (all 1 when Metal refuses that specialization; a
`[census] RETRY` line names the refusal): kernels get a compute pipeline; vertex functions a
render pipeline with a fragment stage that reads nothing (rasterization off for a `void` one); fragment functions a
render pipeline with a position-only vertex stage, then, when Metal's link step names an input it lacks, the
library's vertex functions that share most identifiers with it (one whose own compile fails is passed over: the
fragment already compiled with the position-only stage). Functions with no stage (MTLB type 3, linked by other
libraries) are not asked for: `newFunctionWithName:` asserts on them on every device, the host's M4 Max included.

| Class | Meaning |
|---|---|
| `ok` | the pipeline was made |
| `ok-fragment-unlinked` | 3802 compiled the fragment (Metal compiles it first); no vertex stage of its library linked with it on the host |
| `not-a-pipeline-stage` | no stage (MTLB type 3), or a visible/stitchable function: used through function stitching or linking, not as a pipeline |
| `visible-function` | calls a visible function (function pointers): the stand-in refuses them, the device answers `supportsFunctionPointers` NO |
| `crash-SITE` | the compile ended the process; SITE from the backtrace and the compiler's own message (q2log): `igil-unsupported-function` (IGIL has no definition for a call: detail names it), `igil-max-workgroup-size`, `llvm-fatal`, `intel-plugin`, `31001-read`, `metal-validation`, `other` |
| `compile-*` | a failed compile with Metal's error (`compile-intrinsic` names the intrinsic: also the stand-in's answer for a call the runtime has no block for) |
| `refused-*` | the stand-in's own failed compile before 3802: `unreadable-module` (a type 31001 passes through that 32023 and 3802 cannot read: bfloat), `multisample-array`, `matrix-elements` (a simdgroup_matrix used through `thread_elements()`), `ray-tracing`, `imageblock` (imageblock data in a fragment function), `argument-buffer-texture-write` (a kernel writes a texture it reads from an argument buffer), `generic-pointer` (the generic address space from device, constant or threadgroup memory), `endless-loop` (a loop that never exits with a branch inside it) |
| `specialize`, `timeout`, `killed` | as named |
| `census-no-partner`, `census-vertex-descriptor`, `host-rosetta` | not decided on the host: no linkable vertex stage before the fragment compiled, a stage-in type without a vertex format, Rosetta stopping the x86_64 compiler |

A library's verdict: `passes`, `passes-checked-part` (passes where checked; some functions undecided), `fails`,
`binary-archive` (native GPU slices only: loaded as an `MTLBinaryArchive` without a slice for this GPU, and a pipeline
compiles from AIR with it attached), `llvm-module-index` (CoreImage's indexed LLVM modules, no Metal function),
`no-functions`, `not-loaded`.

The detail of a crash or compile failure names an intrinsic family where the compiler's message does (IGIL's
`undefined reference to `air_...`'); the AIR lowerings in `metal/shaders` match failures by it.

## Results

Each build through its own Metal27 (the bundle cut from that build's x86_64 cache), the stand-in with its AIR
translation and check, the runtime with the 1,218 helpers, and the profile's 29 libraries as the pack installs them
(`--overlay` of `metallib` made from that build's System):

| | 27.2.1 (26B131) | 27.3 (26C62) |
|---|---|---|
| libraries (regular `*.metallib` files) | 405 | 408 |
| functions | 44,056 | 44,105 |
| pipeline made (`ok`) | 20,700 | 20,729 |
| fragment compiled, link unchecked | 264 | 264 |
| not a pipeline stage | 13,870 | 13,895 |
| undecided on the host (`host-rosetta`: AvatarKit's SceneKit profiles need 3802 files at `/System` paths) | 966 | 966 |
| failing | 8,256 | 8,251 |
| libraries: passes / passes where checked / fails | 164 / 8 / 67 | 163 / 8 / 67 |
| libraries: binary archives / stitchable-only / AGX driver resources | 14 / 9 / 143 | 16 / 11 / 143 |

26C62's libraries through 26B131's Metal27 with the same code give every function the same class as through 26C62's
own: what changed below is the AIR translation and the runtime, not 27's Metal. Failing functions by family (26C62;
26B131 within 5 of each), against the same census before the AIR translation and the 1,218 helpers (2026-12-15, both
builds through 26B131's Metal27):

| Family | before | after |
|---|---:|---:|
| IGIL has no definition for a call (`crash-igil-unsupported-function`, now `compile-intrinsic`) | 2,042 | 793 |
| module 3802 cannot read: bfloat (`crash-3802-read` "Invalid value", now `refused-unreadable-module`) | 2,269 | 2,269 |
| IGIL refuses `air.max_work_group_size` metadata (process ends) | 1,750 | 900 |
| `simdgroup_matrix` element by element (`refused-matrix-elements`) | 0 | 1,181 |
| Intel plugin crashes | 256 | 155 |
| visible functions | 398 | 398 |
| MPS texture argument location in a specialization | 285 | 285 |
| other compile failures (1,892 AGX archives' bitcode, links, validation) | 2,097 | 2,100 |
| other crashes and timeouts | 190 | 170 |

Of the 2,042 functions that called what IGIL had no definition for, 1,015 now make their pipeline
(`get_simdgroup_size` 283, `simd_max`/`min`/`product` 422, prefix scans 145, `quad_sum` 120, float
`atomic_global_add` 12, ...); the 330 MLX kernels calling `simdgroup_matrix_8x8_multiply_accumulate` are refused for
`thread_elements()`; 36 (CorePhotogrammetry's `radix_reorder_*`) now reach 3802 and end it in the Intel backend
("Cannot select: v4i16 = IGILISD::SELECT", from the inlined `simd_prefix_exclusive_sum` ushort4 helper, which compiles
in a kernel of its own); CoreComposite's 10 `simd_shuffle_rotate_down` functions get "Compilation failed"; 648 still
call what the runtime lacks (793 in all, with 137 former Intel plugin crashes and 8 others; by family:
`imageblock_data` 147, visible and intersection function tables 157, ray tracing
intersection and acceleration structures, `map_screen_to_physical_coordinates` 21, implicit imageblocks 21,
`unpack_unorm_rg11b10f` 12, `get_local_size` 9. The 137 found their missing call before 3802 now. 850 of the `air.max_work_group_size` functions are MLX kernels refused for
`thread_elements()` first. No function that made its pipeline before fails now (`compare`, both builds). Ten
libraries pass whole that failed: Espresso (1,988 pipelines), AppleMetalGLRenderer (274), FRC, AccelerateGPU,
VideoProcessing's three, AppleDepth, DeepVideoProcessingCore's frame-rate conversion, RealityCoreTextureImport.
Weather's `ForegroundEffectShaders` (5) and `WeatherMapsMetalLib` (11; 13 on 26C62), SkyLight (33), CoreDisplay,
Vision, PhotosUICore and MediaAnalysis compile whole; QuartzCore fails 48 of 240 (46 tile kernels calling
`imageblock_data`). Repaired, the profile's 29 libraries make 5,912 pipelines and fail 712 functions (26B131).

Since the baselines (26B131, the same libraries and overlay): AvatarKit's two libraries make 1,098 of 1,098 pipelines
(the runtime's `root/` serves 3802's `/System` files; 965 were undecided). The 285 specialization failures are
argument locations computed from function constants (MPS places a texture at index `MPSMaxBatchSize`; with every
constant 0 two arguments share index 0): of the 282 a native run reached, 27's own compiler (host M4 Max) refuses 280
with the same text, and the other 2 are the MPSNDArray ones below. With every constant 1 the route makes 270 of the 285 pipelines; 11 are still refused by both compilers
(VideoToolbox, PencilKit: constants that need other values), 2 by 31001 alone (MPSNDArray's
`NDArrayQuantizedMatmul{,_int8Affine}`: it cannot evaluate their two constructors; both call a visible function, which
this device refuses anyway), and 2 end in the Intel plugin. No other function of the nine libraries changes class.

Process-ending compiles, 26B131, all 405 libraries, the merged stand-in against the one with the translations and
refusals of [metal/adapter's AIR pass](../../adapter/README.md) (both with this driver; `compare` lists 3 new
failures, CoreRE's `fsBreakthroughMeshStoreBreakers`, which reads imageblock data and is refused):

| | before | after |
|---|---:|---:|
| pipeline made (`ok`) | 23,647 | 23,680 |
| failing | 5,247 | 5,214 |
| compiles that ended the compiler process (`crash-*` but `crash-metal-validation`) | 304 | 42 |
| `crash-metal-validation` (vertex descriptors the census invents) | 28 | 28 |
| libraries: passes / passes where checked / fails | 164 / 9 / 66 | 165 / 9 / 65 |

Where the 262 went: CorePhotogrammetry's 36 `radix_reorder_*` make their pipelines (narrow dynamic inserts; the
library passes); `refused-ray-tracing` 140 (GPUToolsReplay 116, VFX 18, Eryx 3, GESS and CorePhotogrammetry `rtak`,
CoreUSDEdit 1; 406 more that were refused after the downgrade for a missing `air.intersect*` block are now refused
before it); `refused-endless-loop` 43 (MTLBVHBuilder 33, MPSRayIntersector 9, MPSNeuralNetwork 1);
`refused-imageblock` 36 (Vista 16, CoreRE 8, CoreComposite 5, VectorKit 5, CoreRE3DGSFoundation 2);
`refused-argument-buffer-texture-write` 4 (MXI); `refused-multisample-array` 1 (a specialization); MetalTools' 2 `mtl.force_not_checked.load` calls are
`compile-intrinsic`. The 42 left: vertex and fragment functions the Intel plugin ends the process on in
IGILair_ldst_handling or IGILInstructionCleanup (VFX 8, MetalTools' ICB encoders 8, CoreRE 6, VectorKit 6, Vista 1,
CommunicationsUI 1; most use a buffer, texture or sampler they read from an argument buffer, but the same form
compiles in other functions, so the module does not tell them apart),
CoreOCModules 5 (IGILUniformAnalysis on a call), SceneKit 2 ("Broken function found"), MagnifierSupport 2 (a 64-bit
shift by a variable amount in a fragment function, "Cannot select: shl_parts"), PortraitFilters 2,
CoreRE3DGSFoundation 1. CoreComposite's 11 `simd_shuffle_rotate_down` kernels fail cleanly ("Compilation failed")
for the textures they read from an argument buffer, as under OCLP's own MetalOld; the shuffle compiles.

## Baselines

[baseline-26B131.json](baseline-26B131.json) (27.2.1) and [baseline-26C62.json](baseline-26C62.json) (27.3): totals by
class, intrinsic family and language version, and per library its container, verdict, counts and failing functions,
each build through its own Metal27 as above. The profile's libraries are counted as the pack installs them (repaired,
`repaired: true`). Failing functions are grouped by class and detail. What failed where is the input for repairs
(`metal/shaders/metallib/profiles/`) and for the AIR lowerings; `compare` between the two builds lists one new failure
on 27.3 (CoreRE `fsClearDepthWithBlur`, a visible function).

Limits: compile only (no pixels); constants all 0 (or all 1); vertex descriptors invented from the stage-in types; fragments
paired with vertex stages by name and shared identifiers; the host's x86_64 compilers run under Rosetta.
