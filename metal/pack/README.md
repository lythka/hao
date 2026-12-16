# metal pack

Writes the metal27 stack as an installer hardware pack: a file tree rooted at the target volume, which
`hao-installer finalize` copies onto the System volume as it is (`<sources>/hardware/<pack>/`), and a manifest of
every file in it. Two packs:

- `gpu-hd4000-metal27`: macOS 27's own x86_64 Metal on the Intel HD 4000 (MacBookPro9,2) with OCLP's 11.7.10 driver
  and legacy compilers, in place of OCLP's Metal wrapper and MetalOld;
- `gpu-skl-metal27` ([gpu-skl-metal27.json](gpu-skl-metal27.json)): the same Metal on Intel Skylake with OCLP's 12.5
  driver stack, compiling with the System's own MTLCompiler, untouched, and the 12.5 IGC plugin (Skylake below).

```sh
python3.14 -I metal/pack/pack.py build metal/pack/gpu-hd4000-metal27.json NEW_OUT --build 26B131 \
    --store STORE --metal27 MAKE_PY_INSTALLED_OUT --system SYSTEM \
    [--input repairs=METALLIB_OUT --input hello=METALLIB_OUT] [--with oclp-compiler-sandbox]
# NEW_OUT/gpu-hd4000-metal27/        the tree, paths relative to the target volume's root
# NEW_OUT/gpu-hd4000-metal27.manifest.json   path, sha256 (or link), mode and source of every file; edits; omissions
python3.14 -I metal/pack/pack.py check NEW_OUT      # the tree against its manifest
python3.14 -I -B -m unittest discover -s metal/pack/tests
```

`STORE` holds the pinned artifacts the spec names (`artifacts/...`). `--metal27` is
[metal/adapter](../adapter/README.md) `make.py installed OUT` for the same build. `--system` is that build's System
volume (mounted read only), needed for the repaired libraries. `--input NAME=DIR` gives any input from a local build
instead of the store; `repairs` and `hello` are [metal/shaders/metallib](../shaders/metallib/README.md) outputs made
from that System (`profiles/metallib-repairs-golden-gate.txt`, `profiles/hello-golden-gate.txt`).

## What is in it

| Piece | From | Where |
|---|---|---|
| HD 4000 driver stack: GL, MTL and VA drivers, the Capri framebuffer and HD 4000 kexts, IVBVA, GraphicsShared | OCLP (PatcherSupportPkg 2.0.5, 11.7.10 and 11.7.10-23.4) | `System/Library/Extensions` |
| legacy compilers: MTLCompiler 31001 and 3802, GPUCompiler 31001 and 3802 | OCLP (13.6-25, 13.2.1-25) | `PrivateFrameworks/{MTL,GPU}Compiler.framework/Versions/` |
| video decode (AppleGVA, AppleGVACore) and OpenCL (IGIL plugins, kernels, runtime) | OCLP (11.7.10; 12.5, then 11.6) | as OCLP installs them; no NVPTX (Kepler) files |
| 27's own Metal with the shim re-exported, the shim `libHaoMetal.dylib`, the compiler stand-ins (32023, 32024) | `make.py installed`, cut from the build's own x86_64 dyld cache | `Metal.framework/Versions/A/{Metal,libHaoMetal.dylib}`, `MTLCompiler.framework/Versions/3202{3,4}` |
| the shader repair library the stand-ins bind into 3802 | `libhaoMetalCompilerCompat.dylib` | `MTLCompiler.framework/Versions/3802/Libraries` |
| 31001's `libLLVM.dylib` with its helper's path made absolute | OCLP's, one byte pattern replaced, ad hoc signed | `GPUCompiler.framework/Versions/31001/Libraries` |
| Intel shader runtime with OCLP's 4,357 blocks and the 1,251 helpers, the repaired iCBE (`iCBE-real.dylib`), argbuf's iCBE wrapper, the IGIL filter | `metallib runtime-build` of the `oclp_hardware` row's files (input `quad`), rows `metal_argbuf`, `igil_compiler` | `AppleIntelGraphicsShared.bundle`, `AppleIntelHD4000GraphicsGLDriver.bundle` |
| argument buffers and ASTC (`libargbuf`), framebuffer reads, planar surfaces | rows `metal_argbuf`, `metal_framebuffer`, `hd4000_planes` | driver bundle, `usr/lib`; the driver weakly loads all three |
| repaired system shader libraries (28, `profiles/metallib-repairs-golden-gate.txt`) and the hello library | `metallib` from the build's own System | the libraries' own paths |
| the compile-reply seed | row `metal27_replies` | `MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies`, only when its key matches |

Not in it, and why:

| Left out | Why |
|---|---|
| OCLP's Metal wrapper (`Metal.framework/Versions/A/Metal`) and `MetalOld.dylib` | replaced by 27's own Metal |
| OCLP's 13.2.1 `MTLCompilerService.xpc` | 27's Metal needs 27's own service (OCLP's knows only 3802 and 31001); the target's own stays |
| OCLP's 12.5 compiler-service sandbox profile (`(allow default)`) | 27's own profile stays; `--with oclp-compiler-sandbox` installs OCLP's, the profile every metal27 trial so far ran with |
| OCLP's 26.0 copies of RenderBox, Tungsten, VFX, VectorKit and AlloyCommonLibrary metallibs | the repaired 27 libraries replace them |
| `libmetalold-selectors.dylib` | its selectors are MetalOld's; the shim's `selectors.m` gives 27's Metal the same answers on the driver's classes |
| `libhelloblur.dylib` | only OCLP's wrapper loads it; nothing does on this route |
| shader caches (`PerUserSeed/metal/...`) | MetalOld's cache layout and compiler keys (`com.apple.metal/31001`); 27's Metal does not read them |
| RenderBox `archive.metallib` removal | not needed: 27's Metal loads it as a binary archive with no slice for this GPU and compiles from AIR (`metal/shaders/census27`) |
| OCLP bookkeeping (`OpenCore-Legacy-Patcher.plist`, `rc.server`, `Library/Relocated Extensions`) | not Metal; the installer's OCLP layer |

## Checks

Every input is checked before anything is written; on any refusal no output is left:

- store files and trees by the sha256 the spec pins (a tree: every file's path, sha256 and mode, every link);
- `--metal27` by its `build.json`: cut from the build's own x86_64 dyld cache (`cache_uuid` per build), every file present;
- repaired libraries by their `build.json` (`system_build` is the build) and `SOURCES`: each library they replace has
  the sha256 of `--system`'s own (`--system`'s own build must be the build asked for);
- the Intel runtime (`runtime.igil64.split`) of a pack with the compiler stand-in holds every helper block this
  checkout's generators make (`metal/shaders/metallib` `quad-shuffle`, `lib/collective_runtime.py`,
  `lib/air_runtime.py`: 1,251): the stand-in's AIR translation links against them, and a module calling a name the
  runtime lacks is a failed compile. The manifest records the counts (`runtime`);
- the reply seed by its key: made for the build, made by the pack's stand-in (both stand-ins carry the seed's source
  stamp, the key's `translator`, and its downgrade template, as metal/adapter `stackcheck.py` checks an image), the
  compiler stack's digest (`replyseed.py` `stack()`, the identity the stand-in computes) measured on the pack's own
  tree equals the seed's, the key's Metal is the pack's Metal27 (its LC_UUID: what the installed compiler service
  loads), and the key's parts give its profile (`replyseed.py` `profile_digest`, replycache.c format 3). Otherwise it
  is left out and the manifest says why.

- every input's provenance (spec `"provenance": "required"`). OCLP's payload is `third_party`, pinned by sha256. The
  reply seed is `verified_by` its key (above). Every other input is `built`: each file the pack takes is in the input's
  build record with the same sha256 (`outputs`, `files`, `output_sha256` or a SHA256SUMS). Each declared source
  (files and folders of this checkout) equals the record's digest, or, when the record names none, is unchanged
  since the record's clean `commit` (git). A mismatch refuses the pack, unless the input says why it is a deliberate
  reuse (`reuse`). The manifest's `provenance` gives each input's status, commit, file and source counts, and what a
  reuse differs in. In `gpu-hd4000-metal27`, two inputs are labelled reuses: `compat` (its record names the dylib but
  not compat.c) and `igil` (built from a dirty tree in a layout this repository replaced).

Edits are made in the pack's tree: `weak-dylibs` adds `LC_LOAD_WEAK_DYLIB` commands after the existing ones (ordinals
unchanged) into zero header padding; `bytes` replaces one exact match; both re-sign ad hoc keeping the identifier.

## Skylake (`gpu-skl-metal27`)

```sh
python3.14 -I metal/pack/pack.py build metal/pack/gpu-skl-metal27.json NEW_OUT --build 26C62 \
    --metal27 MAKE_PY_INSTALLED_OUT --input psp=PSP --input native=NATIVE_OUT [--with standin]
```

`PSP` is OCLP's PatcherSupportPkg 2.0.5 (`Universal-Binaries.dmg`, mounted read only); `--metal27` is
`make.py installed OUT --psp PSP` (the shim must carry Metal 263.8's descriptor tables: refused otherwise);
`native` is [metal/adapter](../adapter/README.md) `native.py build OUT` for the same build.

| Piece | From | Where |
|---|---|---|
| OCLP's Skylake file set for macOS 26 and later (`intel_skylake.py`, `monterey_opencl.py`): `AppleIntelSKLGraphics.kext` and `AppleIntelSKLGraphicsFramebuffer.kext` (12.5-23.4), the MTL driver (12.5-25), GL, VA and VAME drivers and `AppleIntelGraphicsShared.bundle` (12.5: the IGC plugin, `libigc`) | PSP | `System/Library/Extensions` |
| OpenCL 12.5 (IGIL, `libCLVMIGCPlugin`, `libCLVMIGILPlugin`, kernels and runtimes) | PSP 12.5 | `OpenCL.framework/Versions/A/{Libraries,Resources}` |
| 27's own Metal with the shim re-exported, the shim | `make.py installed --psp` | as for the HD 4000 |
| the MTL driver's `impostor.dylib`: an IOKit re-export in place of OCLP's | `native.py build` | the driver bundle |
| `--with standin` only: the compiler stand-ins (32023, 32024) | `make.py installed --psp` | `MTLCompiler.framework/Versions/3202x/MTLCompiler` |
| `--with standin` only: 27's own MTLCompiler 32023 and 32024 | `native.py build` | `MTLCompiler.framework/Versions/3202x/Libraries/MTLCompilerOS.dylib` |

By default the System's own `MTLCompiler.framework` is left as Apple ships it: 27's Metal and 27's
`MTLCompilerService` load Apple's compiler, which takes the 12.5 IGC plugin through its classic interface. The device
side (the shim's ABI adapter and selectors, the impostor's IOKit re-export) is the same in both variants. On the host
replay the two give the same results (metal/adapter README, "Skylake: the stand-in against 27's own MTLCompiler":
26 cases, 26C62 and 26B131, 32023 and 32024). `--with standin` installs the stand-in, which hands every request to
27's own compiler at its own path (the native route), for a build where Apple's compiler needs adapting.

Not in it: OCLP's legacy compilers (3802, 31001), the Intel AIR runtime and its helpers, the repaired libraries and
the reply seed (all for the 3802 route), OCLP's Metal wrapper and MetalOld. The pack check of the Intel runtime
applies only to a pack with OCLP's 3802. A `--with` name the spec has no entry for is refused.

## Status

Measured 2026-12-16 on the host from clean inputs at `metal/metal27-admission` e9d74500 (26C62 first; the HD 4000
rows at `metal/metal27-frontend` 01d84b2a (frontend27.c changes the stand-in source stamp): the stand-ins of those
sources, the seeds `replyseed.py build` made from those packs' trees, then the packs made again with the seeds from the
store's layout):

- `make.py installed` from each build's own x86_64 cache;
- `metallib` repairs and hello from each build's own System (metal/metal27-fix5 77b59144; metallib is unchanged since,
  and the provenance check confirms it);
- the Intel runtime (`quad`) from `artifacts/metal-quad-runtime-20261216-589bbbfcfca9`;
- argbuf from `argbuf OUT --icbe-stub` at e9d74500 (`artifacts/metal-argbuf-20261216-e9d74500`: `iCBE.dylib`
  `ac807bdf…`, the same bytes as 9c8facef's, and `libargbuf.dylib` `45c7ae0a…`, rebuilt; the earlier pin `bd5c98c0…`
  was 48e49b8e's device side);
- the framebuffer adapter from `metal-framebuffer build OUT` at e9d74500 (`artifacts/metal-framebuffer-20261216-e9d74500`:
  `3fa96407…`; the earlier pin `3feb88cf…` was built 2026-12-08 from an older `encoder.m`);
- every other input from the store.

| Build | Pack | Measured (host) |
|---|---|---|
| 27.3 (26C62) | `gpu-hd4000-metal27`: 1,933 files, 2 edits: 227 (Metal `f046b091…`, shim `e7ebcf89…`, stand-ins 32023 `ce4f5338…`, 32024 `84531018…`, source stamp `82c75baf…` at metal/metal27-frontend 01d84b2a; runtime `589bbbfc…`; argbuf `ac807bdf…`/`45c7ae0a…`, framebuffer `3fa96407…`) and the reply seed's 1,706 (`artifacts/metal27-replies-26C62-20261216-23c7e25d2cfd`: 1,466 replies, 238 family entries, manifest, stack.txt; profile `49a6a611…`, Metal `0C728E18…`). The seed's requests: the 692 recorded 26B131 requests and 774 26C62 requests remade from them (`artifacts/metal27-requests-26C62-20261216-f4d4d3521130`, metal/adapter requests.py make: the same 457 proven, 85 failed and 129 unplanned units and request files as `…-333ee33d11f5`). Provenance: 8 inputs verified (metal27 15 sources at 01d84b2a), compat and igil reused with their reasons, the seed verified by its key | `pack.py check` 0 mismatches; manifest `d36b2d11…`. The remade requests stand for 457 of the 693 recorded ones, WindowServer's 70 among them: on the host every WindowServer-equivalent 26C62 request (122 distinct, three fills of 27.3's two new QuartzCore constants) is served from the seed |
| 27.2.1 (26B131) | `gpu-hd4000-metal27`: 1,034 files, 2 edits, the same sources; Metal `42a1e514…`, the same shim and stand-ins; the reply seed `artifacts/metal27-replies-26B131-20261216-27c73aab2c0c` (692 replies, 113 family entries; profile `6f3935d1…`, Metal `0A0F6749…`). The same provenance | `pack.py check` 0 mismatches; manifest `d6cd4eab…`; the 70 WindowServer requests of the recordings (75 records, #30 among them) served from the seed on the host |
| 27.3 (26C62) | `gpu-skl-metal27`: 111 files (PSP 108, `make.py installed --psp` 2, `native.py` 1), 0 edits; Metal `f046b091…`, shim `992abf50…`, impostor `09d69efd…`; the System's MTLCompiler untouched (inputs built at `metal/metal27-native`) | `pack.py check` 0 mismatches; manifest `678e19eb…` |
| 27.3 (26C62) | `gpu-skl-metal27 --with standin`: 115 files; stand-ins 32023 `6302d4d5…`, 32024 `c70f784b…`, `MTLCompilerOS.dylib` 32023 `8f7887bf…`, 32024 `7546398a…` | `pack.py check` 0 mismatches; manifest `6b72e2b8…` |
| 27.2.1 (26B131) | `gpu-skl-metal27`: 111 files; Metal `42a1e514…`, shim `992abf50…`, impostor `09d69efd…` | `pack.py check` 0 mismatches; manifest `9dd5f636…` |
| 27.2.1 (26B131) | `gpu-skl-metal27 --with standin`: 115 files; the same stand-ins, `MTLCompilerOS.dylib` 32023 `dc35d7f2…`, 32024 `4dd0d9cd…` | `pack.py check` 0 mismatches; manifest `bfe761d1…` |

Laptop proof needed: a first boot with the pack applied to a clean System (no `gpu-hd4000`), with 27's own
compiler-service sandbox. `gpu-skl-metal27` needs a Skylake Mac (MacBookPro13,x, MacBook9,1, iMac17,1): nothing of
it has run on hardware.

## What the installer needs

A pack ID with the tree under `<sources>/hardware/gpu-hd4000-metal27/`, its manifest beside it:

- registry: `{ID: "gpu-hd4000-metal27", Category: hardware, Conflicts: ["gpu-hd4000", "gpu-metal-native"],
  PostInstall: true, Recovery: false, DefaultEnabled: false}`, and `gpu-hd4000-metal27` in finalize's list of
  hardware packs and in the GPU-pack test (`isValidHardwarePack`: it holds `.kext`, `.bundle`, `.framework` and
  `.dylib` files);
- hardware detection: offered for the HD 4000 (the same detection as `gpu-hd4000`), opt-in;
- applied to a System that never had `gpu-hd4000`: the copy cannot remove OCLP's `MetalOld.dylib`,
  `MTLCompilerService.xpc` or sandbox profile, and 27's own service must be on disk;
- the kernel-collection rebuild the kexts need (`AppleIntelFramebufferCapri.kext`, `AppleIntelHD4000Graphics.kext`),
  as for `gpu-hd4000`;
- after an OTA, the pack for the new build (a pack is made for one build) applied again.

For `gpu-skl-metal27`: `{ID: "gpu-skl-metal27", Category: hardware, Conflicts: ["gpu-hd4000", "gpu-hd4000-metal27",
"gpu-metal-native"], PostInstall: true, Recovery: false, DefaultEnabled: false}`, in finalize's list of hardware packs;
offered for an Intel Skylake GPU (PCI 8086: 0x1902, 0x1912, 0x1916, 0x1917, 0x191B, 0x191E, 0x1926, 0x1927, 0x1932,
0x193B: OCLP's `skylake_ids`), opt-in; the
kernel-collection rebuild for `AppleIntelSKLGraphics.kext` and `AppleIntelSKLGraphicsFramebuffer.kext`; applied to a
System with no other GPU pack (the copy cannot remove another pack's `AppleIntelGraphicsShared.bundle` files, OCLP's
compilers or impostor). The default variant needs 27's own `MTLCompiler.framework/Versions/3202x/MTLCompiler` on the
System as Apple ships it: going from `--with standin` back to the default means restoring Apple's two files (the copy
cannot), and the standin variant is a separate pack build (its manifest records `options`). Not for a MacBookPro13,3 or another Skylake Mac with a Polaris GPU, where OCLP installs its
12.5-GCN-SKL-25 MTL drivers and AMD's stack: no pack covers that pair yet.
