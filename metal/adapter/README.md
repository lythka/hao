# metal-adapter

Lets macOS 27's own x86_64 `Metal.framework` (27.2.1 26B131: 383.1; 27.3 26C62: 384.7) drive the Intel HD 4000
(MacBookPro9,2) through OCLP's legacy compilers and driver, instead of OCLP's `MetalOld` + our
[metal-wrapper](../wrapper/README.md). The fallback, and what every image ships today, is still the wrapper. Both
builds are pinned ([inputs.json](inputs.json) `x86_64_cache`/`metal27` for 26B131, `builds` for 26C62); the build is
picked by the cache's UUID, and one shim (byte-identical from either build) serves both.

**Status (2026-12-01): experimental, opt-in, for v0.0.2** ([golden-gate-metal27](../../../patches/golden-gate-metal27/README.md),
pack `metal27`, never detected, in no set; v0.0.1 ships on OCLP's Metal). Its first boots as the system's Metal
(2026-11-30) aborted WindowServer in 27's type-15 reply handler; the stand-in now gives 31001 the specialized name
(below), which the host replay shows fixed. The installed build's
shim is `/System/Library/Frameworks/Metal.framework/Versions/A/libHaoMetal.dylib`, beside Metal27, which re-exports it
by that absolute path (every Metal client reads and maps that folder, 27's own compiler service among them: Compiler-service
sandbox, below); it weakly loads the Live Text runtime, and the stand-in binds metal-compiler-compat's repairs into 3802
(`attach_compat`). Before that: **a test bundle, and a dev-only installed trial.** The test bundle loads 27's Metal with `DYLD_FRAMEWORK_PATH`
inside a sandboxed test process; nothing on the system is changed. Compute is proven on the target (r2); render
aborted on the target in r3 (27's reflection reader, reached through the image's `libmetal-framebuffer` hook); r4
fixes that, and compute, render and reflection pass on the target with it. `make.py installed` builds the same pieces
for the whole system (every process, WindowServer included); the opt-in recipe
[golden-gate-metal27](../../../patches/golden-gate-metal27/README.md) (pack `metal27`, opt-in, in no set)
installs them.

| Piece | Source | What |
|---|---|---|
| Metal27 | (input) | 27's own x86_64 Metal, cut from a pinned build's Rosetta dyld cache (26B131 or 26C62) with [src/host-tools/cache-dylib](../../host-tools/cache-dylib/README.md), under Apple's install name, plus `LC_REEXPORT_DYLIB` of the shim ([src/add_reexport.py](src/add_reexport.py)) |
| `libHaoMetalShim.dylib` (installed: `libHaoMetal.dylib`) | [src/shim.c](src/shim.c), [src/selectors.m](src/selectors.m), [src/ivars.inc](src/ivars.inc), `layouts.inc` (generated at build) | the 72 ivar offsets and 31 superclasses the pinned OCLP drivers and compilers bind from Metal (Driver ABI, below); a `copyAndNullifyRefsInDescriptor` stub; the `isInternalBuild` flip; the private descriptor structs a driver reads, in the layout of the Metal it was built for (MetalOld 306 for the HD 4000 driver, Metal 263.8 for OCLP's 12.5 drivers), picked by the calling driver's image; the selectors 27's Metal sends to the driver's objects that the driver does not answer (Selectors, below) |
| compiler stand-in | [src/standin.c](src/standin.c), [src/airpass.c](src/airpass.c), [src/native.c](src/native.c) | `MTLCompiler.framework/Versions/{32023,32024}/MTLCompiler`, the in-process compiler 27's Metal `dlopen`s; routes a 3802 plugin's requests to OCLP's 31001 and 3802, translating 27's AIR forms the legacy compilers cannot take, and any other plugin's to 27's own MTLCompiler (Native route, below) |
| native route files | [native.py](native.py) | 27's own MTLCompiler of each version cut to `Versions/3202x/Libraries/MTLCompilerOS.dylib`; the IOKit re-export that replaces OCLP's `impostor.dylib` in each 12.5 MTL driver |
| test program | [src/test.m](src/test.m), [src/kernels.metal](src/kernels.metal), [src/render.metal](src/render.metal) | one compute kernel checked against a CPU reference, or one offscreen draw read back pixel by pixel |
| `q2log.dylib` | [src/q2log.c](src/q2log.c) | passive: echoes LLVM/MTLCompiler `os_log` faults to stderr, private strings included |
| runner | [run.sh](run.sh) | the target run: manifest check, one sandboxed process per case, summary |
| builder | [make.py](make.py), [inputs.json](inputs.json), [abi.py](abi.py) | the bundle; the host replay runtime; the descriptor layout table |
| user's Mac | [on-mac](on-mac) | Metal27 of the installed build, made from the user's own 26B131 cache (Python and codesign) |
| host replay | [host-replay.sh](host-replay.sh), [host-control.sh](host-control.sh) | the bundle against the fake HD 4000 (or another replay driver); the same under MetalOld, with its requests captured |
| installed trial | `make.py installed` | Metal27 (the bundle's file), and the installed builds of the shim and the stand-in, as System files |
| reply seed | [replyseed.py](replyseed.py), [recorded.py](recorded.py), [tests/recorded](tests/recorded) | the compile-reply seed of an image, keyed as its installed service keys; the recorded-request suite (Compile-reply cache and seed, below) |

## How it works

1. **Where compiles run.** 27's Metal compiles through `MTLCompilerService` (XPC) unless
   `MTLEnvVarAggregator::isInternalBuild(false)` is true and `MTL_MONOLITHIC_COMPILER=1`. 27.2.1's own x86_64
   service picks its compiler by the request's LLVM version (32023 → `MTLCompiler.framework/Versions/32023/MTLCompiler`,
   32024 → `Versions/32024`, anything else aborts), `dlopen`s it and calls the four entry points below with the
   request bytes it received: with the stand-in at those paths, compiles run out of process, as Apple ships them.
   The installed build uses that path. The in-process compiler is for the test bundle and the host replay: the shim
   (with `HAO_METAL27_INTERNAL=1`) writes the function's cached answer and its guard, both in Metal27's `__DATA_DIRTY`,
   located from the function's own RIP-relative loads. It refuses (exit 70) unless the instruction pattern matches
   exactly once in Metal27's `__text` (26B131: at +0x1a72d8, 26C62: at +0x1a7304; the offset is not used), the only
   Metal loaded is a pinned build's Metal27 (by UUID), and `MetalOld` is not loaded. No code is patched.
2. **The stand-in.** 27's in-process connection `dlopen`s `MTLCompiler.framework/Versions/32023/MTLCompiler` and
   calls `MTLCodeGenServiceCreate/Destroy/SetPluginPath/BuildRequest`, the four entry points OCLP's 3802 also
   exports. `DYLD_FRAMEWORK_PATH` makes that the stand-in, which routes as MetalOld does:
   - plugin-bound type 1 (backend): 27's AIR → OCLP 31001 downgrade (a type-7 request in 13.2.1 framing, built from
     a template with 27's function name and module spliced in) → 27's own request with the downgraded module →
     OCLP 3802 + the Intel plugin. 3802 accepts 27's type-1 header as it is. A render pipeline is two such
     requests, fragment then vertex; nothing else differs from compute.
   - 3802's reply, in 27's reflection layout. The reply is a list of sections (u64 count; per section u64 type, u64
     size, data, padding to 8); type 2 is the stage's reflection (`MTLPSBIN`, version 0x10001), which 27's Metal
     parses only when the pipeline asks for reflection (`MTLPipelineOptionArgumentInfo`). For a vertex or compute
     function (Metal's input-stage reader) 3802 writes, after the arguments and the stage-input attributes, a second
     table (u32 end, u32 count, 36 bytes per entry) that MetalOld 306 reads or skips by its end offset. 27's reader
     (383) has no such table: it reads the next u32 and the trailing data where the table starts, then aborts because
     it did not end at the blob's end. The stand-in cuts that table out (and shrinks the section) when the blob's
     whole tail checks: an end offset pointing at the table, the table's end = its start + 8 + 36 × count, and the
     trailing length ending the blob exactly. Fragment blobs are the same for both readers and are left alone.
     `HAO_STANDIN_REFLECTION=0` turns it off (A/B).
   - 27's serialized vertex descriptor in 3802's layout. A post-tessellation vertex function's vertex descriptor and
     a kernel's stage-input descriptor travel in the request (header words 6/7); 27's Metal writes 16 bytes per buffer
     layout (a fourth u32 after the stride, 0), MetalOld and 3802 12 (buffer index and step function, step rate,
     stride). With two or more layouts 3802 read the second stride from the step rate ("Vertex buffer stride is not a
     multiple of 4 bytes": CoreRE's vsRealityPbrOpenSubdiv, control points and per-patch data in two buffers; a kernel
     with two stage-input buffers alike). The stand-in writes each layout in 12 bytes; the record is then MetalOld's
     byte for byte (host control, the same pipelines). A nonzero fourth word is refused. `HAO_STANDIN_LAYOUTS=0` sends
     27's form (A/B).
   - AIR translation and check ([src/airpass.c](src/airpass.c), with the C API of 27's own GPUCompiler 32023
     `libLLVM.dylib`). Before the downgrade, on 27's module:
     - sampler-form texture reads (since the macOS 26 target every `air.read_{texture,depth}_*` takes the builtin
       read sampler and an offset): 31001 lowers them for 2d, 2d_array and 2d_ms and ends the process on 1d,
       1d_array, 3d, cube, cube_array, depth_2d, depth_2d_array, depth_cube and texture_buffer. Each becomes the
       declaration 27's toolchain writes for the macOS 15 target (sampler and constant-zero offset dropped); a
       nonzero offset or another sampler leaves it as it is. 113 of 262 of 27.2.1's metallibs outside the AGX
       bundles contain sampler-form reads; among their shapes 3d, cube, depth_2d and depth_2d_array.
     - `air.atomic.fence(flags, order, scope)` (void) becomes the runtime's `i32 (flags, order, scope, i1 false)`:
       linked against the three-operand form 3802 faulted.
     - `sample_compare` with gradients (2d, 2d_array, cube, cube_array): 27's level form of the same shape at
       lod = max(log2(rho), min_lod_clamp), rho = max(|dPdx * size|, |dPdy * size|) from the level-0 size (a cube
       face scales by width / (2 |major axis|)). The HD 4000 sampler has no compare-with-gradient message: the
       runtime's grad blocks end 3802 ("Cannot select").
     - `os_log`: every call of a void variadic function that calls `air.os_log` is removed with that function (the
       message is dropped, as on a queue without a log state); 3802 faults on the variadic body.
     - multisample array textures: refused (a failed compile naming the function). 31001 asserts on a
       texture2d_ms_array read and 3802 cannot select a depth2d_ms_array read, in the macOS 15 target's form too.
     - float compare-and-exchange (`atomic<float>` `compare_exchange_weak`; the global and local, weak and strong
       declarations): OCLP's runtime blocks convert the expected and desired values to integers (`fptosi`), compare and
       store those, and convert the old value back, so 1.5 is stored as the bits 0x00000001. MSL compares and
       exchanges the bits. Each call becomes the i32 form on the same memory (operands and result bitcast), which
       31001 lowers to the runtime's integer blocks. This host's GPU gives MSL's results for 27's form and the
       translation alike (tests/cas_gpu.m: a compare-and-exchange add loop, -0.0 against +0.0, a NaN against its
       own bits); no system library of 27.2.1 uses it.
     - threadgroup globals of type i1: LLVM's global optimizer gives a threadgroup bool set to one value at a time
       the type i1 with an initializer (CMImaging's `tgValid`), and the Intel backend cannot select the 1-bit store
       ("Cannot select: store<ST1>", the process ends). Each becomes an i8 global with no initial value, as 27's
       compiler emits an unshrunk threadgroup bool (with a constant initializer 3802's own optimizer shrinks it
       again); stores write the zero-extended value, loads truncate.
     - a value written at a lane known only at run time into a vector of 8- or 16-bit integers (`v[i] = x` on a
       `ushort4`, `uchar3`, `bool4`; CorePhotogrammetry's radix sort counts digits in a `ushort4`): the Intel backend
       lowers the dynamic `insertelement` to a whole-vector select it cannot select ("Cannot select: v4i16 =
       IGILISD::SELECT", the process ends); 32-bit and half vectors compile. Each such insert becomes one compare
       and one scalar select per lane, the lanes put back at constant indices (an index outside the vector leaves
       it unchanged, where LLVM gives poison).
     - the generic address space (8; MSL 4's `this` in a member function declared without an address space, which
       27's compiler reaches with an `addrspacecast`): the legacy compilers have no such space ("Cannot select:
       load<(addrspace=8)>"). When every pointer into it comes from a private pointer, it is the private space:
       the module's text drops `addrspace(8)` and the casts become bitcasts. A pointer from device, constant or
       threadgroup memory in it is refused.
     - forms that ended the Intel compiler's process in the census, each reduced to the form that does
       (tests/air/crash_*; src/airpass.c, end of file):
       - atomics: 27's take a memory-flags operand the runtime's blocks lack (3802 links the call through a cast;
         IGIL's uniformity analysis ends the process on an exchange: CoreOCModules' voxel hashing). Calls with flags 0
         and relaxed orders get the legacy form (the flags operand dropped, as metallib's legacy_sync does for the
         repaired libraries). A float exchange (its block uses an intrinsic the backend cannot select) becomes the i32
         exchange of the same bits.
       - in a vertex or fragment function, a constant-space pointer compared with null (MetalTools' ICB validation,
         CoreRE's fsRectLightSpill: the backend ends the process legalizing it): compared on the pointer cast to
         device space.
       - a float (vector) store below 4-byte alignment (packed structs; SceneKit's bezier deformer): IGIL split it
         with integer operations on the float ("Broken function found"); one byte store per byte instead.
       - a sample or gather whose offset is known only at run time (PortraitFilters' cube erode/dilate,
         CoreRE3DGSFoundation's ComputeRefinementWeight) with a constexpr sampler that reads one level: the offset is
         added to the coordinate (pixel coordinates; divided by level 0's size in normalized coordinates without a
         mip filter) and the offset operand is zero. A sampler parameter of an internal function counts when every
         call passes such a sampler of the same kind (QuartzCore's simple_rim_*: a helper sampling a disc of run-time
         radius; 3802 failed without a message).
       - in a vertex or fragment function, private memory of one or two 16-bit lanes (i16, half, and their 2-vectors)
         indexed at run time (CoreRE's vsSdfFont, a ushort2 corner table; the backend ends the process loading it, or
         "Cannot select" a 16-bit extending load; kernels compile it): held in 32-bit lanes (stores zero-extend, loads
         truncate; a scalar's load volatile, else the backend narrows it back).
       - in a vertex or fragment function, a 64-bit shift by an amount known at run time, in the module or in the
         runtime's float to 64-bit integer blocks (MagnifierSupport's person fragments, "Cannot select: shl_parts";
         kernels compile it): done on 32-bit halves; such a conversion becomes the block's own computation with that
         shift.
       - in a fragment function, a byte store at the buffer plus a fragment input (a flat integer, `[[sample_id]]`,
         `[[primitive_id]]`; CoreRE's fsFragmentQuery): 3802 builds the byte's compare-and-exchange loop in the
         register holding the address, there the pixel shader's input register, which IGIL does not let it write
         (the compile fails without a message). The input is copied first (`air.max.u.i32(q, 0)`, which LLVM does not
         fold), so the address is a temporary (tests/bytes_gpu.m: 27's results byte for byte).
       - refused: a sample or gather whose texel offset is known only at run time with a sampler that is not a
         constexpr one reading one level (CoreRE's fsOverdrawHeatmap, the viewport index as offset with a mipmapped
         sampler) whose value comes from outside the function's own arithmetic (an argument, a load, a call that is
         not arithmetic): the sampler message takes the offset as an immediate, and the level it counts texels in is
         the hardware's choice. An offset built from constants and loop counters alone is left to 3802, which unrolls
         such loops into constant offsets (MPSImage, AvatarKit, VFX, MetalFX, VectorKit, Chess: 260 such functions
         compile).
       On this Mac's GPU every probe's translation gives 27's own results byte for byte (tests/crash_gpu.m: kernels,
       and a render pass whose fragment writes a buffer; float to 64-bit conversions with values in range, where
       27's and the Intel runtime's results are defined alike; run-time offsets with a normalized linear sampler on a
       13x7 texture). With repeat or mirrored_repeat addressing and offsets past the edge of a non-power-of-two
       texture, 27's own build on this Mac's GPU departs from MSL's definition (offset added in texels, then
       addressing) while the translation matches a CPU computation of it (measured, 13x7, offsets ±5).
     - calls the runtime has no block for whose meaning is a plain operation here: `coherent(device)` loads and
       stores (`air.load.device_coherent`, `air.store.device_coherent`: MPSCore's and MPSNDArray's scans) become
       volatile loads and stores, as the runtime's own atomic load and store blocks are (the data port reaches device
       memory through the GPU-wide L3); MetalTools' `mtl.force_not_checked.load.*` (a load shader validation does not
       check) a load; a rasterization rate map's decoder (`air.map_screen_to_physical_coordinates`,
       `air.map_physical_to_screen_coordinates`: CoreRE, SceneKit, CoreComposite, Vista, SpatialConnect,
       CoreRE3DGSFoundation) the coordinate itself: the device answers `supportsRasterizationRateMapWithLayerCount:` NO
       and `newRasterizationRateMapWithDescriptor:` nil, so every pass it draws has no rate map, where physical and
       screen coordinates are the same.
     - `bfloat` (MLX's, Morpheus's and MPSNDArray's kernels): 31001 passes the type through and 3802's reader ends
       the process on it ("Invalid value"). Every bfloat becomes i16, its storage, and arithmetic on it is done in
       float: a load widens exactly (`zext << 16`), a store rounds to nearest even (NaN kept quiet; a subnormal
       flushed to zero when the module has `air.compile.denorms_disable`, as 27's compiler does), `fadd`, `fsub`,
       `fmul`, `fdiv` and `fcmp` run on the widened operands (float's 24 bits round the bfloat result correctly),
       `fneg` flips the sign bit, and a function declared with bfloat (`llvm.fmuladd.bf16`, `air.convert.*.bf16`)
       becomes its f32 version with the operands widened and the result rounded. Anything else on a bfloat
       (`frem`, an external function without `bf16` in its name, atomics) is refused with its reason. The module
       is printed with 32023's LLVM, rewritten line by line and parsed again in a new context (struct names kept).
       Results against 27's own compiler on this host's GPU ([tests/bfloat_gpu.m](tests/bfloat_gpu.m), every
       bfloat bit pattern): 1,245,184 of 1,245,184 output words equal with `-fmetal-math-mode=safe`; in fast math
       27's compiler contracts `a * b + c` into one rounding where the translation rounds twice (74 of 65,536).
     - `air.max_work_group_size` (`[[max_total_threads_per_threadgroup(N)]]`, MLX and Morpheus): the Intel plugin
       ends the process on any kernel that has it ("Encountered unsupported air.max_work_group_size", IGIL's kernel
       metadata reader). It promises dispatches of at most N threads per threadgroup, so the kernel compiled without
       it is correct for every such dispatch; the entry is dropped. N goes to the client in the reply: a 16-byte
       trailer after the kernel binary of the reply's driver section ("HAOMTPTG", u32 N, u32 1), past what the
       driver's decoder reads by the binary's own offsets. The HD 4000 driver answers `maxTotalThreadsPerThreadgroup`
       from the SIMD width alone (`-[MTLIGComputePipelineState storeCompilerOutput:]`: min(1024, SIMD width × 64))
       and consults neither N nor the descriptor's maximum; the shim's answer (selectors.m, below) is the least of
       the three.
     - refused before the downgrade, as a failed compile that names the function and the reason, what the HD 4000
       compilers cannot take at all (each ended the process):
       - ray tracing: a declared `air.intersect*`, `air.*acceleration_structure*`, `air.*intersection_function*` or
         `air.*intersection_query*` function. 31001's downgrade pass ends the process on GPUToolsReplay's
         intersectors, Eryx's and VFX's ray-traced passes; the runtime has none of them and the device answers
         `supportsRaytracing` NO. A specialization request (type 15) is checked for multisample arrays: 31001
         asserts on a `texture2d_ms_array` while it specializes (AppleMetalOpenGLRenderer's `dsTextureToBuffer`).
       - imageblock data in a fragment function (`[[imageblock_data]]` argument or result: tile memory, which no GPU
         of the device's family, Mac1, has): the Intel backend ends the process lowering most of them
         (`SelectionDAGISel::LowerArguments`, iCBE `DeclareOutput`, "Cannot select: f16 = fp_extend", "non-trivial
         scalar-to-vector conversion"); of the 49 such fragments of 26B131's libraries (census, every constant 0)
         36 ended the process, 10 failed and 3 compiled (CoreRE's `fsBreakthroughMeshStoreBreakers`), reading tile
         memory nothing on this GPU writes. One guarded by a function constant that is false is gone after
         specialization (VectorKit's).
       - a kernel's write to a texture it reads from device or constant memory (a texture held in an argument
         buffer, followed through GEPs, casts, phis and selects, into and out of aggregates such as
         `metal::texture2d`, into the parameters of the functions it is passed to and out of their returns, to an
         `air.write_*` or texture atomic): 3802 ends the process (`SelectionDAGBuilder::LowerCallTo`, MXI's tile
         packers) or fails ("Compilation failed", MetalOld's own route alike; CoreComposite's 18 copy and blur kernels
         that write it in a callee failed silently before the check followed calls). No lowering: the argument-buffer
         support binds such textures for reads only (metal/shims/argbuf: a typed UAV write through an argument-buffer
         handle is its open problem 4), so the write would need a writable binding the driver side does not make. Kernels sample textures and use buffers and samplers from argument buffers, and write
         textures they keep in their own memory (CCPortrait's).
       - what the device answers NO to, with that answer in the reason (census class `refused-device-feature`):
         indirect command buffers (`air.*_compute_command`, `*_render_command`; `supportsGFXIndirectCommandBuffers` and
         `supportsCMPIndirectCommandBuffers` NO: MetalTools' ICB support, Vista), tensors (`air.*_tensor*`;
         `newTensorWithDescriptor:` nil: MPSNDArray), simdgroup asynchronous copies (`simdgroup_async_copy`, events;
         Apple families NO: MPSMatrix, MPSNDArray), texture atomics (`air.atomic_*_texture_*`; Mac2 and Metal3 NO:
         MetalFX), and two Apple GPU forms with no HD 4000 form: shader validation's `air.get_private_data`
         (MetalTools) and block texture reads (`air.block_read_texture_*`, MPSImage). The runtime has no block for any
         of them; before, a failed compile named the missing block.
       - a fragment's `[[stencil]]` output (stencil export: CoreRE's `fsSFBStencilBreakthrough`, `fsSeparateStencil`,
         `fsMXIStencilAlpha`): Gen7's pixel shader writes no stencil value (stencil export came with Gen9) and 3802
         fails such a fragment without a message; dropping the output would draw a wrong stencil.
       - a call through a function cast to another parameter list (CoreRE's fsBlurTransparent: IGIL ends the
         process; which argument goes to which parameter is not defined), and in a vertex or fragment function a
         pointer loaded from device memory (MetalTools' ICB validation: the Intel compiler has no binding for it in
         those stages; metal/shims/argbuf covers pointers loaded from constant memory).
     Census of the 13 libraries that have either (GESS and CorePhotogrammetry MLX, Morpheus, MPSNDArray,
     CoreRE3DGSFoundation, CoreOCModules; 26B131 host replay): pipelines 9,718 → 12,297; bfloat refusals 2,269 → 0,
     max_work_group_size process ends 900 → 0; no function newly fails. 1,770 of what still fails there use
     `simdgroup_matrix::thread_elements()` (MLX's GEMM and attention, written for 32-lane SIMD groups).
     - simdgroup_matrix (8x8): 27's AIR types a matrix `<64 x T>`, but a lane's value holds only the lane's own two
       elements, at vector elements 0 and 1: `thread_elements()` is an `extractelement`/`insertelement` at index 0 or
       1, and arithmetic on the vector acts on those two. Lane l holds row (l & 16 ? 4 : 0) + ((l >> 1) & 3), columns
       (l & 8 ? 4 : 0) + (l & 1) × 2 and the next (measured on this host's GPU; MLX's `mma.h` computes the same). The
       runtime's blocks keep that layout (init, load, store; multiply_accumulate for every combination of float and
       half, a fused multiply-add per k in float as Apple's GPU rounds, all-half in half steps: bit for bit against
       this host's GPU in all 16 combinations), so modules pass as they are. The layout needs a 32-lane SIMD-group,
       and the Intel compiler picks the width per kernel: any cross-lane operation (`simd_shuffle`, `simd_broadcast`,
       a multiply_accumulate) gives at most 16 lanes, and register use less (host replay: 8 live floats compile at 32,
       16 at 16, 24 or more at 8). A kernel that calls a simdgroup_matrix block is a failed compile, naming the
       width, unless 3802 built it for 32 lanes (LargestCompiledSIMDSize of the execution-environment patch token of
       the kernel binary in the reply; a reply that does not read so is refused too). Kernels that only load, store
       and use `thread_elements()` compile at 32 lanes; none that multiplies does.
     A module with nothing to translate is passed on byte for byte. After the downgrade, every `air.*` function the
     module calls must be a block of the Intel runtime (`runtime.igil64.split`, `air.a.b` is `air_a_b`), and every
     `mtl.*` one (MetalTools' `mtl.force_not_checked.load.*`) one by its own name: 3802 ends the process on a name it
     cannot link ("LLVM ERROR: undefined reference"). A missing one, a module 32023's reader cannot read, and a loop
     that never exits with a branch inside it whose condition depends on more than constants or that holds a barrier (a block from which no return is reachable ending in a branch to two places:
     IGIL's uniformity analysis ends the process on it; with every function constant 0, MTLBVHBuilder's and
     MPSRayIntersector's binning loops step by 0; such a loop whose branches follow constants alone and that holds no
     barrier compiles, as MPSNeuralNetwork's LSTM kernels, and so does one without a branch) give a failed compile
     that names it.
     `HAO_STANDIN_AIR=0` turns both off; `HAO_STANDIN_RUNTIME` names another runtime file (tests). The runtime
     blocks 27's AIR calls are added by [metallib's air_runtime.py](../shaders/metallib/README.md).
     Host replay (r38 runtime with the extended split, metal-compiler-compat bound), 118 probe functions of 27's
     MSL (compute, fragment, every read shape): 106 compile, 12 are refused with a reason, none ends the process;
     before, of the first 103 (68 compute, 19 fragment, 16 read), 37 compiled and 66 ended the process
     ([tests/test_airpass.py](tests/test_airpass.py)).
   - plugin-less requests (3/13 source, 14 stitching, 15 specialization) → OCLP 31001. Type 3 and 13 options are
     read as 31001's driver reads them (blank-separated, `"…"` quoting, `\` escapes) and translated by class:
     27's options 31001 does not know, each a failed compile on 31001 ("unknown argument"), become what OCLP's
     MetalOld 13.2.1 sent for the same `MTLCompileOptions` property (`-fmetal-math-mode=fast|relaxed|safe` →
     `-ffast-math`, `-frelaxed-math`, `-fno-fast-math`, three different outputs from 31001), or are dropped when
     13.x had no spelling (`-fmetal-math-fp32-functions=fast`, `-fmetal-enable-logging`,
     `-fmetal-rtz-fp-conversion`, and `-fimplicit-invariant-position`, which 27's Metal sends only together with
     `-fpreserve-invariance`); `-fmetal-math-fp32-functions=precise` (13.x's fp32 functions are precise only without
     fast math) becomes `-fno-fast-math` and the math mode is dropped, in either order: at least the precision asked
     for, at the cost of speed; that, and a drop that changes what the caller gets (`-fmetal-enable-logging`;
     `-fmetal-rtz-fp-conversion`), is a unified-log line naming the option, every time; `-std=metalM.N` above 3.0 becomes `metal3.0`; with `HAO_FE_MODULE_CACHE` (test
     harness: run.sh's sandbox denies the user cache dir) the module cache moves, and the installed build keeps 27's
     path (Compiler-service sandbox, below); then every
     option must be one of 31001's own: [src/options31001.inc](src/options31001.inc), its clang option table read
     by [options31001.py](options31001.py) from the pinned `libGPUCompilerImplLazy.dylib` (`inputs.json`
     `options_31001`: 2,397 names), with `-active-platform=` (Mac Catalyst, read by 31001's Metal driver before
     clang). Any other option is dropped and the unified log names it; an option's own arguments (`-x metal`,
     `-working-directory "DIR"`) are not checked. Host replay (OCLP's 31001): each of the 8 options of 27 that
     failed compiles; the 9 distinct source requests of the capture set (94 captured, 27.2.1) compile before and
     after, every captured option kept.
     Type 15: 31001 reads 27's function-constant values as they are. MPS computes argument locations from them (a
     texture at index `MPSMaxBatchSize`, stored by the module's `air.static_init` constructor into the argument's
     location global), so a specialization with every constant 0 is refused as "texture argument … has invalid
     location (<0,1>)": 27's own compiler on the host GPU refuses the same specializations with the same text (280 of
     the census's 285); with every constant 1, 270 of the 285 make their pipeline on the host replay (census27).
     31001 alone cannot evaluate the two constructors of MPSNDArray's `NDArrayQuantizedMatmul{,_int8Affine}` ("cannot
     have global constructors"); both call a linked function. Type 15 also gets its
     specialized name (`MTLFunctionDescriptor.specializedName`, QuartzCore's shaders) moved: 27 puts the name's
     (offset, size) pair at header 0xa8, 31001 reads it at 0x88 (`getReadParametersFromRequest`), which 27 leaves 0.
     Without it 31001 returns the function under its own name, 27's reply handler does not find the specialized
     name, releases the function's library object while holding the object's lock, and aborts ("Unlock of an
     os_unfair_lock not owned by current thread": WindowServer at first boot). A type-15 reply that still lacks the
     name goes to 27 as a failed compile, not as a reply it would abort on. The test program's `HAO_FC_SPECIALIZED=1`
     specializes the `fc-*` cases that way (host: QuartzCore's 9 functions, CoreDisplay's GPUPass, the constants
     compute and render pipelines crash before, compile after).
     Type 14 (function stitching: `newLibraryWithStitchedDescriptor`, CoreImage's filters) gets 27's per-module
     `sahb` records (a 32-byte hash before each module's bitcode) dropped: OCLP's 31001 reads a module as `lprt`
     strings then `bitc`, and aborts the process on any other record (Language Chooser at first boot). The graph text
     is the same in both (src/cache/shaders/lib/capture_dag.py reads it), and 31001 does not read the records 27 adds
     after the modules (`smun`, `rcsa`, `mftp`, `dira`). A request whose layout is not recognised is not sent: the
     stand-in keeps it (the dump trigger folder when there is one, else `hao-metal27-PROG-PID-NNN.req14` in the
     process's `DARWIN_USER_TEMP_DIR`, else in `/private/var/tmp`) and answers it as a
     failed compile. `HAO_STANDIN_STITCH=1` sends 27's request as it is (A/B). Test cases `stitch` (a function
     graph), `stitch-kernel` (CoreImage's form: a kernel graph with the thread position, a texture and an early
     return; run and read back on the target) and `coreimage` (a CIContext render; target only: the host replay's
     device has no command queue): on the host the first two abort before and compile after.
   - Request types by 27's `MTLBuildRequestType` (32023's `MTLBuildRequestTypeToString` and `buildRequest`, the
     same in 26B131 and 26C62): the stand-in serves plugin-bound 1 (and 10, below) and plugin-less 3, 13, 14 and 15;
     every other request is answered as a failed compile (status 2) and sent to no compiler, whatever its binding:
     OCLP's compilers know no 19 and not 27's layouts of the others, and end the process on a module or record they
     cannot read. 3 `MTLBuildLibraryFromSource` is 13 (`…ToArchive`) without the archive, one handler and layout in
     32023: it gets type 13's options. 6 `MTLSpecializeFunction` and 11 `MTLStitchFunctionDagRequest` get 27's own
     answer ("request type is deprecated, use …ToArchive"), so 27's Metal sends 15 and 14. 2, 9 (ping), 12, 18 and
     above 19 are unknown to 32023 itself. The 5,011 captured requests of 27.2.1 (first boot, apps) are all served
     types (1, 10, 13, 14, 15). A plugin-bound request is downgraded by its record, not its type: header words 22-25
     name the function and an LLVM bitcode module inside the request; a type 1 without one is a failed compile.
     `HAO_STANDIN_TYPES=1` sends the other types as before (A/B), a plugin-bound one with a module downgraded first.
   - Function-stitching and dynamic-library metadata (`air.stitching_info`, `air.stitching_modules_signature`,
     `air.dyld_flat_table`, `air.dyld_lib_table`): none of the 513 distinct modules of the capture set (type 1, 10,
     14 and 15) carries any of them (27's Metal stitches from the graph text, and the HD 4000 has no dynamic
     libraries). Added to a captured WindowServer fragment function, all four pass through 31001's downgrade and 3802
     compiles it (status 0, a reply of the same size); the 12 distinct captured stitching requests compile.
   - 27.3 (26C62, Metal 384.7, MTLCompiler and GPUCompiler 32023.925.10): the request writers and reply readers the
     stand-in reads are instruction for instruction 26B131's (`MTLCompilerRequest`, `MTLCompilerFunctionRequest` and
     `MTLCompilerStitchingRequest::serializedRequest`, the monolithic connection's `BuildRequest`, the pipeline
     reflection readers; elsewhere in the compile path only register allocation, assertion line numbers and one
     outlined flag setter differ), Metal dlopens the same two MTLCompiler paths for the same four entry points,
     32023's request types are the same, the option strings Metal sends are the same, and the 47 symbols OCLP's
     `libLLVM_helper` imports from 32023 are all exported by 26C62's (no 26B131 export is gone). Host replay through
     26C62's own Metal27 (`make.py bundle` from 26C62's cache): every function of 26C62's 408 metallibs, 20,729
     pipelines, and none that made its pipeline through 26B131's Metal27 fails ([census27](../shaders/census27/README.md)).
     Not yet run on the target.
   - Type 10 `MTLStatelessBackendCompileRequest` (one function, no entry point) is served in one form: reflection
     only (option word bit 1) with a plugin, what `-[_MTLFunctionInternal returnType]` and `-arguments` of a
     stitchable function send (CoreImage's kernel reflection; Photo Booth's effects). 27's completion block releases
     the answer without testing it, so a failed request ends the client. It takes type 1's route: the module is
     downgraded by 31001 without the function loader (which answers "no entry point defined"), then 3802 answers.
     3802 knows no stitching reflection: its reply is an empty one (32 bytes), and Metal gives no return type and no
     arguments. Test case `stitch-reflect` (host: crash before, both calls return after). Not checked on the target:
     what CoreImage does with the empty reflection. Other forms of type 10 stay a failed compile.
   - Linked functions and function pointers ([src/fnptr.c](src/fnptr.c), before the AIR translation; the shim's half
     is [src/fnptr.m](src/fnptr.m), Selectors below). A pipeline stage is one type-1 request whatever the device
     answers for `supportsFunctionPointers` (host replay: the same bytes with the answer forced YES). Its header lists
     the stage's `MTLLinkedFunctions`: words 36/37 `functions` (visible: what function handles and tables may name),
     words 40/41 `privateFunctions` (bound by name), 56-byte records (name, bitcode, a 32-byte hash), each record a
     module holding that one function. The stage names a linked function through a declaration
     `NAME.MTL_VISIBLE_FN_REF` (section `air.externally_defined`; listed in `!air.visible_function_references` when
     the stage needs it), and reads a `visible_function_table` with `air.get_function_pointer_`, `get_size_`,
     `is_null_` and `get_null_visible_function_table`. The HD 4000 compilers have no indirect call, and every function
     a stage can call through a pointer is known when it is compiled, so:
     - every record's module is linked into the stage's (32023's `LLVMLinkModules2`), the linked functions made
       internal; the stage keeps its own triple, data layout and per-module lists (AIR version, language version,
       compiler, options, source: VFX's iOS-on-Mac library linked into a macOS 13 stage replaced its triple), and
       `air.visible_function_references`/`air.visible` go (31001's loader does not finish on a reference whose
       function is defined: host replay, a hang);
     - each visible function gets the index 1 + its place in the request's list (0: the null function); a table is
       a device buffer of u32, [0] its size, [1 + i] entry i's index; the table argument becomes a read-only `uint`
       buffer argument at the same location (the opaque table type gets the body `{ i32 }`);
     - a stage that only calls NAME gets the record's definition linked under the reference's name, so the linker
       pairs them and maps the record's struct types onto the stage's where their bodies match (an opaque one of the
       stage takes the record's body); where they do not (a library and its client built against two versions of a
       header: VFX's `system_treatment_parameters`, whose pointers point to structs with other fields in
       CinematicCommunication's, WeatherUI's and DynamicBackgroundPoster's custom shaders), the call through the
       linker's function cast becomes a direct call with those pointer arguments cast (parameter lists that differ only
       in pointer types of the same address space, the same return type): the same addresses, read by the callee
       with its own types, as Apple's compilers do. IGIL ends the process on a call through a function cast;
       airpass.c refuses any other;
     - a call of `NAME.MTL_VISIBLE_FN_REF` calls NAME directly; any other use is NAME's index; every indirect call
       becomes a call of a dispatcher per function type (a switch over the visible functions of exactly that type,
       the type's zero for any other index); NAME not linked is Metal's "unresolved visible function reference:
       NAME" when the stage lists it, else the null function (RenderBox's stitched fragments call a `custom_blend` they
       do not list and link only `custom_fn`); the address of a function linked only as private, and any other table
       intrinsic, is refused (a failed compile naming it);
     - the reply's driver section carries the visible names in index order after the kernel binary, before the
       threadgroup-limit trailer: the names (NUL-terminated, padded to 4), "HAOFNIDX", u32 the trailer's size, u32
       the count.
     Checks ([tests/test_fnptr.py](tests/test_fnptr.py)): tests/air/fnptr.metal's kernels (a table of one type, two
     tables of two types, taken addresses, a void function writing through its pointer, a private function, the
     table's size and null test, a private function whose parameter points to another version of a struct than the
     kernel's) lowered and run on this Mac's GPU with 27's own compiler, tables as buffers of indices: 8 of 8 checks,
     64 of 64 threads each; the same kernels with 27's own function pointers (linked functions,
     handles, tables): the same results ([tests/fnptr_gpu.m](tests/fnptr_gpu.m)). The two requests of the capture set
     that link functions (MPSNDArray's `ndArrayConvolution2D`, 10 private functions; a RenderBox fragment, 1) compile
     through 31001 and 3802 (status 0, 15,496 and 36,968 B replies); with 31001's own loader (`HAO_STANDIN_LINK=1`,
     the earlier route) the first ended the process in the Intel backend. `HAO_STANDIN_FNPTR=0` turns this off (A/B:
     linked functions only through `HAO_STANDIN_LINK`, otherwise the failed compile "unresolved visible function
     reference").
   - Language version: 31001's frontend knows `-std=` up to `metal3.0` (its option table; its headers test
     `__METAL_VERSION__` up to 300), so a request above 3.0 is clamped to 3.0. A source that only names a newer version
     compiles as 3.0 (`#if __METAL_VERSION__ >= 310` branches fall back); one that uses a construct of 3.1 or later
     (`bfloat` types, 3.2's and 4.x's additions, tensors) gets a compile error from 31001, a failed compile for the
     caller, not a crash, and its error text ends with a note naming the version the source asked for and the one
     it was compiled as (host: a `bfloat` kernel). 31001 cannot accept 3.1 constructs: neither its frontend nor its
     headers have them.
   - Source requests through 27's own frontend ([src/frontend27.c](src/frontend27.c), off by default:
     `HAO_STANDIN_FRONTEND27=1`, or the root-owned switch file `/private/var/db/hao/metal27-frontend27`; part of the
     reply key). A type-3 or type-13 request that asks for a language above 3.0 (`-std=metalM.N`, `macos-metal`,
     `ios-metal`) or for `-fmetal-rtz-fp-conversion` goes to 27's own MTLCompiler (`MTLCompilerOS.dylib`, the native
     route's file; `HAO_MTLCOMPILER_NATIVE` moves it) with 27's own bytes; every other source request keeps 31001 as
     above, and each request's route is logged. Its reply is 27's own library of 27's AIR, and each pipeline stage of
     it then takes the type-1 route above (AIR translation, function pointers, the downgrade, 3802). Two changes to the
     request: `-fmetal-math-fp32-functions=precise` turns a fast or relaxed `-fmetal-math-mode` (or none: 27's
     default is fast) into `safe`, as 31001's route compiles it with `-fno-fast-math` (27's frontend marks the precise
     calls and the module fast, and the downgrade keeps the marks); `HAO_FE_MODULE_CACHE` moves the module cache. A
     native failure is the answer, with 27's diagnostics: no version is lowered because a retry compiles. Without
     27's compiler the request is a failed compile that says so. `HAO_STANDIN_FRONTEND27=all` sends every source
     request (A/B).
     27's compiler and its frontend library (`libGPUCompilerImplLazy.dylib`) are files on disk, so dyld bound their
     weak LLVM references to OCLP's libLLVMs, loaded first: 9 of 9 captured source requests (26B131 capture set)
     ended in a fault (in `llvm::StoreInst` with 3802 loaded, in 31001's `PassManager::run` with 31001 loaded). The
     stand-in loads 3802 and 31001 first, then 27's compiler, and binds each pointer of 27's images into an OCLP
     image to the same name in 32023's libLLVM, libGPUCompilerImpl, the frontend library or 27's compiler, the name
     read from the OCLP image's export trie (OCLP's 31001 libLLVM keeps no symbol table): 9 moved, 0 left
     (`HAO_STANDIN_FRONTEND27_BINDS=0`: A/B).
     Host replay, 26C62 (its Metal27 and `MTLCompilerOS`, the host's GPUCompiler) and 26B131: the 9 captured source
     requests compile through the bridge (with `=all`; 1 of them, Photo Booth's Core Image source at `metal4.0` with
     `CIKernelMetalLib.h`, takes it with `=1`); 26C62's own frontend alone (its GPUCompiler cut from its cache, its
     frontend library and headers) takes the 9 unchanged. [tests/frontend27_probe.m](tests/frontend27_probe.m) cases
     ([tests/test_frontend27.py](tests/test_frontend27.py) `Replay`), each from an empty reply cache and again from
     the kept replies: a 4.1 kernel storing `__METAL_VERSION__` stores 410 and takes its `>= 410` branch (300 and the
     other branch with the switch off); bfloat kernels make their pipelines (the switch off: 31001's error); a
     library holding a kernel with a texture atomic gives its other kernel a pipeline and refuses that one with the
     reason; a texture atomic behind a function constant: false gives the pipeline, true the refusal; a linked
     function with a texture atomic refuses the caller's pipeline, an ordinary one gives it; precise fp32 functions
     reach 3802 as precise calls without fast math. The bfloat library's kernels (float to bfloat, bfloat to float,
     `a * b + 0.25` in bfloat steps, `bfloat4` scaling), as 27's frontend wrote them and as airpass.c translates them,
     on this Mac's GPU against a CPU model of MSL's bfloat ([tests/bfloat_model.py](tests/bfloat_model.py), exact
     arithmetic, ties to even, denormals off): 0 of 720,896 outputs differ for either (the two differ in 2,031 NaN
     payloads). On the HD 4000 itself: not run. Type 14 and 15: 27's own compiler takes the 257 distinct captured
     stitching and specialization requests unchanged (status 0, both builds), and so does the legacy route; nothing
     measured differs, so they stay on 31001. The `gpu-hd4000-metal27` pack does not carry `MTLCompilerOS.dylib`.
   - 31001's `libLLVM.dylib` links `libLLVM_helper.dylib` by a relative path. The stand-in loads the helper by its
     absolute path first, and retries the 31001 `dlopen` once with cwd `/` if that is not enough.
   - 31001 reads 27's AIR in every request type itself: its `getLazyBitcodeModule` hands the module to the helper's
     `fixIr`, which parses it with GPUCompiler 32023's LLVM, repairs it and writes it as 31001 bitcode (32023's
     `llvm::air::WriteBitcode31001ToFile`). dyld binds weak definitions by coalescing (the first loaded image that
     defines the name), and OCLP's 3802 `libLLVM.dylib`, loaded first, defines many of the same LLVM names for its
     own layout. On 26B131 three pointers landed in 3802: the helper's `SymbolTableListTraits<GlobalVariable>::
     addNodeToList` (32023's) and `Function::getFunctionType` (the helper's own weak definition), and 32023
     `libGPUCompilerImpl`'s `addNodeToList`; `fixIr` then corrupted any module it added a global to (a constant
     sampler) and 32023's writer faulted. After 31001 is loaded, the stand-in reads every 4-byte-aligned 8-byte value
     of every section of the `__DATA*` and `__AUTH*` segments of the helper and of 32023's `libLLVM` and
     `libGPUCompilerImpl` (a bound pointer can be in `__got`, `__data` or `__const`, by chained fixup or bind opcode;
     4 is the smallest chained-fixup stride). A value at the start of a symbol of an OCLP compiler image
     (`Versions/3802/`, `Versions/31001/`, the helper excepted) is bound to the same name's definition in 32023's
     `libLLVM`, else `libGPUCompilerImpl`, else the helper (`helper_binds`; the name is the target's, by `dladdr`).
     A value inside an OCLP data segment (a vtable's address point) moves with its offset. A second, independent
     walk then counts every value still pointing into a loaded OCLP image: at a symbol's start or inside a data
     segment. Values inside OCLP code but not at a symbol's start are counted apart: data constants that fall in
     that address range (0 to 95 per run on the host, by where ASLR puts the images; no binding points into the
     middle of a function). 26B131: 3 moved, 0 left. `HAO_STANDIN_HELPER_BINDS=0` turns it off (A/B).
   - Service creation, destruction, the plugin path and every request run under one lock.
   - Dumps without an environment variable (WindowServer inherits none): when `/private/var/db/hao/metal27-dump`
     exists, is a directory owned by root and is not writable by others (or is sticky), every process writes its
     first 200 requests and replies there as `PROG-PID-NNN.TAG` and one line per step to `PROG-PID.log`: start
     (type, thread), the compiler's reply (thread, caller's stack range, the reply's stack pointer and whether it is
     on the caller's stack, status, timings), delivery to 27. For WindowServer (`_windowserver`), make it group
     writable: `mkdir -m 0770 DIR; chgrp _windowserver DIR`. Absent: nothing is written. `HAO_STANDIN_DUMP` keeps
     its own layout (`NNN.TAG`, `log.txt`, no cap). WindowServer's sandbox (`com.apple.WindowServer.sb`) lets it read
     the folder's metadata but write only temporary folders, and MTLCompilerService's only its own temporary folder:
     a process that cannot write there writes `hao-metal27-PROG-PID-…` to its `DARWIN_USER_TEMP_DIR` instead (the
     service: `/private/var/folders/…/T/com.apple.MTLCompilerService/`), else to `/private/var/tmp`, and every log line
     also goes to the unified log (`log show --predicate 'subsystem == "org.hao.metal27"'`).
   - OCLP's 3802 and 31001 run each request on a stack of their own (`split_stack_call`: an 8 MB `mmap`, unmapped
     when the call returns) and call the reply block there. MetalOld got its replies over XPC. The stand-in takes
     each reply with its own block, copies it, and calls 27's reply handler after the compiler returned, on the
     calling thread and its own stack (and waits if a reply has not arrived; none seen; `standin_harness send`,
     real 31001). This did not change WindowServer's first-boot abort, which was the specialized name (above).
   - One request at a time (a recursive lock): 27's Metal compiles from several threads, and OCLP's services were
     written for `MTLCompilerService`, which serializes.
   - **Native route ([src/native.c](src/native.c)).** OCLP runs Broadwell, Skylake and its 12.5 AMD drivers on the
     OS's own MTLCompiler. Per compiler service, at `MTLCodeGenServiceSetPluginPath`, the stand-in reads the plugin
     file's load commands (nothing is loaded): a plugin that links `GPUCompiler.framework/Versions/3802` (OCLP's HD
     4000 and Haswell `libMTLIntelCompilerPlugin`) keeps the 3802 route above, unchanged; any other plugin (12.5's
     `libMTLIGCCompilerPlugin` for Broadwell and Skylake, `AMDShared`) gets a service of 27's own MTLCompiler of the
     stand-in's version, at `Versions/3202x/Libraries/MTLCompilerOS.dylib` ([native.py](native.py) cuts it from the
     build's own cache under that install name: the stand-in holds Apple's path). That service then takes the
     service's requests, plugin-bound and plugin-less, as 27's Metal sent them (27's AIR, no downgrade, no reply
     cache), not serialized by the stand-in. A plugin file that cannot be read keeps the 3802 route; a plugin for
     27's compiler when that compiler cannot be loaded fails `SetPluginPath` and every request of the service (no
     other compiler gets them). The service table is a list (no capacity) under a lock held only to find, add or
     retire an entry: 27's compiler and 27's reply handler run with nothing held, so a handler may compile again or
     make a service on another thread; each call holds a reference to its service, and `MTLCodeGenServiceDestroy`
     during a build (or before a reply that comes after `BuildRequest` returned) destroys the native service after
     it; a request's handler gets the first reply only. Measured with 27's own compiler (26C62 and 26B131, 32023 and
     32024, a type-13 request; the reply handler waits for another thread's `MTLCodeGenServiceCreate`): before, the
     handler waited out its 5 s and the compile took 5.56–5.58 s; now the other thread's call returns at once and the
     compile takes 0.55–0.56 s.
     Plugin-less requests a service sends before it names its plugin (a library from source) still go to 31001 when
     OCLP's 3802 is installed; without it, `MTLCodeGenServiceCreate` makes a native service at once and every
     request is native. `HAO_STANDIN_NATIVE=0` turns the route off; `HAO_MTLCOMPILER_NATIVE` moves the compiler.
     27's compiler takes a 12.5 plugin through its classic interface (`MTLCompilerBuildRequestWithSerializedBitcode`;
     the IGC plugin has `AIRNTInit` but none of the `AIRNTEmit*` and `…WithModuleRef` entry points, so 27's AIRNT
     mode stays off), and its plugin check needs the path under `/System/Library/Extensions/` (or
     `/System/Library/PrivateFrameworks/`, `/Library/GPUBundles/`), inside a `.bundle` or `.framework`, and
     `gpu_bundle_is_path_trusted` (libsystem_sandbox) to answer 0, as for the 3802 plugin's IGIL.
3. **Descriptor structs.** A driver asks a descriptor for its private struct (`-_descriptorPrivate`,
   `-descriptorPrivate`) and reads fields at the offsets of the Metal it was built for, its donor: MetalOld 306 for the
   11.7.10 HD 4000 driver, Metal 263.8 for OCLP's 12.5 Intel and AMD drivers (`inputs.json` `driver_abi`). Between
   306 and 27 three of the structs the HD 4000 driver reads changed: `MTLRenderPipelineDescriptorPrivate` (16 bytes
   inserted before `textureWriteRoundingMode`, the flag bitfield repacked: 0x100 is now the vertex function, not the
   vertex descriptor), its colour attachments' `MTLRenderPipelineAttachmentDescriptorPrivate` (one 64-bit bitfield,
   every field moved: pixel format from bit 36 to 42), and `MTLTextureDescriptorPrivate` (`resolvedUsage`,
   `cpuCacheMode`, `storageMode` 24 bytes later). Between 263.8 and 27 five differ: the same three (render pipeline
   400 → 736 B, texture 176 → 216 B), `MTLComputePipelineDescriptorPrivate` (168 → 264 B, 20 of 26 fields moved;
   `functionPointerGroups` is gone and stays zero) and `MTLRenderPassDescriptorPrivate` (`ditherEnabled` and
   `openGLModeEnabled` one byte later). The sampler, heap, render pass attachment and motion estimator structs keep
   their fields' places. Without the translation the first HD 4000 render pipeline aborts in
   `-[MTLIGAccelDevice vertexFunctionKeyWithRenderPipelineDescriptor:…]` (`-[_MTLFunctionInternal attributes]:
   unrecognized selector`: the driver took 27's vertex function for MetalOld's vertex descriptor), and OCLP's X5000
   compute pipeline init would read 27's `pluginData` (offset 136) as the linked functions (27 moved them to 160).
   - `layouts.inc` holds one table set per donor (`DONOR` rows, one table per struct that moved). Each class with a
     table gets one trampoline; a caller inside an importer's image (`ivars.inc` `IMPORTER`: a path fragment and the
     donor) gets a copy in that importer's donor layout, kept alive with the descriptor; a caller in no importer, or
     whose donor kept the struct's layout, gets 27's own struct. So one shim serves the HD 4000 driver and the 12.5
     drivers side by side (test: from two images in one process, one named like the HD 4000 driver's bundle, one like
     the SKL driver's, the same descriptors come back in 306's and in 263.8's layout, and the HD 4000 caller gets 27's
     own compute pipeline struct).
   - The copy is made once per descriptor and donor (an atomic association, made under a lock) and translated again
     only when 27's struct changed since the last translation, so threads reading one descriptor never see it half
     written (test: 8 threads, 200 new descriptors, 80,000 reads, one copy each, none torn).
   - What each driver reads (`abi.py callers`, pinned in the tests): the 11.7.10 driver sends the two selectors at 26
     call sites (render pipeline state, sampler, texture inits and `fillTextureData`, the vertex function key, heap,
     render pass); none is a compute pipeline: `-computeFunctionKeyWithComputePipelineDescriptor:options:keySize:` only
     allocates and zeroes its key, and `MTLIGComputePipelineState` uses the descriptor's public getters. The 12.5
     drivers (HD 5000 25, BDW 26, SKL 29, Bronze 21, X5000 18, X6000 19 call sites) also read the compute pipeline's
     (SKL, Bronze, X5000, X6000: the compute function key; X5000 and X6000 the compute pipeline state's init) and,
     AMD, the motion estimator capabilities'. `abi.py` `READS` is the union per donor.
   - [abi.py](abi.py) computes both layouts from each binary's ObjC metadata: a class's `_private` ivar carries the
     whole struct, field names included, in its type encoding. `make.py` runs it on the hash-checked donors and the
     Metal cut before compiling the shim and writes `OUT/work/layouts.inc`: MetalOld's tables always, 263.8's when
     the build has `--psp` (a shim without them refuses the 12.5 drivers at their first device, "is built against a
     Metal whose descriptor tables this shim lacks"). The table carries Apple's private type encodings, so it is
     generated on the building machine and never committed (`.gitignore`). Bitfield runs are 32-bit units (27's
     getters read `logicOp` at bit 32, not 29); two flags grew from 1 to 2 bits and keep 27's getters' meaning
     (`blendingEnabled`: `== 1`; `alphaToCoverageEnabled`, `alphaToOneEnabled`: nonzero). The compute pipeline's
     offsets in 263.8 and 27 are checked against both binaries' getters.
   - The shim checks 27's encoding of each `_private` against the table at load; a class whose encoding differs is
     left untranslated and the drivers of that table's donor are refused at their first device. `HAO_METAL27_LAYOUTS=0`
     turns the translation off (A/B).
   - The drivers only read these structs: every method or function of the HD 4000 driver typed with one takes it
     const (ObjC `r^{…}`, C++ `PK`/`RK`), and no store goes through the returned pointer at its call sites. A write
     into the copy would be reported once (`[shim] layouts: the driver wrote into its copy of …`; installed build: a
     fault in the unified log) and is not carried back to 27's struct.
   - `abi.py layouts` refuses a binary in which no class carries one of the structs a donor's drivers read (an image
     whose Objective-C metadata it cannot read must not pass as "nothing moved").
   - OCLP's 12.5 drivers load an `impostor.dylib` from their bundle (OCLP pointed their IOKit load command at it). It
     swizzles the same five descriptor getters, `-[_MTLDevice supportsFamily:]` and texture validation for the OS it
     targets, and checks process names. Under the shim it would translate the shim's 263.8 copy a second time. The
     drivers bind only IOKit functions from it (`IOConnectCall*`, AMD also `IORegistryEntry*`), so with metal27 it must
     be a dylib that only re-exports IOKit under the same install name (tests/test_replay_12_5.py builds one).
4. **Why Apple's install name.** On macOS 27 every x86_64 process already loads `/System/.../Metal` (Foundation →
   … → ImageIO → Metal). A second Metal under another name would duplicate every Metal class. The bundle's copy
   replaces it inside the test process only, so OCLP's driver and 31001 MTLCompiler (which link `/System/.../Metal`)
   load unmodified from their installed paths and bind the shim through Metal27's re-export.
5. **Selectors ([src/selectors.m](src/selectors.m)).** 27's base classes (`_MTLDevice`, `_MTLCommandQueue`,
   `_MTLCommandEncoder`, `MTLIOAccel*`, `_MTLResource`, ...) answer some selectors of their protocols with an abstract
   stub (`doesNotRecognizeSelector:`, or `MTLReportFailure`): `respondsToSelector:` says YES and the call ends the
   process. Others nobody answers. OCLP's 11.7.10 driver predates them. The shim adds them to the driver's classes, with
   the answer a device without the feature gives, by the rules of
   [metalold-selectors](../../shims/metalold-selectors/README.md) (MetalOld's equivalent), whose answers it reuses
   where 27 does not answer them either. **When:** at the first `-[MTLIOAccelDevice initWithAcceleratorPort:]` for a
   device class of a managed driver image that is admitted (Driver ABI, Device admission, below; the driver's init
   reaches it through `super`; 27's `MTLIOAccelService` makes every such device that way), every class of that image is
   attached, before any queue, buffer or encoder exists. dyld
   reports a new image to add-image callbacks before the Objective-C runtime knows its classes, and the runtime's
   load-image callback holds its lock, so neither can add a method. **What:** a driver class whose superclass is
   outside the image gets the donor methods of each 27 base class above it, unless it already answers with code
   outside 27's Metal (the driver's own method, or another fix: libargbuf's `useHeap(s):` hooks, metalold-selectors).
   On the host replay with the real driver: 175 methods on 13 classes (155 before the function-pointer answers), on
   26B131 and 26C62. `HAO_METAL27_SELECTORS=0` turns it off.
   **Coverage:** for every instance method of every protocol the driver's 15 Metal-subclassing classes adopt, who
   answers it is measured on the host replay (tests/protocol_dump.m, `abi.py protocol_gaps`; 27's answer counts as an
   abstract stub when it reaches `doesNotRecognizeSelector:` or `MTLReportFailure` before any conditional branch).
   Without the table 105 required methods end in a 27 stub and 5 have no answer; with it none, on both builds. 72
   optional methods stay unanswered (callers test them). The donors of 27 answers that the table replaces are the
   same code in 26B131 and 26C62 (103 of the table's 129 selector and base class pairs; 24 unanswered in both), except
   `lookupRecompiledBinaryArchive:` and `recordBinaryArchiveUsage:`, whose 27 answers changed with the archive
   ivars 26C62 dropped from `_MTLDevice`; the shim replaces both in either build.

   | Class (27 base) | Selectors | Answer |
   |---|---|---|
   | queue | `add/removeResidencySet(s)` | no-op: the device makes no residency set (below), so the only set it can be handed is nil; a set that is not nil (another device's) is reported once |
   | command buffer, every encoder | `useResidencySet(s)` | the same |
   | device | `newResidencySetWithDescriptor:error:` | nil and `NSCocoaErrorDomain`/`NSFeatureUnsupportedError` (27's base returned nil without an error) |
   | every encoder, parallel encoder | `barrierAfterQueueStages:beforeStages:` | no-op, reported once: ordering is left to Metal's hazard tracking of tracked resources and to the driver's pass boundaries (Ordering, below) |
   | render, compute encoder | the 8 dynamic-attribute-stride setters | the static call; another stride than `MTLAttributeStrideStatic` is bound with the pipeline's stride and reported once (unified log) |
   | render encoder | `setDepthTestMinBound:maxBound:` | no-op; bounds other than [0, 1] reported once |
   | compute encoder | `useHeap:`, `useHeaps:count:` | no-op, as 27's render encoder of this class (libargbuf's hook, when present, turns its emulated heaps into `useResources`; Ordering, below) |
   | device | `newIndirectCommandBufferWithDescriptor:maxCommandCount:options:` | nil: nothing can run one here (the render encoder's execute calls are abstract stubs in 27 and in MetalOld, the compute ones do nothing; the device answers both indirect-command-buffer capabilities NO), so no buffer is made and a caller takes its direct path. This replaces a working 27 method on purpose |
   | render encoder | `executeCommandsInBuffer:withRange:`, `…indirectBuffer:indirectBufferOffset:` | no-op, reported once |
   | render, compute, blit encoder | `sampleCountersInBuffer:atSampleIndex:withBarrier:`; blit `resolveCounters:inRange:destinationBuffer:destinationOffset:` | no-op: the device has no counter sets, so no sample buffer of it exists |
   | every encoder, parallel encoder | `insertSplit` | no-op |
   | command buffer | `commitWithDeadline:` | the driver's `commit` |
   | render encoder | the 13 object-stage and 13 mesh-stage setters (bytes, buffers, offsets, textures, samplers with and without LOD clamps, acceleration structure, visible function tables), `setObjectThreadgroupMemoryLength:atIndex:` | no-op: `supportsMeshShaders` is NO and no pipeline of the device has those stages; reported once when something is bound |
   | render, compute encoder | `set{Vertex,Fragment,Tile}VisibleFunctionTable(s):…`, compute `setVisibleFunctionTable(s):…` | no-op for anything but the shim's tables (Function pointers, below) |
   | device, compute and render pipeline state | `functionHandleWithFunction:` (device, with and without `resourceIndex:`; compute; the render per-stage hooks), `functionHandleWithName:`, `functionHandleWithBinaryFunction:`, the function-descriptor reflection calls | nil, unless the pipeline's stage was lowered (Function pointers, below); binary functions: none |
   | a driver's function handle (`_MTLFunctionHandle`) | `gpuResourceID` | 0: OCLP's 12.5 drivers' handles predate resource IDs and 27's base is an abstract stub (the process ended) |
   | compute and render pipeline state | `new…PipelineStateWithAdditionalBinaryFunctions:…error:`, `new…PipelineStateWithBinaryFunctions:error:` | nil and the error |
   | texture | `newTextureViewWithDescriptor:` | the driver's `newTextureViewWithPixelFormat:textureType:levels:slices:swizzle:` with the descriptor's values |
   | texture, buffer | `sparseTextureTier`, `sparseBufferTier` | none (0) |
   | texture | `firstMipmapInTail`, `tailSizeInBytes` | `mipmapLevelCount` (no level is in a tail), 0 |
   | buffer | `newTensorWithDescriptor:offset:error:` | nil and the error |
   | compute pipeline state | `forwardProgressUsage` | automatic (0) |
   | device | `copyIOSurfaceSharedTextureProperties:` | nil: 27's `newSharedTextureWithDescriptor:` sends it to the device, unguarded, for a private-storage descriptor, and returns nil without properties |
   | device | `newTextureWithDescriptor:iosurface:plane:slice:` | the plane call for slice 0, else nil |
   | device | `targetDeviceArchitecture`, `lookupRecompiledBinaryArchive:`, `recordBinaryArchiveUsage:` | an architecture of zeros (`MTLTargetDeviceArchitecture`: cpuType, subType, version, driverVersion 0); no lookup, no record. 27's base answers nil and `+[MTLLoader sliceIDForDevice:…]` asserts on nil ("Target device architecture is nil") whenever a binary archive is loaded or serialized: RenderBox's `archive.metallib` in iconservicesagent, the Dock's extra service and Siri. OCLP's MetalOld has that assert's branch replaced by nops, so its slice ID is 0; zeros give 27 the same. Every other reader in 27 only takes the fields (0, as from nil); the two that test for nil keep the nil behaviour |
   | command buffer | `encodeDashboardTagForResourceGroup:`, the two `encodeDashboardFinalizeForResourceGroup:…` | no-op: the device makes no resource groups |
   | blit encoder | `copyFromTensor:…destinationPlane:` | no-op, reported once: no tensor is ever made here |
   | compute encoder | `setThreadgroupPackingDisabled:`, `setToolsDispatchBufferSPI:atIndex:` | no-op (a scheduling hint; tools SPI) |
   | render encoder | `setColorAttachmentMap:`; `setToolsDispatchBufferSPI:atIndex:stages:` | attachments keep their indices (no Metal 4 family), a map is reported once; no-op |
   | texture | `sparseSurfaceDefaultValue` | 0 |
   | compute pipeline state | `recommendedPersistentThreadgroupsPerGridForThreadsPerThreadgroup:` | 1: a persistent kernel loops over its grid |
   | render pipeline state | `newRenderPipelineDescriptorForSpecialization` | nil: no unspecialized pipelines |
   | depth-stencil state | `gpuResourceID`, `resourceIndex`, `uniqueIdentifier` | 0 (metalold-selectors' answer), 0, the object's address |
   | heap | `detachBacking`, `replaceBackingWithRanges:readOnly:` (optional SPI that 27 stubs) | NO |
   | device, texture | metalold-selectors' 15 that nobody answers under 27 (`newBufferWithDescriptor:`, `newBufferWith…gpuAddress:`, `newTextureWithBytesNoCopy:…`, `newLibraryWithGraphs…`, `newLibraryWithCIFilters…`, `newIndirectArgumentEncoderWithArguments:`, `newMotionEstimationPipelineWithDescriptor:`, `newResourceGroupFromResources:count:`, `newTextureLayoutWithDescriptor:…`, `newCompressedTextureViewWithPixelFormat:…`; the two page-size sparse tile sizes are in the capability table below) | metalold-selectors' answers |

   **Ordering and residency (what the no-ops rest on).** Residency: exact. The device makes no residency set, so
   there is nothing to add, remove or use, and the driver makes a command buffer's resources resident from what it
   is told (bound resources, `useResource(s)`). Queue barriers: nothing here adds ordering the driver does not give.
   27's own barrier on this device class (`-[MTLIOAccelComputeCommandEncoder memoryBarrierWithScope:]`) only posts a
   notification. The 11.7.10 driver's own `memoryBarrierWithScope:…`, `textureBarrier` and fences act inside a render
   pass or between encoders through its fence lists, not on a queue. For tracked resources (Metal's default), Metal
   orders dependent passes whatever a barrier asks. Untracked resources and heaps across passes rely on the
   driver's pass boundaries alone, which is not proven. `useHeap(s):` on compute relies on the heap's resources being
   resident through the driver's own tracking, as on 27's render encoder of this class. Laptop proofs needed: (1) a
   producer kernel writing an untracked buffer, then a consumer kernel in the next pass of one command buffer, with
   and without the barrier, 1,000 iterations; (2) the same with a render pass as producer; (3) a kernel reading a
   real driver heap's buffer through an argument buffer after compute `useHeap:`. Until then, the barrier report
   (`log show --predicate 'subsystem == "org.hao.metal27"'`) names the processes that ask for one.

   **Function pointers ([src/fnptr.m](src/fnptr.m)).** For a pipeline whose compiler output carries the stand-in's
   names trailer (above), read per stage in `-storeCompilerOutput:` (compute) and the render pipeline's init with
   its two variants: `functionHandleWithFunction:`, `functionHandleWithName:` and the render per-stage hooks give a
   handle holding the function's index (nil for a function the stage does not link); `newVisibleFunctionTableWith
   Descriptor:` (compute; the render pipeline's vertex and fragment forms) gives a shared buffer of the device of
   `functionCount + 1` words, its class a subclass of the driver's own buffer class with `setFunction:atIndex:`,
   `setFunctions:withRange:` and `gpuResourceID` (the buffer's GPU address), so the driver binds, tracks
   (`useResource:`) and frees it as the buffer it is. The encoders' `set…VisibleFunctionTable(s):` bind such a table
   as the buffer at that index. A table that cannot be made is nil, never an ordinary buffer: no device, more than
   2^24 entries, no buffer, or a buffer whose contents cannot be written. The device answers
   `supportsFunctionPointers` YES when its compiler is OCLP's 3802 (`llvmVersion` 3802), otherwise the driver's own
   answer. The evidence for compute: the lowered kernels run on a GPU (tests/test_fnptr.py) and compile through
   31001 and 3802 in the host replay. `supportsFunctionPointersFromRender` stays the driver's own (HD 4000: NO). The
   stand-in lowers a fragment stage too, and its handles and tables are made, but no lowered render stage has run on
   any GPU and no vertex stage has been lowered in a test, so render is not claimed. Tables inside argument buffers
   are covered for neither: the stand-in lowers table arguments only, and argbuf's encoder logs
   `setVisibleFunctionTable(s):` as unsupported. `supportsBinaryFunctionPointers` stays the driver's (HD 4000: NO). A
   pipeline without the trailer (OCLP's 12.5 drivers on 27's own compiler) keeps the driver's own handles and tables.
   Host test ([tests/test_fnptr_shim.py](tests/test_fnptr_shim.py), on the fake driver): the answers with and
   without 3802, the handles in request order and nil for an unlinked name, the table words after nulls,
   rebinding, a write past the end and ranges (one running past the end), the compute encoder binding tables (and a
   nil in a range) as buffers, and nil with no buffer or with a buffer without contents (the buffer released).
   `HAO_METAL27_FNPTR=0` turns this off. Host replay: on the HD 4000, `fnptr` gives handles 1, 2, 3 (the request's
   order) and table words 4, 2, 1, 3, 2, `fnptr-render` a fragment handle and table; on the SKL driver (27's own
   compiler and the IGC plugin, 27's AIR as it is) both compute pipelines compile and the driver makes its own handles
   and table, and render stages get none (`supportsFunctionPointersFromRender` NO, the driver's answer). Reflection
   names a lowered table argument a 4-byte buffer (27's own stack: a visible function table).

   **Answers that follow the device's capabilities.** 27's `_MTLDevice` computes sizes and objects for features the
   device reports it lacks, and the 11.7.10 driver's own `sparseTileSizeWithTextureType:pixelFormat:sampleCount:`
   asserts ("not yet implemented") and ends the process. For the selectors below the shim puts an answer on every
   device and heap class of a driver image, in place of whatever answered before (27's base or the driver's own): a
   device whose capability answer is YES keeps that answer; one whose answer is NO gets what 27 itself answers for a
   feature it lacks (`tensorSizeAndAlignWithDescriptor:` gives 0/0 on this device): sizes 0, no object, NO, and
   `NSCocoaErrorDomain`/`NSFeatureUnsupportedError` where the call takes an error.

   | Capability (the device's own answer) | Selectors | Host replay, HD 4000: before → after |
   |---|---|---|
   | `supportsRaytracing` | `accelerationStructureSizesWithDescriptor:`, `heapAccelerationStructureSizeAndAlignWithSize:`, `…WithDescriptor:`, `newAccelerationStructureWithSize:`, `…WithDescriptor:` (device); the heap's four `newAccelerationStructure…` | 1536/6400/512 for one triangle → 0/0/0; 4096/4 and 1536/4 → 0/0; nil |
   | `supportsSparseTextures` | `sparseTileSizeWithTextureType:pixelFormat:sampleCount:` (and the `sparsePageSize:` and `tileSizeWithSparsePageSize:` forms), `sparseTileSizeInBytes`, `sparseTileSizeInBytesForSparsePageSize:` | driver assert (abort) → 0×0×0; 16384, 16/64/256 KB → 0 |
   | `counterSets` not empty | `supportsCounterSampling:`, `newCounterSampleBufferWithDescriptor:error:` | YES at draw, dispatch and blit boundaries → NO; nil without an error → nil with the error |
   | `supportsDynamicLibraries` | `newDynamicLibrary:error:`, `newDynamicLibraryWithURL:error:` | the archive loader's error → nil with the unsupported error |

   Checked and already consistent on this device (`device-info`'s query lines): rasterization rate maps (NO, nil),
   vertex amplification (NO), tensors (0/0, nil and an error), the Metal 4 queue, allocator, argument table, compiler
   and counter heap (nil; entry size 0), log states (nil and an error), residency sets and indirect command buffers
   (the table above). 26B131 and 26C62 give the same 99 family, capability, value and query lines.

   **A compute pipeline's `maxTotalThreadsPerThreadgroup`.** The driver's own answer is min(1024, SIMD width × 64),
   whatever the kernel's `[[max_total_threads_per_threadgroup(N)]]` and the descriptor's
   `maxTotalThreadsPerThreadgroup`; an app that sizes its threadgroups from the pipeline would exceed N. The shim
   puts two methods on every compute pipeline class of a driver image (in place of the driver's, which they call):
   `storeCompilerOutput:` reads N from the compiler output's trailer (the stand-in's, above; through the variant's
   `getCompilerOutputData`/`getCompilerOutputSize`) and the descriptor's maximum (`descriptor`), and keeps the
   smaller of those set; `maxTotalThreadsPerThreadgroup` answers the least of it and the driver's. Host replay
   (`HAO_TEST_MAX_THREADS` sets the descriptor's): a kernel limited to 256 answers 256 (1024 before), one without
   a limit 1024; with a descriptor maximum of 128 both answer 128, of 512 they answer 256 and 512.

   `supportsDynamicAttributeStride` (and `supportsFamily:MTLGPUFamilyMac2`) is NO for the HD 4000 under 27: 27 computes
   the families from the driver's `featureProfile` (10000, set in `-[MTLIGAccelDevice initWithAcceleratorPort:]`),
   which gives Common1, Common2, Mac1 (and MacCatalyst1); `familySupportsDynamicAttributeStride` asks Mac2.

## Inputs

Every input is read-only and checked against [inputs.json](inputs.json) before use; `make.py inputs` checks them
alone. Nothing Apple's is in this repository or built from anything but these. What the repository carries from
Apple's binaries is interface facts only: class, ivar and symbol names with numbers ([src/ivars.inc](src/ivars.inc),
the getter offsets in the tests), the `isInternalBuild` instruction pattern, and the type-7 request framing.
Tables copied out of Apple binaries (`layouts.inc`) are generated on the building machine.

| Input | Where | Pin |
|---|---|---|
| 26B131 x86_64 dyld cache | `System/Library/dyld` of the 26B131 IPSW's Rosetta cryptex (input row `ipsw_27_0`), mounted read-only; `--cache DIR` | cache UUID, sha256 of the 7 cache files and `.map`; the unsigned Metal cut `dbb5e8e8…` (UUID `0A0F6749…`) |
| 26C62 x86_64 dyld cache | `System/Library/dyld` of the Rosetta cryptex `141-78745-087.dmg` in `UniversalMac_27.3_26C62_Restore.ipsw`, mounted read-only; `--cache DIR` | the same, under `builds.26C62`; Metal cut `fb78b3fa…` (UUID `0C728E18…`) |
| OCLP's PatcherSupportPkg 2.0.5 | `Universal-Binaries.dmg`, mounted read-only; `--psp DIR` (optional for `bundle` and `installed`, where it adds Metal 263.8's descriptor tables for the 12.5 drivers; needed by `ivars` and `driver-abi`) | `driver_abi`: sha256 of every importer file (8 MTL drivers, the 31001 and 3802 compilers) and of the two donor Metals (MetalOld 306.3.5, Metal 263.8) |
| `release/host-tools/cache-dylib` of this repository | this checkout's, or `CACHE_DYLIB=DIR` | r9, sha256 of `cache_dylib.py`, `check.py`, `dsc.py` (r6, which made the pinned row, cuts the same Metal) |
| type-7 template | built from the framing in `inputs.json`; or `--template FILE`, the MetalOld capture r2 shipped (sha256 `ce4640d4…`) | see below |
| OCLP's compilers, HD 4000 driver, plugin chain | on the target, at their installed paths, only read | `run.sh` records their sha256 in `system.txt` |
| OCLP's `MetalOld.dylib` | OCLP hardware artifact, `payload/13.2.1-25/System/Library/Frameworks/Metal.framework/Versions/A/MetalOld.dylib`; `--metalold FILE` | sha256 `90a1ff7a…`; with the Metal cut, `abi.py` generates `OUT/work/layouts.inc` from it, and from PatcherSupportPkg's Metal 263.8 with `--psp` (never committed) |
| a src/cache/shaders replay runtime | host replay only (`make.py host-runtime --from RT`) | the runtime's own `sources.json` |

**The template.** r2 shipped MetalOld's captured type-7 request for `add1` (3,504 bytes). The stand-in only uses its
framing: it replaces the name and the module, and shifts the five header words that point at the module end. The
default template is that framing with an 8-byte placeholder module (248 bytes, `inputs.json`), so no captured AIR
is needed. Rebuilt from target run 2's own type-1 requests, the stand-in sends byte-identical type-7 requests with
either template (tests).

## Driver ABI

What a driver takes from Metal besides selectors: ivar offsets (by symbol), superclasses (its classes subclass 27's
`MTLIOAccel*` and `_MTL*` classes) and symbols. `make.py ivars --psp DIR` writes [src/ivars.inc](src/ivars.inc) from
the binds (imports and fixups) of every importer in `inputs.json` `driver_abi`: `IMPORTER` rows (a path fragment the
shim knows the image by), `IVAR` rows with the mask of the importers that bind them, `SUPER` rows. The 31001 compiler
is cut from a shared cache and binds 146 Metal symbols through GOT slots, 8 of which its code reads; dyld resolves all
of them, among them 31 ivar offsets and `copyAndNullifyRefsInDescriptor`, which 27 does not export (the shim's stub,
never called).

27's Metal exports every one of the 72 ivar symbols itself and its own definition wins; the shim's copies, filled at
load from the Objective-C runtime, stand in for a Metal that does not.

**Device admission** ([src/shim.c](src/shim.c) `hao_device_admission`, [src/selectors.m](src/selectors.m)
`device_init`). A managed driver is an image at an `IMPORTER` path. At the first device of such an image, the
shim checks every fact it holds about the image. The first failure refuses the image:

1. this process's Metal is a pinned build's Metal27, it is the only Metal, and MetalOld is not loaded;
2. every ivar and Metal superclass the importer binds exists, and the shim has the descriptor tables of its donor;
3. the image is the one the facts were taken from: its LC_UUID equals the `PLUGIN` row (the main binary of
   `inputs.json` `driver_abi`; the pack's weak-dylib edit keeps the UUID);
4. every ivar offset the image binds, as the symbol resolves from Metal (27's own, else the shim's copy), is the
   runtime's offset of that ivar at that moment;
5. every library the image loads weakly is loaded. OCLP's drivers load no library weakly, so each one is a
   device-side shim that a pack added (`libargbuf`, `libmetal-framebuffer`, `libhd4000-planes`).

A refused image gets no device. Its initializer returns nil, as 27's own `-[MTLIOAccelDevice
initWithAcceleratorPort:]` does when it cannot open the accelerator (`-[_MTLDevice init]`, then a release). The
11.7.10 driver's initializer tests for that nil, so the object is released once, by its own class's dealloc. No
selector is added to the image, and the refusal is written once (unified log, subsystem `org.hao.metal27`; stderr with
`HAO_SHIM_LOG=1`; test bundle: exit 70). The verdict is kept for every later device of the image. When this
process's Metal is refused at load (check 1), the shim installs only this hook, so a managed driver is refused and
not left without the shim. Devices of 27's own classes and of images at no importer's path are not managed. The shim
leaves them alone and adds no selectors to them. `HAO_METAL27_SELECTORS=0` leaves out the selectors only, not the
admission.

Host tests ([tests/test_admission.py](tests/test_admission.py), installed build, no display). On this host's x86_64
Metal, and with `METAL_ADAPTER_INSTALLED_26C62`/`_26B131` on that build's cut Metal27 with its own descriptor
tables, these cases are refused with one diagnostic, and each of two devices is nil and deallocated once: a Metal UUID
that is not pinned, a missing superclass, a missing ivar, a wrong bound offset, a donor without tables, a wrong plugin
UUID (the real table's `D5CE0008-…` against a fake driver), and a missing weak library. An admitted image gets the
selectors. An unrelated image and 27's own `MTLIOAccelDevice` are left alone. All 8 cases passed on 26C62, 26B131 and
the host on 2026-12-16.

**The device-side shims on an installed system** ([tests/devshims_probe.m](tests/devshims_probe.m), built by
[tests/test_devshims.py](tests/test_devshims.py)). A loadable driver can hide a missing adapter, so the probe reports,
for each library the default device's driver image loads weakly, these facts: whether it is loaded, the image dyld
loaded, its UUID, version and file sha256 (to compare with the pack's manifest), and the image that answers the
selector the shim is known by (a block IMP is attributed to its invoke function's image). It then runs three
functional checks on that device:

- an argument buffer read and written by a kernel (two buffer members, 64 values);
- a fragment function reading its colour attachment (`[[color(0)]]`, 0.25 cleared, 0.5 expected);
- plane 1 of a two-plane IOSurface whose row pitches differ (64 and 256 bytes), read through a texture of that plane.

On the host: the functional checks pass on this Mac's own GPU (the control: Metal's own answers, no shim). The
driver section on a fake driver that weakly loads three fake shims (one deleted) gives each shim's path, UUID and
sha256, attributes the block IMPs, and reports the missing one as not loaded. The host replay cannot run these
checks: its 11.7.10 driver is not the pack's edited one, and its GPU is a fake. Laptop proof needed: run
`devshims_probe` on the HD 4000 with the pack applied, compare the three sha256 with the pack manifest, and expect
three PASS results.

`make.py driver-abi --psp DIR --cache DIR` (and `bundle`/`installed` with `--psp`, into `OUT/work/driver-abi.json`)
compares each importer's binds in the Metal it was built for with the cut: an error for an ivar, superclass, class or
symbol 27 lacks and for an ivar whose size changed; a delta for a moved offset (the driver binds 27's), a changed type
encoding, a changed instance size (with whether the runtime moves the driver class's ivars). On 26B131 and 26C62: 0
errors for all 10 importers; the HD 4000 driver has 13 deltas (6 moved offsets, 7 grown superclasses: the runtime moves
the ivars of 6 driver classes, e.g. `MTLIOAccelDevice` 54200 → 54424 B in 26B131, 54408 B in 26C62). No bound ivar
changed type in any importer.

| Importer (PatcherSupportPkg payload) | Family | Donor Metal | Ivars | Superclasses | Deltas |
|---|---|---|---|---|---|
| AppleIntelHD4000GraphicsMTLDriver (11.7.10) | Ivy Bridge | 306.3.5 | 31 | 15 | 13 |
| AppleIntelHD5000GraphicsMTLDriver (12.5) | Haswell | 263.8 | 31 | 17 | 13 |
| GeForceMTLDriver (11.0 Beta 3-22) | Kepler | 306.3.5 | 46 | 18 | 12 |
| AppleIntelBDWGraphicsMTLDriver (12.5-25) | Broadwell | 263.8 | 30 | 17 | 12 |
| AppleIntelSKLGraphicsMTLDriver (12.5-25) | Skylake | 263.8 | 36 | 21 | 14 |
| AMDMTLBronzeDriver (12.5-25) | Legacy GCN, Polaris | 263.8 | 24 | 20 | 18 |
| AMDRadeonX5000MTLDriver (12.5-25) | Vega | 263.8 | 26 | 23 | 19 |
| AMDRadeonX6000MTLDriver (12.5-25) | Navi | 263.8 | 26 | 26 | 20 |
| MTLCompiler 31001, 3802 (13.6-25) | compilers | 306.3.5 | 31, 0 | 0 | 13, 0 |

Each `IMPORTER` row also names the importer's donor; the shim picks the descriptor tables by it (Descriptor structs).

**`_MTLDevice` on 26C62.** 27.3 dropped `_recompiledBinaryArchiveMap` and `_binaryArchiveUsage` from `_MTLDevice`
(712 → 696 B), so every ivar after them sits 16 bytes earlier (`_featureQueries` 680 → 664, `_supportedGPUFamilies`
648 → 632, `_isFirstParty` 608 → 592). 268 of `_MTLDevice`'s methods read one of the moved ivars (`abi.py
moved_ivar_readers`; 242 feature getters through `_featureQueries`), each the same ivar at its own build's offset; no
importer binds a `_MTLDevice` ivar, and the two methods whose ivars 26C62 dropped are the shim's on both builds. The
test pins both builds' offsets and these counts.

## Building the test bundle

On the Apple-silicon host, with Xcode (macOS 27 SDK) and the cache mounted:

```sh
python3.14 -I src/metal/adapter/make.py bundle OUT --cache ROSETTA_CRYPTEX/System/Library/dyld \
    --metalold OCLP_ARTIFACT/payload/13.2.1-25/System/Library/Frameworks/Metal.framework/Versions/A/MetalOld.dylib --tar
# OUT/metal27-adapter-test/, OUT/metal27-adapter-test.tgz (+ .sha256), OUT/work/ (cut, cache-dylib report and check,
# layouts.inc, AIR, host/metal-adapter-test-r38 for host-control.sh)
python3.14 -I src/metal/adapter/abi.py show OCLP_METALOLD OUT/work/Metal27.cut MTLRenderPipelineDescriptorPrivate
# one struct's two layouts, field by field
```

`make.py` picks the build by the cache's UUID, cuts Metal27 and refuses unless the cut and its UUID match the build's
pins and `check.py` reports 0 errors, generates
`layouts.inc` with `abi.py`, builds the shim with Metal27's UUID, the stand-in at both paths, the test program and
`q2log`, builds the kernels and render shaders (27.2 default target and `-mmacos-version-min=11.0`), signs every
x86_64 binary ad hoc, then makes the framework symlinks: `fw/Metal.framework/Versions/A/{Resources,XPCServices}`
point at the running system's own `/System/Library/Frameworks/Metal.framework/Versions/A/…` (without them 27's
Metal finds no `MTLCompilerService`). `MANIFEST.sha256` lists every binary, the metallibs, the template and `run.sh`.

**Reproducing r2.** `make.py bundle OUT --cache … --template R2_TEMPLATE` at the commit that added this tool gave
r2's `MANIFEST.sha256` exactly, except `bin/q2log.dylib`: r2 built it without an install name, so it carried the
scratch build path; this builder names it `@loader_path/q2log.dylib`. It is loaded by path through
`DYLD_INSERT_LIBRARIES`, so the install name is never used. Metal27 (`e0d38ca0…`, UUID `0A0F6749…`), the shim,
both stand-ins, the test program and both metallibs were byte-identical. The host replay of that rebuild gave 6/6
COMPILE-OK with request dumps byte-identical to target run 2's.

## Running the test bundle

Copy only the tarball and unpack it in the test user's home; a recursive copy or Finder would break the symlinks into
`/System`.

```sh
# copy OUT/metal27-adapter-test.tgz to the target user's home
# on the target, as the logged-in user (no sudo)
tar -xzf ~/metal27-adapter-test.tgz -C ~ && cd ~/metal27-adapter-test && ./run.sh
```

`run.sh` checks `MANIFEST.sha256` and refuses on any mismatch, records the OCLP files it will use (`system.txt`),
then runs each case as its own process under `sandbox-exec`, with every file write denied except into
`results/<timestamp>/`, and a 120 s watchdog; after two timeouts it skips the rest. `DYLD_*` go through
`/usr/bin/env`'s argv (SIP-protected binaries drop them from their own environment). Afterwards
`rm -rf ~/metal27-adapter-test*` removes everything; nothing outside the results folder is written, which
`writes-check.txt` shows for Metal's user cache dir. No root. 46 processes, a few minutes.

On the image, OCLP's HD 4000 driver carries two weak dylibs (`/usr/lib/libmetal-framebuffer.dylib` from
[golden-gate-metal-framebuffer](../../../patches/golden-gate-metal-framebuffer/README.md), `libmetalold-selectors.dylib`
from [metalold-selectors](../../../patches/metalold-selectors/README.md)); they load into the adapter's process with the
driver. The framebuffer dylib hooks the device's render pipeline factories and asks every render pipeline for
argument reflection, so on the target every render case goes through 27's reflection reader, with or without
`HAO_REFLECTION`. `system.txt` records both dylibs and whether the driver names them (by `grep`: `otool`
would ask to install the developer tools on the target).

| run | Metal in the process | compile path | device |
|---|---|---|---|
| `control-*` | system: OCLP wrapper + MetalOld | XPC `MTLCompilerService` | `MTLCreateSystemDefaultDevice` |
| `adapter-*` | bundle Metal27 + shim | in process: stand-in → 31001 downgrade → 3802 + Intel plugin | default, then by hand if nil |
| `adapter-manual-*` | same | same | by hand: driver bundle + `-initWithAcceleratorPort:` |
| `adapter-nolayouts-render-color` | same, `HAO_METAL27_LAYOUTS=0` | same | default |
| `adapter-noreflection-render-color` | same | same, `HAO_STANDIN_REFLECTION=0` (3802's reflection unchanged) | default |
| `control-reflect-*`, `adapter-reflect-*` | as `control-*`, `adapter-*`, with `HAO_REFLECTION=1` | as `control-*`, `adapter-*` | as `control-*`, `adapter-*` |
| `xpc-*` | bundle Metal27 + shim, no flip | the system's x86_64 `MTLCompilerService` | as `adapter` |

`HAO_REFLECTION=1` makes the test program create its pipeline with `MTLPipelineOptionArgumentInfo` and print every
argument of the reflection (`[test] reflection STAGE name=… type=… index=…`, buffer and texture details).

Cases (`KERNEL` argument of the test program):

| case | what | checked |
|---|---|---|
| `add1`, `saxpy_long_name` | compute kernels from `lib/kernels-{27,11}.metallib` | add1 exact over 1024 floats; saxpy within 2e-3 relative |
| `source` | compute kernel compiled from MSL at run time | exact over 1024 floats |
| `render-color` | `tri_vertex` (positions from `setVertexBytes`) + `solid_fragment` (colour from `setFragmentBytes`) into a 64×64 RGBA8 managed texture cleared to blue | the lower-left half (x < y) is (255, 51, 153, 255), the rest (0, 0, 255, 255), ±1 per channel; the diagonal is not checked |
| `render-texture` | `tri_vertex` + `tex_fragment`: a 4×4 texture (`replaceRegion`), nearest sampler (`setFragmentSamplerState`) | every pixel equals texel (x/16, y/16) |
| `render-source` | as `render-color`, shaders compiled from MSL at run time (type 13, then two type-1 requests) | as `render-color` |
| `fc-compute` | `add_fc` from `lib/constants-*.metallib`, specialized (`newFunctionWithName:constantValues:`, a type-15 request) | a[i] = i + 3, exact |
| `fc-render` | `fc_vertex` + `fc_fragment`, both specialized; the colour is a function constant | as `render-color` |
| `fc-coredisplay` | the system's CoreDisplay `default.metallib` (`lib/coredisplay.metallib` links to it): `ViewportToNDC` + `GPUPass` specialized with `HAO_FC_AVAILABLE`, `HAO_FC_OPTIONAL` (default 0) | pipeline only |
| `fc-all` | every function of METALLIB with function constants (`lib/quartzcore.metallib`: QuartzCore's), each specialized with every constant 0 (or every byte `HAO_FC_FILL`) | specializations only |
| `binary-archive` | `-newBinaryArchiveWithDescriptor:error:` with METALLIB as the archive's URL (`lib/renderbox-archive.metallib` links to RenderBox's own); with `HAO_ARCHIVE_KERNELS=LIB`, then `add1`'s compute pipeline with that archive in `binaryArchives`, and the pipeline added to a new archive that is serialized into `TMPDIR` | an archive or nil with an error, and the pipeline; add and serialize are reported only |
| `fnptr` | `fnptr-27.metallib`: `fp_table` through a table of [twice, add_one, neg, twice] (entry `i % 4`) and `fp_addr` through taken addresses, each pipeline linking the three (`MTLLinkedFunctions.functions`) | 512 outputs exact; the handles' IDs and, for the shim's table, its words are printed |
| `fnptr-render` | as `render-color` with `fp_fragment`, whose red channel goes through entry 0 of a fragment-stage table (twice) | as `render-color`; UNSUPPORTED when the stage has no function handle and the device answers no function pointers from render stages (the lowered stage still gets its handle and table; the HD 4000 device answers NO) |
| `device-info` | `supportsFamily:` for every GPU family, the capability getters that gate paths the driver has no code for, a few limits | every answer printed (`[test] family`, `capability`, `value`); nothing raised |

Render read-back: a blit `synchronizeResource:` of the managed target, then `getBytes:`. On the host's own GPU
(M4 Max), through the system Metal and through Metal27 + shim (27's XPC compiler), all three render cases PASS with
maxdiff 0, so the expected values are right.

`summary.txt` has one line per run, `RESULT kernel=K status=S …` then `TEARDOWN …`, two verdicts (compute,
render) and a reflection line (`adapter-reflect-*` PASS with the same argument reflection as `control-reflect-*`).

| status | meaning |
|---|---|
| PASS | ran on the GPU; every output matched |
| FAIL | ran, wrong values (`first_bad`, `got`, `want`, `maxerr` / `maxdiff`) |
| NO-DEVICE / NO-LIBRARY / NO-PIPELINE | that step returned nil; the Metal error text follows |
| GPU-ERROR | the command buffer did not complete, or a texture, sampler or queue could not be made |
| CRASH signal=N / TIMEOUT | caught in the test process; backtrace in the log |
| SETUP-ERROR | the wrong Metal was loaded for the run (e.g. `DYLD_*` lost) |
| COMPILE-OK | host replay only (`HAO_COMPILE_ONLY=1`): the pipeline was created, nothing ran |
| UNSUPPORTED | the device answers the feature NO and gives no object for it |

Log prefixes in `<run>/log.txt`: `[shim]` (Metal image and UUID, ivar offsets, the three layouts, the flip),
`[standin]` (every request and reply; raw dumps in `<run>/dump/`), `[q2log]`, `[test]` (for render also two
pixels: `pixel(0,63)`, `pixel(63,0)`).

## The installed trial (`make.py installed`)

```sh
python3.14 -I src/metal/adapter/make.py installed OUT --cache ROSETTA_CRYPTEX/System/Library/dyld --metalold OCLP_METALOLD
# OUT/root/System/...: the four files below; OUT/build.json: inputs, toolchain, commit, sha256 of each, Metal27's UUID
```

`release/build/build metal27-installed --with rosetta-cache=ROSETTA_CRYPTEX/System/Library/dyld` runs the same build with
OCLP's MetalOld taken from the row `oclp_hardware`; its outputs are locked in `release/build/outputs.lock` (row
`metal27_installed`).

**On the user's Mac.** A release publishes the row's compiled files (the shim, the stand-ins) and the cut's
`check.json` (check.py's counts and errors; its lines of Apple's disassembly are kept as a count, the full record
stays in the build's `work/Metal27.check-full.json`); Metal27 and the cut's report are Apple-derived and are made by `release/make-on-mac` with

```sh
python3 -I src/metal/adapter/on-mac metal ROW --cache ROSETTA/System/Library/dyld   # ROW: the placed asset folder
```

the same cut, re-export and ad hoc signature as `make.py installed` (`cut_metal`), with Python and macOS's
`codesign` only (the UUID is read in Python; `adhoc_sign.py` makes the signature's size the same on any macOS). It
picks the build by the cache's UUID, skips `check.py` (developer tools), checks the cut against the build's
`cut_sha256` and each file against the build's `installed` pins in `inputs.json`, and writes nothing on a mismatch.
Both builds' files come out with their pinned hashes (26B131 Metal `42a1e514…`, 26C62 `f046b091…`).

| System file | What |
|---|---|
| `Frameworks/Metal.framework/Versions/A/Metal` | Metal27: the bundle's cut, re-exporting the installed shim by its absolute path, over OCLP's wrapper |
| `Frameworks/Metal.framework/Versions/A/libHaoMetal.dylib` | the shim, installed build (`-DHAO_METAL27_INSTALLED`); the same file from either build |
| `PrivateFrameworks/MTLCompiler.framework/Versions/{32023,32024}/MTLCompiler` | the stand-in, installed build (`-DHAO_STANDIN_INSTALLED`) |

Metal and both MTLCompiler paths are images of the x86_64 dyld cache. On the image dyld loads the file at such a
path instead of the cache's copy (an on-disk root) because dyld counts as an internal install
([golden-gate-dyld-internal](../../../patches/golden-gate-dyld-internal/README.md); earlier images used the
`ic_csr_internal=1` boot argument); that is how OCLP's wrapper replaces 27's Metal today. No cache image links MTLCompiler 32023 or 32024 (`ipsw dyld imports`); 27's Metal `dlopen`s them.

What the installed builds change (the routing, the flip, the layouts and the reflection cut are the same code):

- **Shim:** no flip unless `HAO_METAL27_INTERNAL=1`: every process compiles through `MTLCompilerService`, which must
  be 27.2.1's own (OCLP's 13.2.1 build cannot serve 27's Metal: `xpc-*` in target run 2), loading the stand-in. Nothing on stderr unless `HAO_SHIM_LOG=1`.
  A refusal (another Metal, MetalOld loaded, the flip's pattern or offset not found) never ends the process: it goes
  to the unified log (`log show --predicate 'subsystem == "org.hao.metal27"'`) and the shim does nothing more there.
- **Stand-in:** carries the type-7 template (generated from `inputs.json` at build); `HAO_DOWNGRADE_TEMPLATE` still
  overrides it. Nothing on stderr unless `HAO_STANDIN_LOG=1`; a compiler that cannot be loaded is a fault in the
  unified log, then `abort` as before. Both builds now map any `-std=metalM.N` above 3.0 to `-std=metal3.0` (was:
  only 4.1), since apps choose their language version.

Host replay with the installed shim and stand-ins in the r4 bundle (`HAO_REFLECTION=1`, `HAO_DOWNGRADE_TEMPLATE`
empty, so the built-in template): `add1`, `saxpy_long_name`, `source`, `render-color`, `render-texture`,
`render-source` give their pipeline as r4 did; no `[shim]` or `[standin]` line in any log; every type-1, type-7,
spliced and 31001 reply dump byte-identical to r4's (type 13 differs only in the run's folder paths); reflection
lines identical.

Host replay of each build's installed files (2026-12-15: Metal27, the shim found by its leaf name through
`DYLD_LIBRARY_PATH`, the stand-ins, in a copy of that build's bundle; the host runtime's driver bundle also under its
`root/System/Library/Extensions`, where 27's Metal checks the plugin path): 21 cases (compute, render, both targets,
reflection, function constants, CoreDisplay, stitching, linked functions, device info) give the same results as the
bundle on 26B131 and 26C62, 19 of them COMPILE-OK or PASS; `source` and `render-source` end in the runtime's lazy
GPUCompiler link (`__clang_metalfe_GPUCompiler_linkToBufferWrapper`) with the bundle too.

## The native route files (`native.py`)

```sh
python3.14 -I metal/adapter/native.py build OUT --cache CACHE      # a pinned build's x86_64 dyld cache folder
# OUT/root/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/{32023,32024}/Libraries/MTLCompilerOS.dylib
# OUT/root/System/Library/Extensions/<driver>.bundle/Contents/MacOS/impostor.dylib   (SKL, BDW, Bronze, X5000, X6000)
# OUT/build.json (the build, its cache UUID, every file's sha256), OUT/work/ (cache-dylib reports, check.py records)
```

27's own MTLCompiler of each version, cut with [cache-dylib](../../release/host-tools/cache-dylib) under its new
install name, `check.py` clean, signed ad hoc; and for each of OCLP's 12.5 MTL drivers a dylib under its impostor's
install name that only re-exports IOKit. OCLP's `impostor.dylib` also swizzles the five descriptor-private getters,
`-[_MTLDevice supportsFamily:]` and texture validation, and checks process names; under the shim it would translate
the shim's donor-layout copy a second time. The drivers bind only `IOConnectCall*` (AMD also `IORegistryEntry*`) from
it. Measured: 26B131 32023 `dc35d7f2…`, 32024 `4dd0d9cd…`; 26C62 32023 `8f7887bf…`, 32024 `7546398a…`; 0 `check.py`
errors each. [metal/pack](../pack/README.md) `gpu-skl-metal27` ships them.

## Donor drivers in a dyld cache (`donors.py`)

```sh
python3.14 -I metal/adapter/donors.py inventory EXTENSIONS [--name KBL] [--cache DIR ARCH] [--map MAP]
python3.14 -I metal/adapter/donors.py closure DIR ARCH IMAGE [--root DIR]... [--target DIR ARCH] [--direct]
python3.14 -I metal/adapter/donors.py cut DIR ARCH IMAGE OUT
```

A donor bundle whose executable is in the donor OS's dyld cache, not beside it: `inventory` lists each bundle's files
and whether its executable is present, and finds a missing one in the cache (file, LC_UUID, segments); `closure` its
dependencies, recursively, against another OS's cache; `cut` extracts it with
[cache-dylib](../../release/host-tools/cache-dylib), runs `check.py` (errors split into instructions Ivy Bridge lacks and
structural ones) and signs a copy ad hoc. Measured 2026-12-16 on macOS 26's 25G342 (`di-extensions-donors-25G342-20261110`,
its only cache is x86_64h): the KBL and ICL MTL and GL bundles hold `libigdmd.dylib` and no executable; the four are in
`dyld_shared_cache_x86_64h.03`. Cut: 0 structural errors each (CPU-only errors: KBL MTL 1,164, ICL MTL 1,191, KBL GL
7,795, ICL GL 7,820, instructions Haswell and later have); every symbol they bind exists in 26B131. Against 27's
Metal (abi.py drift, donor 25G342's Metal 373.7.1): KBL and ICL MTL each bind 36 ivars, 23 superclasses, 0 errors
(26C62: 27 deltas, 26B131: 23); the descriptor structs they read (30 call sites each) keep every field in 27: no
translation tables. Their IGC plugin (26's, x86_64h, AIRNT version 17) links no GPUCompiler 3802: the native route.

## Compile-reply cache and seed

With 27's Metal every compile runs in the calling process (or, later, in one compiler service instance per client),
one at a time. QuartzCore's generic fragment shader takes 81.5 s in OCLP's IGIL on the HD 4000 (45.4 s with the IGIL
filter), which blocks WindowServer until its watchdog ends it. [src/replycache.c](src/replycache.c) (C API in
[src/replycache.h](src/replycache.h), included by the stand-in, usable in a compiler service) answers a request from a
reply kept under a content key:

- **Profile** (format 3): one SHA-256 over every request-independent part: the format, the stand-in's source stamp
  (`make.py standin_source_sha`: every file the stand-in is built from), the type-7 template, the OS build
  (`kern.osversion`), the LC_UUIDs of Golden Gate's own Metal and GPUCompiler 32023 `libLLVM` and
  `libGPUCompilerImpl` (31001's `fixIr` reads 27's AIR with them), the switches that change a reply, and the
  compiler stack's digest. Each image counts as dyld loads it: the image loaded at its exact path, else the Mach-O on
  disk there (the pack's Metal27), else the process's dyld shared cache record, so a service that has not loaded
  Metal and a client that has agree. On an image these are its Metal27 (the cut's UUID: `0A0F6749…` 26B131,
  `0C728E18…` 26C62; Apple's `48F171CD…` / `12AD39CE…` stay in the cache) and its build's 32023 (26B131 `BA514B58…`
  `9BA459B6…`, 26C62 `C95FFABC…` `ABC291F2…`; `inputs.json` pins each build's).
- **Key**: SHA-256 over the profile, plugin-bound or not, the type, the plugin path, the plugin file's identity, the
  target data, and 27's request bytes. 27's bytes, not the translated ones: every translation is a function of what
  the key holds, and a hit must not pay for the type-1 AIR downgrade (a 31001 compile).
- **Switches in the key** (`standin.c key_switches`): `reflection`, `stitch`, `binds`, `compat`, `layouts`, `fnptr`,
  `air`, `types`, `link` (also the switch file `metal27-link-functions`), `native`. A test checks that every
  environment variable a stand-in source reads is keyed, moves a compiler input (the installed build then turns the
  cache off: the compilers, the helper, 32023, the template, `HAO_STANDIN_ROUTE`, `HAO_STANDIN_RUNTIME`,
  `HAO_MTLCOMPILER_NATIVE`), or changes no reply (logging, dumps, capture, the module-cache folder).
- **Stack**: `kStack` in `replycache.c` (OCLP's 3802/31001 MTLCompiler and GPUCompiler libraries,
  metal-compiler-compat, the Intel plugin, libIGIL-Metal, iCBE and iCBE-real, the IGIL runtime bitcode). A signed
  Mach-O counts by its code identity (load commands and page hashes, without the signature's size: a file signed in
  the builder VM and on the host agree), any other file by its SHA-256. A file the shared-cache fold took off disk
  counts with the seed's `stack.txt` identity.
- **Lookup**: the read-only seed (`/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/
  org.hao.metal27.replies`, recipe [golden-gate-metal27-replies](../../../patches/golden-gate-metal27-replies/README.md)),
  then the process's own cache, `DARWIN_USER_TEMP_DIR/org.hao.metal27/replies` (in the compiler service
  `/private/var/folders/…/T/com.apple.MTLCompilerService/org.hao.metal27/replies`, shared by every service instance of
  one user; written atomically, 256 MB at most). An entry carries its key and the SHA-256 of its bytes; one that does
  not check is ignored. Only status-0 replies are kept.
- **Switch files**: root-owned files in `/private/var/db/hao` (a compiler service gets no client environment):
  `metal27-replies-off`, `metal27-replies-seed-only`, `metal27-replies-cache-only`, `metal27-log`,
  `metal27-link-functions` (linked functions, above). The test build reads `HAO_REPLY_*` instead, and derives another
  image's profile as that image's service would: `HAO_REPLY_STACK_ROOT` (the image's root: its stack, plugin and
  Metal27 measured there), `HAO_REPLY_OS`, `HAO_REPLY_APPLE` (`NAME=UUID,…`: images the image has only in its cache).
- **Capture** (`make.py capture`): the installed stand-ins with the cache off that write every request with its key
  (`PROG-PID-NNNNN.cap`, `.caplog`, `.stack`) to `/private/var/db/hao/metal27-capture` (1777, root-owned), else to
  `DARWIN_USER_TEMP_DIR/org.hao.metal27/capture`. `make.py standins` builds the product stand-ins alone.
- **Seed**: [replyseed.py](replyseed.py) `build OUT --view PACK_TREE --captures SET --build BUILD --cache CACHE
  --expect tests/recorded/26B131.json`. The key is BUILD's installed service's, never the host's: `identity` checks
  separately against BUILD's record in `inputs.json` the image's Metal27 (the installed file's SHA-256 and the cut's
  UUID, neither Apple's Metal nor another build's), the build's x86_64 cache (its UUID and the three image UUIDs) and
  the replay engine; the harness's description of the key must equal replyseed.py's own derivation
  (`profile_digest`), and every key the harness gives must equal `request_key`'s. Every distinct request replays in a
  process of its own; only status-0 replies of processes that ended normally, with the outcome the recorded suite
  expects, are seeded; a family entry only after the family's other formats and hash give the same reply. The
  replay engine's GPUCompiler 32023 is the host's: 26C62's does not load on a 26B131 host (its `libLLVM` binds
  `_exclaves_indicator_chillpill_state`, which 26B131's libSystem lacks), so a 26C62 seed made here needs
  `--other-engine` and records it (`build.replay_engine_32023`). `replyseed.py hits` replays a process's requests
  against a built seed as the installed service reads it, then checks that #30's key misses after each
  code-generating input changes and that a damaged or misplaced entry is ignored.
- **Recorded-request suite**: [recorded.py](recorded.py) `run tests/recorded/26B131.json --captures SET --view
  PACK_TREE --build BUILD` replays the 693 distinct requests of the capture set (1,933 records of 26B131 laptop
  boots: Setup, the desktop, 48 apps), each in a process of its own with the cache off, and names every outcome
  (ok, refused, abort, timeout) that differs from [tests/recorded/26B131.json](tests/recorded/26B131.json); `check`
  checks the file without the store (CI).

Measured on the host (27.2.1, 26B131, Apple silicon, Rosetta), 2026-12-16, stand-in source stamp `75359acf…`, the
`gpu-hd4000-metal27` trees of this checkout (stack `429a2611…`, the same in both builds):

| | 26B131 | 26C62 (host engine) |
|---|---:|---:|
| distinct requests (records) | 693 (1,933) | 693 (1,933) recorded, 774 (1,371) remade for 26C62 (`requests.py`) |
| ok / refused / abort | 692 / 1 / 0 | 1,466 / 1 / 0 |
| seeded entries, family entries; seed tar | 692, 113; 23.1 MB | 1,466, 238; 44.5 MB |
| keys shared with the other build | 0 | 0 |
| WindowServer requests served from the seed (records), slowest answer (8 processes at once) | 70 of 70 (75), 2.7 ms | recorded: 70 of 70 (75), 2.9 ms; remade: 122 of 122 (210), 2.5 ms |
| every recorded request served from the seed (stamp `17f1b97d…`, before the native route's change) | 692 of 693 (the refusal is not seeded) | |
| #30 after a switch, the OS build, Metal27, the stack, the target data or the plugin path changes | miss, compiled (12.9-13.3 s) | miss, compiled (10.2-13.2 s); the slowest remade WindowServer request: 8.3-8.5 s |
| #30 with its entry damaged, or another key's entry under its name | entry ignored; its family entry answers | entry ignored; its family entry answers |
| `keys.json` of two runs (stamp `17f1b97d…`) | identical | identical |

Remade at stand-in source stamp `82c75baf…` (frontend27.c, metal/metal27-frontend): 26B131 `replyseed.py build`, 692
seeded entries and 113 family entries, the 70 WindowServer requests served (2.5 ms at most); 26C62 `requests.py make`
(the recorded and the remade 26C62 requests), 1,466 and 238, the 122 WindowServer-equivalent requests served (2.5 ms at
most); no key shared with the `75359acf…` seeds; the recorded suite with the switch off: 692 ok, 1 refused, 0
differences on 26C62 and 26B131.

The refusal is MPSNDArray's `custom_fn` (a call through a function cast). The 44 SceneKit `commonprofile_vert`
requests the Intel plugin asserted on (`hsModule`) under the replay runtime compile: the plugin compiles their vertex
fetch from source with 3802's frontend, which reads its precompiled headers by System path, and the replay runtime
now maps `/System/Library/PrivateFrameworks/{GPU,MTL}Compiler.framework` to its compilers (as `make.py host-runtime`
does); the laptop's own service had compiled all 44 (the capture set's device entries, status 0).

**26C62 requests are not 26B131's.** The same test-program cases through 26B131's and 26C62's Metal27 with the same
libraries give byte-identical requests (36 of 38; the two type-13 requests differ only in the bundle's own paths), but
26C62's system libraries are other bytes: 395 of 397 common `*.metallib` files differ, and every function module of
QuartzCore (240), SkyLight (33), CoreDisplay, CoreImage, SceneKit and CoreUI differs (`metalfe-32023.925.10`,
`macosx27.3.0` in place of `32023.922.4`, `macosx27.2.0`). 1,888 of the 1,933 recorded requests carry 26B131's
modules (every type 14 and 15, 1,169 of 1,193 type 1), so on a 26C62 image their keys are other keys. The 26C62 seed
therefore also holds 26C62 requests remade on the host from the recorded ones ([requests.py](requests.py), below).

### Another build's requests (`requests.py`)

A recorded request names what its process asked 27's Metal for, and every part of it can be read back:

- **Type 15** (`MTLSpecializeFunctionToArchive`): the function's name and module (the module is the library function's
  bitcode verbatim; the library's HASH tag is its SHA-256, which also sits at 0xf0), the constant-values block at the
  header pair 0x08 (u32 count, then per value u16 index, u8 `MTLDataType`, the value), the specialized name at the pair
  0xa8. The 32-byte hash at 0x38 is SHA-256 of u32 15, the module's SHA-256, the constants block and, with a specialized
  name, its `-[NSString hash]` as a u64 (27's Metal `createSpecializedFunctionHashForArchive`; a u64 1 follows when
  `MTL_REPLACE_FAST_MATH_WITH_RELAXED_MATH` is set). Recomputed for all 245 distinct recorded type-15 requests.
- **Type 1**: the stage's function and module, and after the module the pipeline script, an `AIRP` flatbuffer
  (`Air.PipelineScript`, the schema 27's Metal toolchain carries): both stages' function names and the render, compute
  or tile descriptor's state. Its enums have Metal's values; [requests.py](requests.py) maps each field to the
  descriptor's key path (`colorAttachments[0].pixelFormat`, `vertexDescriptor.layouts[1].stride`,
  `forwardProgressUsage`). Word 1 bit 0 is `MTLPipelineOptionArgumentInfo` (or `BufferTypeInfo`) asked.
- A function constant is set by name (Metal's reflection of the recording's library names each index), so a library
  that renumbers its constants gets the same values: 27.3's QuartzCore `fixed_frag_lpf_cpf` moves 65 and 66 to 67 and 68
  and declares two new optional constants, `fc_color_match_skip_premultiply0` and `1`, at 65 and 66.

`requests.py plan` writes one unit per recorded request that a System library can answer: its library by System path,
its functions (a stage named by a recorded specialization gets that specialization; each candidate is a unit of its
own), the constants by name, the descriptor's key paths. `run` asks the build's own Metal27 for each unit in a process
of its own ([requests/driver.m](requests/driver.m), the host replay, the libraries read from that build's System), the
stand-in recording what Metal sends (`HAO_STANDIN_CAPTURE_DIR`). `check` proves the plan on the recording's own build:
a unit's request that is byte for byte a recorded one stands for it. `collect` takes, from another build's run, the
request in the same place of the same unit as that request's counterpart. `make` does all of it from
[requests/pins.json](requests/pins.json) and builds the seed.

Measured 2026-12-16 (host 26B131; this checkout's stand-in, stamp `75359acf…`; the recorded set of 693 distinct
requests):

| | |
|---|---:|
| units planned (type 1 and 15 requests a System library answers) | 595 (542 requests) |
| recorded requests remade on 26B131 byte for byte | 457: 266 type 1, 191 type 15 (WindowServer 70 of 70) |
| planned, not remade | 85: 84 of one Mac Catalyst process (below), 1 SetupAssistantSupportUI fragment whose specialization's module is no library function |
| not planned | 129: 82 type 1 and 45 type 15 of modules made at run time (MPS and Espresso graphs, CoreImage's stitched kernels, 31001's source compiles), 2 type 1 without a pipeline script; and the 22 requests of types 13, 14 and 10 |
| 26C62 counterparts of the 457, per fill (unset, zero, one) | 457, 457, 457; 774 distinct requests |
| type 1 the same with the new constants unset and 0 | 266 of 266; with them 1, 91 differ |
| 26C62 seed: recorded and remade requests, replies, family entries | 1,467 distinct, 1,466 kept, 238; 44.5 MB tar |
| WindowServer's remade 26C62 requests served from the seed (`replyseed.py hits`) | 122 of 122 (210 records), at most 2.5 ms; 0 compiled |
| remade 26C62 requests the recorded-only seed answers (exact or family) | 0 of 774 |

The one process the driver does not remake ran as Mac Catalyst (it loads iOSSupport's AvatarKit): its requests carry the
process's platform at 0x110 (6, where every other process has 1) and word 1 bit 15, which 27's Metal takes from
bit 7 of `[[device compiler] compilerFlags]` (`MTLGetCompilerOptions`), flags the HD 4000 driver gives it. A Mac
Catalyst build of the driver gives the platform field, not the flag.

What only a 26C62 install can show: that 27.3's WindowServer asks for the same pipelines with the same constants and
state as 27.2.1's (its framework code changed with its shaders; the two new QuartzCore constants are the one change
the libraries show, and the seed holds them unset, 0 and 1); a capture there (`make.py capture`) answers it.

Tests: [tests/test_replycache.py](tests/test_replycache.py) (a fake compiler: key parts and every switch, the image's
identities, replyseed.py's key model against the harness, hit and miss, seed then cache, damaged entries, switch
files, capture records, the C and Python identities, the build records, the manifest check; the installed cache
inside 27's own compiler-service sandbox, [tests/sandbox_probe.c](tests/sandbox_probe.c);
`REPLYSEED_BUILD=DIR REPLYSEED_VIEW=TREE` also replays WindowServer's request #30 from a seed on the host's Rosetta
runtime), [tests/test_recorded.py](tests/test_recorded.py) (the suite's file; out-of-process outcomes).

## Compiler-service sandbox

The installed stand-ins run in 27's own x86_64 `MTLCompilerService` (the pack keeps 27's profile). The service
unsets `TMPDIR`, sets the user-dir suffix `com.apple.MTLCompilerService`, makes `DARWIN_USER_TEMP_DIR` and enters the
named profile `com.apple.MTLCompilerService` with `_TMPDIR` = its real path (`initializeSandbox`), before it loads
any compiler. The profile (`/System/Library/Sandbox/Profiles/com.apple.mtlcompilerservice.sb`; the file, its
`dyld-support.sb` import and `initializeSandbox` are the same in 26B131 and 26C62) lets it read all of `/System`,
map executables from `/System/Library`, read and write `_TMPDIR`, write `/Library/Logs/DiagnosticReports/MTLCompiler`,
read and write what a client's sandbox token opens (27's Metal sends one for the client's module cache,
`MTLGetModulesCachePath`, as `sandboxTokens`), read metadata under `/private` and `/usr`, every sysctl, the
preference domains `com.apple.Metal`, `com.apple.MTLCompilerService` and any-application, and a short list of mach
services (logd, diagnosticd, cfprefsd, notifyd, opendirectory). Measured on the host with the real profile, entered
the same way (an arm64 probe; the rules are the same for x86_64): a file under `/usr/lib` or in a folder outside
`/System` can be neither read nor loaded ("file system sandbox blocked open()"); `DARWIN_USER_CACHE_DIR` and
`/private/var/tmp` cannot be written, `chdir` is denied; in `_TMPDIR` mkdir, exclusive create, write, rename, read,
readdir, lstat and unlink work; `kern.osversion`, `mmap`/`mprotect`/`munmap` of 8 MB work.

| What runs in the service | Path or operation | Under 27's profile |
|---|---|---|
| stand-in, both compilers, GPUCompiler libraries, compat, Intel plugin, IGIL, iCBE, runtime bitcode | `/System/Library/...` read and mapped | allowed |
| reply seed | `/System/.../32023/Resources/org.hao.metal27.replies` read | allowed |
| reply cache, capture | `DARWIN_USER_TEMP_DIR/org.hao.metal27/` | allowed (was `DARWIN_USER_CACHE_DIR`: denied, every store failed and every lookup missed) |
| 31001's module cache (source requests) | 27's `-fmodules-cache-path`, the client's folder | allowed by the client's token (the installed build used to move it to the cache root: denied) |
| switches | `lstat` in `/private/var/db/hao` | allowed (metadata) |
| dumps, unrecognised stitching requests | trigger folder, then `DARWIN_USER_TEMP_DIR`, then `/private/var/tmp` | the temporary folder is allowed |
| the shim, `Metal.framework/Versions/A/libHaoMetal.dylib` | both MTLCompilers link Metal, which re-exports the shim | allowed (read: `/System`; mapped: `/System/Library`). Measured: an on-disk dylib at the same place in another framework (`CreateML.framework/Versions/A/CreateML`) loads, arm64 and x86_64 ([tests/test_installed.py](tests/test_installed.py) `ShimInTheCompilerService`) |
| a dylib under `/usr/lib` (where the shim was) | read, mapped | denied: `libLeaksAtExit.dylib`, `libgmalloc.dylib` "file system sandbox blocked open()"; with the shim there no compiler would load |
| the shim's weak `/usr/lib/hao-live-text/LiveText.dylib` | weak load | denied; a weak load, nothing in the service uses it |
| `open_31001`'s retry with cwd `/` | `chdir` | denied; only reached when the first `dlopen` fails, which the pack's absolute helper path prevents |
| Intel plugin's preferences | domain `com.apple.MTLIntelCompiler` (shader dumps) | not in the profile's domains: no value, the plugin's default (no dumps) |
| unified log, os_log | logd, diagnosticd | allowed |

## Host replay

The host (Apple silicon, x86_64 under Rosetta) has no HD 4000. metal/shaders' replay interposer (`ip.dylib`,
`src/interpose.c` and `src/resources.h`) fakes its IOAccelerator, so OCLP's driver creates an `MTLIGAccelDevice` and
the whole compile path runs, up to the pipeline state. Resources have memory: the fake shared object is a real
`IOAccelShared` instance, so the host's own IOAccelerator makes them, and the fake kernel answers with anonymous CPU
memory, a GPU address and the client-shared blocks (`RP_RESOURCES=0`: every resource NULL, as before). Nothing
executes on a GPU, so draws and read-back still cannot run on the host.
The adapter needs a runtime whose OCLP files link `/System/.../Metal` (so Metal27 serves them), not the runtime's
own MetalOld:

```sh
python3.14 -I src/metal/adapter/make.py host-runtime HOSTRT --from REPLAY_RUNTIME [--laptop-paths] [--pack PACK]
src/metal/adapter/host-replay.sh HOSTRT OUT/metal27-adapter-test RUNS NAME render-texture render-27.metallib
src/metal/adapter/host-control.sh REPLAY_RUNTIME OUT/metal27-adapter-test OUT/work/host/metal-adapter-test-r38 \
    RUNS NAME render-texture render-27.metallib
```

The interposer also serves the System files the runtime's compilers open by absolute path from the runtime's
`root/` (any `/System/...` path with a copy there, for `stat`, `open`, `fopen`, `access` and `dlopen`); `host-runtime`
puts the GPUCompiler and MTLCompiler frameworks there, so 3802's frontend finds its precompiled headers and
libGPUCompiler `libGPUCompilerImplLazy.dylib` (AvatarKit's SceneKit profiles: 1,098 of 1,098 pipelines on the census,
966 undecided before). `host-runtime` builds `bin/ip.dylib` from this checkout's `metal/shaders/src/interpose.c`; the
replay runtime's own copy predates the `root/` lookups (with it the census leaves the 966 undecided).
`--pack PACK` (a [metal/pack](../pack/README.md) `gpu-hd4000-metal27` tree) takes the compile path's files as the pack installs them: its Intel runtime (`root/`), argbuf's iCBE wrapper as `dl/iCBE.dylib` over the repaired iCBE as `dl/iCBE-real.dylib`, `libhaoMetalCompilerCompat.dylib` and the IGIL filter (`dl/`; its 3802 libLLVM link renamed to `fw/`'s copy in its own load command, since install_name_tool refuses an image cut from a dyld cache); `HOSTRT/pack.txt` records them. The census ([census27](../shaders/census27/README.md)) runs on such a runtime.
`REPLAY_RUNTIME` is a runtime made by `src/cache/shaders/lib/prepare.py` (r38 was used). `--laptop-paths` restores OCLP
31001 libLLVM's relative helper path, as installed on the target. `host-control.sh` runs the same case under the
runtime's MetalOld with the stand-in in capture mode (`HAO_STANDIN_ROUTE=3802`), so MetalOld's 3802 requests and
replies land next to the adapter's for a byte comparison.

## Results so far

**Host replay, compute (2026-11-12, Q2 and r2).** 27.2's Metal compiled `add1`, `saxpy_long_name` and an MSL
source kernel to `MTLIGComputePipelineState` (maxTotalThreadsPerThreadgroup 1024) for metallibs at the 27.2 and
11.0 targets: 6/6 COMPILE-OK, the same as MetalOld. The downgraded module is identical to MetalOld's, and 3802's
reply too except one statistics byte that also differs between two MetalOld runs. A kernel with threadgroup
barriers crashes in the Intel backend exactly as under MetalOld (the known AIR repair, not the adapter).

**Laptop run 1 (r1, 2026-11-12 16:04): aborted.** Control 5/5 PASS. The adapter made the real HD 4000 device
(`MTLIGAccelDevice`, llvmVersion 3802), loaded the library, reached the stand-in and loaded OCLP 3802 and the
Intel plugin. Then every adapter run aborted (signal 6) in the stand-in: `dlopen` of 31001 failed with
`Library not loaded: System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib`.
OCLP's 31001 `libLLVM.dylib` (payload 13.2.1-25) links its helper by a relative path, which dyld resolves against
the current directory: `/` in `MTLCompilerService`, the bundle folder in the test. The host never hit it because
its runtime had the helper relinked to `@loader_path`. The requests were not the cause: the target's dumps were
byte-identical to the host's.

**Laptop run 2 (r2, 2026-11-12 16:42): PASS (compute).** r2 preloads the helper by its absolute path and moves the
frontend module cache. Results:

| run | result |
|---|---|
| control (5) | PASS, `Intel HD Graphics 4000`, threadExecutionWidth 32, maxTotalThreadsPerThreadgroup 1024 |
| `adapter-add1`, `-saxpy`, `-source`, `-11-add1`, `-11-saxpy` | PASS, same device and values (add1 exact over 1024 floats, saxpy maxerr 5.34e-07, same as control), teardown OK |
| `adapter-manual-*` | NO-DEVICE (expected: the IOAccelerator has `MetalPluginName` but no `MetalPluginClassName`) |
| `xpc-*` | NO-PIPELINE `XPC_ERROR_CONNECTION_INTERRUPTED`: the image's `MTLCompilerService` is OCLP's 13.2.1 build, whose `CompilerPluginInterface(int)` knows only 3802 and 31001; for 27's 32023 it calls address 0 |

Verdict: macOS 27's own Metal ran both kernels on the HD 4000 with correct results, through 27.2.1's
`MTLCreateSystemDefaultDevice`, in process.

**Host replay, render (r3, 2026-11-12).** All six render cases (`render-color`, `render-texture`, `render-source`
for metallibs at the 27.2 and 11.0 targets) give `MTLIGRenderPipelineState` through 27's Metal, and the same under
MetalOld. Each stage's downgraded module is identical to MetalOld's, and 3802's replies are the same size and
differ only in the same few bytes that also differ between two MetalOld runs (a 4-byte value near the start and
two 5-byte values near the end, process-specific). Without the descriptor translation (`HAO_METAL27_LAYOUTS=0`)
the first pipeline aborts in the driver's vertex function key. The compute cases still give 6/6 COMPILE-OK.

**Laptop run 3 (r3, 2026-11-12 17:55): compute PASS again, render aborted.** Control render 3/3 PASS (maxdiff 0).
Every adapter render case (27.2 and 11.0 targets, and `nolayouts`) compiled both stages through 31001 and 3802,
then aborted (signal 6) inside 27's Metal, called from `libmetal-framebuffer.dylib`'s pipeline hook. The hook is
not the cause: it asks for `MTLPipelineOptionArgumentInfo` reflection, and 27's input-stage reflection reader
aborts on 3802's vertex reflection (the second table, see How it works). The host replay reproduces it with the
image's two driver dylibs added to its driver (the abort, the same stack), and without them with `HAO_REFLECTION=1`
alone, for compute too: every adapter pipeline that asks for reflection aborted, render or compute.

**Host replay, reflection (r4, 2026-11-12).** With the stand-in's cut: all ten cases (`add1`, `saxpy_long_name`,
`source`, `render-color`, `render-texture`, `render-source`; 27.2 and 11.0 targets) give their pipeline with
`HAO_REFLECTION=1`, and every argument's reflection (name, type, index, active, access, buffer alignment, size and
data type, texture type and data type, array length) is identical to MetalOld's for the same case
(`host-control.sh`). With the image's framebuffer and selector dylibs on the replay driver, all render and compute
cases give their pipeline; `HAO_STANDIN_REFLECTION=0` aborts as on the target. Fragment replies are not changed;
vertex replies lose 44 bytes (one table entry), compute replies 8 (an empty table).

**Host replay, function constants (r5, 2026-11-30).** The laptop's WindowServer segfaulted at first boot in its
first pipeline (`CoreDisplay::MetalDevice::GetGPUPassRenderPipelineState`): a type-15 request to 31001, in 32023's
`WriteBitcode31001ToFile` under the helper's `fixIr`. The host replay reproduces it with the system's own CoreDisplay
metallib (`fc-coredisplay`: `ViewportToNDC` + `GPUPass` specialized with its two uint constants): SIGSEGV on the type-15
request for each of four constant pairs, and the same request sent alone faults only when 3802 was loaded first.
With `helper_binds` (3 pointers moved, none left in an OCLP image) all four give `MTLIGRenderPipelineState` (type 15, then two type-1 requests through the
downgrade, reflection asked for), and the type-15 reply equals the reply without 3802 loaded. `fc-compute` and
`fc-render` (27.2 and 11.0 targets) give their pipelines before and after; the other cases' requests are
byte-identical to before the change. 3802's replies differ between any two runs, with or without the change and
under MetalOld too, in 1 to 6 bytes at the same offsets, same size (not identified; a per-process value).

**Host replay, binary archives and the device's answers (2026-12-01).** In an app sweep on the target, iconservicesagent
(6 reports), the Dock's extra service (5) and Siri (1) aborted in `RB::FunctionLibrary` → `-[_MTLBinaryArchive
initWithOptions:device:url:error:]` → `+[MTLLoader sliceIDForDevice:…]` ("Target device architecture is nil"). The host
replay reproduces it (`binary-archive` with RenderBox's archive: CRASH signal 6, the same assertion). Under MetalOld
(`host-control.sh`) the same call gives an archive, a pipeline that names it compiles, a new archive takes the pipeline
and `serializeToURL:` fails with an error. With the shim's architecture of zeros 27's Metal gives exactly that
(`url=1 archive=1 error=-/0 pipeline=1 new=1 add=1 serialize=0`; `HAO_METAL27_SELECTORS=0`: the abort). Not run on the
target yet. `device-info` gives the same answers under MetalOld and under 27's Metal on the replay device: families
Mac1, Common1, Common2 (no Mac2, no Metal3); function pointers, binary function pointers, dynamic libraries, ray
tracing, mesh shaders and indirect command buffers NO; binary archives and pipeline libraries YES. The one difference:
`supportsDynamicAttributeStride` is unanswered under MetalOld and NO under 27.

**Host replay, 27.3 (2026-12-15).** The same bundle built from each pinned build (`make.py bundle`, the r38 runtime
with `--laptop-paths`): `add1`, `saxpy_long_name`, `source`, `render-color`, `render-texture`, `render-source` (with
`HAO_REFLECTION=1`), `fc-compute`, `fc-render` at the 27 and 11 targets, `fc-coredisplay`, `stitch`, `binary-archive`
and `device-info`: 20/20 COMPILE-OK or PASS on 26B131 and on 26C62. Reflection lines and the 60 `device-info`
answers are identical between the builds; on 26B131 every request is byte-identical to the one before the 26C62
changes, and the replies differ only in 3802's per-process bytes. Compute cases ended with a signal in teardown on the
fake device (exit 111), before and after; resource memory in the interposer ended that (below).

**Compute teardown on the host (2026-12-15).** The signal was the fake device's: decoding the kernel binary allocates
its heap through `IOAccelResourceCreate`, which the replay interposer answered with NULL. With resource memory the 20
cases above end with exit 0 (the 8 compute cases exited 111 before), threadExecutionWidth 32 as on the laptop (0
before), and the stand-in's 95 requests are byte-identical to before except the 8 that name the run folder.

**OCLP's 12.5 SKL driver (2026-12-15).** tests/test_replay_12_5.py runs the SKL driver (12.5-25) as the replay's
driver: its `impostor.dylib` replaced by an IOKit re-export, PCI ID 0x1916, and the two device-info fields it tests set
(selector 11's 92-byte struct, offsets 0x14 and 0x38; tests/fake_devinfo.c). The shim lets it through (72 ivars, 31
superclasses, 263.8's tables), 162 selectors attach to its 14 classes (141 to 13 before the function-pointer answers and the
function handle's `gpuResourceID`), 27's `-initWithAcceleratorPort:` hands over to
the driver's `-initializeDevice:sharedRef:`, and the device initializes (13 resource pools, 4 fixed allocators):
`Intel(R) Iris(TM) Graphics 550`, llvmVersion 3902, families Mac1, Mac2, Common1–3; function pointers, dynamic
libraries, ray tracing and binary archives answered YES by the driver. Its compiler plugin is 12.5's IGC plugin
(`AppleIntelGraphicsShared.bundle/Contents/MacOS/libMTLIGCCompilerPlugin.dylib` with `libigc.dylib`), which the
stand-in gives to 27's own MTLCompiler (Native route). The bundle's cases, 26B131 and 26C62 bundles each with its own
build's `MTLCompilerOS.dylib`: 21/21 COMPILE-OK or PASS (`add1`, `saxpy_long_name`, `source`, `render-color`,
`render-texture`, `render-source` with `HAO_REFLECTION=1`, `fc-compute`, `fc-render` at the 27 and 11 targets,
`fc-coredisplay`, `stitch`, `linked`, `binary-archive`, `device-info`), threadExecutionWidth 32, teardown OK; the same
21/21 with OCLP's 3802 and 31001 absent, every request then native (types 1, 13, 14, 15). `dynamic-library` (a
dynamic library from source made an `MTLDynamicLibrary` for the device) gives one too: its type-10 request goes to
27's compiler, which answers it through the plugin's classic entry point (status 0, 6,352 B; the plugin has no
`AIRNTEmitDylibImageWithModuleRef`); whether that code runs needs the GPU. The HD 4000 answers it NO-DYLIB (not
supported, the shim's capability answer). With the native route off
(`HAO_STANDIN_NATIVE=0`) OCLP's 3802 also takes the IGC plugin and compiles the downgraded modules: 20/21 (`linked`
fails).

**Skylake: the stand-in against 27's own MTLCompiler loaded without it (2026-12-16).** The same SKL replay, with
the bundle's stand-ins (this checkout) or with 27's own MTLCompiler of one version (`native.py`'s cut of that build)
at both `Versions/3202x/MTLCompiler` paths, so 27's Metal loads Apple's compiler itself and no stand-in is in the
process (checked in each run's load log). Routes: stand-in 32023, stand-in 32024 (`HAO_MTLCOMPILER_NATIVE`), stock
32023, stock 32024, and on 26B131 also the host's own `/System` 32023 (no MTLCompiler in the bundle). 26 cases: the
21 above at both targets, `fnptr`, `fnptr-render`, `dynamic-library`, `binary-archive` with RenderBox's archive and
with `HAO_ARCHIVE_KERNELS` (a pipeline from an archive, a new archive, `addComputePipelineFunctions`,
`serializeToURL`), and `async` (8 source libraries and their compute pipelines with completion handlers, 2 render
pipelines with one, 8 pipelines from 8 threads: 36 compiler requests). 26C62: 104 runs, 26B131: 130 runs; every
case gives the same RESULT line (timing aside), the same reflection lines and TEARDOWN OK on every route: 22
COMPILE-OK, 3 PASS, `fnptr-render` UNSUPPORTED (`supportsFunctionPointersFromRender` NO) each. Every reply of 27's
compiler came before its `BuildRequest` returned (164 native requests per build); in one process 27's Metal makes one
compiler call at a time (`async`: never two in flight). With the in-process compiler 27's Metal calls a completion
handler on its compile queue, and a compile started inside the handler `dispatch_sync`s onto that queue (libdispatch
traps, SIGILL), with or without the stand-in: `async` starts its pipelines outside the handlers. Not covered on the
host: 27's `MTLCompilerService` (XPC). Without the in-process switch launchd starts the host's arm64 service, which
aborts in `CompilerPluginInterface::messageHandler` (`XPC_ERROR_CONNECTION_INTERRUPTED` for `add1`, `source`,
`render-color`, both builds) and could not load the x86_64 IGC plugin anyway; the service, its sandbox and the plugin
path check need a Skylake Mac.

## Verify

```sh
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests
METAL_ADAPTER_METALOLD=OCLP_METALOLD METAL_ADAPTER_METAL27=OUT/work/Metal27.cut[:OUT_26C62/work/Metal27.cut] \
METAL_ADAPTER_PSP=PATCHER_SUPPORT_PKG METAL_ADAPTER_BUNDLE=OUT/metal27-adapter-test METAL_ADAPTER_HOSTRT=HOSTRT \
METAL27_ROSETTA_CACHE=CACHE_26B131[:CACHE_26C62] \
METAL_ADAPTER_R2_RESULTS=LAPTOP_RESULTS/20261112-164152 METAL_ADAPTER_TEMPLATE=R2_TEMPLATE \
METAL_ADAPTER_R3_RESULTS=LAPTOP_RESULTS/20261112-175530 METAL_ADAPTER_INSTALLED=INSTALLED_OUT \
METAL_ADAPTER_NATIVE=NATIVE_OUT \
    python3.14 -I -B -m unittest discover -s src/metal/adapter/tests
```

Function pointers ([tests/test_fnptr.py](tests/test_fnptr.py), Xcode and a macOS 27 host): the stand-in's lowering on
requests in 27's layout made from tests/air/fnptr.metal (no indirect call or table intrinsic left, dispatcher cases
by function type and index, the table argument a `uint` buffer, the stage's own triple and lists, refusals, the null
function for an unlisted reference, the reply trailer), and both GPU runs above; the host replay's `fnptr`,
`fnptr-render` and `linked` cases are in test_helper_binds.py, the SKL driver's in test_replay_12_5.py.

Without Apple binaries (Xcode needed for the compiled parts): the selector table ([tests/test_selectors.py](tests/test_selectors.py):
the installed shim and a fake driver image, classes placed like the HD 4000 driver's under the host's own x86_64 27
Metal in Rosetta; before, 27's stubs raise or nothing answers; after a device of the fake driver is made, every
selector answers from the shim with the answers above, forwarded arguments checked, the driver's and another image's
answers kept, a second attach adds nothing, `HAO_METAL27_SELECTORS=0` adds nothing; with `METAL_ADAPTER_HOSTRT` and
`METAL_ADAPTER_BUNDLE` also `binary-archive` on RenderBox's archive through the real driver, with and without the
table, and the protocol coverage above); inputs, both builds' pins, the build by cache UUID and their refusal; the
driver ABI pins and `ivars.inc`'s rows; the template's framing;
`add_reexport` on a dylib built here; `run.sh`'s syntax; the stand-in's type-7 build, module splice, refusal of an
unknown layout and type-13 rewriting, on synthetic requests, built natively from `src/standin.c`; its reflection cut
on synthetic replies (vertex and compute cut; fragment, newer versions, a wrong table count and a reply that is not
a section list left alone); `helper_binds` against native fakes (weak names coalesced into a fake 3802 LLVM are
bound back to the fake 32023 LLVM and to the helper's own definition, through `__got` and through a function pointer in
`__data`, natively and for x86_64 with chained fixups and with bind opcodes; the re-walk counts what cannot move;
`-k HelperBinds`; with `METAL_ADAPTER_HOSTRT` and
`METAL_ADAPTER_BUNDLE` also `fc-coredisplay` through the real compilers, with and without the binds); `abi.py`'s
parser, layout (unions, objects, 32-bit bitfield units), field mapping and table output on encodings written in
the test.

With the variables: `METAL_ADAPTER_METALOLD` and `METAL_ADAPTER_METAL27` (each cut checked against a build's pin in
`inputs.json`) generate `layouts.inc` in a temporary folder, recompute it from its own encodings, and check its bit
positions against what both binaries' getters read and the driver's read offsets landing on the right fields; with
both cuts, their tables are equal and the flip's pattern matches once in each, at the recorded offset.
`METAL_ADAPTER_PSP`: `ivars.inc` is what `make.py ivars` makes, the HD 4000 driver's private-struct readers are the 26
call sites above and take every struct const, each 12.5 driver's call sites are counted and mapped to structs of
`READS['263.8']`; with a cut, `driver-abi` has no error, and `layouts.inc` also carries 263.8's five tables (their
compute pipeline offsets checked against both binaries' getters, the 12.5 drivers' reads landing on the right
fields). With both cuts: `_MTLDevice`'s moved-ivar readers (above). [tests/test_replay_12_5.py](tests/test_replay_12_5.py):
with `METAL_ADAPTER_PSP` the 12.5 drivers' impostor binds and swizzles; with `METAL_ADAPTER_HOSTRT` and a `--psp`
`METAL_ADAPTER_BUNDLE` too, the SKL replay above through this checkout's replay interposer (device-info; without
27's own compiler the 3802 route); with `METAL_ADAPTER_NATIVE` (`native.py build` for the bundle's build) also `add1`
and `render-color` through 27's own compiler, and `source` with OCLP's 3802 absent. `tests/test_standin.py` Native:
the native route against fake compilers (a fat plugin linking GPUCompiler 3802 keeps the 3802 route; another plugin
goes native with its request unchanged; an unreadable plugin and `HAO_STANDIN_NATIVE=0` keep the 3802 route, a
missing native compiler fails the request with nothing sent to 3802; without 3802 every request is native).
`tests/test_native.py`: the native route's service lifecycle against a fake 27 compiler (tests/native_fake.c,
tests/native_harness.c): a reply handler that makes a service on another thread or compiles again on its own, 8
devices compiling at once (builds overlap), Destroy during a build and before a late reply (the native service goes
after it), one reply per request when the compiler replies twice, 200 services, and a missing native compiler
(SetPluginPath -1, the request fails, 3802 gets nothing); each of these failed or hung before.
`tests/test_installed.py`: the installed stand-in built natively (silent, its template equal to `make.py`'s); the
installed shim, built with an empty layout table, loaded under Rosetta into a process whose Metal is the host's own:
quiet refusal, the process goes on (the test build still exits 70). `METAL_ADAPTER_INSTALLED=OUT` (a `make.py
installed` result) checks `build.json` against the files, and a Rosetta probe on OUT's Metal27: no in-process
switch and nothing on stderr by default, the switch with `HAO_METAL27_INTERNAL=1`, the shim's log with `HAO_SHIM_LOG=1`; with
`METAL_ADAPTER_BUNDLE` too, OUT's Metal is the bundle's.
`METAL_ADAPTER_BUNDLE` runs a Rosetta probe that makes texture, render pipeline and colour
attachment descriptors through 27's public API and reads their private structs through the shim, from a dylib in a
folder named like the HD 4000 driver's bundle, checking every value at MetalOld's offset (and that ordinary callers
still get 27's struct), the copy reused and translated again after a change, eight threads at once, and a write
reported; with a `--psp` bundle, the same from a folder named like the SKL driver's bundle at 263.8's offsets
(compute pipeline, texture, render pipeline, render pass), and a shim rebuilt with MetalOld's tables alone refusing
the SKL driver (exit 70) while letting the HD 4000 driver through. `METAL_ADAPTER_R2_RESULTS` makes the stand-in rebuild target run 2's own type-7 and spliced type-1
requests from its type-1 requests and 31001 replies, byte for byte, with the built template (and the captured one,
with `METAL_ADAPTER_TEMPLATE`). `METAL_ADAPTER_R3_RESULTS` runs the reflection cut on target run 3's own 3802
render replies: each vertex reply loses only its table, each fragment reply is left alone.

Host replay of the reflection matrix: each case with `HAO_REFLECTION=1` through `host-control.sh` and
`host-replay.sh`, then the `[test] reflection` lines of the two logs compared. To reproduce the image's driver, add
the two weak dylibs to a copy of the host runtime's driver with
`patches/metalold-selectors/src/add_weak_dylib.py` (the edit `patches/golden-gate-metal-framebuffer/edits/driver.json`
declares; the `metalold_selectors` and `metal_framebuffer` input rows' dylibs, by their absolute path) and sign it
ad hoc.
