# metal pack

Writes the metal27 stack as an installer hardware pack: a file tree rooted at the target volume, which
`hao-installer finalize` copies onto the System volume as it is (`<sources>/hardware/<pack>/`), and a manifest of
every file in it. Two packs:

- `gpu-hd4000-metal27`: macOS 27's own x86_64 Metal on the Intel HD 4000 (MacBookPro9,2) with OCLP's 11.7.10 driver
  and legacy compilers, in place of OCLP's Metal wrapper and MetalOld;
- `gpu-skl-metal27` ([gpu-skl-metal27.json](gpu-skl-metal27.json)): the same Metal on Intel Skylake with OCLP's 12.5
  driver stack, compiling with 27's own MTLCompiler and the 12.5 IGC plugin (Skylake below).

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

Edits are made in the pack's tree: `weak-dylibs` adds `LC_LOAD_WEAK_DYLIB` commands after the existing ones (ordinals
unchanged) into zero header padding; `bytes` replaces one exact match; both re-sign ad hoc keeping the identifier.

## Skylake (`gpu-skl-metal27`)

```sh
python3.14 -I metal/pack/pack.py build metal/pack/gpu-skl-metal27.json NEW_OUT --build 26B131 \
    --metal27 MAKE_PY_INSTALLED_OUT --input psp=PSP --input native=NATIVE_OUT
```

`PSP` is OCLP's PatcherSupportPkg 2.0.5 (`Universal-Binaries.dmg`, mounted read only); `--metal27` is
`make.py installed OUT --psp PSP` (the shim must carry Metal 263.8's descriptor tables: refused otherwise);
`native` is [metal/adapter](../adapter/README.md) `native.py build OUT` for the same build.

| Piece | From | Where |
|---|---|---|
| OCLP's Skylake file set for macOS 26 and later (`intel_skylake.py`, `monterey_opencl.py`): `AppleIntelSKLGraphics.kext` and `AppleIntelSKLGraphicsFramebuffer.kext` (12.5-23.4), the MTL driver (12.5-25), GL, VA and VAME drivers and `AppleIntelGraphicsShared.bundle` (12.5: the IGC plugin, `libigc`) | PSP | `System/Library/Extensions` |
| OpenCL 12.5 (IGIL, `libCLVMIGCPlugin`, `libCLVMIGILPlugin`, kernels and runtimes) | PSP 12.5 | `OpenCL.framework/Versions/A/{Libraries,Resources}` |
| 27's own Metal with the shim re-exported, the shim, the compiler stand-ins (32023, 32024) | `make.py installed --psp` | as for the HD 4000 |
| 27's own MTLCompiler 32023 and 32024 | `native.py build` | `MTLCompiler.framework/Versions/3202x/Libraries/MTLCompilerOS.dylib` |
| the MTL driver's `impostor.dylib`: an IOKit re-export in place of OCLP's | `native.py build` | the driver bundle |

Not in it: OCLP's legacy compilers (3802, 31001), the Intel AIR runtime and its helpers, the repaired libraries and
the reply seed (all for the 3802 route), OCLP's Metal wrapper and MetalOld. The pack check of the Intel runtime
applies only to a pack with OCLP's 3802.

## Status

Measured 2026-12-16 on the host; the first two rows at `metal/metal27-seed` (the seeds made by `replyseed.py build`
from the pack trees, then the packs made again with them), the others from clean inputs at `metal/metal27-fix5`: `make.py installed`
and `native.py build` from each build's own x86_64 cache (Metal and its report as `inputs.json` pins them),
`metallib` repairs and hello from each build's own System, the Intel runtime (`quad`) from `metallib runtime-build` at
this checkout in the store's layout (`artifacts/metal-quad-runtime-20261216-589bbbfcfca9`), every other store input
from the store, argbuf from `argbuf OUT --icbe-stub` at 9c8facef in the store's layout
(`artifacts/metal-argbuf-26B131-20261216-9c8facef`: the new `iCBE.dylib`, `iCBE-real.dylib` and `libargbuf.dylib`
the previous artifact's bytes).

| Build | Pack | Measured (host) |
|---|---|---|
| 27.3 (26C62) | `gpu-hd4000-metal27`: 1,034 files: the 227 of fix5 below (Metal `f046b091…`) and the reply seed's 807 (`artifacts/metal27-replies-26C62-20261216-7b47f018b69d`: 692 replies, 113 family entries, manifest, stack.txt; profile `34ca3fba…`, Metal `0C728E18…`); stand-ins 32023 `8966c97d…`, 32024 `ed3cf2df…` (source stamp `17f1b97d…`) | `pack.py check` 0 mismatches; manifest `479f4af3…`. The seed's requests are 26B131 recordings: on 26C62 nearly all of them have other bytes (metal/adapter, Compile-reply cache and seed), so it serves none of WindowServer's first-boot requests there |
| 27.2.1 (26B131) | `gpu-hd4000-metal27`: 1,034 files: the 227 of fix5 below (Metal `42a1e514…`) and the reply seed's 807 (`artifacts/metal27-replies-26B131-20261216-146c41749229`: 692 replies, 113 family entries; profile `b00cd5cf…`, Metal `0A0F6749…`); the same stand-ins | `pack.py check` 0 mismatches; manifest `14436cb4…`; the 70 WindowServer requests of the recordings (75 records, #30 among them) served from the seed on the host |
| 27.2.1 (26B131) | `gpu-hd4000-metal27`: 227 files (OCLP 186, two of them edited; repaired libraries 28, hello 1, `make.py installed` 4, runtime and repaired iCBE 2, argbuf 2, compat, IGIL filter, framebuffer, planes); Metal `42a1e514…`, shim `7c5423b6…`, stand-ins 32023 `afaffb4d…`, 32024 `ca2db738…` (source stamp `6afa3ecc…`); runtime `589bbbfc…`; argbuf wrapper `ac807bdf…` (input `argbuf`: `artifacts/metal-argbuf-26B131-20261216-9c8facef`); the reply seed is left out (made by another stand-in, source stamp `a1d7040a…`) | `pack.py check` 0 mismatches; runtime 5,608 blocks, 1,251 helpers; manifest `373e8719…`; census through 26B131's own Metal27: 25,059 pipelines, 2,897 failing, 0 process ends ([census27](../shaders/census27/README.md)) |
| 27.3 (26C62) | `gpu-hd4000-metal27`: 227 files, the same sources, 2 edits; Metal `f046b091…`, the same shim, stand-ins and runtime; no reply seed for 26C62 | `pack.py check` 0 mismatches; runtime 5,608 blocks, 1,251 helpers; manifest `dc39d41f…`; census: 25,083 pipelines, 2,897 failing, 0 process ends |
| 27.2.1 (26B131) | `gpu-skl-metal27`: 115 files (PSP 108, `make.py installed --psp` 4, `native.py` 3), 0 edits; Metal `42a1e514…`, shim `992abf50…`, `MTLCompilerOS.dylib` 32023 `dc35d7f2…`, 32024 `4dd0d9cd…` | `pack.py check` 0 mismatches; manifest `61188b4a…` |
| 27.3 (26C62) | `gpu-skl-metal27`: 115 files; Metal `f046b091…`, `MTLCompilerOS.dylib` 32023 `8f7887bf…`, 32024 `7546398a…` | `pack.py check` 0 mismatches; manifest `63b994dc…` |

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
compilers or impostor). Not for a MacBookPro13,3 or another Skylake Mac with a Polaris GPU, where OCLP installs its
12.5-GCN-SKL-25 MTL drivers and AMD's stack: no pack covers that pair yet.
