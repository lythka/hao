# hao-runtime-fold

[hao-runtime](../hao-runtime/README.md)'s installation for the shared-cache fold-in, in hao-runtime's place. No set takes
it alone since its sets were retired: hao-runtime-fold-catalog replaces it in the rebuilt-cache sets. The rebuilt cache family has its own cache UUID, and hao's
generated data names the UUID it was made for, so these images take a payload built for that family (runtime builds
it from research's generated lock for the family). The row is separate because `hao_runtime` is the payload of every
other set (and `pipeline/latest`, `swaps.py` and release-cut read that row by name).

## Input

`hao_runtime_fold` (`pipeline/inputs/golden/26B131/`): hao-runtime-26B131-20261127-497f126-fold, a payload folder as
`hao_runtime` (payload-manifest sha256 checked by the row), from hao-runtime 497f126 for family B (cache 31C0215A,
row `rebuilt_cache`). Its records name that UUID only: the B+catalog family (row `rebuilt_cache_catalog`) has another UUID and takes [hao-runtime-fold-catalog](../hao-runtime-fold-catalog/README.md).

## How it works

`src/kc-hook.sh` runs hao-runtime's target step (`src/embed_step.py`, staged by `make.sh`) on `inputs/hao_runtime_fold`,
after the overlays installed the payload's files. Variant `cache-fold` replaces hao-runtime.

## Verify

- `python3.14 -I -B -m unittest discover -s patches/hao-runtime-fold/tests`: the hook is hao-runtime's on this row, and
  only the fold sets other than B+catalog use it, in hao-runtime's place.
- On the image: `usr/lib/hao/install.json` and the payload's `build.json` name the fold family's cache UUID.

## Validation

NEEDS VALIDATION: r13 (497f126 payload) not built by golden-run or booted. Earlier, r10: A QEMU boot of an aae0ab3 image with family 31C0215A and this payload
swapped in reached sshd, with loginwindow and WindowServer up. The payload: 963 embedded, 965 of 969 AOT caches with
none failed.

## Revisions
- r13 2026-11-27 Row `hao_runtime_fold` -> hao-runtime 497f126 payload for family B 31C0215A (manifest 329b1095; the runtime of hao_runtime and hao_runtime_fold_catalog). Its hao-install.py has the separate steps, so the target step is hao-runtime's embed_step.py (make.sh stages it) and the payload's files come from the overlays.
- r12 2026-11-27 Still whole: its row's hao-install.py (cabc1d5) has no separate steps, so hao-runtime's embed_step.py cannot run on it; its writes name the row's embed manifest.
- r11 2026-11-27 Its target step states why it still installs every file: the payload's hao-install.py embeds the stubs on the target and has no mode that leaves the payload's files to the overlays. Nothing it installs changes.
- r10 2026-11-18 Row `hao_runtime_fold` -> hao-runtime cabc1d5 payload for fold family B 31C0215A (manifest 8e45ee9e,
  libhao b739adbd). The B+catalog set takes hao-runtime-fold-catalog instead.
- r9 2026-11-17 Status product (was experiment): it ships in the release profiles. Declaration only; `validated` stays false until a boot proves the re-cut. Nothing it installs changes.
- r8 2026-11-17 Declares its scope (`requires`, docs/requires.md): the fold payload for the rebuilt 26B131 family; x86-64-v2 like hao-runtime. Nothing it installs changes.
- r7 2026-11-17 Row `hao_runtime_fold` -> hao-runtime bfce4a1 payload for fold family B 954aa5de (manifest cde83630,
  libhao c1a948e9), after golden-gate-shared-cache r7 rebuilt that family.
- r6 2026-11-16 Declares its pack (base): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r5 2026-11-16 Row `hao_runtime_fold` -> hao-runtime 1a290d7 payload (manifest 721ec2eb, libhao d6b9b712).
- r4 2026-11-15 Declares its installed files (patch.json files). Installed bytes unchanged.
- r3 2026-11-15 Row `hao_runtime_fold`: the units set 2 payload (-B2: same hao-runtime 96870dd and libhao; 16 more B records typed). No recipe change.
- r2 2026-11-15 Row `hao_runtime_fold`: hao-runtime-26B131-20261115-96870dd3f441-B (hao-runtime 96870dd, both fold families); status experiment.
- r1 2026-11-15 New: hao-runtime's installation on row hao_runtime_fold (the payload for the fold-in family), for the two fold sets.
