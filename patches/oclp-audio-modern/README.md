# oclp-audio-modern

OCLP's driver for the built-in sound (pack `audio-modern`).

macOS 26 removed AppleHDA after its first beta. OCLP brings that beta's driver back.

## How it works

The image's `hardware` layer installs it, before any recipe: `src/host-tools/oclp-hardware` applies the operations of
`profiles/mbp92.json` (OCLP patch sets Modern Audio) from the pinned overlay (row `oclp_hardware`), in OCLP's order. This recipe
has no script and installs nothing at its turn: its `files` entries have `"layer": "hardware"`, so each file has a recipe
that answers for it, with its reason, and the row is part of the recipe's digest. Where OCLP merges a folder, only the files
it brings are listed.

## Verify

- `python3.14 -I -B -m unittest discover -s pipeline/tests -k base_layers` checks that every file of the overlay is declared
  by the recipe of its pack, and nothing else is.
- `python3.14 -I pipeline/patches.py explain oclp-audio-modern` lists the files.

## Validation

No boot is recorded for this recipe. It declares what the `hardware` layer already installed in every MacBookPro9,2 image
before the recipe existed (2026-12-08).
