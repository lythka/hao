# rec-power

Sets the Recovery's sleep policy at every boot (the Recovery keeps `pmset` settings only in RAM). On AC power the
Mac never sleeps and the display turns off after 10 minutes, so long work is not interrupted; on battery it sleeps
after 20 minutes idle and the display turns off after 5 minutes.

Installs `/usr/local/ssdtools/power.sh` and the LaunchDaemon `local.power` (RunAtLoad, log `/var/log/power.log`).
Stage `recovery`.

Installs (paths in the Recovery BaseSystem root; the files are new, so no edit spec) `usr/local/ssdtools/power.sh` and the LaunchDaemon `System/Library/LaunchDaemons/local.power.plist`, declared in `patch.json` `files`. [pipeline/recovery](../../pipeline/recovery) lists them ([stages/rec-files.py](../../pipeline/stages/rec-files.py)) and [stages/recovery.sh](../../pipeline/stages/recovery.sh) installs them in set order, both from `src/`, root:wheel (the script 0755, the plist 0644); `tests/test_files.py` checks the lines it lists.

## Verify
`pmset -g custom` in the Recovery shows `sleep 0` under AC Power and `sleep 20` under Battery Power.
`python3.14 -I -B -m unittest discover -s patches/rec-power/tests` checks the declared files and the lines they give.

## Validation
NEEDS VALIDATION: the daemon installs in every Recovery build; the policy has not been read back in a booted Recovery
built from this repository.

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): the Tahoe Recovery. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery): recipe layout format pass; nothing it installs changes.
- r2 2026-11-12 Declare the installed files in `patch.json` `files` (Recovery BaseSystem root); the recipe is unchanged.
- r1 2026-11-10 Initial public release.
