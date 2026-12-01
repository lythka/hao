# golden-gate-live-text-shared

Live Text on the HD 4000: installs the `src/metal/live-text` runtime in `/usr/lib/hao-live-text`, which every Metal
client loads through [golden-gate-metal27](../golden-gate-metal27/README.md)'s shim (`/usr/lib/libHaoMetalShim.dylib`
weakly loads `LiveText.dylib`, so the runtime is in the client's initial closure and its interposers apply), so Vision text recognition works in `mediaanalysisd` (which answers
Photos' Live Text requests), in Photos and in any other Metal client. Photos, Metal and every Apple binary keep
their bytes.

## How it works

Until 2026-11-30 the runtime hung off OCLP's Metal wrapper's weak load of `libhelloblur` (an edited copy with a load
command for `LiveText.dylib`); under golden-gate-metal27 the shim names `LiveText.dylib` directly, which needs the
helpers:

- `libLiveTextConfig.dylib` sets `HAO_LIVE_TEXT_ROOT` and `VISION_MPSNDARRAY_LIBRARY` in the process.
- `libLiveTextPolicy.dylib` interposes `e5rt_e5_compiler_compile`: for TextRecognition's models only, it compiles
  for the GPU (x86_64 Espresso has no backend for their default compute units), substitutes the runtime's
  detector (input bound as a uint8 tensor buffer and transposed; weights unchanged), and turns MPSGraph's memref
  bufferization off. Other models compile as before.
- `libhao_input_coherence.dylib` locks and unlocks the detector's input IOSurfaces before each execution.
- `libLiveTextLibrary.dylib` makes Intel HD Graphics 4000 devices load the runtime's `MPSNDArray.metallib`
  (`src/cache/metallib --legacy-sync-only` of the build's own library) instead of Apple's.
- `gpu-client.dylib`: `src/cache/metallib`'s GPU-client adapter for translated shaders.

None of them requests a GPU, loads MPSGraph or does work until a TextRecognition model compiles. Shader compiles go
through golden-gate-metal27's stand-in, which binds `metal-compiler-compat`'s repairs into 3802 in process. The MPS matrix initializer repair comes from
`golden-gate-userspace` (x86_64 dyld cache).

The files this adds to the System are declared in `patch.json` `files`: the runtime's files (origin: row
`live_text_framework`) and `usr/lib/libhelloblur.dylib`, whose one added load command (`LC_LOAD_DYLIB`, timestamp 0,
then an ad-hoc signature with identifier `local.libhelloblur`) is `edits/libhelloblur.json`. `pipeline/materialize.py`
makes them on the build Mac, and the image build installs them from the overlays at the recipe's turn in set order
(after `golden-gate-hello` and `metal-compiler-compat`), checked by sha256, with the declared mode, owner and flags
(root:wheel 0755 `restricted` on libhelloblur). The installer refuses the libhelloblur edit if the file it finds
differs from the one the materialiser started from. The repaired `MPSNDArray.metallib` is made from 26B131's library
(`ae6566b2...`); the recipe's `requires` names that build. `tests/test_edits.py` proves the spec writes the same bytes
as `src/metal/live-text/lib/framework.py`.

## Input

Row `live_text_framework` is `framework/` of a `src/metal/live-text build` (26B131:
`store/artifacts/live-text-26B131-20261113-fa444101`); it is built for one System build and one `libhelloblur`.

## Verify

```sh
python3.14 -I -B -m unittest discover -s patches/golden-gate-live-text-shared/tests
python3.14 -I -B -m unittest discover -s src/metal/live-text/tests
```

`tests/test_edits.py` also runs on the real files: `LIVE_TEXT_SHARED_INPUT` (libhelloblur.dylib) and
`LIVE_TEXT_SHARED_FRAMEWORK` (the row's `framework/` folder).


On the laptop (with `golden-gate-live-text-service` in the image):

1. `launchctl print gui/501/com.apple.mediaanalysisd` shows `state = running` (or a clean exit 0), not
   `runs` climbing with exit 78; `log show --last 10m --predicate 'process == "kernel"' | grep -i mediaanalysisd`
   has no `Operation not permitted`.
2. `vmmap $(pgrep -n mediaanalysisd) | grep hao-live-text` lists `LiveText.dylib`.
3. Photos: open a photo with clear text; the Live Text button appears at the lower right, text highlights on hover,
   and dragging selects text that Copy puts on the pasteboard (`pbpaste`).
4. No new crash reports for mediaanalysisd, MTLCompilerService, Photos or photoanalysisd in
   `/Library/Logs/DiagnosticReports` and `~/Library/Logs/DiagnosticReports`; mediaanalysisd's PID stays stable.
5. Background load: `top -l 3 -o cpu -stats pid,command,cpu,mem | head -20` over the first 30 minutes after login;
   mediaanalysisd may run hot while it analyses the library (OCLP disabled it for that reason), it must not
   crash-loop or exhaust memory.

## Validation

NEEDS VALIDATION: r15's `MPSNDArray.metallib` is built by the pinned LLVM 15.0.7 tools and has not been installed on hardware; the result below is r13's, whose other files r15 installs unchanged.
Laptop 2026-11-19, a MacBookPro9,2. On the release-EFI image 8acc07f (26B131, built from fb6542df with r13), mediaanalysisd maps `LiveText.dylib` and its two libraries, and the boot log has no `Code=11`. On the acceptance image 5e30343 (26B131, same recipe revision), Photos showed the Live Text button on a photo of two lines of text; a drag-select and Copy put the first line on the pasteboard (`pbpaste`). No mediaanalysisd, MTLCompilerService or Photos crash report on image 8305fdd over a 48-app sweep. Background load over the first 30 minutes was not sampled.

## Revisions
- 2026-11-30 No longer edits libhelloblur (edits/libhelloblur.json removed): golden-gate-metal27's shim weakly loads LiveText.dylib.
- r16 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r15 2026-11-22 Row `live_text_framework` (26B131) is built with the release's pinned LLVM 15.0.7 Metal tools instead of Xcode's, the tools a user's Mac makes the library with: a release build stopped because its `MPSNDArray.metallib` was not the recorded one. Installed bytes that change: `runtime/MPSNDArray.metallib` and `runtime/build.json` only.
- r14 2026-11-19 Validated r13 on hardware (Validation). Nothing it installs changes.
- r13 2026-11-17 Row `live_text_framework` (26B131) is the ec5fe76b build: before the first TextRecognition compile in a process, `libLiveTextPolicy` removes deny-delete ACEs below e5rt's own cache folder, and it compiles once more if a compile failed and something was removed (diag#0017). Reason (S18): mediaanalysisd's e5 cache held empty entries whose folders deny delete; e5rt's remove_all() failed with EACCES and every TextRecognition compile returned Code 11. Moving those entries aside by hand made Live Text work on the MacBookPro9,2 (2026-11-14); the host test recreates the state and fails without the change. Installed bytes that change: `runtime/libLiveTextPolicy.dylib` and `runtime/build.json` only.
- r12 2026-11-17 `requires`: os 26B131, donor 25G332/25G342, gpu intel-ivb (the HD 4000), cpu and firmware any; replaces `applies`. status product: it ships in the release profiles (what it installs is unchanged; `validated` stays false until the re-cut's laptop boots prove it).
- r11 2026-11-16 Declares its pack (metal-3802): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r10 2026-11-16 Row `live_text_framework` is the f479d6c7 build, reproducible from source with Xcode 27.2: runtime code identical, gpu-client.dylib linked with a fixed install name, build records hold content hashes only, libhelloblur is the 9c273f39 build (edits/libhelloblur.json `expect` follows it).
- r9 2026-11-14 Input row `live_text_framework` names framework/ of live-text-26B131-20261114-679d5b1b, so the runtime can be folded into a rebuilt x86_64 shared cache. libLiveTextPolicy and libhao_input_coherence now import the hao symbols two-level, and the recognition flag lives in libLiveTextConfig; only their e5rt interpose originals stay flat. Installed bytes that change: those three libraries, `gpu-client.dylib` (LC_UUID and ad hoc signature only) and the two build.json files. Behaviour on disk is unchanged (host OCR test).
- r8 2026-11-14 Input row `live_text_framework` now hashes only the files a release can give a user's Mac (`# hash: release-files`: its published files plus the made-on-Mac ones, pipeline/lock.py scope()) (its sha256 is the same: the folder holds only those files). The same artifact, so what this recipe installs is unchanged.

- r7 2026-11-13 Input row `live_text_framework` (26B131) now names framework/ of live-text-26B131-20261113-fa444101, rebuilt from a clean fa444101 so its build.json files name inputs as `store/...` paths instead of the builder's home folder (the row can be published). Installed bytes that change: `/usr/lib/hao-live-text/build.json` (commit, date, input paths, gpu-client.dylib's hash, src/cache/metallib revision 56) and `/usr/lib/hao-live-text/gpu-client.dylib`: its LC_UUID and ad hoc signature differ, every other byte is identical (ld derived the UUID from the build folder's absolute path, which src/cache/metallib translation-build used as the install name before src/metal/live-text sets the final one). libhelloblur, LiveText.dylib, the other helpers, MPSNDArray.metallib and the detector are byte-identical.
- r6 2026-11-13 Input rows record their content sha256 (folder rows sealed with `lock.py seal`); the same artifacts at the same paths, so what this recipe installs is unchanged.
- r5 2026-11-12 Declare install attributes in patch.json `files` (root:wheel 0755 and `restricted` on libhelloblur), as the hook sets them, so overlays carry them; the hook is unchanged.
- r4 2026-11-12 Declare where each installed file is inside its row ("source"; tar members as ARCHIVE!MEMBER) for pipeline/materialize.py; the hook is unchanged.
- r3 2026-11-12 Declare the runtime files and the libhelloblur load command in edits/libhelloblur.json; the hook is unchanged.
- r2 2026-11-11 Runtime in System (/usr/lib/hao-live-text, umbrella LiveText.dylib: the load command must fit libhelloblur's 64-byte header padding) instead of a Data-volume alias; built for 26B131 by src/metal/live-text (MPSNDArray repaired from 26B131's library, no matrix helper); refuses another MPSNDArray library or a missing compiler-service repair; selected by dev-bs-test.
- r1 2026-11-09 Add unselected shared-framework OCR image recipe without modifying Photos or Metal.
