# golden-gate-font-registry

fontd's font registries of this OS build, so Setup and each new account do not wait while fontd scans every font
from scratch. One input, `font_registry_golden_gate`, made by `src/cache/seeds/seeds` from a laptop harvest of an image of
the same build (`src/cache/seeds/README.md`; the recipe of the earlier Tahoe image project's font-registry recipe r2).

| From the artifact | Installed at | Read by |
|---|---|---|
| `setup.tar`: the Setup account's `C/com.apple.FontRegistry/` (WAL folded in) | `private/var/folders/zz/zyxvpxvq6csfxvn_n00000z000007r/...`, owner 248 | Setup's fontd |
| `user/fontregistry.user` (user-font-folder row reset to `/var/empty/Library/Fonts`, no bookmark) | `Library/Application Support/PerUserSeed/fonts/` | golden-gate-user-seed writes the new account's `~/Library/Fonts` into it and places it |

The files are declared in `patch.json` `files`; `pipeline/materialize.py` puts them in the overlays on the build
Mac, and the image build installs them from the overlays at the recipe's turn in set order, checked by sha256, with
the declared mode, owner and flags. Post patch; list it after golden-gate-user-seed. The recipe's `requires` names the
OS build its artifact was made for.
Split out of golden-gate-user-seed r2/r3 (26A428 registry), so the font seed can be dropped alone.

## Why per build
A registry's version (26B131: 104/88) and its font rows follow the build's fonts; fontd compares each font's
stored bookmark with a fresh one, so a registry from another build is at best rescanned.
26B131 artifact `font-registry-26B131-20261111-81a2b271420f`: 3,921 fonts in both registries; the user seed names no
`/Users/<account>` path.

## Declared files
`patch.json` `files` lists the two files the recipe installs on the Data volume, both whole files from row
`font_registry_golden_gate` (no edit specs): the Setup account's `C/com.apple.FontRegistry/fontregistry.user` and
`PerUserSeed/fonts/fontregistry.user`. `tests/test_edits.py` derives them from the artifact manifest and checks a fixture
artifact holds them. Not declared: the per-account registry golden-gate-user-seed writes at run time (its path holds the account's
uid and cache-folder hash, and its content has that account's `~/Library/Fonts` in it).

## Verify
Declaration: `python3.14 -I -B -m unittest discover -s patches/golden-gate-font-registry/tests` (with FONT_REGISTRY_ARTIFACT=the artifact folder it also compares the artifact manifest).
Host: `patches/golden-gate-user-seed/tests` (the seed chain). On the laptop: `peruser-seed.log` reports "font
registry placed" for the new account; fontd's scan count at Setup and first login.

## Validation
Laptop 2026-11-11, image 4d1c48c (26B131): the user seed placed fontd's registry in the new account before its first login; text renders in Setup and apps.
Earlier: built and chain-tested on the host only; no image with it has booted. OPEN (carried from
the earlier Tahoe image project): that fontd adopts a seeded registry without a full rescan.
r2 changes only whether the patch is planned (patch.json "optional"); apply.sh and inputs are r1's, so the result above stands.

## Revisions
- r12 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r11 2026-11-19 The Setup account's fontregistry.user is declared `"content": "seed"`: fontd rewrites it at runtime, so `hao verify` checks its presence, type, owner and flags, not its bytes (the release image's verify stopped on it). The PerUserSeed copy stays a checked source. Declaration only; nothing installed changes.
- r10 2026-11-17 Status product (was experiment): it ships in the release profiles. Declaration only; `validated` stays false until a boot proves the re-cut. Nothing it installs changes.
- r9 2026-11-17 Declares its scope (`requires`, docs/requires.md): registries harvested from 26B131. `proven_on` records the laptop boot of 2026-11-11. Nothing it installs changes.
- r8 2026-11-16 Declares its pack (base): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r7 2026-11-15 Row `font_registry_golden_gate` names the src/cache/seeds r3 remake (font-registry-26B131-20261115-e09b952363a1): the two installed files are the same bytes; only its build.json changes (the reset user-font folder written as ~/Library/Fonts, not the harvest account's home). validated_digest carried forward for that reason.
- r6 2026-11-13 Input rows record their content sha256 (folder rows sealed with `lock.py seal`); the same artifacts at the same paths, so what this recipe installs is unchanged; validated_digest carried forward for that reason.
- r5 2026-11-12 Declare where each installed file is inside its row ("source"; tar members as ARCHIVE!MEMBER) for pipeline/materialize.py; the hook is unchanged.
- r4 2026-11-12 Declare the installed files in patch.json `files` (whole files from the row; test derives them from the artifact manifest); the hook is unchanged.
- r3 2026-11-11 Row `font_registry_golden_gate` (26B131) now names the pack from the 4d1c48c laptop harvest. No recipe change.
- r2 2026-11-11 Optional (group caches): a build without the harvest row or its store artifact skips this patch instead of stopping. apply.sh unchanged.
- r1 2026-11-11 Setup and per-user font registries harvested from 26B131 (bf10de4). Root cause: a54ec244 removed the 26A428 registries with golden-gate-user-seed, so Setup's and each new account's fontd built its registry from scratch.
