# rec-bluetooth-input

Makes external keyboards, mice and trackpads (USB and Bluetooth) work in the Recovery and turns Bluetooth on at boot.
Apple's Recovery has only the safe-boot HID drivers in its kernel collection and leaves the Bluetooth controller off.
Stage `recovery`.

## How it works
- Six of Tahoe's HID, Bluetooth and multitouch kexts (`IOHIDEventDriver`, `AppleHIDKeyboard`, `AppleHIDMouse`,
  `IOBluetoothHIDDriver`, `AppleMultitouchDriver`, `AppleBluetoothMultitouch`) go on the installer's EFI partition, and
  OpenCore loads them into the Recovery it starts, in the order of `kexts.txt`.
- `btpower` (`src/recovery/btpower/btpower.c`, LaunchDaemon `local.btpower`, once at boot) calls
  `IOBluetoothPreferenceSetControllerPowerState(1)` until the controller is on, for at most 60 s. This needs the
  Bluetooth TCC allowance, granted by the ad-hoc entitlements in `src/recovery/btpower/bt.entitlements` (the Recovery boots with
  `amfi=0x80`). Pairing is Apple's cable pairing: connect the Magic Keyboard, Mouse or Trackpad once by cable.

Declared in `patch.json` `files`: the six bundles, whole, under `EFI/OC/Kexts`, and `btpower` and its LaunchDaemon plist
in the Recovery. `hao create-installer` copies the kexts (`tools/hao/src/stick.py` `add_kexts`) and adds their OpenCore
entries, which [rec-opencore](../rec-opencore/README.md) declares; [`tests/test_edits.py`](tests/test_edits.py) checks the
declaration against `kexts.txt`.

## Verify
`/var/log/btpower.log` in the Recovery reads `btpower: controller on`; a Magic Keyboard connected by cable pairs.

Declaration test:
```sh
python3.14 -I -B -m unittest discover -s patches/rec-bluetooth-input/tests
```

## Validation
NEEDS VALIDATION: `btpower` builds; input devices have not been tested in
a booted Recovery built from this repository.

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): the Tahoe Recovery's HID and Bluetooth stack. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery-mbp92): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r2 2026-11-12 Declare the four kext bundles, btpower, its plist and the kernel collection link in `patch.json` `files` and `edits/kc.json`; the recipe is unchanged.
- r1 2026-11-10 Initial public release.
