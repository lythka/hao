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
python3.14 -I census27.py compare OLD NEW [--strict] [--json OUT]  # OLD, NEW: a baseline or a run folder; exit 1 on a regression
python3.14 -I control.py runtime CTL --store STORE --ip HOSTRT/bin/ip.dylib --q2log BUNDLE/bin/q2log.dylib
python3.14 -I census27.py run SYSTEM CTL_OUT --control --hostrt CTL/runtime --driver DRIVER_CONTROL --partners PARTNERS ...
python3.14 -I census27.py peer NEW_OUT CTL_OUT [--json OUT]        # the two routes, function by function
python3.14 -I -B -m unittest discover -s tests                      # parser, classifier, join, baselines (no Apple files)
```

- `SYSTEM`: a Golden Gate System root (read only), or a folder holding its `*.metallib` files at their System paths
  and `System/Library/CoreServices/SystemVersion.plist`.
- `HOSTRT`: the compile path as the pack installs it. [metal/adapter](../../adapter/README.md) `make.py host-runtime`
  from the r38 replay runtime (store `shader-replay-runtime-r38-58517acfb9fa/runtime`) with `--pack` and a
  `gpu-hd4000-metal27` tree [metal/pack](../../pack/README.md) built for the same checkout:

  ```sh
  python3.14 -I metal/pack/pack.py build metal/pack/gpu-hd4000-metal27.json PK --build BUILD ...   # see metal/pack
  python3.14 -I metal/adapter/make.py host-runtime HOSTRT --from R38/runtime --pack PK
  ```

  It keeps r38's OCLP compilers, HD 4000 driver and Intel plugin, builds `bin/ip.dylib` from this checkout's replay
  interposer, and takes from the pack's tree (`HOSTRT/pack.txt` names each file's sha256):
  `root/.../AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split` (the pack's input `quad`:
  OCLP's 4,357 blocks and the 1,251 helpers; the stand-in reads its block names through the replay's `/System`
  redirection, as on the target); `dl/iCBE.dylib`, the argument-buffer iCBE wrapper
  ([argbuf](../../shims/argbuf/README.md), input `argbuf`), which re-exports the repaired iCBE beside it as
  `dl/iCBE-real.dylib` (DYLD_LIBRARY_PATH finds it by leaf name): its AIR hook rewrites the pointers vertex and
  fragment functions load from constant memory (argument buffers), on which 3802 ends the process without it;
  `dl/libhaoMetalCompilerCompat.dylib` (the stand-in binds it into 3802 as on the image); and `dl/libIGIL-Metal.dylib`,
  the IGIL filter (input `igil`), its 3802 libLLVM link pointed at `fw/`'s copy (the same image, UUID `D5CE0007…`).
  The pack's tree is the same for both builds on these files. The compilers' own files at `/System` paths (3802's
  precompiled headers, `libGPUCompilerImplLazy.dylib`) come from the runtime's `root/` through the replay
  interposer. Baselines before 2026-12-16's rebase were recorded with the repaired iCBE alone as `dl/iCBE.dylib`,
  r38's own IGIL and the runtime with 1,237 helpers.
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
| `refused-*` | the stand-in's own failed compile before 3802: `unreadable-module` (a type 31001 passes through that 32023 and 3802 cannot read: bfloat), `multisample-array`, `matrix-width` (a simdgroup_matrix kernel the Intel compiler built for fewer than 32 lanes; `matrix-elements` in baselines before it: a simdgroup_matrix used through `thread_elements()`), `ray-tracing`, `imageblock` (imageblock data in a fragment function), `stencil-export` (a fragment that writes its stencil value), `sample-offset` (a texel offset from a stage input, a load or a call with a sampler that is not a constexpr one reading one level), `device-feature` (a feature the device answers NO to: indirect command buffers, tensors, simdgroup asynchronous copies, texture atomics; or an Apple GPU form with no HD 4000 form: shader validation's private data, block texture reads), `argument-buffer-texture-write` (a kernel writes a texture it reads from an argument buffer), `generic-pointer` (the generic address space from device, constant or threadgroup memory), `endless-loop` (a loop that never exits with a branch inside it), `function-cast` (a call through a function cast to another parameter list), `device-pointer` (a pointer loaded from device memory in a vertex or fragment function), `function-pointer` (a form the function pointer lowering refuses: an address taken of a private function, another table intrinsic) |
| `specialize`, `timeout`, `killed` | as named |
| `agx-driver-resource` | not applicable, not failing: a function of an Apple GPU driver's own resource (`AGXMetal*.bundle/Contents/Resources`) that does not compile. In the x86_64 cache only `AGXCompilerCore` and the `AGXMetal*` images name these files and no image links either; an `AGXMetal*` bundle is the Metal driver of an AGX accelerator, whose kexts have no x86_64 code and match only Apple silicon GPU nodes (`AppleARMIODevice`, `gpu,t8103` …) |
| `census-no-partner`, `census-vertex-descriptor`, `host-rosetta` | not decided on the host: no linkable vertex stage before the fragment compiled, a stage-in type without a vertex format, Rosetta stopping the x86_64 compiler |

A library's verdict: `passes`, `passes-checked-part` (passes where checked; some functions undecided), `fails`,
`binary-archive` (native GPU slices only: loaded as an `MTLBinaryArchive` without a slice for this GPU, and a pipeline
compiles from AIR with it attached), `llvm-module-index` (CoreImage's indexed LLVM modules, no Metal function),
`no-functions`, `not-loaded`.

The detail of a crash or compile failure names an intrinsic family where the compiler's message does (IGIL's
`undefined reference to `air_...`'); the AIR lowerings in `metal/shaders` match failures by it.

## Rows and the comparison

`summary` writes one row per function and variant to the run's `rows.jsonl`: the library's content (sha256 of the file
the run loaded: a repaired copy's own), symbol, stage, Metal language version, target (the fake HD 4000), route
(`metal27` or `metalold-control`), where the outcome was decided (`compiler`, `stand-in`, `metal`, `census`), the
number of function constants and the specialization used (`spec`: `none`, `0`, `1`, `required-0`, `numbers-1`), the
partner stage, rasterization, input topology, colour and depth formats, vertex or stage-input layout (the driver's
`[census] VARIANT` line), the functions linked with their source, the class and its detail. A run from before the
VARIANT line gives what its log shows (specialization, partner) and `?` for the rest; a `?` is not compared.

`compare OLD NEW` joins the two sides' rows on (library, symbol) as a full outer join. Outcomes rank: pipeline made,
fragment compiled with its link unchecked, a clean failure (an error to the caller: `refused-*`, `compile-*`,
`visible-function`, `specialize`), the process ended or stalled (`crash-*`, `timeout`, `killed`); no stage, an Apple
GPU driver's resource and what the host could not decide are outside the ranks. Every difference is listed:

| Category | Tag | Meaning |
|---|---|---|
| `regression` | REGRESSION | a lower rank: a pipeline lost, a link lost (`ok` → `ok-fragment-unlinked`), a clean failure that now ends the process |
| `missing`, `missing-library` | REGRESSION | in OLD, not in NEW |
| `new-failure` | REGRESSION | a function NEW lists failing that OLD did not list failing |
| `scope-loss` | REGRESSION | decided in OLD, undecided or out of scope in NEW |
| `class-changed`, `variant-changed`, `content-changed`, `count-changed`, `digest-changed`, `new-input`, `new-library`, `scope-gain`, `unlisted` | CHANGE | the same rank with another class or variant; another library file; a baseline's counts or digest (below) |
| `improvement` | info | a higher rank |
| `detail-changed` | info | the same class with another detail (compiler message) |

[reviewed.json](reviewed.json) holds the reviewed changes of OS inputs between builds (entries by build pair,
library, symbol and category, each with its reason); a change it covers is tagged `reviewed`. Exit 1 on an unreviewed
regression; `--strict` also on any other unreviewed change except `detail-changed`.

A baseline (format 2) names every function except those with a pipeline made and those with no stage, which it keeps
per library as a count and the sha256 of their sorted `symbol TAB variant` lines (the run's rows.jsonl names them: the
repository's 1 MiB file limit does not hold 44,000 names). Against a baseline the join covers the named rows, and the
counts and digests the rest; against a format 1 baseline (failing functions named, the rest counted per class) the
named failures and the per-class counts. A run folder against a run folder joins every row.

Workload scorecards (`summary`, baseline `scorecards`; `peer`): CoreDisplay, QuartzCore, RenderBox, VectorKit,
WeatherUI, CoreComposite and GESS by library path, the repaired-library overlay (`repaired`: the libraries the census
took from `--overlay`), everything, everything but GESS. Per scorecard: libraries, functions, `ok`, `unlinked`,
`failed` (clean), `aborted`, `not-a-stage`, `not-applicable`, `undecided`.

## The shipping stack as a peer

[control.py](control.py) makes a host replay runtime of the stack the HD 4000 image ships: OCLP's wrapper in front of
Ventura's MetalOld 306.3.5, OCLP's 31001/3802 compilers and HD 4000 driver, and hao's recipes, each file the one its
release row pins for the Golden Gate image (oclp_hardware, metal_quad_runtime_golden_gate, metal_compiler_compat,
metalold_selectors, metal_framebuffer, metal_argbuf); the driver with the recipes' three weak load commands. Its
docstring lists what it takes and what not. `run --control` sends the same census through it: the same libraries,
overlays, partner library, constants policy, fake HD 4000 (the metal27 host runtime's interposer) and driver source
(`driver.m` built with `-DCENSUS_CONTROL_EXPORTS`). The entry point differs: on the target MetalOld compiles through
its MTLCompilerService, here in process (the replay's one-byte MetalOld patch), with compat inserted into the process.
`peer` joins the two runs: per function which route made the pipeline the other did not, a function whose variants
differ (another specialization, partner stage, attachment or layout) apart, per library and per scorecard.

## Results

Measured 2026-12-16 at `metal/metal27-compare` (the code of `metal/metal27-fix5`, which these numbers first came from).
Each build through its own bundle (`make.py bundle` from that build's x86_64 cache: the Metal27 cut is the pinned
one, `dbb5e8e8…` and `fb78b3fa…`; stand-in source stamp `6afa3ecc…`, the same in the installed stand-ins) and its own
host runtime, made with `--pack` from that build's `gpu-hd4000-metal27` tree (runtime `589bbbfc…`: OCLP's 4,357
blocks and the 1,251 helpers; `iCBE.dylib` argbuf's wrapper `ac807bdf…` over `iCBE-real.dylib` `25ea0603…`; compat
`9ed9b335…`; IGIL filter `e6edde5f…`: the same files in both trees), the 900 s limit, and `--overlay` of the
profile's 28 repaired libraries and the hello library, made by `metallib` from that build's System. 27.3 is the
System volume of `UniversalMac_27.3_26C62_Restore.ipsw` (`141-78788-086`), which does not hold the App cryptex's 3
Safari libraries; 27.2.1 is the Golden Gate System. Wall time 14.9 min on 27.3 (`-j 10`), 45.9 min on 27.2.1 (`-j 5`,
the host shared with other work). The bundles and host runtimes are byte for byte those of the fix5 runs.

| | 27.2.1 (26B131) | 27.3 (26C62) |
|---|---:|---:|
| libraries (regular `*.metallib` files) | 405 | 405 |
| functions | 44,056 | 44,104 |
| pipeline made (`ok`) | 25,059 | 25,083 |
| fragment compiled, link unchecked (`ok-fragment-unlinked`) | 338 | 338 |
| not a pipeline stage | 13,870 | 13,894 |
| not applicable: AGX driver resources (`agx-driver-resource`) | 1,892 | 1,892 |
| undecided on the host | 0 | 0 |
| failing | 2,897 | 2,897 |
| compiles that ended the compiler process (`crash-*`) | 0 | 0 |
| libraries: passes / passes where checked / fails | 186 / 10 / 43 | 184 / 10 / 43 |
| libraries: binary archives / stitchable-only / AGX driver resources | 14 / 9 / 143 | 16 / 9 / 143 |

Failing functions by class (the same functions on both builds):

| Class | Functions | Where |
|---|---:|---|
| `refused-matrix-width` | 1,772 | GESS 1,734 (MLX), CorePhotogrammetry 27, Morpheus 9, MPSNeuralNetwork 2; built for 8 lanes 1,706, 16 lanes 66 |
| `refused-ray-tracing` | 546 | GPUToolsReplay 507, VFX 18, Metal 8, CoreUSDEdit 6, Eryx 3, GPUToolsCapture 2, 2 others |
| `visible-function` | 280 | MPSNDArray 262, RenderBox 8, ComputeGraph 5, CoreRE 4, MPSImage 1 |
| `compile-intrinsic` | 168 | tile memory alone: `imageblock_data` 144, implicit imageblocks 21, `get_imageblock_width` 3 (QuartzCore 46, CMImaging 46, Portrait 22, DeepVideoProcessingCore 18, ...) |
| `refused-imageblock` | 49 | Vista 17, CoreComposite 13, CoreRE 12, VectorKit 5, CoreRE3DGSFoundation 2 |
| `refused-argument-buffer-texture-write` | 42 | CoreComposite 33 (18 write it in a function the kernel calls), Vista 5, MXI 4 |
| `refused-device-feature` | 26 | indirect command buffer encoding 12 (MetalTools 11, Vista 1), tensors 6 and simdgroup asynchronous copies 2 (MPSNDArray, MPSMatrix), texture atomics 2 (MetalFX), shader validation's private data 3 (MetalTools), block texture reads 1 (MPSImage) |
| `refused-device-pointer` | 4 | MetalTools `MTLGPUDebugICBSupport` vertex functions |
| `refused-stencil-export` | 3 | CoreRE `fsSFBStencilBreakthrough`, `fsSeparateStencil`, mxi `fsMXIStencilAlpha` |
| `specialize` | 2 | MPSNDArray (31001 cannot evaluate their global constructors) |
| `refused-function-cast` | 1 | CoreRE `fsBlurTransparent` (a `FragmentGeometry` constructor called with other value types) |
| `refused-sample-offset` | 1 | CoreRE `fsOverdrawHeatmap` (the viewport index as texel offset, mipmapped sampler) |
| `refused-multisample-array` | 1 | AppleMetalOpenGLRenderer `dsTextureToBuffer` |
| `refused-endless-loop` | 1 | MPSNeuralNetwork `cnnConv_Update_Depthwise_Apple` (with every constant 1 to 16 too) |
| `compile-other` | 1 | MLCompute `pad_channels_mps_image`: with every constant 0 both texture arguments are specialized away while a write to the `undef` texture stays; both real specializations (`is_2d`, `is_array`) compile |

No compile ends the compiler process. The profile's 29 libraries, repaired: 14 pass, 3 pass where checked, 12 fail;
6,882 pipelines (6,887 on 27.3), 164 failing functions. 42 of the 43 functions retried after an endless-loop refusal
make their pipeline (`loop_retry`). CoreUSDEdit's `generate_camera_rays` compiles under the limit.

The regenerated rows against the fix5 runs' rows (full outer join, each build): no unexplained change; 1 detail change,
the same on both builds (GESS `steel_gemm_splitk_nt_float32_float32_bm16_bn32_bk16_wm2_wn2_MN_naligned_K_naligned`,
`refused-matrix-width` both times, built for 8 lanes where it was 16). Against the format 1 baselines (failing
functions by name, the rest by count per class): no change.

26B131 against 26C62 (rows): no function both builds have changes its class or rank. 401 of the 403 libraries both
have are rebuilt (sha256), MusicUI and MusicUI_Mac are gone (4 `ok` functions each), 2 binary archives are new
(AccessibilityPhysicalInteraction, VideoProcessing `ProcessAccelerateAOT`), 56 functions are new (NodesUI 23, CoreRE
25, CommunicationsUI 4, ShaderGraph 2, WeatherMaps 2: 36 `ok`, 20 with no stage), and 70 functions in rebuilt
libraries take another partner stage (or specialization) with the same class. Each of these is an entry of
[reviewed.json](reviewed.json); `compare --strict` 26B131 to 26C62 exits 0, on the rows and on the baselines.

### The shipping stack (peer)

The census of 27.3's libraries through the shipping stack's host replay (control.py; `-j 8`, 64 min: every compile
that ends the compiler starts the process again), with the metal27 census's inputs (the same overlays, partner
library, constants policy and fake device). The shipping stack's own repaired libraries (row
metallib_repairs_golden_gate) are made from 27.2.1 and name 27.2.1's libraries as their sources: none of the 21 is
27.3's, so on 27.3 its recipe has no library to install; the inputs here are the metallib tool's repairs of 27.3's
libraries, which on 27.2.1 are byte for byte the row's.

| Scorecard (27.3) | Functions | metal27: ok / unlinked / failed / aborted / undecided | Shipping: ok / unlinked / failed / aborted / undecided |
|---|---:|---|---|
| CoreDisplay | 4 | 4 / 0 / 0 / 0 / 0 | 4 / 0 / 0 / 0 / 0 |
| QuartzCore | 240 | 146 / 48 / 46 / 0 / 0 | 143 / 0 / 4 / 46 / 47 |
| RenderBox (2 libraries) | 109 | 71 / 3 / 8 / 0 / 0 | 70 / 0 / 9 / 0 / 3 |
| VectorKit (2) | 353 | 282 / 65 / 6 / 0 / 0 | 282 / 0 / 0 / 7 / 64 |
| WeatherUI (2) | 31 | 30 / 1 / 0 / 0 / 0 | 30 / 0 / 0 / 0 / 1 |
| CoreComposite | 186 | 130 / 9 / 47 / 0 / 0 | 123 / 0 / 37 / 23 / 3 |
| GESS (2) | 12,836 | 11,101 / 0 / 1,735 / 0 / 0 | 8,056 / 0 / 0 / 4,780 / 0 |
| repaired overlay (29) | 7,467 | 6,887 / 248 / 164 / 0 / 0 | 6,827 / 0 / 57 / 178 / 237 |
| all but GESS (403) | 31,268 | 13,982 / 338 / 1,162 / 0 / 0 | 13,122 / 0 / 337 / 1,697 / 326 |
| all (405) | 44,104 | 25,083 / 338 / 2,897 / 0 / 0 | 21,178 / 0 / 337 / 6,477 / 326 |

Function by function (`peer`; the rest have no stage, are an Apple GPU driver's, or rank the same: 21,175 pipelines
and 325 clean failures on both):

- metal27 makes the pipeline, the shipping stack does not: 3,908 (3,902 end its compiler: 3802's reader on bfloat 1,679,
  IGIL's missing intrinsics 1,099, `max_work_group_size` 900, the Intel plugin 199, 31001's downgrade 24, other 1;
  6 fail cleanly); metal27
  compiles the fragment (link unchecked) where the shipping stack fails: 12.
- both fail, metal27 cleanly where the shipping compiler ends: 2,569 (simdgroup_matrix width 1,772, ray tracing 546,
  tile-memory intrinsics 168, imageblock 31, device features 26, argument-buffer texture writes 19, others 7).
- the shipping stack makes the pipeline, metal27 refuses: 3, CoreRE's `fsBreakthroughMeshStoreBreakers` (3
  libraries): imageblock data, refused by design (tile memory nothing on this GPU writes).
- not decided for the shipping stack: 326 fragments metal27 compiles with their link unchecked. The census tells a
  compiled fragment from the stand-in's request trace, which MetalOld's route has not; these are a harness limit, not
  a result.
- different entry: 74 functions whose variants differ, counted apart in `peer`: 20 with the same outcome; 43 where
  metal27's endless-loop refusal makes the census retry with numbers 1 (MTLBVHBuilder 33, MPSRayIntersector 9,
  MPSNeuralNetwork 1), which it never reaches on the shipping stack, whose compiler ends on the first
  specialization; AppleMetalOpenGLRenderer's `dsTextureToBuffer`, whose specialization the stand-in refuses (a multisample array
  texture) and MetalOld sends to 31001, which ends; 10 fragments whose own compile fails on the shipping stack, so no partner
  stage is looked for.
- library verdicts: 26 libraries pass on metal27 (3 where checked) and fail on the shipping stack; MetalOld refuses 3 binary archives
  27's Metal loads (VFXAssets, PhotosUIPrivate, AccessibilityPhysicalInteraction: "invalid format").

Every compile that ended the shipping stack's process ended in its compilers (31001's downgrade, IGIL, the Intel
plugin, 3802's LLVM): no backtrace runs through the replay's fake device. On the target those compiles run in
MTLCompilerService, whose end the client sees as a failed compile, the service started again.

27.2.1, the shipping stack's own build (`-j 6`, 45 min), the same inputs: the same outcome pairs as on 27.3 but one
(metal27 compiles the fragment where the shipping compiler ends: 7, 6 on 27.3): 3,902 + 6 pipelines and 13 fragments
metal27 only, 2,569 clean failures where the shipping compiler ends, the same 3 CoreRE refusals, 325 undecided, 28
library verdicts that differ; shipping stack: 21,154 ok, 337 failed, 6,478 aborted of 44,056. With each stack's own
repaired libraries (the shipping stack repairs 21 of the 28: CoreImage `default`, CMImaging, ClothPhysics,
CoreComposite `default-cc`, HDRProcessing, PhotosSpatialMediaCore and RealityCoreTextureProcessing are the System's
own; the 21 are byte for byte the same files), the shipping stack makes 18 fewer pipelines in those 7 libraries
than with the repaired copies (where 3802's reader ends 12, the downgrade 3, other 3; 1 more ends in the downgrade
where it failed cleanly), and there metal27 makes 40 pipelines the installed shipping stack ends on, and fails
cleanly on 61 more.

## Baselines

[baseline-26C62.json](baseline-26C62.json) (27.3) and [baseline-26B131.json](baseline-26B131.json) (27.2.1), format 2:
route, target, totals by class, intrinsic family and language version, the scorecards, and per library its content
sha256, container, verdict and counts, its rows (every function but those with a pipeline made or no stage: symbol,
class, detail, variant; details and variants interned at the top) and the digests of the rest, each build through its
own Metal27 as above. The profile's libraries are counted as the pack installs them (repaired, `repaired: true`). What
failed where is the input for repairs (`metal/shaders/metallib/profiles/`) and for the AIR lowerings; `compare
--strict` between the two builds lists no unreviewed change.

Limits: compile only (no pixels); constants all 0 (or the retries above), not an app's own values; vertex and
stage-input descriptors made from the stage-in types; fragments paired with vertex stages by name and shared
identifiers; the host's x86_64 compilers run under Rosetta.
