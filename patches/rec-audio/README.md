# rec-audio

Sound in the Recovery (speakers, headphones, HDMI/DisplayPort audio). Apple's Recovery has no AppleHDA stack for this
Mac.

`AppleHDA.kext` with its plug-ins (OCLP's, row `oclp_hardware`), `IOAudioFamily.kext` and `AppleGFXHDA.kext` (Tahoe's, from
the KDK) go on the installer's EFI partition, and OpenCore loads them into the Recovery it starts, in the order of
`kexts.txt` (IOAudioFamily, IOHDAFamily, AppleHDAController, DspFuncLib, AppleHDA, AppleHDAHardwareConfigDriver,
AppleMikeyDriver, AppleGFXHDA). The Recovery's own kernel collection is not rebuilt. Stage `recovery`.

Declared in `patch.json` `files`: the three bundles, whole, under `EFI/OC/Kexts`. `hao create-installer` copies them
(`tools/hao/src/stick.py` `add_kexts`) and adds their OpenCore entries, which [rec-opencore](../rec-opencore/README.md)
declares; [`tests/test_edits.py`](tests/test_edits.py) checks the declaration against `kexts.txt`.

## Verify
`kextstat | grep AppleHDA` in the Recovery lists the driver, and the volume keys
([rec-brightness-keys](../rec-brightness-keys/README.md)) play the feedback sound.

Declaration test:
```sh
python3.14 -I -B -m unittest discover -s patches/rec-audio/tests
```

## Validation
NEEDS VALIDATION: host tests only; audio in a
booted Recovery has not been tested.

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): the Tahoe Recovery's audio stack. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery-mbp92): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r2 2026-11-12 Declare the three kext bundles and the kernel collection link in `patch.json` `files` and `edits/kc.json`; the recipe is unchanged.
- r1 2026-11-10 Initial public release.
