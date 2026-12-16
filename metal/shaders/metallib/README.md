# src/cache/metallib: Metal shader repairs for the HD 4000

Produces the shader inputs that let OCLP's legacy Intel Metal stack (MetalOld, the 31001 AIR downgrader and the
MTLCompiler 3802 backend) compile the Golden Gate (macOS 27) system shader libraries on the HD 4000:

- **Repaired metallibs**: Apple's own libraries, rewritten module by module so the old compiler accepts them. Every
  exported Apple function is kept. Input row `metallib_repairs_golden_gate`.
- **Extended Intel shader runtime**: OCLP's `runtime.igil64.split` plus the SIMD/quad helpers 27.0 shaders call, and
  `iCBE.dylib` with its active-channel-mask emitter repaired. Input row `metal_quad_runtime_golden_gate`.
- **Compiler-entry translation** (opt-in, not installed in the image): dylibs that apply the same repairs to shaders
  compiled at run time, for private test processes.

Both rows are installed by [`golden-gate-metal-libraries`](../../../patches/golden-gate-metal-libraries/README.md),
which also explains why each repair is needed. [`tools/metal-fixes`](../../../tools/metal-fixes/README.md) wraps the
commands below. Apple binaries are inputs only; nothing from them is committed.

## Usage

Repaired libraries, from the read-only mounted Golden Gate System (the `golden_gate_userspace` filesystem):

```sh
python3.14 -I src/cache/metallib/metallib SYSTEM NEW_OUTPUT --work NEW_WORK \
  --paths src/cache/metallib/profiles/metallib-repairs-golden-gate.txt
```

`profiles/hello-golden-gate.txt` selects the first-boot hello library (row `hello_metallib_golden_gate`) the same way.

`metallib from-image IMAGE NEW_OUTPUT ...` takes the System as a filesystem image instead and attaches it read-only
for the run: `release/build/build metallib-repairs` and `release/build/build metallib-hello` make both rows that way, from the
`golden_gate_userspace` row's `filesystem.dmg` with the `metal_llvm` row's tools (`--llvm-bin`), into `payload/`.

A fat (`0xCAFEBABE`) library is repaired slice by slice: each AIR (MTLB) slice goes through the recipe as a library
of its own and is put back in its place, and the native slices (other GPUs' binaries) stay byte for byte
(`lib/fat_container.py`; QuartzCore's `default.metallib`: 21 slices, the AIR one rewritten, the 20 others identical).
A fat library with no AIR slice is a binary archive of other GPUs' code (RenderBox's `archive.metallib`, CoreRE's
and CoreImage's `*_bin`/`*binaryarchive` files): the build stops with `UNSUPPORTED/binary-archive`, since nothing in
it reaches this GPU's compiler; 27's Metal loads such a file as an `MTLBinaryArchive` with no slice for the device and
compiles the pipeline from the library's AIR ([census27](../census27/README.md)).

`NEW_OUTPUT` is System-rooted and holds `SHA256SUMS`, `SOURCES` (the sha256 of SYSTEM's own copy of each library,
which the output replaces) and `build.json` (revision, commit, SYSTEM's `ProductBuildVersion` as `system_build`,
every input's sha256 and recipe). A listed library missing from SYSTEM stops the build (`MISSING/unsupported`). `--overlay DIR` (repeatable) takes a library from an existing System-rooted artifact instead of `SYSTEM`; the
last overlay holding the path wins. `--air-lowerer DIR` names a checkout of the
[MetallibSupportPkg](https://github.com/dortania/MetallibSupportPkg) fork with AIR 2.8 support, needed only for the
`lower` step.

Extended runtime, from OCLP's original split runtime, its 3802 `libLLVM.dylib` and the original `iCBE.dylib`:

```sh
python3.14 -I src/cache/metallib/metallib runtime-build ORIGINAL_SPLIT NEW_OUTPUT \
  --llvm LEGACY_LLVM --compiler ORIGINAL_ICBE
```

Without `--compiler` only the quad-shuffle helpers are added: the collective helpers (and `air_runtime.py`'s) give
wrong results with the unrepaired mask emitter. With them, OCLP's 4357 blocks are kept byte for byte and 1,251 are
added (`lib/test_air_runtime.py` runs `air_runtime.py`'s on the CPU with a lane model: widths 8 to 32, sparse masks). Every original runtime block is preserved and duplicate definitions refuse. The same
inputs give identical runtime bytes.

### Profile format

A profile lists one library per line as `RECIPE PATH` (PATH relative to the System
root). RECIPE is one or more steps joined by `+`, at most one of them a rewrite:

| Step | What runs |
|---|---|
| `golden-gate` | The compatibility suite plus the synchronization ABI repair, assembled with `metal-as` so repaired intrinsic signatures survive. Used for every Golden Gate library. |
| `rewrite` | The compatibility suite (`lib/compatibility.py`) for Tahoe (AIR 2.8) libraries. |
| `half-vector` | Only the half-vector integer pass (`lib/mkfix_half_vec_int.py`). |
| `reads` | Only the sampler-form read repair (`lib/sampler_reads.py`). |
| `lower` | AIR 2.8 / Metal 4.0 to AIR 2.5 / Metal 3.0 with the MetallibSupportPkg fork, before any rewrite. |

## How it works

`lib/build_metallib.py` disassembles each distinct AIR module, runs the passes, reassembles it and splices it back
into the original MTLB container (`lib/mtlb.py`), keeping container metadata, HDYN/RLST/ILST payloads and UUIDs.
Modules shared by many exports are assembled whole, and their reachable metadata graph is compared with the
original. `lib/compatibility.py` refuses output that still contains a known unsupported pattern.

| Pass | Fixes |
|---|---|
| `legacy_sync.py` | 27.0 three-argument barriers and atomics with an extra memory-flags operand, rewritten to the legacy runtime signatures. Only `seq_cst` barriers and relaxed atomics (including compare-exchange) convert; anything else refuses. |
| `tile_memory.py` | Fragment functions that take tile memory (`air.imageblock_data`) when a function constant asks for it: the constant reads as false, because these GPUs have no tile memory and the compiler crashes on the argument. VectorKit's eight `useFV2BlendLayer` fragments. Unguarded imageblocks and compute kernels are unchanged. |
| `mkfix_half_vec_int.py` | Integer ops on `bitcast <N x half> to <N x i16>` (N >= 3), scalarized to i16 lanes. |
| `null_compare.py` | Device-pointer comparisons with null, which crash legalization; validity is threaded as an integer. |
| `half2_load.py`, `private_half2.py`, `inline_private.py` | Dynamically indexed private `<2 x half>` loads. |
| `read_sampler.py`, `texture_coords.py`, `sampler_reads.py` | Sampler-form reads of 2D, depth 2D, cube and 1D textures (the downgrader crashes on depth, cube and 1D ones) and modules mixing 16- and 32-bit coordinate overloads, which the downgrader cannot lower. |
| `winograd_matrix.py`, `winograd_offsets.py` | Apple GPU matrix instructions in MPS Winograd kernels, lowered to ordered FMAs over the existing shared tiles; bounded dynamic sample offsets become constant-offset selections. |
| `collective_runtime.py`, `quad_runtime.py`, `compiler_mask.py` | Runtime helpers (SIMD/quad reductions, scans, shuffles, XOR, broadcast, ballot) built from Intel lane-ID and shuffle intrinsics; the iCBE mask-emitter repair. |
| `air_runtime.py` | Runtime blocks for the AIR functions 27's toolchain emits that OCLP's runtime lacks (3802 ends the compile on a name it cannot link), each family generated from one template over its type matrix: SIMD/quad reductions (sum, product, min, max, and, or, xor) and prefix scans for 8-, 16- and 32-bit integers, half and float, scalar and vector; quad shuffles, rotations, `shuffle_and_fill`, `broadcast_first`, `quad_is_first`, `quad_ballot`, active masks, `get_simdgroup_size`; `frexp`, `ilogb`, `interleave`/`deinterleave`; float atomic add, sub, load and store (a compare-and-swap loop on the bit pattern); atomic notify and `yield_simdgroup` (no-ops: nothing waits); `calculate_{clamped,unclamped}_lod` from the fragment derivatives and the level-0 size (the HD 4000 backend has no LOD query; isotropic, cube faces approximated, clamped to the mip range only); simdgroup_matrix 8x8 init, load and store for float and half and multiply-accumulate for every combination of float and half, in Apple's lane layout (each lane's two elements at vector elements 0 and 1, so `thread_elements()` agrees with them; 32 lanes); thread positions in function form (`get_local_size.i16`, `get_group_id.i16`, `thread_index_in_simdgroup`, `simdgroup_index_in_threadgroup`, `simdgroups_per_threadgroup`, `local_linear_id`, `get_simdgroup_size.i32`) from the Intel intrinsics OCLP's sub-group blocks use; `extract_bits`/`insert_bits` on 64-bit integers; `unpack.unorm.rg11b10f` and `unpack.unorm.rgb9e5` to float3 and half3 (exact in both). 1,221 blocks; a block cannot call another (3802 links only what the module declares). |
| `block_reads.py` | Diagnostic only: texture block reads expanded to sampler reads. No profile uses it; native results differ from Apple's. |

The helper bodies in `quad-shuffle/`, `shader-runtime-helpers/` and `shader-simd-reductions/` are hand-written LLVM IR
with CPU semantic tests. Helper semantics follow the
[Metal Shading Language specification](https://developer.apple.com/metal/Metal-Shading-Language-Specification.pdf),
section 6.10.3; the mask-emitter encoding follows Intel's
[command enumerations](https://www.x.org/docs/intel/KBL/intel-gfx-prm-osrc-kbl-vol02b-commandreference-enumerations.pdf).

### Compiler-entry translation

`lib/runtime/` builds three dylibs around the 3802 compiler plugin entry. `compat.dylib` clones each module, applies
the synchronization, private-pointer, null-compare, half-vector and block-read repairs, verifies the clone and passes
it on; a refused clone leaves the caller's module unchanged. `gpu-client.dylib` supplies per-axis sampler modes to the
driver in the GPU client process, and `sampler-query.dylib` answers the matching compiler-side query. Each checks the
UUIDs of the compiler, LLVM, IGIL or driver image it patches.

```sh
python3.14 -I src/cache/metallib/metallib translation-build NEW_OUTPUT [--llvm LEGACY_3802_LIBLLVM]
python3.14 -I src/cache/metallib/metallib translation-package NEW_BUNDLE \
  --runtime REPLAY_RUNTIME --payload HELPER_RUNTIME --libraries REPAIRED_LIBRARIES
python3.14 -I src/cache/metallib/metallib translation-environment NEW_BUNDLE \
  --role compiler|gpu-client --cache PRIVATE_CACHE_ROOT [--reviewed-mps-dispatch]
```

The environment command prints JSON for a clean child process environment. Block-read translation is enabled with
`COMPAT_BLOCK_READS=per-axis-mip0` and `COMPAT_CLIENT_ABI=axis-st-v1`; the MPS SIFT logical-SIMD32 pass with
`COMPAT_LOGICAL32=mps-sift-32x1x1`, which asserts a 32x1x1 dispatch rather than enforcing it. Everything is off by
default. Use a fresh private shader cache whenever a translation changes.

### Replay runtime

Host tests and controls compile shaders through a Rosetta replay runtime: copies of OCLP's MetalOld, the 3802/31001
compilers and the HD 4000 driver, prepared from an OCLP-patched System by `src/cache/shaders/lib/prepare.py` with
`src/cache/shaders/profiles/ivybridge.json` and driven by `src/cache/shaders/lib/harness.py` (sources in `src/cache/shaders/src`).
Nothing on the source System is modified.

### Without Xcode

The rows an installed image needs can be made on a Mac with no Xcode and no command-line tools (the user's Mac,
including an Intel Mac started from hao), with LLVM 15.0.7's `llvm-as` and `llvm-dis` in a folder (universal,
built from the 15.0.7 source with no code generators; Apache 2.0 with LLVM Exceptions):

```sh
make SYSTEM OUT --work WORK --paths profiles/metallib-repairs-golden-gate.txt --llvm-bin LLVM_BIN
make assembler ASSEMBLER                      # once, where Xcode is: the x86_64 helper assembler (assemble.c)
make runtime-build SPLIT OUT --llvm LIBLLVM_3802 --compiler ICBE --assembler ASSEMBLER
```

`--llvm-bin` (or `HAO_METAL_LLVM`) uses the pinned LLVM 15.0.7 tools built by
`src/metal/llvm/metal-llvm`. The `golden-gate` and `legacy-sync` paths assemble directly.
The hello `rewrite` path uses `opt` instruction combining with floating-point
reassociation withheld to match the Metal linker, then `llvm-as`; it preserves
the container and checks reachable metadata. Runtime extensions use the prebuilt
`assemble` helper with the pinned legacy LLVM library from OCLP.

`src/metal/llvm/arch-gate` compares both architecture outputs with Xcode-produced
reference modules while denying Xcode tools. Its result records module equality
separately from byte equality. Build records use `.hao-source` in a frozen kit.

## Controls

These commands build Apple GPU controls on the host and, where noted, fixtures to run on the HD 4000; each writes
`build.json` with source, toolchain and input hashes. Native runs print the library name before each JSON result.

| Command | Checks |
|---|---|
| `make winograd-check OUT` | Winograd matrix and sample-offset lowering against Apple's operations. |
| `make collective-check OUT` | Collective helpers against Apple builtins; `intel/` fixtures for native runs, verified with `collectives/verify.py`. |
| `make quad-check OUT`, `make quad-verify --data --outputs --log --report` | Quad shuffle/XOR/broadcast helpers, bit for bit. |
| `make block-read-check OUT`, `make block-read-verify ...` | The diagnostic block-read expansion. |
| `make translation-native-runtime OUT --runtime --payload` | A private native compiler copy for translation controls. |
| `make translation-block-check OUT`, `make translation-block-verify ...` | Per-axis block-read translation against Apple output. |
| `make mps-sift {build,reference,native,inputs,compare,width8,logical32,compile}` | MPSImageSIFT multifetch replay on recorded dispatches (`mps-sift/`). |

On Apple silicon hosts every x86_64 binary is ad-hoc signed as it is built: unsigned ones hang in exec.

## Verify

```sh
python3.14 -I -B -m unittest discover -s src/cache/metallib/lib
```

Tests that need Apple binaries are skipped unless `METALLIB_RUNTIME` (a prepared replay runtime),
`METALLIB_DEPLOYMENT_PAYLOAD` and `METALLIB_DEPLOYMENT_LIBRARIES` name them. To check a rebuild, compare its
`SHA256SUMS` with the selected artifact's.

## Limitations

- Successful compilation does not prove correct pixels. GPU results are checked per helper and per kernel family,
  not for every application workload; performance is not measured.
- Known remaining failures: texture atomic max, imageblocks that no function constant guards, rasterization-rate coordinate mapping, indirect
  visible-function tables, CoreRE manual vertex fetch, and MPSImage multifetch block reads in the image.
- Not lowered for shaders compiled at run time (27's metal27 route refuses them with a failed compile, and the device
  reports none of the features): 64-bit atomics, texture atomics, `critical_section`, `bfloat`, pull-model
  interpolation (`interpolate_at_*`), multisample array textures, simdgroup_matrix kernels the Intel compiler builds
  narrower than 32 lanes (every one that multiplies: a cross-lane operation caps the width at 16).
- OCLP's runtime compares float `compare_exchange` operands converted to integers (`fptosi`), not by bit pattern; on
  the metal27 route the stand-in sends the i32 form instead ([adapter](../../adapter/README.md)).
- The compiler-entry translation runs only in private test processes; the image installs only the offline repairs.
- The all-0 / all-1 function-constant specializations used by host sweeps are diagnostic controls, not a claim about
  every application's constants.

## Revisions

- r61 2026-12-01 `metallib-repairs-golden-gate.txt` adds CoreImage's `default.metallib` (the depth-effect kernels `compute3DCoefficients`, `compute4DCoefficients`, `computeInverted4DGuideCovarianceMatrix`), HDRProcessing (7 tone-mapping kernels) and the iOSSupport VFX library: modules mixing 16- and 32-bit read coordinates, and depth, cube and 1D sampler-form reads. Unrepaired, the 3802 backend aborts on the first two ("Inserted value type doesn't match aggregate type") and the 31001 downgrader crashes on the third; with 27's Metal that ends MTLCompilerService. Host sweep of every kernel through the replay runtime (compat.dylib inserted, constants all 0 and all 1): CoreImage 3 failing kernels of 60, then none; HDRProcessing 7 of 160, then none; iOSSupport VFX 46 of 366, then 14 (ray tracing, `cull_particles_simdgroup`, `vfx_ssao_trace`, `doughnut_bokeh`, `vfx_back_buffer_copy`), no new failure. The eleven earlier libraries are byte-identical. Not run on the target.

- r60 2026-11-22 The portable hello path assembles AIR and runs instruction combining with reassociation withheld, replacing the Metal frontend/linker. Portable inlining preserves the AIR triple around target-independent LLVM passes.

- r59 2026-11-16 runtime-build signs the repaired iCBE.dylib through `lib/adhoc_sign.py`: codesign, then the signature's reserved space trimmed to macOS 27 codesign's size and the page hashes refreshed. macOS 26's codesign reserved about 18 KB more, so the row differed on a Tahoe Mac. Output on a macOS 27 Mac unchanged (row d0f0f4e3).
- r58 2026-11-16 translation-build links gpu-client.dylib and compat.dylib with a fixed install name (callers set the real one), so the output folder no longer changes their header size and UUID: the same source gives the same bytes in any folder. Code unchanged; the metallib repairs are unaffected.
- r57 2026-11-13 Rows without Xcode: `make --llvm-bin` (or `HAO_METAL_LLVM`) runs the AIR tools from a bundled LLVM 15.0.7 (`lib/toolchain.py`) and refuses Xcode-only tools; `make assembler` + `runtime-build --assembler` replace the clang step; build records take the commit from `.hao-source` when there is no `.git`. Default (xcrun) output unchanged. 26B131 golden-gate profile through LLVM: all 5117 functions of the 11 libraries identical (3901) or the same module under Apple's metal-objdump (1216); runtime-build with the prebuilt assembler byte-identical to the row.
- r56 2026-11-12 `read_sampler.py` also converts cube and 1D sampler-form reads (no offset operand; only the builtin sampler is dropped). The 31001 downgrader crashed on them (SceneKit `texturecube_copy_kernel`, used for every cube-map environment, and `adaptative_lum`), so SceneKit failed to build those pipelines and divided by zero in `dispatchOnTextureCube`; VFX and CoreRE have the same reads. A SceneKit scene with a cube-map environment, shadows and SSAO renders on the HD 4000.
- r55 2026-11-12 `metallib-repairs-golden-gate.txt` adds SceneKit (`default.metallib`, macOS and iOSSupport): the 31001 downgrader crashed (libLLVM_real+0x7f02a9) on its depth sampler-form reads when SceneKit drew; 40 of 339 functions repaired in each. SceneKit Quick Look still crashes there with both installed; only the repaired library is mapped, so the remaining requests are shaders compiled at run time (compat.dylib runs after the downgrader).
- r54 2026-11-11 `metallib-repairs-golden-gate.txt` adds VectorKit (`default.metallib`, `metal_libraries/AlloyCommonLibrary.metallib`) and VFX, which OCLP otherwise leaves as its 26.0 copies (27.2 VectorKit asks for `Icon::shadow_vertex` and other functions they lack). `legacy_sync.py` also converts `air.atomic.*.xchg` (27.2 VFX `particle_fill_grid` crashed IGIL's uniform analysis).
- r53 2026-11-11 Profiles name Golden Gate's libraries for any 27.x build (`metallib-repairs-golden-gate.txt`, new `hello-golden-gate.txt`); outputs record `SOURCES` and `system_build` so installers can refuse a library they were not made from; a listed library missing from SYSTEM stops the build.
- r52 2026-11-10 Initial public release.
