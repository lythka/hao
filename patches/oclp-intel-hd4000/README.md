# oclp-intel-hd4000

OCLP's drivers for the Intel HD 4000 (Ivy Bridge) (pack `intel-hd4000`).

The display, 3D, OpenGL, Metal and video drivers of macOS 11.7.10, the last that had them. Tahoe's kernel collection
builder links the two kexts ([darwin27-kernel](../darwin27-kernel/README.md)). Our own fixes in these drivers are separate
recipes: [metalold-selectors](../metalold-selectors/README.md),
[golden-gate-metal-framebuffer](../golden-gate-metal-framebuffer/README.md),
[golden-gate-metal-argbuf](../golden-gate-metal-argbuf/README.md) and
[golden-gate-hd4000-planes](../golden-gate-hd4000-planes/README.md).

## How it works

The image's `hardware` layer installs it, before any recipe: `src/host-tools/oclp-hardware` applies the operations of
`profiles/mbp92.json` (OCLP patch sets Intel Ivy Bridge) from the pinned overlay (row `oclp_hardware`), in OCLP's order. This recipe
has no script and installs nothing at its turn: its `files` entries have `"layer": "hardware"`, so each file has a recipe
that answers for it, with its reason, and the row is part of the recipe's digest. Where OCLP merges a folder, only the files
it brings are listed.

## Verify

- `python3.14 -I -B -m unittest discover -s pipeline/tests -k base_layers` checks that every file of the overlay is declared
  by the recipe of its pack, and nothing else is.
- `python3.14 -I pipeline/patches.py explain oclp-intel-hd4000` lists the files.

## Validation

No boot is recorded for this recipe. It declares what the `hardware` layer already installed in every MacBookPro9,2 image
before the recipe existed (2026-12-08).
