# rec-installer-startup

Starts the installer's session when the installer's Recovery starts, with no window: the session script and the Aqua
launch agent of [src/installer/installer-boot](../../src/installer/installer-boot/README.md),
taken from its pinned tar (row `installer_boot`) and installed into the Recovery's BaseSystem like every recovery
recipe's files (the recovery pack's overlay, which `installer-boot/prepare` installs). Stage `recovery`. The session finds hao on
the installer drive or fetches it from the NetBoot server for Install macOS Golden Gate (rec-reinstall), which is all
the user sees; its messages go to `/private/var/log/hao-installer-session.log`, which `hao report` includes.

The same tar holds two files for the USB installer itself, which `hao create-installer` writes (`tools/hao/src/stick.py`)
and this recipe declares: `HaoLoading.efi`, the driver that says the installer is loading while OpenCore reads the
Recovery (switched on by [rec-opencore](../rec-opencore/README.md)), and the drive's icon.

## Verify
`python3.14 -I -B -m unittest discover -s patches/rec-installer-startup/tests` checks the declaration and that every
member is in the pinned tar when the row is present.

## Validation

Host tests only: no hardware boot is recorded for this recipe yet.
