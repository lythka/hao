# rec-wifi-autojoin

Lets the Recovery rejoin the Wi-Fi network it saved in NVRAM (at boot, after wake and when Wi-Fi is turned on). The
stock Recovery saves the network but never auto-joins it on this Mac: `airportd` refuses with "Already associated",
because the legacy Broadcom driver keeps reporting the last SSID while disassociated. Stage `recovery`; needs
[rec-wifi](../rec-wifi/README.md).

## How it works
- `wifijoin.dylib` (`src/recovery/wifijoin/wifijoin.m`) is loaded only into `airportd` and replaces `-[CWInterface ssidData]`: it
  returns Apple's answer while the link is up and nil while it is down (`SIOCGIFMEDIA` without `IFM_ACTIVE`).
- `src/wifijoin.sh` (LaunchDaemon `local.wifijoin`, once at boot) restarts `airportd` with the dylib inserted.
  launchd drops `DYLD_*` from a job's own environment, so it uses `launchctl debug --environment
  DYLD_INSERT_LIBRARIES=...` followed by `kickstart -k`. If `airportd` restarts later it runs unmodified.
- `make.sh` builds the dylib for x86_64 and signs it ad hoc (the Recovery boots with `amfi=0x80`).

The three installed files are new and declared in `patch.json` `files`, with paths in the Recovery BaseSystem root (`usr/local/ssdtools/wifijoin.dylib`, `wifijoin.sh` and `System/Library/LaunchDaemons/local.wifijoin.plist`); [pipeline/recovery](../../pipeline/recovery) lists them ([stages/rec-files.py](../../pipeline/stages/rec-files.py)) and [stages/recovery.sh](../../pipeline/stages/recovery.sh) installs them in set order: the dylib from make.sh's `build/` and the script from `src/` (0755), the plist (0644), root:wheel; `tests/test_files.py` checks the lines it lists and that make.sh builds the dylib.

## Verify
Join a network in the Recovery and reboot: it rejoins without asking for the password. `/var/log/wifijoin.log`
records the hook.
`python3.14 -I -B -m unittest discover -s patches/rec-wifi-autojoin/tests` checks the declared files and the lines they give.

## Validation
NEEDS VALIDATION: the dylib builds and installs; the method checks were written against 25G241's `airportd`, and
auto-join in a booted 25G332 Recovery has not been tested (on a mismatch the dylib changes nothing).

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): airportd's methods in the Tahoe Recovery. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery-mbp92): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r2 2026-11-12 Declare the installed files in `patch.json` `files` (Recovery BaseSystem root); the recipe is unchanged.
- r1 2026-11-10 Initial public release.
