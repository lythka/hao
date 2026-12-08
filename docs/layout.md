# Recipe layout: OS layer, platform packs, dev

Every recipe belongs to one pack, every pack to one layer, and an image's patch list is generated from one build
order and a profile. A new Mac or GPU adds a pack and its recipes; no hand-made list is edited.

## Layers

| Layer | Holds | Selected by |
|---|---|---|
| **os** | what any Intel Mac running this macOS build needs: the Darwin 27 kernel and its repairs, the hao runtime and the `hao` command, the userspace cryptex, dyld, launchd, identities, the per-build caches and seeds (pack `base`; opt-in pack `os-extras`; the installer's Recovery: pack `recovery`) | always for that build (`base`), or by name in a profile (opt-in packs) |
| **platform** | one hardware family each, with a `kind`: GPU (`intel-hd4000`, `metal-3802`), Wi-Fi (`wifi-broadcom-modern`), audio (`audio-modern`), CPU, model (`mbp92`: OpenCore config, board, early kexts), the model's Recovery drivers (`recovery-mbp92`) | the pack's `detect` (OCLP patch sets, board id) on the target, as `hao detect` reads it |
| **dev** | test-image-only recipes (SSH, measurement, no sleep) | by name only |

## Declarations

- `patches/NAME/patch.json` has `"pack": PACK`, exactly one. A recipe's machine scope is its pack's detection;
  `requires` ([requires.md](requires.md)) states the builds, GPU, CPU features and firmware it is valid for, and
  `patches.py plan` stops on an unmet one (it replaces `applies`).
- `packs/PACK.json` has `"layer"` (`os`, `platform`, `dev`); a platform pack also `"kind"` and `"platform"`
  (`apple-intel`). A pack lists no recipes: `pipeline/patches.py` collects them from the recipes' `pack`.
- A variant recipe has `"variant": NAME` and may have `"replaces": RECIPE` of the same pack (e.g. `hao-runtime-fold`
  replaces `hao-runtime` in variant `cache-fold`).
- `patches/` stays flat: the layer is declared, not encoded in the path.

## Target platform data

Data that belongs to one machine, not to the OS layer (a model name to rename in a list, a board-specific value),
goes in the target, `pipeline/targets/NAME.json`, as `"platform_data": {KEY: VALUE, ...}`: each KEY lower-case
letters, digits and `_`, each VALUE any JSON. An OS-layer recipe stays model-neutral and reads it:

- Every hook and post (`src/hook.sh`, `src/kc-hook.sh`, `apply.sh`; in the builder VM and wherever a kit is assembled,
  `hao build-disk` and `hao install`) gets `HAO_TARGET_MODEL` (the target's `model`) and `HAO_TARGET_DATA` (a JSON
  file holding its `platform_data`, `{}` when it has none). golden-run writes the file into the kit
  (`target-data.json`).
- An edit spec with `"when_target": KEY` applies only on a target whose `platform_data` has KEY and is skipped
  elsewhere ([src/host-tools/edit-engine](../src/host-tools/edit-engine/README.md)).

Keys in use: `model_gates` (golden-gate-userspace), `opencore_reasons` and `kext_provenance` (the reasons and
provenance of the model's own OpenCore elements, merged by hao-opencore's `config_reasons.py`), `opencore_generic`
(the generic image's config may carry the generic-only elements).

`patches.py check` refuses a `platform_data` that is not an object or has a key of another form.

## Target ESP base

The target's `"efi_build"` says what the image's base ESP is built from (`pipeline/stages/build-efi.py`, with the
assembly's pinned OpenCore release; the set's post recipes then complete it). golden-run refuses a target without
one, or with another `base`, before staging anything.

- `"base": "oclp"` (the default when `base` is absent; `mbp92`): OCLP's OpenCore build for the target's `model`
  from the pinned OCLP source, with `"settings"` (OCLP build settings).
- `"base": "qemu_reference"` (`generic`): the row `qemu_reference_efi` (OpenCore tested on OVMF:
  `EFI/BOOT/BOOTx64.efi`, `EFI/OC` with its drivers, kexts and `config.plist`), copied as
  `src/kernel/foundation/vm_esp.py` copies it, with the release's binaries. No OCLP configuration; no `settings`.

## Sets are generated

- `pipeline/order.txt` lists every image recipe once, in build order, each with the reason for its position.
- `pipeline/profiles/NAME.json` says what an image is: `target` (a `pipeline/targets/*.json`), opt-in `packs` and
  single opt-in `recipes` by name, and `variants`.
- A profile marked `"release": true` is one that ships to people. `release-cut` cuts only those, and `patches.py
  check` (so `pipeline/ci`) refuses one that holds a dev-layer pack's recipe or a recipe with status `dev` or
  `diagnostic` (`release_problems`). `patches.py release-gate [PROFILE...]` also refuses a recipe that is unproven
  (no `proven_on` entry names its digest) or has status `experiment` (`release-cut` lists those in `release.json`
  `"unvalidated"` and goes on: a release's proof is its walkthrough, docs/versioning.md), unless the owner waived it:
  `pipeline/release-waivers.json` = `{"waivers": [{"profile", "recipe", "digest", "reason", "decided"}]}`, the reason
  saying `owner DATE: ...` with `decided` that date. A waiver covers only that recipe with that digest in that
  profile; other bytes need a new waiver, and `check` refuses one that names an unknown or non-release profile, a
  recipe not in it, a digest other than the current one, or a recipe that no longer needs it.
- The set = `order.txt` filtered to the packs the target detects, the profile's named packs and recipes, and its
  variants (each replacing the recipe it names). `pipeline/patches.py set PROFILE` prints it. golden-run,
  `hao build-image`, release-cut and `patches.py plan` take a set name and read its profile when there is one; the
  hand sets that remain (`pipeline/sets/`: the `recovery` set and the bootstrap set) are read as files.
- Each profile generates exactly its former set file (`pipeline/tests/test_layout.py`).

## Checks

`pipeline/patches.py check` refuses a recipe without a pack, a pack without a layer (a platform pack without its kind
and platform), a pack that lists recipes, an image recipe missing from `order.txt` or listed twice, a variant that
replaces a recipe of another pack, a profile that does not generate, and a target whose `platform_data` is malformed. The tracker and the catalog
(`patches.py tracker`, `catalog`) are made from the declarations at cut time.

## Profiles of a release

A release carries one or more profiles, each its own image: `beta-v0.0.1` (target `mbp92`: the OS layer plus the
9,2's GPU, Wi-Fi, audio and model packs) and `generic` (target `generic`: the same OS layer plus the model pack
`generic`, software graphics). The generic target has no board id and an OCLP hardware profile whose
`patchset_order` is an explicit empty list, so detection selects no platform pack; its model pack is opt-in and named
by the profile, so it never reaches another target's image. `hao build-image --profile NAME`, `hao create-installer`
(`--profile generic`, or its question) and `release-cut` (one assembly per profile, `release.json` `profiles`) choose
between them; see [building](building.md#choosing-a-profile).

## Blank image

**Blank** (`pipeline/profiles/blank.json`, set `blank`, assembly `blank-26B131`; experimental in v0.0.1:
never built or booted, listed in the release as unproven) is the OS layer alone: Golden Gate's System and Data,
the Tahoe donors (every Intel kext and native root Tahoe has, the same for every machine), the Darwin
27 kernel with the collections linked over them, and the recipes of pack `base`. It has no platform pack, no OCLP
hardware overlay and no model OpenCore. Every image is blank plus one platform:

| Platform | What it adds to blank | Where it goes | Example |
|---|---|---|---|
| none (a VM or PC) | pack `generic`: an identity-free OpenCore with VirtualSMC and a generated SMBIOS; the Language Chooser without Metal | ESP and Data only (posts) | `generic` |
| a PC with its own OpenCore | its OpenCore, with only what macOS 27 needs merged in (`hao create-installer --opencore EFI`) | ESP only | composed |
| a Mac with no OCLP patch set (Tahoe-native, 2017 and later) | OCLP's OpenCore build for the model | ESP only | composed |
| a Mac with OCLP patch sets | OCLP's hardware overlay for them, the packs they detect, and OCLP's OpenCore for the model | System, linked into the kernel collections | `mbp92` |

Why this is the line (each point is a test in `pipeline/tests/test_blank.py`):

- Every image profile's OS-layer recipes are blank's, with its own variants: no target changes the OS layer.
- Posts run after the System snapshot with System read-only (`golden-image.py` `LAYERS`), and the generic platform is
  posts only, so the generic image's System volume is blank's.
- A target whose OCLP profile selects no patch set gets no hardware overlay (golden-run) and no platform pack, so its
  System is blank's too; only its ESP differs.
- A platform with OCLP patch sets changes System before the kernel collections are linked (`hardware` comes before
  `recipes`, and `darwin27-kernel` links every kext under System), and `hao-opencore` binds the kernel repairs to the
  collection linked. So that platform is composed when the image is built (one assembly: blank's set plus the
  detected packs), never onto a finished blank image.

Blank does not start any machine by itself: it has no SMBIOS, SMC or board of a machine. `hao build-image --profile
blank` makes it; `install`, `create-installer` and `build-disk` refuse it (exit 5) and ask for the machine instead.
How a machine's platform is chosen: [Composed targets](#composed-targets).

## Composed targets

A Mac without a reviewed target (`pipeline/targets/*.json`) gets one composed from OCLP's model table
(`src/host-tools/oclp-hardware/models.json`) by `tools/hao/src/compose.py`; the MacBookPro9,2 always keeps its reviewed
target byte for byte (`tools/hao/tests/test_compose.py`, class `Golden`).

1. **Compose**: board id, stock GPUs, CPU generation (or the probed CPU's features) and the OCLP hardware items with
   the patch sets OCLP selects. An item is kept only when packs cover all of its patch sets.
2. **Fit to this release** (`compose.fit`): an OCLP hardware overlay is an input row made for one patch-set list, and
   this release has the rows of its reviewed targets. A composed target keeps its patch sets only when a reviewed
   target's OCLP profile has the same ones with the same file operations (the other Ivy Bridge Macs share the 9,2's
   overlay and packs, without the 9,2's model pack). Otherwise every OCLP item is left out and the Mac gets blank:
   software graphics, Ethernet, no patched audio, each named on screen.
3. **Refuse** (exit 5, before anything is erased): a CPU without SSSE3, SSE4.1, SSE4.2 and POPCNT (the hao runtime's
   minimum; probed when hao runs on that Mac, else what its CPU generation guarantees). A machine whose firmware is not
   Apple's, or a model OCLP does not know, gets the choice of the generic image or its own OpenCore.
4. **Write** (`compose.materialize`) into `pipeline/composed/NAME/` (git-ignored, copied with hao onto the USB
   installer): `targets/NAME.json`, `oclp/NAME.json` beside it, `profiles/NAME.json` (its set: blank plus what it
   detects) and `assemblies/NAME-GOLDEN.json`, the base assembly (`blank-GOLDEN`, or the reviewed target's whose
   overlay it shares) with `"target_file"`, `"patch_set"` as paths relative to that folder and `"composed"` saying
   what it came from. patches.py, the ledger and golden-run read it as they read `pipeline/targets`.

**Its own OpenCore** (`create-installer --opencore EFI`, `compose.compose_own`): a PC, or a Mac with a hand-made
OpenCore, is composed as `own-MODEL` (MODEL from its SMBIOS): blank, `efi_build` base `user` (their EFI folder, the
release's OpenCore binaries, only what macOS 27 needs merged in, their original kept as `EFI/OC/config-yours.plist`) and
the opt-in pack `user-opencore`, whose `opencore-user` gives their boot arguments and NVRAM Delete keys back after
hao-opencore and checks that their protected sections are unchanged.

**Unreviewed OpenCore elements.** hao-opencore refuses an OpenCore element without a recorded reason and a kext without
a pinned source. A reviewed target carries its model's in `platform_data`; for a composed target golden-run adds, to
the kit's target data, a reason naming the source (OCLP's build for that model, or the user's own OpenCore: "composed
target, not reviewed") for each element of the base ESP build-efi made, and pins the files it wrote
(`golden-run` `unreviewed_base`).

A composed target is never a release profile's: it is unproven until its model has a boot proof, so `install` and
`create-installer` need `--unproven` for it, as for any unproven Mac. `hao install` composes the Mac it runs on again
and stops when it differs from the platform the installer was made for.

## What a new Mac or GPU adds

- **Another Intel Mac with a supported GPU**: `pipeline/targets/NAME.json`, its OCLP hardware profile
  (`src/host-tools/oclp-hardware/profiles/NAME.json`) and a model pack (`packs/NAME.json`, kind `model`: board id, its OpenCore
  config recipe, early kexts). The OS layer comes unchanged; GPU, Wi-Fi and audio packs come from detection. What
  an OS recipe needs to know about the model goes in the target's `platform_data`.
- **Another GPU**: a platform pack of kind `gpu` with its `detect` and its recipes, each with `"pack"` and a line in
  `order.txt`.
- **Another macOS build**: rows under `pipeline/inputs/golden/BUILD`, `applies.builds` widened on the recipes that
  carry over, and the per-build data (caches, seeds, metallib repairs) remade as rows.

## Source tree

A recipe folder holds what is installed and how: `patch.json`, edit specs, its hook (`src/kc-hook.sh` or
`apply.sh`), a `make.sh` when the build stages files or calls `src/build`, tests and its README. What we compile is
in `src/`, one folder per program or library, grouped by what it is ([src/README.md](../src/README.md)):

| Folder | Holds |
|---|---|
| `src/shims/` | the small x86_64 libraries and tools the image installs beside Apple's code |
| `src/metal/` | the Metal layer for the legacy Intel stack (LLVM 15 AIR tools, the Metal wrapper, the Metal27 adapter) |
| `src/kernel/` | the Darwin 27 kernel's Intel repairs and the binder that fits them to each linked collection |
| `src/cache/` | the per-build caches: shared-cache rebuild, metallib rewrites and their replay runtime, seeds, MobileAssets |
| `src/recovery/` | the x86_64 programs the installer's Recovery adds |
| `src/installer/` | how an image reaches a Mac: installer startup, ssdinstall and its agent, ssdimg, the NetBoot server |
| `src/host-tools/` | what the build Mac and the builder VM run: ripatch, the pristine tools, OCLP's files, Tahoe donors |
| `src/vm/` | the builder VM's launcher and the QEMU boot tool |

`src/build NAME | all | --list` is the one build driver. `src/targets.json` declares each target (its folder, sources,
architecture, outputs, signing, the input rows it pins, and the commands or the one script that builds it);
`src/outputs.lock` lists every output as `SHA256 SIZE TARGET/FILE`. `pipeline/ci` checks that every target's outputs
have lock lines and the lock names nothing else (`src/build --check-table`). A folder whose program starts from
Apple's files (the shared-cache rebuild, metallib, seeds, the kernel tools, Tahoe donors) keeps its own tool, named
for it; only what builds from our source, the SDK and `third_party/` is a table target.

