# rec-installer-startup

Opens the **hao installer** window when the installer's Recovery starts: the session scripts, the foreground helper,
the Terminal profile and the Aqua launch agent of [src/installer/installer-boot](../../src/installer/installer-boot/README.md),
taken from its pinned tar (row `installer_boot`) and installed into the Recovery's BaseSystem like every recovery
recipe's files (the recovery pack's overlay, which `installer-boot/prepare` installs). Stage `recovery`.

## Verify
`python3.14 -I -B -m unittest discover -s patches/rec-installer-startup/tests` checks the declaration and that every
member is in the pinned tar when the row is present.
