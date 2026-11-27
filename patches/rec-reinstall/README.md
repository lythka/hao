# rec-reinstall

Turns the Recovery's **Reinstall macOS** entry into an installer for a hao-patcher image on a USB disk, or from the
build Mac's NetBoot server ([src/installer/netboot](../../src/installer/netboot/README.md)). The entry keeps its name, icon and
place, but instead of downloading stock macOS (which does not start on this Mac) it writes the image to the internal
disk, verifies it, grows the APFS container to fill the disk and makes the internal
OpenCore the startup disk. Stage `recovery`, any model and build; needs
[rec-startup-guard](../rec-startup-guard/README.md) in the same set. The Recovery reaches the image's own Recovery
volume through [rec-install-volume](../rec-install-volume/README.md).

## How it works
- Recovery Springboard reads `System/Installation/CDIS/Recovery Springboard.app/Contents/Resources/Utilities.plist`
  and starts the button marked `IsInstallAssistant` by its `Path` (for 25G332,
  `/Install macOS Tahoe.app/Contents/MacOS/InstallAssistant -RunInOSIEnv`) without a signature or bundle-ID check.
  The recipe declares that path (its value on 25G342's BaseSystem, read from `Utilities.plist`:
  `/Install macOS Tahoe.app/Contents/MacOS/InstallAssistant`) and replaces only that file, keeping its owner and mode;
  the Recovery build stops when that file is not there. Apple's Info.plist and icon stay, so the menu looks the same.
- The replacement `InstallAssistant` (`src/Reinstall.m`, AppKit) lists image bundles on attached volumes and, with
  none, the images of a server `ssdinstall list-images --find` finds on the network; then the internal disks. It
  runs `ssdinstall install BUNDLE|URL /dev/diskN --startup`. From a server it first shows the handshake code, which
  the build Mac's user must see and confirm there. Then, for either source, the same screens: the erase confirmation
  at ssdinstall's `ASK erase` (nothing is written before it; from a server the sheet repeats the code), a progress
  bar, Restart. It warns when not on AC power. Without an image it explains how to attach one or start the server,
  and offers Try Again; it never offers Apple's downloader.
- `ssdinstall` ([src/installer/ssdpush](../../src/installer/ssdpush/README.md)) checks the bundle's hashes (from a server, also
  that its `IMAGE` is the one the code was computed from), streams its frames (over HTTP, resuming a dropped
  connection at the frame it stopped on) into
  `ssdpush-agent` (BLAKE2b per chunk with read-back), relocates the backup GPT, re-reads every chunk, grows the APFS
  container and runs `startup-internal`. It accepts only physical, internal, fixed whole disks and refuses the disk
  that holds the bundle.
- `src/startup-internal` leaves a NetBoot firmware default untouched. Otherwise it restarts `bootguard` so it watches
  the new ESP, blesses the internal macOS, lets `bootguard` redirect that to `\EFI\OC\OpenCore.efi` and reads
  `efi-boot-device` back.

## Build
`make.sh OUT` (run by [pipeline/recovery](../../pipeline/recovery)) builds `InstallAssistant` and `ssdinstall` for
x86_64 and signs them ad hoc, and builds `ssdpush-agent` with `src/build ssdpush-agent` (zstd source from
`third_party/zstd`, fetched by `third_party/fetch zstd`, or `$ZSTD`). Installed files:

| Path in the BaseSystem | Source |
|---|---|
| the installer button's `Path` | `src/recovery/install-assistant/Reinstall.m` |
| `usr/local/ssdtools/ssdinstall` | `src/installer/ssdpush/ssdinstall.c` |
| `usr/local/ssdtools/startup-internal` | `src/startup-internal` |
| `usr/local/ssdtools/bin/ssdpush-agent` | `src/installer/ssdpush/agent.c` with zstd 1.5.7 (BSD/GPLv2 dual license) |

The installed files are declared in `patch.json` `files` as whole files (nothing is byte-edited), with paths in the Recovery BaseSystem root. [pipeline/recovery](../../pipeline/recovery) lists them ([stages/rec-files.py](../../pipeline/stages/rec-files.py)) and [stages/recovery.sh](../../pipeline/stages/recovery.sh) installs them in set order: the first, the installer button's path (`Install macOS Tahoe.app/Contents/MacOS/InstallAssistant`, the value of the `IsInstallAssistant` button's `Path` in 25G342's `Utilities.plist`), is written over Apple's file from make.sh's `build/` with its owner and mode kept, and the Recovery build stops when that file is not there; the others are installed 0755 root:wheel from `build/` and `src/`. `tests/test_files.py` checks the lines it lists and that make.sh builds each `build/` file.

## The USB disk
Any FAT32, exFAT, APFS or HFS+ volume with a bundle folder at its top level (`/Volumes/<USB>/<bundle>/IMAGE`).
Write one from an image repository:

```sh
tools/bin/ssdimg -C /path/to/image-repository bundle "/Volumes/USB/<name>" \
    --name "<name shown in Reinstall macOS>" --model MacBookPro9,2 --macos-version VERSION --macos-build BUILD
tools/bin/ssdimg bundle-check "/Volumes/USB/<name>"
```

A bundle holds `IMAGE` (key=value metadata and hashes), `index.bin` (64 bytes per frame), `stream.NNN` (frames in
2 GiB files so FAT32 can hold them), `head.bin` (MBR and GPT) and `tail.bin`; the format is in
[src/installer/ssdimg/streamfile.py](../../src/installer/ssdimg/streamfile.py). Its size is the image's compressed chunks, about
20 GB for a full image, so use a 32 GB disk.

## Verify
- In the builder VM (it refuses elsewhere): `zsh patches/rec-reinstall/test.sh WORK [-k]` builds the three x86_64 binaries, makes a small
  GPT/APFS disk with a random file, commits it to an `ssdimg` repository, writes and checks a bundle, installs it into
  a larger file with a verify pass and again with `--delta`, and compares the file. `-k` keeps `WORK/bundle` as a
  test bundle.
- In the Recovery, non-destructively: copy `src/recovery-check.sh` and a test bundle to a USB disk and run
  `sh /Volumes/USB/recovery-check.sh /Volumes/USB/<test bundle>` in Terminal. It lists disks and images, installs
  into a file in RAM with verify and delta passes, checks that the USB disk is refused, and prints the `bootguard`
  state and `efi-boot-device`.
- Full test: Reinstall macOS with a real bundle; the internal disk boots the image to Setup Assistant.
- Host: `python3.14 -I -B -m unittest discover -s patches/rec-reinstall/tests` checks the declared files and the lines they give.
- Host, the network path: `python3.14 -I -B -m unittest discover -s src/installer/netboot/tests` installs from the server over
  HTTP into a file (byte-equal to the folder install), resumes dropped connections and refuses a wrong code or a
  bundle changed after the handshake. `src/recovery-check.sh` also lists what a running server offers.

## Safety
Reinstall erases the internal disk the user picks and confirms. Only internal fixed whole disks are offered, the disk
holding the bundle is refused, the bundle index is hash-checked before any write, every chunk is hashed before
writing and re-read at the end, and the exit status is 0 only when everything verified. Bundles are not signed:
anyone who can put a bundle on a USB disk can have it installed once the user confirms the erase. From a server the
image is the one whose code the build Mac's user confirmed; what an attacker on the network can and cannot do is in
[src/installer/netboot](../../src/installer/netboot/README.md#the-handshake). To remove the
patch, drop it from the set; Apple's InstallAssistant returns with the next Recovery build.

## Validation
NEEDS VALIDATION: `test.sh` passes on the build Mac and `apply.sh` finds and replaces 25G332's installer; a full
Reinstall from the Recovery menu on a MacBookPro9,2 has not been run, from a USB disk or from a server.

## Revisions
- r9 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r8 2026-11-26 Reinstall macOS also installs from the build Mac's NetBoot server: it searches the network when no volume has an image, shows the handshake code, and asks for the erase at ssdinstall's `ASK erase` for both sources (ssdinstall reads bundles over HTTP and reports its rate and CPU).
- r7 2026-11-17 Every expansion in apply.sh is quoted (the plist keys too): an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r6 2026-11-17 Declares its scope (`requires`, docs/requires.md): the Tahoe Recovery. Nothing it installs changes.
- r5 2026-11-16 Declares its pack (recovery): recipe layout format pass; nothing it installs changes.
- r4 2026-11-12 Declare the installed files in `patch.json` `files` (Recovery BaseSystem root); the recipe is unchanged.
- r3 2026-11-10 Initial public release.
