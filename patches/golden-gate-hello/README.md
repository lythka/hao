# golden-gate-hello

**Retired 2026-11-30** (status deprecated, opt-in pack `metal-3802-extras`, in no set): every HD 4000 image runs
27.2.1's own Metal ([golden-gate-metal27](../golden-gate-metal27/README.md)), which does not skip hello, so the wrapper
edits below have nothing to undo; the repaired hello library is
[golden-gate-metal-libraries](../golden-gate-metal-libraries/README.md)'s (same row, same bytes); nothing loads
`libhelloblur` (the blur cache and Continue-button warm-up). If the laptop shows hello needs the blur cache under
Metal27, it attaches through golden-gate-metal27's shim, not a wrapper edit. What follows is the recipe as it was.

Plays the first-boot cursive **hello** (Language Chooser) and **Welcome to Mac** (Setup Assistant) on the Intel HD 4000
under macOS 27 (Golden Gate; 26A428 and 26B131).

## Why
- OCLP's Metal wrapper skips hello deliberately: `_helloSetup` swizzles `+[LCAUtilities shouldSkipHello]` to return
  YES.
- Apple's hello fragment shaders (`textFragment`, `textFragment_watchPreview`) crash the HD 4000 compiler in
  `SelectionDAG::LegalizeOp`, in 27.0 as in Tahoe. The other hello functions compile.
- The edited Metal wrapper is OCLP's, from the hardware overlay; the recipe runs in set order after
  [golden-gate-userspace](../golden-gate-userspace/README.md), like every fix.

## How it works
The recipe installs three files as root:wheel with the `restricted` flag, like Apple's:

| File on System | Change | Source |
|---|---|---|
| `System/Library/PrivateFrameworks/SetupAssistantSupportUI.framework/Versions/A/Resources/default.metallib` | the build's own library rewritten by [src/cache/metallib](../../cache/metallib/README.md) (`profiles/hello-golden-gate.txt`) so `textFragment` compiles; Apple's own shader, not a substitute. The row's `SOURCES` names the System library it was made from; installed only over the library the materialiser replaced | row `hello_metallib_golden_gate` (System-rooted folder) |
| `System/Library/Frameworks/Metal.framework/Versions/A/Metal` (OCLP's wrapper) | `edits/metal.json`: `shouldSkipHello` returns NO, Setup Assistant is not swizzled, `LC_LOAD_WEAK_DYLIB /usr/lib/libhelloblur.dylib`; re-signed ad hoc | made by `pipeline/materialize.py` |
| `usr/lib/libhelloblur.dylib` (new) | blur cache and Continue-button warm-up | row `libhelloblur` |

The Metal edits are declared in [`edits/metal.json`](edits/metal.json) for
[src/host-tools/edit-engine](../../src/host-tools/edit-engine/README.md), anchored on the wrapper's symbols, each checking the bytes it
replaces; `tests/test_edits.py` proves the engine writes the same bytes as the two byte flips plus
`patches/metalold-selectors/src/add_weak_dylib.py`. All three files are declared in `patch.json` `files`.
`pipeline/materialize.py` makes them on the build Mac (Metal signed there ad hoc), and the image build installs them
from the overlays at the recipe's turn in set order, checked by sha256, with the declared mode, owner and flags. The
overlay installer refuses the Metal edit or the library replacement over a base file other than the one the
materialiser started from. The shared cache rebuild accepts the host-signed Metal by code identity
(`pipeline/cache-rebuild/26B131-inputs.json` `code_identity`). The image needs AMFI relaxed
(`amfi_get_out_of_my_way=1`, set by [hao-opencore](../hao-opencore/README.md)).

## Source
The `libhelloblur` row is built by [`src/shims/helloblur`](../../src/shims/helloblur/README.md) from `hello_blurcache.m` (`src/build helloblur`:
x86_64, macOS 13, `MacOSX26.sdk`, install name `/usr/lib/libhelloblur.dylib`, ad hoc signed as `local.libhelloblur`).
A rebuild with today's linker differs from the row's file only in the linker version, the UUID and the ad hoc
signature; `src/shims/helloblur/compare.py` checks that, and `pipeline/reproductions.json` records it.

## Verify
```sh
python3.14 -I -B -m unittest discover -s patches/golden-gate-hello/tests   # HELLO_OCLP_METAL=PATH adds OCLP's wrapper
python3.14 -I -B -m unittest discover -s src/shims/helloblur/tests   # HELLOBLUR_REFERENCE=PATH adds the row's file
```
Boot with NVRAM `prev-lang:kbd` cleared so the Mac starts at the Language Chooser: hello draws there, then Welcome in
Setup Assistant, with no MTLCompilerService crash report.

## Validation

NEEDS VALIDATION: portable LLVM-produced input bytes need installation acceptance. Host module comparisons are recorded separately.
Laptop 2026-11-19, a MacBookPro9,2 with the release-EFI image 8acc07f (26B131, built from fb6542df with r11) and `prev-lang:kbd` cleared: hello drew at the Language Chooser 76.5 s after kernel start, then Setup Assistant ran to the desktop with 0 crash reports (MTLCompilerService included). The build log lists the SHA-256 of the three files. Frame rate on the HD 4000 and `textFragment_watchPreview` are untested.

## Revisions
- r15 2026-11-30 Retired (top of this file): the hello library moves to golden-gate-metal-libraries; the wrapper edit and libhelloblur stay here, in no set. Its beta waiver goes with it.
- r14 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r13 2026-11-22 Pin the portable LLVM 15.0.7 output for 26B131; the builder uses release tools without Xcode.
- r12 2026-11-19 Validated r11 on hardware (Validation). Nothing it installs changes.
- r11 2026-11-17 `requires`: os 26A428/26B131, donor 25G332/25G342, gpu intel-ivb (the HD 4000), cpu and firmware any; replaces `applies`. status product: it ships in the release profiles (what it installs is unchanged; `validated` stays false until the re-cut's laptop boots prove it).
- r10 2026-11-16 Declares its pack (metal-3802): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r9 2026-11-16 Row `libhelloblur` is the Xcode 27.2 build of `build/make.sh` (9c273f39), which the same command reproduces byte for byte; code identical to d471519b (SDK and linker stamps, UUID and signature differ).
- r8 2026-11-14 Input rows `hello_metallib_golden_gate` now hash their payload only (`# hash: without build.json ...` in the row: the build record's dates and paths and README.txt are left out, pipeline/lock.py without()), so a remake of the same payload on a user's Mac matches; their sha256 changed, the artifacts did not, so what this recipe installs is unchanged.
- r7 2026-11-13 Input rows record their content sha256 (folder rows sealed with `lock.py seal`); the same artifacts at the same paths, so what this recipe installs is unchanged.
- r6 2026-11-12 The `libhelloblur` source and builder are in `build/` (from the hello-render recipe); the row and the hook are unchanged.
- r5 2026-11-12 Declare install attributes in patch.json `files` (root:wheel and `restricted` on Metal, the hello library (0644) and libhelloblur), as the hook sets them, so overlays carry them; the hook is unchanged.
- r4 2026-11-12 Declare the Metal wrapper edits in `edits/metal.json` and the three files in `patch.json` `files`; the hook is unchanged.
- r3 2026-11-11 README and hook comment: runs in set order; golden-gate-userspace no longer replaces System. Recipe unchanged.
- r2 2026-11-11 The hello library row is a System-rooted folder with `SOURCES`; the hook refuses a System library the rewrite was not made from. 26B131 library (the rewrite touches the same eight functions as 26A428's).
- r1 2026-11-10 Initial public release.
