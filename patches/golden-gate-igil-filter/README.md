# golden-gate-igil-filter

The HD 4000 shader compiler spends most of a heavy compile in `IGILHelperFunctions::trackArgIndexOfMemInst`
(OCLP's `libIGIL-Metal.dylib`, MTLCompiler 3802's Intel plugin). It runs a forward search from every root of the
function to find which argument a memory instruction reads. On a 27.2.1 first boot, WindowServer compiles
QuartzCore's generic fragment shader (`CA::OGL` FragmentShaderConfig) in process, and that one compile took 81.5 s
on the laptop.

This recipe installs the same compiler with a root filter in front of that function
([src/cache/igil](../../src/cache/igil/README.md)). For each query a backward walk builds a conservative set of
values that could reach the target. Apple's original loop and traversal then run unchanged, and they skip only the
roots outside that set. The answers do not change: the filter only removes roots that cannot reach the target.

## How it works

The row `igil_compiler` is made by `src/build igil-compiler`. It splices the `igil_payload` row (our code) into the
`oclp_hardware` row's `libIGIL-Metal.dylib`, using only Python and codesign, so a user's Mac can make it
(`pipeline/make-on-mac`). The source file is from PatcherSupportPkg 2.0.5 (sha256 6d731842, CDHash 9b41eb86, UUID
D5CE0008-8103-3F3D-BB7C-32D0F8F049BD). The installed file has sha256 e6edde5f and CDHash 7134b2cd. The generator
refuses another UUID, prologue or call site. The recipe replaces the file that OCLP's Intel Ivy Bridge patch set
installs, as a declared whole file. The ledger takes OCLP's overwrite of `AppleIntelGraphicsShared.bundle` as its
base, as it does for `runtime.igil64.split` (golden-gate-metal-libraries). The precondition
(`pipeline/step-reads.json`, hardware layer) refuses an image without OCLP's file. The recipe is in pack
`intel-hd4000` because that patch set ships this Ivy Bridge build.

The shared-cache fold leaves `libIGIL-Metal.dylib` on disk
(`src/cache/shared-cache/features/graphics-in-26B131.json`). Its UUID, symbols and every address except
`trackArgIndexOfMemInst`'s entry and two call sites are unchanged, so the hooks that metal-compiler-compat's
sampler query and src/shims/argbuf set up by UUID and offset still apply.

## Verify

```sh
codesign -dvvv /System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/MacOS/libIGIL-Metal.dylib
otool -l /System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/MacOS/libIGIL-Metal.dylib | grep __PATCH
```

## Tested

Host, 2026-12-01, through the replay runtime (Rosetta):
- `tests/semantic.c`: 24 of 24 cases pass, and `tests/exception.cpp` passes.
- The `--differential` build ran all 42 captured WindowServer requests. All 1,272 queries gave the original's answer.
- Capture request #30 took 16.3 to 17.8 s to compile with the original and 8.5 to 9.1 s with the filter.

It has not been tested on the laptop yet. The Tahoe images shipped the same generator (701918a, ff46a50)
(beta and dev).
