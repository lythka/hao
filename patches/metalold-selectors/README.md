# metalold-selectors

**OCLP fallback only since 2026-12-01** (opt-in pack `metal-3802-extras`, in no HD 4000 set): every HD 4000 image runs
27.2.1's own Metal ([golden-gate-metal27](../golden-gate-metal27/README.md)), whose base classes (Metal 383) answer the
selectors this shim adds to MetalOld's. It stays for an image on OCLP's wrapper path, where it is the first driver
edit (golden-gate-metal-framebuffer's spec takes either driver). What follows is the recipe as it is.

Adds the Metal selectors that newer macOS frameworks send but OCLP's legacy Metal
stack (MetalOld 306 with the HD 4000 driver) does not answer. A dylib loaded by the
driver bundle adds them to MetalOld's base classes, each with the answer a device
lacking the feature gives. This fixes a class of `unrecognized selector` crashes,
for example USDZ Quick Look and WindowServer's desktop effects.

## Why

Tahoe's and Golden Gate's Metal clients (CoreRE, MetalFX, CMImaging, MPS,
QuartzCore, RenderBox, Tungsten, libswiftMetal and others) are compiled against
Metal 373 or later and send selectors Metal 306 never had. The newer `_MTLDevice`
answers most of these from its feature table; OCLP's MetalOld path has neither those
answers nor the driver's, and callers do not guard the calls. Examples:

- RealityKit's Quick Look extensions call
  `-[MTLIGAccelDevice supportsDynamicAttributeStride]` while building materials.
- 27.0's MPSCore sets `forwardProgressUsage` on every compute pipeline descriptor.
- Residency-set APIs (`newResidencySetWithDescriptor:error:`) are called directly.

A survey of the legacy stack against Metal 373's protocols found 686 selectors not
answered by the class that should answer them; 35 of those are called from product
frameworks, mostly without a `respondsToSelector:` guard. The rest are called only
by Metal debugging and replay tools. Details and tooling: [src/shims/metalold-selectors](../../src/shims/metalold-selectors/README.md).

## What it changes

| File on System | Change |
|---|---|
| `usr/lib/libmetalold-selectors.dylib` (new) | x86_64 dylib from the `metalold_selectors` input, ad hoc signed. At load it adds each selector in its table that the class does not already answer; it never overrides a method. |
| `System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelHD4000GraphicsMTLDriver` | One `LC_LOAD_WEAK_DYLIB /usr/lib/libmetalold-selectors.dylib` in the zero padding after the load commands, then re-signed ad hoc. |

The driver edit is declared in [`edits/driver.json`](edits/driver.json) for
[src/host-tools/edit-engine](../../src/host-tools/edit-engine/README.md) and both files in `patch.json` `files`;
`tests/test_edits.py` proves the engine writes the same bytes as `src/add_weak_dylib.py` (kept for
`src/shims/argbuf/argbuf`). `pipeline/materialize.py` makes both files on the build Mac, and the image build installs
them from the overlays at the recipe's turn in set order, checked by sha256.

Both are installed root:wheel 0755 with the `restricted` flag. Because both are ad hoc
signed, the boot arguments must relax AMFI ([hao-opencore](../hao-opencore/README.md)
does).

The driver bundle is the right host: it is not part of the shared cache, MetalOld
`dlopen`s it to create the device, and every missing selector is sent to an object
that exists only afterwards. The shim is therefore present exactly when the classes
are, and no shared-cache artifact changes. The engine's `macho.add-dylib` refuses unless the
padding is zero and large enough, and the overlay installer refuses the edit if the driver it finds differs from the
one the materialiser started from.

What the shim answers, in short: capability queries answer NO (except where the stack
has the capability, such as tier-1 argument buffers); factories for object kinds the
stack lacks return nil with `NSFeatureUnsupportedError`; renamed selectors forward to
their Metal 306 names; residency-set calls are no-ops; dynamic-attribute-stride
encoder calls forward to the static variants; `forwardProgressUsage` and
`shaderValidation` are stored and returned. Selectors with no honest answer are left
out so the call still fails loudly. The full list is in
[src/shims/metalold-selectors/metalold_selectors.m](../../src/shims/metalold-selectors/metalold_selectors.m).

`METALOLD_SELECTORS=0` in a process's environment disables the shim for that process.

## When it runs

Its files install from the overlays in set order like every other recipe's. It needs only OCLP's HD 4000 Metal
driver bundle, which the hardware overlay (a base layer) installs, so nothing requires it to run before the kernel
collections. The set
lists it just before [golden-gate-metal-framebuffer](../golden-gate-metal-framebuffer/README.md), which adds a second
weak dylib to the same driver binary; that keeps the load-command order of the earlier builds.

## Builds

The `metalold_selectors` input (rows in `pipeline/inputs/25G332` and `25G342`) was built and surveyed for 27.0
(26A428). It is not yet checked on 27.2.1 (26B131): the dev-26B131 assembly uses the same artifact, and nobody has
re-run the survey against 26B131's Metal clients.

## Build

```sh
python3.14 -I src/build metalold-selectors --artifact OUTPUT_PARENT
```

See [src/shims/metalold-selectors](../../src/shims/metalold-selectors/README.md) for the survey options and outputs.

## Verify

- `hao verify` on the image checks both installed files against the manifest.
- In the image, `otool -L` on the driver lists `/usr/lib/libmetalold-selectors.dylib
  (weak)`, and `codesign -vvv` accepts both files.
- On the target, in a user session: `qlmanage -p` of a system USDZ file shows the
  preview, `log show --predicate 'subsystem == "metalold-selectors"'` has
  `N Metal selectors added` lines, and no RAQL* or WindowServer crash report appears.
- On the host: `python3.14 -I -m unittest discover -s src/shims/metalold-selectors/tests`.
- The declared edit: `python3.14 -I -B -m unittest discover -s patches/metalold-selectors/tests`
  (`METALOLD_SELECTORS_INPUT=PATH`, OCLP's HD 4000 driver, adds the real file).

## Upstream

OCLP is the natural home: the shim is a list of what MetalOld lacks and the honest
answer for each. Its table adds to MetalOld's base classes and does not depend on the
HD 4000 driver, so it could ship in the 3802 Metal payload for every legacy GPU.

## Validation
Laptop 2026-11-18, candidate C3 (release/v0.0.1 d0c96b9): the installed dylib is 36faea40, WindowServer loads it, the accelerated desktop and the Metal probes pass with no MetalOld or shim crash (r10).
Laptop 2026-11-11, image 4d1c48c (26B131): the accelerated desktop and the Metal paths of Maps, Safari and Preview run on the HD 4000.
Earlier: Host tests cover every answer, the kill switch and the Mach-O, and
on the target a native probe of `setForwardProgressUsage:` fails without the shim and
succeeds with it. Quick Look of USDZ files and WindowServer's desktop effects on a
built image remain open, and nothing has been checked on 26B131.

## Revisions
- r12 2026-12-01 Opt-in OCLP fallback (pack `metal-3802-extras`): out of every HD 4000 set, golden-gate-metal27's Metal answers these selectors. Nothing it installs changes.
- r11 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r10 2026-11-18 Row metalold_selectors hashes and publishes only libmetalold-selectors.dylib (`# hash: release-files`), so `tools/asset-build` reproduces it from source; the folder and the installed dylib (36faea40) are unchanged.
- r9 2026-11-17 `requires`: os 26A428/26B131, donor 25G332/25G342, gpu intel-ivb (the HD 4000), cpu and firmware any; replaces `applies`.
- r8 2026-11-16 Declares its pack (intel-hd4000): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.

- r7 2026-11-13 Input rows record their content sha256 (folder rows sealed with `lock.py seal`); the same artifacts at the same paths, so what this recipe installs is unchanged; validated_digest carried forward for that reason.
- r6 2026-11-12 Declare install attributes in patch.json `files` (root:wheel 0755 and `restricted` on the library and the driver), as the hook sets them, so overlays carry them; the hook is unchanged. Keeps r3's validation: what it installs is unchanged (validated_digest).
- r5 2026-11-12 Declare where each installed file is inside its row ("source") for pipeline/materialize.py; the hook is unchanged.
- r4 2026-11-12 Declare the driver's weak load command in `edits/driver.json` and the two files in `patch.json` `files`; the hook is unchanged. Keeps r3's validation: what it installs is unchanged (validated_digest).
- r3 2026-11-11 `src/hook.sh` became `src/kc-hook.sh` (same commands): the Golden Gate runner runs every recipe once, in set order; the sets list it before golden-gate-metal-framebuffer, the order it already had in effect. README: built for 26A428, not yet checked on 26B131. Build validation pending.
- r2 2026-11-10 Initial public release.
