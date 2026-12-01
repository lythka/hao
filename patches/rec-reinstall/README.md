# rec-reinstall

Turns the Recovery's **Reinstall macOS Tahoe** entry into **Install macOS Golden Gate**, an installer with the stock
installer's flow and words: intro, license, choose the disk, Install, progress, restart. Where Apple shows the time
remaining, the progress shows the transfer: bytes copied of the total and the rate, then chunks verified of the
total. It installs a hao-patcher image that this Mac pulls from one list of sources: an image bundle on any
attached drive (USB stick or SSD) and the NetBoot server it started from
([src/installer/netboot](../../src/installer/netboot/README.md), read-only over HTTP). It writes the image to the
disk the user chooses, verifies it, grows the APFS container to fill the disk and makes the internal OpenCore the
startup disk. The rest of the Recovery stays stock. Stage `recovery`, any model; needs
[rec-startup-guard](../rec-startup-guard/README.md) in the same set. The Recovery reaches the image's own Recovery
volume through [rec-install-volume](../rec-install-volume/README.md).

## How it works
- Recovery Springboard reads `System/Installation/CDIS/Recovery Springboard.app/Contents/Resources/Utilities.plist`
  and starts the button marked `IsInstallAssistant` by its `Path` (on 25G342
  `/Install macOS Tahoe.app/Contents/MacOS/InstallAssistant -RunInOSIEnv`) without a signature or bundle-ID check.
  With no `TitleKey` it titles that button "Reinstall %@" with "macOS Tahoe", a name compiled into Springboard; with
  `TitleKey` and `DescriptionKey` it shows those keys from its own `Localizable.strings`, and the key text itself
  where it has none (every language today).
- [edits/Utilities.plist.json](edits/Utilities.plist.json) (the edit engine's `plist.set`) gives that button
  `TitleKey` "Install macOS Golden Gate", a `DescriptionKey`, and `--name "macOS Golden Gate"` after its
  `-RunInOSIEnv`. The recipe replaces the button's program (`InstallAssistant`) and, in Apple's bundle around it,
  the icon (`Assets.car`, `InstallAssistant.icns`) and the licence (`LANG.lproj/License.rtf`, 43 languages) with
  macOS 27 Golden Gate's own, from row `golden_gate_installer_art` (made from the user's 27.2.1 BaseSystem by
  [pipeline/unpack/installer-art](../../pipeline/unpack/installer-art); no Apple bytes in git); owners and modes kept.
  [edits/Info.plist.json](edits/Info.plist.json) and [edits/InfoPlist.strings/](edits/InfoPlist.strings) (40
  languages, `plist.set`) put Golden Gate in the bundle's names where Tahoe's said Tahoe: the menu bar, the Dock and
  the About window.
- `InstallAssistant` (`src/recovery/install-assistant/Reinstall.m`, AppKit) reads Apple's localized strings, license
  and icon from that bundle at run time, so the stock words appear in the user's language with the name from
  `--name`. Ours, in English: the image source on the choose step, the transfer line and errors. The source list is
  `ssdinstall list-images --all` (drives, then every server found, the server this Mac started from first). The
  user chooses the disk and clicks Install: that is the erase confirmation (ssdinstall's `ASK erase` is answered
  with that disk), and the page says the disk is erased. From a server, ssdinstall first shows the handshake code
  that the build Mac's user confirms there. On battery it asks first, with Apple's wording. Then the progress and
  a 10 s restart countdown. There is no unattended mode.
- With hao found, an attached installer drive's (`DRIVE/hao` with `DRIVE/kit/py-x86_64`) or else the release the
  installer session fetched from the NetBoot server (`/private/var/tmp/hao`) with the Recovery's own Python
  (`/usr/local/hao/python`, [rec-python](../rec-python/README.md)), the image, a drive's or a server's, goes down
  through hao's one way down, `waydown.py install SOURCE /dev/diskN --confirm ERASE` (the same ssdinstall, then the
  finish the bundle's `FINISH.json` asks for), whose JSON events drive the same pages; `waydown.py sources` adds its
  bundles to the list. Without hao, ssdinstall alone. `tests/test_kit_lookup.py` checks the lookup.
- With hao found the choose step's source list has one more choice, building the image on a drive: the drives take
  the disks' place, Continue runs the kit's `hao build-image --target T --to DRIVE --log json` (T: `mbp92` on a
  MacBookPro9,2, the one model NetBoot starts, else `generic`), the progress page follows, and the choose step comes
  back with the new image selected.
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
The installed files are release rows: `rec_install_assistant` (`src/build install-assistant`, x86_64, ad hoc signed;
after a change `src/build install-assistant --update-lock --artifact store/artifacts` and the row line), `ssdinstall`
and `ssdpush_agent_x86_64` (`src/build ssdinstall`, `src/build ssdpush-agent`, zstd 1.5.7 from `third_party/zstd`),
and `golden_gate_installer_art`:

| Path in the BaseSystem | Source |
|---|---|
| the installer button's `Path` | row `rec_install_assistant` (`src/recovery/install-assistant/Reinstall.m`) |
| that bundle's `Resources/Assets.car`, `InstallAssistant.icns`, `LANG.lproj/License.rtf` | row `golden_gate_installer_art` |
| Springboard's `Resources/Utilities.plist` | edited: [edits/Utilities.plist.json](edits/Utilities.plist.json) |
| `usr/local/ssdtools/ssdinstall` | row `ssdinstall` (`src/installer/ssdpush/ssdinstall.c`) |
| `usr/local/ssdtools/startup-internal` | `src/startup-internal` |
| `usr/local/ssdtools/bin/ssdpush-agent` | row `ssdpush_agent_x86_64` (`agent.c` with zstd 1.5.7, BSD/GPLv2 dual license) |

They are declared in `patch.json` `files`, with paths in the Recovery BaseSystem root, and installed from the
recovery pack's overlay (`pipeline/materialize.py` with the stock BaseSystem as `--base-root`, which is also the
edit's input). `tests/test_files.py` checks the lines `stages/rec-files.py` gives; `tests/test_edit.py` the edit.

## The USB disk
Any FAT32, exFAT, APFS or HFS+ volume with a bundle folder at its top level (`/Volumes/<USB>/<bundle>/IMAGE`).
Write one from an image repository:

```sh
tools/bin/ssdimg -C /path/to/image-repository bundle "/Volumes/USB/<name>" \
    --name "<name shown in the installer>" --model MacBookPro9,2 --macos-version VERSION --macos-build BUILD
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
- Full test: Install macOS Golden Gate with a real bundle; the internal disk boots the image to Setup Assistant.
- Host: `python3.14 -I -B -m unittest discover -s patches/rec-reinstall/tests` checks the declared files, the lines
  they give and the edit spec on a fixture button list.
- Host, the network path: `python3.14 -I -B -m unittest discover -s src/installer/netboot/tests` installs from the server over
  HTTP into a file (byte-equal to the folder install), resumes dropped connections and refuses a wrong code or a
  bundle changed after the handshake. `src/recovery-check.sh` also lists what a running server offers.

## Safety
The installer erases the internal disk the user chooses before clicking Install. Only internal fixed whole disks are offered, the disk
holding the bundle is refused, the bundle index is hash-checked before any write, every chunk is hashed before
writing and re-read at the end, and the exit status is 0 only when everything verified. Bundles are not signed:
anyone who can put a bundle on a USB disk can have it installed once the user confirms the erase. From a server the
image is the one whose code the build Mac's user confirmed; what an attacker on the network can and cannot do is in
[src/installer/netboot](../../src/installer/netboot/README.md#the-handshake). To remove the
patch, drop it from the set; Apple's InstallAssistant returns with the next Recovery build.

## Validation
NEEDS VALIDATION: `test.sh` passes on the build Mac; the installer's pages have not been seen in a Recovery, and a
full install from the Recovery menu on a MacBookPro9,2 has not been run, from a USB disk or from a server.

## Revisions
- r9 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r8 2026-11-26 Reinstall macOS also installs from the build Mac's NetBoot server: it searches the network when no volume has an image, shows the handshake code, and asks for the erase at ssdinstall's `ASK erase` for both sources (ssdinstall reads bundles over HTTP and reports its rate and CPU).
- r7 2026-11-17 Every expansion in apply.sh is quoted (the plist keys too): an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r6 2026-11-17 Declares its scope (`requires`, docs/requires.md): the Tahoe Recovery. Nothing it installs changes.
- r5 2026-11-16 Declares its pack (recovery): recipe layout format pass; nothing it installs changes.
- r4 2026-11-12 Declare the installed files in `patch.json` `files` (Recovery BaseSystem root); the recipe is unchanged.
- r3 2026-11-10 Initial public release.
