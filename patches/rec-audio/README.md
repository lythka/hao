# rec-audio

Sound in the Recovery (speakers, headphones, HDMI/DisplayPort audio). Apple's Recovery has no AppleHDA stack for this
Mac.

`AppleHDA.kext` (which contains its HAL plug-in), `IOAudioFamily.kext` and `AppleGFXHDA.kext` are copied whole from
the root-patched System into the BaseSystem, replacing its own. `kexts.txt` adds the HDA chain (IOAudioFamily, IOHDAFamily,
AppleHDAController, DspFuncLib, AppleHDA, AppleHDAHardwareConfigDriver, AppleMikeyDriver, AppleGFXHDA) to the rebuilt
`BaseSystemKernelExtensions.kc`; [rec-display-ethernet](../rec-display-ethernet/README.md) describes the rebuild.
Stage `recovery`.

Declared in `patch.json` `files` (paths relative to the Recovery BaseSystem's root: the three kext bundles, whole, and the kernel collection in [`edits/kc.json`](edits/kc.json), a `kc.link` declaration); [pipeline/recovery](../../pipeline/recovery) lists them ([stages/rec-files.py](../../pipeline/stages/rec-files.py)) and [stages/recovery.sh](../../pipeline/stages/recovery.sh) installs them in set order, each bundle copied whole from the root-patched System; [`tests/test_edits.py`](tests/test_edits.py) checks the lines it lists and the kernel collection against `kexts.txt`. No byte edits, so no real-input test.

## Verify
`kextstat | grep AppleHDA` in the Recovery lists the driver, and the volume keys
([rec-brightness-keys](../rec-brightness-keys/README.md)) play the feedback sound.

Declaration test:
```sh
python3.14 -I -B -m unittest discover -s patches/rec-audio/tests
```

## Validation
NEEDS VALIDATION: every listed bundle ID exists in the 25G332 System and the kernel collection builds; audio in a
booted Recovery has not been tested.

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): the Tahoe Recovery's audio stack. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery-mbp92): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r2 2026-11-12 Declare the three kext bundles and the kernel collection link in `patch.json` `files` and `edits/kc.json`; the recipe is unchanged.
- r1 2026-11-10 Initial public release.
