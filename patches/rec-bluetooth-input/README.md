# rec-bluetooth-input

Makes external keyboards, mice and trackpads (USB and Bluetooth) work in the Recovery and turns Bluetooth on at boot.
Apple's Recovery has only the safe-boot HID drivers in its kernel collection and leaves the Bluetooth controller off.
Stage `recovery`.

## How it works
- `AppleHIDKeyboard.kext`, `AppleHIDMouse.kext`, `IOBluetoothHIDDriver.kext` and
  `AppleBluetoothMultitouch.kext` are copied whole from the root-patched System; `kexts.txt` adds the HID and multitouch drivers to
  the rebuilt kernel collection (see [rec-display-ethernet](../rec-display-ethernet/README.md)).
- `btpower` (`src/recovery/btpower/btpower.c`, LaunchDaemon `local.btpower`, once at boot) calls
  `IOBluetoothPreferenceSetControllerPowerState(1)` until the controller is on, for at most 60 s. This needs the
  Bluetooth TCC allowance, granted by the ad-hoc entitlements in `src/recovery/btpower/bt.entitlements` (the Recovery boots with
  `amfi=0x80`). Pairing is Apple's cable pairing: connect the Magic Keyboard, Mouse or Trackpad once by cable.
- `make.sh` builds `btpower` for x86_64 at every Recovery build and signs it with the entitlements.

Declared in `patch.json` `files` (paths relative to the Recovery BaseSystem's root: the four kext bundles, `btpower` and its LaunchDaemon plist as whole files, and the kernel collection in [`edits/kc.json`](edits/kc.json), a `kc.link` declaration); [pipeline/recovery](../../pipeline/recovery) lists them ([stages/rec-files.py](../../pipeline/stages/rec-files.py)) and [stages/recovery.sh](../../pipeline/stages/recovery.sh) installs them in set order: the kexts copied whole from the root-patched System, `btpower` from make.sh's `build/` (0755) and the plist from `src/` (0644), root:wheel; [`tests/test_edits.py`](tests/test_edits.py) checks the lines it lists and the kernel collection against `kexts.txt`. No byte edits, so no real-input test.

## Verify
`/var/log/btpower.log` in the Recovery reads `btpower: controller on`; a Magic Keyboard connected by cable pairs.

Declaration test:
```sh
python3.14 -I -B -m unittest discover -s patches/rec-bluetooth-input/tests
```

## Validation
NEEDS VALIDATION: `btpower` builds and the drivers enter the kernel collection; input devices have not been tested in
a booted Recovery built from this repository.

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): the Tahoe Recovery's HID and Bluetooth stack. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery-mbp92): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r2 2026-11-12 Declare the four kext bundles, btpower, its plist and the kernel collection link in `patch.json` `files` and `edits/kc.json`; the recipe is unchanged.
- r1 2026-11-10 Initial public release.
