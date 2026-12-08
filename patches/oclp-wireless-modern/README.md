# oclp-wireless-modern

OCLP's Wi-Fi support for Broadcom cards (pack `wifi-broadcom-modern`).

macOS 13.7.2's user-space Wi-Fi libraries behind OCLP's wrappers, and its peer-to-peer daemon, for the older kernel driver
that OpenCore loads. [golden-gate-wifi-compat](../golden-gate-wifi-compat/README.md) adds what Golden Gate's Wi-Fi
programs expect of them.

## How it works

The image's `hardware` layer installs it, before any recipe: `src/host-tools/oclp-hardware` applies the operations of
`profiles/mbp92.json` (OCLP patch sets Modern Wireless Common) from the pinned overlay (row `oclp_hardware`), in OCLP's order. This recipe
has no script and installs nothing at its turn: its `files` entries have `"layer": "hardware"`, so each file has a recipe
that answers for it, with its reason, and the row is part of the recipe's digest. Where OCLP merges a folder, only the files
it brings are listed.

## Verify

- `python3.14 -I -B -m unittest discover -s pipeline/tests -k base_layers` checks that every file of the overlay is declared
  by the recipe of its pack, and nothing else is.
- `python3.14 -I pipeline/patches.py explain oclp-wireless-modern` lists the files.

## Validation

No boot is recorded for this recipe. It declares what the `hardware` layer already installed in every MacBookPro9,2 image
before the recipe existed (2026-12-08).
