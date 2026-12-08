# rec-opencore

The OpenCore configuration of the USB installer and the NetBoot Recovery (stage `recovery`, any Intel Mac). The base is the
target's own EFI partition, as its image has it before [hao-opencore](../hao-opencore/README.md);
`hao create-installer` changes its `config.plist` so the Mac starts hao's Recovery and nothing else.

## How it works

`tools/hao/src/stick.py` makes every change (`opencore_config` for both, `opencore_files` for the USB installer's picker,
message and log, `add_kexts` for the Recovery's drivers). This recipe has no script: [edits/config.json](edits/config.json)
declares each change with its reason. The groups:

| Change | Why |
|---|---|
| `DmgLoading` Any, `ScanPolicy` 0x801, `BlessOverride` | OpenCore starts the changed Recovery, and only that: no system on the Mac's disk is offered |
| `LauncherOption` Disabled, `RequestBootVarRouting` false | The Mac's firmware and startup disk stay as they are |
| `amfi=0x80`, `revpatch` without `sbvmm`, no install-phase variables, AutoPkgInstaller off | The Recovery's changed programs start, and settings for an installed system are left out |
| Kernel patch `vc_progressmeter_task` (Darwin 25 only) | The progress bar moves evenly |
| No picker, `HaoLoading.efi` first, tools and NVRAM reset off, no log | The Mac shows a message and then the installer |
| `Kernel.Add` entries | The drivers of rec-display-ethernet, rec-audio, rec-wifi and rec-bluetooth-input |

The generic installer also gets a random machine identity and `-lilubetaall`.
[rec-installer-startup](../rec-installer-startup/README.md) declares the loading driver and the icon.

## Verify

`python3.14 -I -B -m unittest discover -s patches/rec-opencore/tests` runs `stick.py` on a config of OCLP's shape and
requires that what changed is what is declared.

## Validation

Host tests only: no hardware boot is recorded for this recipe. It declares what `stick.py` already did before the recipe
existed (2026-12-08); nothing on the installer changes.
