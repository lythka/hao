# oclp-metal-3802

OCLP's Metal, video and OpenCL support for GPUs whose newest shader compiler is version 3802 (pack `metal-3802`).

Golden Gate's Metal has no driver for these GPUs. OCLP puts macOS 13's Metal behind a wrapper, with the two older shader
compilers it needs, and macOS 11's video acceleration. Our own fixes on top are separate recipes:
[golden-gate-metal-libraries](../golden-gate-metal-libraries/README.md), [golden-gate-hello](../golden-gate-hello/README.md),
[metal-compiler-compat](../metal-compiler-compat/README.md) and the Live Text recipes.

## What every OCLP overlay brings

Three things come with any overlay, not with a patch set. Every overlay hao has includes this recipe's patch sets, so they
are declared here:

- `/private/etc/rc.server` is OCLP's RSRRepair. OCLP installs it for Rapid Security Responses on Macs it root-patched: when
  the kernel collection in Preboot differs from the one in System, it copies it again and restarts the Mac through a kernel
  companion, RSRHelper. hao-opencore turns RSRHelper off, and hao images never install such responses on their own
  ([golden-gate-update-policy](../golden-gate-update-policy/README.md)). Whether Golden Gate's launchd runs `rc.server` at
  all has not been checked. Whether it should stay is an open decision; until then it is installed as OCLP does.
- `OpenCore-Legacy-Patcher.plist` is OCLP's record of what it installed, with the time of the build, so it differs in each
  image.
- `Library/Relocated Extensions` is an empty folder, made by OCLP's cleanup of old kernel extensions, which finds none.

## How it works

The image's `hardware` layer installs it, before any recipe: `src/host-tools/oclp-hardware` applies the operations of
`profiles/mbp92.json` (OCLP patch sets Metal 3802 Common, Metal 3802 .metallibs Tahoe, Big Sur GVA, Monterey OpenCL, Big Sur OpenCL, Tahoe Graphics) from the pinned overlay (row `oclp_hardware`), in OCLP's order. This recipe
has no script and installs nothing at its turn: its `files` entries have `"layer": "hardware"`, so each file has a recipe
that answers for it, with its reason, and the row is part of the recipe's digest. Where OCLP merges a folder, only the files
it brings are listed.

## Verify

- `python3.14 -I -B -m unittest discover -s pipeline/tests -k base_layers` checks that every file of the overlay is declared
  by the recipe of its pack, and nothing else is.
- `python3.14 -I pipeline/patches.py explain oclp-metal-3802` lists the files.

## Validation

No boot is recorded for this recipe. It declares what the `hardware` layer already installed in every MacBookPro9,2 image
before the recipe existed (2026-12-08).
