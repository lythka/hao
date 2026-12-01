# rec-startup-guard

Prevents the Recovery's Startup Disk from leaving the Mac unbootable. Startup Disk runs `bless --setBoot` on the
internal macOS, which points the firmware (`efi-boot-device`, and `Boot0080`/`BootOrder` when OpenCore's boot
variable routing is off) at macOS's own `boot.efi`. This Mac cannot start that without OpenCore. Stage `recovery`.

## How it works
- `bootguard` (`src/recovery/bootguard/bootguard.c`, IOKit NVRAM, built by `make.sh`) checks `efi-boot-device` every second and once
  more at shutdown. When it names a `boot.efi` on an internal volume, it points it at the internal ESP's
  `\EFI\OC\OpenCore.efi`, whose default entry is that macOS. Other choices (NetBoot, an external disk, a one-time
  `bless --nextonly`) are left alone.
- `src/bootguard.sh` (LaunchDaemon `local.bootguard`) tries the ESP of each internal, non-removable disk
  (`src/internal-esp`) for `\EFI\OC\OpenCore.efi` and runs `bootguard` with that partition's UUID, so a second
  internal drive does not hide the boot drive. With no internal OpenCore it exits.

[rec-reinstall](../rec-reinstall/README.md) uses `internal-esp` and `bootguard` to set the startup disk after an
install.

The four installed files are new and declared in `patch.json` `files`, with paths in the Recovery BaseSystem root (`usr/local/ssdtools/bootguard`, `bootguard.sh`, `internal-esp` and `System/Library/LaunchDaemons/local.bootguard.plist`); [pipeline/recovery](../../pipeline/recovery) lists them ([stages/rec-files.py](../../pipeline/stages/rec-files.py)) and [stages/recovery.sh](../../pipeline/stages/recovery.sh) installs them in set order: `bootguard` from make.sh's `build/`, the scripts from `src/` (0755) and the plist (0644), root:wheel; `tests/test_files.py` checks the lines it lists and that make.sh builds `bootguard`.

## Verify
In the Recovery choose Startup Disk, select the internal macOS and restart: OpenCore starts (no prohibited sign), and
`/var/log/bootguard.log` shows the rewrite.
`python3.14 -I -B -m unittest discover -s patches/rec-startup-guard/tests` checks the declared files and the lines they give.

## Validation
NEEDS VALIDATION: `bootguard` builds and installs in every Recovery build; the redirect has not been tested in a
booted Recovery built from this repository.

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): the Tahoe Recovery. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery): recipe layout format pass; nothing it installs changes.
- r2 2026-11-12 Declare the installed files in `patch.json` `files` (Recovery BaseSystem root); the recipe is unchanged.
- r1 2026-11-10 Initial public release.
