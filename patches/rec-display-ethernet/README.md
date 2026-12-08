# rec-display-ethernet

Gives the Recovery an accelerated display at native resolution and the built-in Ethernet. Apple's Recovery has
framebuffers only for newer GPUs, so on the MacBookPro9,2 it runs on the firmware's boot framebuffer. OCLP restores
the Ivy Bridge framebuffer and HD 4000 kexts; this patch has OpenCore load them into the Recovery.
Stage `recovery`.

## How it works
- `AppleIntelFramebufferCapri.kext` and `AppleIntelHD4000Graphics.kext` (OCLP's, row `oclp_hardware`) and
  `AppleBCM5701Ethernet.kext` (Tahoe's Broadcom 57765 driver, from the KDK) go on the installer's EFI partition.
- `kexts.txt` lists their bundle ids in load order; OpenCore loads them into the Recovery it starts, so the Recovery's
  kernel collection is not rebuilt.

Every recovery patch may ship a `kexts.txt`: the kexts the USB installer's OpenCore adds to the Recovery, in set
order (`tools/hao/src/installer.py` `split_efi`); no kext is modified.

Declared in `patch.json` `files`: the three bundles, whole, under `EFI/OC/Kexts`. `hao create-installer` copies them
(`tools/hao/src/stick.py` `add_kexts`) and adds their OpenCore entries, which [rec-opencore](../rec-opencore/README.md)
declares; [`tests/test_edits.py`](tests/test_edits.py) checks the declaration against `kexts.txt`.

## Verify
In the Recovery, `kextstat | grep -E 'Capri|HD4000'` lists both drivers and the screen runs at native resolution.

Declaration test:
```sh
python3.14 -I -B -m unittest discover -s patches/rec-display-ethernet/tests
```

## Validation
NEEDS VALIDATION: host tests only; the display has
not been checked in a booted Recovery built from this repository.

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): the HD 4000 framebuffer in the Tahoe Recovery. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery-mbp92): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r2 2026-11-12 Declare the two kext bundles and the kernel collection link in `patch.json` `files` and `edits/kc.json`; the recipe is unchanged.
- r1 2026-11-10 Initial public release.
