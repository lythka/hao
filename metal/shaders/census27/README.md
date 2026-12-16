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
- `HOSTRT`: [metal/adapter](../../adapter/README.md) `make.py host-runtime` (with this checkout's replay interposer),
  with the Intel shader runtime the pack installs (`runtime.igil64.split` with the 1,237 helpers and the repaired
  `iCBE.dylib`: [metallib](../metallib/README.md)
  `runtime-build`, the pack's input `quad`; the stand-in reads the runtime's block names through the replay's `/System`
  redirection, as on the target),
  and `dl/libhaoMetalCompilerCompat.dylib` (the stand-in binds it into 3802 as on the image). As the pack installs it,
  `dl/iCBE.dylib` should be the argument-buffer iCBE wrapper ([argbuf](../../shims/argbuf/README.md), the pack's input
  `argbuf`) with the repaired iCBE beside it as `dl/iCBE-real.dylib`: its AIR hook rewrites the pointers vertex and
  fragment functions load from constant memory (argument buffers), on which 3802 ends the process without it (20
  functions of the 2026-12-15 baselines, VFX, VectorKit, CoreRE, Vista, CommunicationsUI; 26B131 and 26C62 alike,
  2026-12-16). The baselines here were recorded without the wrapper. The compilers' own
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
crashes, times out (900 s per function) or stops writing is started again after the function it was on. Per library:
`newLibraryWithURL:`; a library with no function is tried as a binary archive (`newBinaryArchiveWithDescriptor:`, then
a compute pipeline with it attached). Per function, constants all 0; when Metal refuses that specialization, all 1,
then only the required constants 0 (an optional constant keeps the library's default: VideoToolbox's and PencilKit's
texture and attachment indices); `[census] REFUSED` and `RETRY` lines name each step. A function the stand-in refuses
as an endless loop is compiled once more with numbers 1 and booleans false (`[census] LOOP-RETRY`: with every
constant 0 MTLBVHBuilder's and MPSRayIntersector's binning loops step by 0). Kernels get a compute pipeline, with a
stage-input descriptor for `[[stage_in]]` attributes; vertex functions a render pipeline with a fragment stage that
reads nothing (rasterization off for a `void` one) and a vertex descriptor of every stage-in attribute (inactive ones
too: reflection calls an attribute inactive that SceneKit's `commonprofile_vert` reads), per control point and per
patch for a post-tessellation vertex function; fragment functions a render pipeline with a position-only vertex
stage, then, when Metal's link step names an input it lacks, the library's vertex functions that share most
identifiers with it (one whose own compile fails is passed over: the fragment already compiled with the
position-only stage). A fragment's colour attachments follow what Metal's validation names: every attachment, a
format with fewer components or an integer one, and an output type one attachment cannot hold (each attachment in
turn gets that type's format). A stage Metal answers "unresolved visible function
reference: NAME" is compiled again with NAME linked (`MTLLinkedFunctions.functions` of that stage), as an app links
what its stage names: the library's own NAME, else the System library that defines NAME as a visible function (MTLB
type 4; of several, the one whose path shares the most with the stage's library; `run` writes them to `visible.tsv`),
specialized like the stage, at most 16 names; a `[census] LINK` line names each, and results.json keeps them
(`linked`). A visible function table gets the functions the stage links (none when it names none: a table's entries
are the app's). Functions with no stage (MTLB type 3, linked by other
libraries) are not asked for: `newFunctionWithName:` asserts on them on every device, the host's M4 Max included.

| Class | Meaning |
|---|---|
| `ok` | the pipeline was made |
| `ok-fragment-unlinked` | 3802 compiled the fragment (Metal compiles it first); no vertex stage of its library linked with it on the host |
| `not-a-pipeline-stage` | no stage (MTLB type 3), or a visible/stitchable function: used through function stitching or linking, not as a pipeline |
| `visible-function` | names a function no library of the System defines as a visible function (an app's own, MPS's generated helpers, stitched functions): Metal's "unresolved visible function reference" with every function the census could link linked |
| `crash-SITE` | the compile ended the process; SITE from the backtrace and the compiler's own message (q2log): `igil-unsupported-function` (IGIL has no definition for a call: detail names it), `igil-max-workgroup-size`, `llvm-fatal`, `intel-plugin`, `31001-read`, `metal-validation`, `other` |
| `compile-*` | a failed compile with Metal's error (`compile-intrinsic` names the intrinsic: also the stand-in's answer for a call the runtime has no block for) |
| `refused-*` | the stand-in's own failed compile before 3802: `unreadable-module` (a type 31001 passes through that 32023 and 3802 cannot read: bfloat), `multisample-array`, `matrix-width` (a simdgroup_matrix kernel the Intel compiler built for fewer than 32 lanes; `matrix-elements` in baselines before it: a simdgroup_matrix used through `thread_elements()`), `ray-tracing`, `imageblock` (imageblock data in a fragment function), `argument-buffer-texture-write` (a kernel writes a texture it reads from an argument buffer), `generic-pointer` (the generic address space from device, constant or threadgroup memory), `endless-loop` (a loop that never exits with a branch inside it), `function-cast` (a call through a function cast to another parameter list), `device-pointer` (a pointer loaded from device memory in a vertex or fragment function), `function-pointer` (a form the function pointer lowering refuses: an address taken of a private function, another table intrinsic) |
| `specialize`, `timeout`, `killed` | as named |
| `agx-driver-resource` | not applicable, not failing: a function of an Apple GPU driver's own resource (`AGXMetal*.bundle/Contents/Resources`) that does not compile. In the x86_64 cache only `AGXCompilerCore` and the `AGXMetal*` images name these files and no image links either; an `AGXMetal*` bundle is the Metal driver of an AGX accelerator, whose kexts have no x86_64 code and match only Apple silicon GPU nodes (`AppleARMIODevice`, `gpu,t8103` …) |
| `census-no-partner`, `census-vertex-descriptor`, `host-rosetta` | not decided on the host: no linkable vertex stage before the fragment compiled, a stage-in type without a vertex format, Rosetta stopping the x86_64 compiler |

A library's verdict: `passes`, `passes-checked-part` (passes where checked; some functions undecided), `fails`,
`binary-archive` (native GPU slices only: loaded as an `MTLBinaryArchive` without a slice for this GPU, and a pipeline
compiles from AIR with it attached), `llvm-module-index` (CoreImage's indexed LLVM modules, no Metal function),
`no-functions`, `not-loaded`.

The detail of a crash or compile failure names an intrinsic family where the compiler's message does (IGIL's
`undefined reference to `air_...`'); the AIR lowerings in `metal/shaders` match failures by it.

## Results

Measured 2026-12-16. Each build through its own bundle (`make.py bundle` from that build's x86_64 cache: the Metal27
cut is the pinned one, `dbb5e8e8…` and `fb78b3fa…`; stand-in source stamp `40410ab5…`, the same in the installed
stand-ins), `make.py host-runtime` from the r38 replay runtime with the pack's runtime (`30d829c9…`: OCLP's 4,357
blocks and the 1,237 helpers), repaired `iCBE.dylib` and `libhaoMetalCompilerCompat.dylib`, `-j 14` (26C62 `-j 12`),
the 900 s limit, and `--overlay` of the profile's 28 repaired libraries and the hello library, made by `metallib`
from that build's System. 27.2.1 is the Golden Gate System; 27.3 is the System volume of
`UniversalMac_27.3_26C62_Restore.ipsw` (`141-78788-086`), which does not hold the App cryptex's 3 Safari libraries.

| | 27.2.1 (26B131) | 27.3 (26C62) |
|---|---:|---:|
| libraries (regular `*.metallib` files) | 405 | 405 |
| functions | 44,056 | 44,104 |
| pipeline made (`ok`) | 24,796 | 24,820 |
| fragment compiled, link unchecked (`ok-fragment-unlinked`) | 335 | 335 |
| not a pipeline stage | 13,870 | 13,894 |
| not applicable: AGX driver resources (`agx-driver-resource`) | 1,892 | 1,892 |
| undecided on the host (`host-rosetta`: MLCompute `pad_channels_mps_image`, Rosetta) | 1 | 1 |
| failing | 3,162 | 3,162 |
| compiles that ended the compiler process (`crash-*`) | 43 | 43 |
| libraries: passes / passes where checked / fails | 173 / 7 / 59 | 171 / 7 / 59 |
| libraries: binary archives / stitchable-only / AGX driver resources | 14 / 9 / 143 | 16 / 9 / 143 |

Failing functions by class (the same counts on both builds):

| Class | Functions | Where |
|---|---:|---|
| `refused-matrix-elements` | 1,771 | GESS 1,734 (MLX), CorePhotogrammetry 27, Morpheus 9, MPSNeuralNetwork 1 |
| `refused-ray-tracing` | 546 | GPUToolsReplay 507, VFX 18, Metal 8, CoreUSDEdit 6, Eryx 3, GPUToolsCapture 2, 2 others |
| `compile-intrinsic` | 351 | CoreImage 90, QuartzCore 46, CMImaging 46, GPUToolsReplay 40, Portrait 22, ...; by family `imageblock_data` 144, visible function tables 133, `map_screen_to_physical_coordinates` 14, implicit imageblocks 21 |
| `visible-function` | 341 | MPSNDArray 262, CinematicCommunication 34, CoreRE 15, ComputeGraph 10, RenderBox 8, ... |
| `refused-imageblock` | 49 | Vista 17, CoreComposite 13, CoreRE 12, VectorKit 5, CoreRE3DGSFoundation 2 |
| `crash-intel-plugin` | 43 | below |
| `compile-other` | 33 | 3802 fails without a message: CoreComposite 18 (a texture from an argument buffer written in a function the kernel calls), CoreRE 7, Vista 5, QuartzCore 2, DeepVideoProcessingCore 1 |
| `refused-argument-buffer-texture-write` | 24 | CoreComposite 15, Vista 5, MXI 4 |
| `specialize` | 2 | MPSNDArray (31001 cannot evaluate their global constructors) |
| `refused-multisample-array` | 1 | AppleMetalOpenGLRenderer `dsTextureToBuffer` |
| `refused-endless-loop` | 1 | MPSNeuralNetwork `cnnConv_Update_Depthwise_Apple` (with every constant 1 to 16 too) |

The 43 compiles that end the compiler process, all in the Intel plugin (the same on both builds): MetalTools'
`MTLGPUDebugICBSupport` 8, VFX 8, CoreRE 7, VectorKit 6, CoreOCModules 5, PortraitFilters 2, SceneKit 2,
MagnifierSupport 2, CoreRE3DGSFoundation 1, Vista 1, CommunicationsUI 1. The profile's 29 libraries, repaired: 14
pass, 15 fail; 6,829 pipelines (6,834 on 27.3), 219 failing functions. 42 of the 43 functions retried after an
endless-loop refusal make their pipeline (`loop_retry` in the baselines). CoreUSDEdit's `generate_camera_rays`
compiles in 554 s of CPU under Rosetta (3802's reply is 1.27 MB).

Against the baselines these replace, `compare` lists on each build 160 functions that no longer fail, no new
failure, and 2 whose failing class changed, both CoreRE's: `vsSdfFont` (`compile-other`, no vertex descriptor, to
`crash-intel-plugin`: the Intel backend's type legalization ends the process once the descriptor is there) and
`vsRealityPbrOpenSubdiv` (`crash-metal-validation` to `compile-other`: 3802 answers "Vertex buffer stride is not a
multiple of 4 bytes" for its per-patch layout). The 1,892 AGX functions move from `compile-other` to
`agx-driver-resource`. `compare` 26B131 against 26C62: no new failure.

**Function pointers (2026-12-16; not yet in the baselines).** The stand-in links a stage's linked functions and lowers
its function pointers (metal/adapter src/fnptr.c), and the driver links what a stage names (above). The full census
on 26B131 against baseline-26B131.json, the same inputs otherwise: `compare` lists 166 functions that no longer fail
and none that newly fails; pipelines 24,645 → 24,811; libraries passing 167 → 169 (CoreImage's `ci_ubershader`,
CoreUSDEdit's `DispEval`). By class: `compile-intrinsic` 351 → 218 (the 133 visible-function-table intrinsics: 0 left),
`visible-function` 345 → 280, `crash-intel-plugin` 42 → 70, `crash-metal-validation` 28 → 32. Of the 65 that no longer
end as `visible-function`, 33 make their pipeline, 28 (VFX custom-shader fragments of CinematicCommunication ×2,
DynamicBackgroundPoster, WeatherUI and VFX ×2, and CoreRE) now reach the Intel plugin and end the process in
`IGILair_ldst_handling` (a texture read from an argument buffer: the site VFX's own fragments already end at; the
linked function they call, `vfx::api::applySystemTreatments`, returns its argument), and 4 reach Metal's validation of
the vertex descriptors the census invents. The 280 left name functions no System library defines as visible
functions: MPSNDArray 262 (`postfixPrimary_f` and its kin: MPSCore defines `postfixPrimary_f_to_f` and the like under
other names), RenderBox 8 (`custom_fn`, a client's), ComputeGraph 5 (`event_source::on_terminate`), CoreRE 4 (stitched
deformers, `cm3d_GeometryVertexData`), MPSImage 1 (`color_conversion`). The 22 affected libraries on 26C62 (System
volume of the 27.3 IPSW) move the same way: pipelines 3,730 → 3,896, `visible-function` 345 → 280,
`compile-intrinsic` 151 → 18, `crash-intel-plugin` 14 → 42, `crash-metal-validation` 4 → 8; 26B131's same 22: 3,725 →
3,891 and the same class counts. 93 stages linked functions (51 from another library, 42 from their own).

## Baselines

[baseline-26B131.json](baseline-26B131.json) (27.2.1) and [baseline-26C62.json](baseline-26C62.json) (27.3): totals by
class, intrinsic family and language version, and per library its container, verdict, counts and failing functions,
each build through its own Metal27 as above. The profile's libraries are counted as the pack installs them (repaired,
`repaired: true`). Failing functions are grouped by class and detail. What failed where is the input for repairs
(`metal/shaders/metallib/profiles/`) and for the AIR lowerings; `compare` between the two builds lists no new failure
on 27.3.

Limits: compile only (no pixels); constants all 0 (or the retries above), not an app's own values; vertex and
stage-input descriptors made from the stage-in types; fragments paired with vertex stages by name and shared
identifiers; the host's x86_64 compilers run under Rosetta.
