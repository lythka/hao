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
- `HOSTRT`: [metal/adapter](../../adapter/README.md) `make.py host-runtime`, with the image's Intel shader runtime
  (`runtime.igil64.split`, the repaired `iCBE.dylib`: row `metal_quad_runtime_golden_gate`),
  and `dl/libhaoMetalCompilerCompat.dylib` (the stand-in binds it into 3802 as on the image). The compilers' own
  files at `/System` paths (3802's precompiled headers, `libGPUCompilerImplLazy.dylib`) come from the runtime's `root/`
  through the replay interposer.
- `--overlay`: a [metallib](../metallib/README.md) output; its copy of a library is used, so the census sees the pack's
  repaired libraries. `--split`: a library with more functions is cut into parts run as separate lines (GESS's
  `mlx.metallib` has 12,812 kernels).
- `BUNDLE`: `make.py bundle`'s `metal27-adapter-test` (Metal27, shim, stand-ins, q2log).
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
library's vertex functions that share most identifiers with it. Functions with no stage (MTLB type 3, linked by other
libraries) are not asked for: `newFunctionWithName:` asserts on them on every device, the host's M4 Max included.

| Class | Meaning |
|---|---|
| `ok` | the pipeline was made |
| `ok-fragment-unlinked` | 3802 compiled the fragment (Metal compiles it first); no vertex stage of its library linked with it on the host |
| `not-a-pipeline-stage` | no stage (MTLB type 3), or a visible/stitchable function: used through function stitching or linking, not as a pipeline |
| `visible-function` | calls a visible function (function pointers): the stand-in refuses them, the device answers `supportsFunctionPointers` NO |
| `crash-SITE` | the compile ended the process; SITE from the backtrace and the compiler's own message (q2log): `igil-unsupported-function` (IGIL has no definition for a call: detail names it), `igil-max-workgroup-size`, `llvm-fatal`, `intel-plugin`, `31001-read`, `metal-validation`, `other` |
| `compile-*` | a failed compile with Metal's error (`compile-intrinsic` names the intrinsic) |
| `specialize`, `timeout`, `killed` | as named |
| `census-no-partner`, `census-vertex-descriptor`, `host-rosetta` | not decided on the host: no linkable vertex stage before the fragment compiled, a stage-in type without a vertex format, Rosetta stopping the x86_64 compiler |

A library's verdict: `passes`, `passes-checked-part` (passes where checked; some functions undecided), `fails`,
`binary-archive` (native GPU slices only: loaded as an `MTLBinaryArchive` without a slice for this GPU, and a pipeline
compiles from AIR with it attached), `llvm-module-index` (CoreImage's indexed LLVM modules, no Metal function),
`no-functions`, `not-loaded`.

The detail of a crash or compile failure names an intrinsic family where the compiler's message does (IGIL's
`undefined reference to `air_...`'); the AIR lowerings in `metal/shaders` match failures by it.

## Results

| | 27.2.1 (26B131) | 27.3 (26C62) |
|---|---|---|
| libraries (regular `*.metallib` files) | 405 | 408 |
| functions | 44,056 | 44,105 |
| pipeline made (`ok`) | 19,666 | 19,695 |
| fragment compiled, link unchecked | 262 | 262 |
| not a pipeline stage | 13,870 | 13,895 |
| undecided on the host (`host-rosetta`: AvatarKit's SceneKit profiles need 3802 files at `/System` paths) | 966 | 966 |
| failing | 9,292 | 9,287 |
| libraries: passes / passes where checked / fails | 154 / 8 / 77 | 153 / 8 / 77 |
| libraries: binary archives / stitchable-only / AGX driver resources | 14 / 9 / 143 | 16 / 11 / 143 |

Failing functions by class (26B131): IGIL has no definition for a call 2,042 (by family: `simdgroup_matrix_8x8`
330, `get_simdgroup_size` 297, `simd_max`/`min`/`product`/prefix scans 603, `imageblock_data` 140, `quad_sum` 120,
ray tracing and intersection 402, `atomic_global_add` (float) 12, ...); 3802 cannot read the downgraded module
("Invalid value", MLX bfloat16 kernels) 2,269; IGIL refuses `air.max_work_group_size` metadata 1,750; AGX archives'
bitcode (not reachable on this GPU) 1,892 of 2,095 `compile-other`; visible functions 403; MPS's texture argument
location in a specialization 285; Intel plugin crashes 258; others 190. Weather's `ForegroundEffectShaders` (5) and
`WeatherMapsMetalLib` (11; 13 on 26C62), SkyLight (33), CoreDisplay, Vision, PhotosUICore and MediaAnalysis compile
whole; QuartzCore fails 48 of 240 (46 tile kernels calling `imageblock_data`). Repaired, the profile's 29 libraries
(28 and hello) make 5,888 pipelines where Apple's make 5,757, and fail 738 functions where Apple's fail 872 (26B131).

Since the baselines (26B131, the same libraries and overlay): AvatarKit's two libraries make 1,098 of 1,098 pipelines
(the runtime's `root/` serves 3802's `/System` files; 965 were undecided). The 285 specialization failures are
argument locations computed from function constants (MPS places a texture at index `MPSMaxBatchSize`; with every
constant 0 two arguments share index 0): of the 282 a native run reached, 27's own compiler (host M4 Max) refuses 280
with the same text, and the other 2 are the MPSNDArray ones below. With every constant 1 the route makes 270 of the 285 pipelines; 11 are still refused by both compilers
(VideoToolbox, PencilKit: constants that need other values), 2 by 31001 alone (MPSNDArray's
`NDArrayQuantizedMatmul{,_int8Affine}`: it cannot evaluate their two constructors; both call a visible function, which
this device refuses anyway), and 2 end in the Intel plugin. No other function of the nine libraries changes class.

## Baselines

[baseline-26B131.json](baseline-26B131.json) (27.2.1) and [baseline-26C62.json](baseline-26C62.json) (27.3): totals by
class, intrinsic family and language version, and per library its container, verdict, counts and failing functions.
Both ran on the 26B131 adapter bundle (Metal27 cut from 26B131's x86_64 cache): the libraries' AIR is the build's own,
27's Metal is 27.2.1's. The profile's libraries are counted as the pack installs them (repaired, `repaired: true`).
Failing functions are grouped by class and detail. What failed where is the input for repairs (`metal/shaders/metallib/profiles/`) and for
the AIR lowerings; `compare` between the two builds lists one new failure on 27.3 (CoreRE `fsClearDepthWithBlur`, a
visible function).

Limits: compile only (no pixels); constants all 0 (or all 1); vertex descriptors invented from the stage-in types; fragments
paired with vertex stages by name and shared identifiers; the host's x86_64 compilers run under Rosetta.
