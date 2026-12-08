# hao-runtime-fold-catalog

[hao-runtime-fold](../hao-runtime-fold/README.md)'s installation for the B+catalog image of the shared-cache fold-in
(the rebuilt-cache sets `beta-v0.0.1` and `dev-beta-v0.0.1`), in hao-runtime-fold's place. The B+catalog family has its own cache UUID, and hao's
generated data names the UUID it was made for, so this image takes a payload built for that family. A set picks
recipes and a recipe names its rows, so the two families' payloads need two recipes.

## Input

`hao_runtime_fold_catalog` (`pipeline/inputs/golden/26B131/`): hao-runtime-26B131-20261208-c5d0510-fold-oclp-e3e1e2c9,
a payload folder as `hao_runtime` (payload-manifest sha256 checked by the row), from hao-runtime c5d05100 for the
family the release pins (cache E3E1E2C9, `pipeline/cache-rebuild/26B131.json`); libhao C3D6608A, as in the stock row.

## How it works

`src/kc-hook.sh` runs hao-runtime's target step (`src/embed_step.py`, staged by `make.sh`) on
`inputs/hao_runtime_fold_catalog`, after the overlays installed the payload's files. Variant `cache-catalog` replaces hao-runtime-fold, which replaces hao-runtime.

## Verify

- `python3.14 -I -B -m unittest discover -s patches/hao-runtime-fold-catalog/tests`: the hook is hao-runtime's on this
  row, and only the B+catalog set uses it, in place of both hao-runtime and hao-runtime-fold.
- On the image: `usr/lib/hao/install.json` and the payload's `build.json` name cache UUID E3E1E2C9.

## Validation

Laptop 2026-11-22, a MacBookPro9,2: the dev-beta image c3c0a5b (26B131, built from 7459d3e6 with r6; profile dev-beta-v0.0.1: the beta set plus dev-access) was pushed, booted to Setup and used (Maps, System Settings, Weather, Control Center). Its QEMU first boot passed in 490 s with the shared cache rebuilt in place and checked against the release (UUID 31DA2287, 36 files). Known issues, not this recipe's: first boot is slow (load above 400 for several minutes) and Setup's Transfer pane leaves its selection ring on "From a Mac".

## Revisions
- r19 2026-12-08 Row hao_runtime_fold_catalog is hao-runtime c5d05100 for E3E1E2C9 (native class records; 1892 of 1892 units); libhao C3D6608A. Not booted yet.
- r18 2026-12-07 Row hao_runtime_fold_catalog is hao-runtime 405597ee for 7D8CA5B2 (the Integration 2 native catalog; 1892 of 1892 units); libhao 1D55D1A3 unchanged.
- r17 2026-12-07 Row hao_runtime_fold_catalog is hao-runtime 405597ee: an accepted guest record answers only its whole key (witness conformances included); libhao 1D55D1A3.
- r16 2026-12-07 Row hao_runtime_fold_catalog is hao-runtime 9bc39efc: first-request admission keeps its own copy of the launch context (79175d13 crashed Dock, Finder, WindowManager, Control Center, Notification Center and MenuBarAgent at their first request on a MacBookPro9,2); libhao 4E76D600.
- r15 2026-12-07 Row hao_runtime_fold_catalog is hao-runtime 79175d13 (first-request admission, packs, generic class records) for 48F35CB1 (guest provider header v3; 1892 of 1892 units); libhao 91FDA058.
- r14 2026-12-07 Row hao_runtime_fold_catalog is hao-runtime e0422273 (main) for 4E5F74CE (1892 of 1892 units); libhao unchanged (F7E4100D).
- r13 2026-12-06 Row hao_runtime_fold_catalog is hao-runtime 980aaf25 for 3DB88B9F (1892 of 1892 units); guest Swift metadata comes only from the family's region.
- r12 2026-12-03 Row hao_runtime_fold_catalog is hao-runtime 019576f5 (rc8) for 8FF27903 (1892 of 1892 units); libhao 7d7c7887, identity 7557ac79.
- r11 2026-12-02 Row hao_runtime_fold_catalog is hao-runtime f3abab48 (rc7) for 8FF27903 (1892 of 1892 units); libhao a37e3aa1, identity 7557ac79, the stock payload's.
- r10 2026-12-01 Row hao_runtime_fold_catalog is hao-runtime 5277488 built for the OCLP-Metal coverage family 8FF27903 (1892 of 1892 units name its images); libhao 4a05c081, the stock payload's.
- r9 2026-11-27 The payload's files come from the overlays; the target step (src/embed_step.py) runs hao-install.py's own steps without install_root and without writing usr/lib/dyld (its declared overlay), so it only embeds the stubs, checks the System and writes install.json. On a scratch 26B131 System both give the same files but dyld. Nothing it installs changes.
- r8 2026-11-27 Its target step states why it still installs every file: the payload's hao-install.py embeds the stubs on the target and has no mode that leaves the payload's files to the overlays. Nothing it installs changes.
- r7 2026-11-22 Validated r6 on hardware (Validation). Status product: it ships in the beta release. Nothing it installs changes.
- r6 2026-11-22 Pin the 497f126 payload for 31DA2287; users complete Apple-derived files locally.
- r5 2026-11-20 Row hao_runtime_fold_catalog is hao-runtime 90c2b9e built for the witness family 31DA2287 (1892 of 1892 units match); libhao 076cc54f.
- r4 2026-11-20 Row hao_runtime_fold_catalog is hao-runtime b05855f built for the witness family 31DA2287 (row rebuilt_cache_catalog r8): 1892 of 1892 units name its images; libhao 9b40371a.
- r3 2026-11-20 Row hao_runtime_fold_catalog is hao-runtime b05855f built for the 66k family 322743F4 (the runtime of row hao_runtime r93; libhao 9b40371a).
- r2 2026-11-20 Row `hao_runtime_fold_catalog`: hao-runtime aba5ce7 (the RC runtime with the JIT arena and the Weather fix) for the 66k-record catalog family 322743F4, libhao db500576: the runtime of the v0.0.1 rebuilt-cache image.
- r1 2026-11-18 New: the B+catalog set's runtime payload (row `hao_runtime_fold_catalog`, hao-runtime 3a6a5d9 for
  D3BDB76E), in hao-runtime-fold's place.
