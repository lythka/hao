TODO(v0.0.1): this file is the text for the GitHub release page of v0.0.1. Before publishing, resolve every line
that starts with TODO(v0.0.1) and delete it (including this one), then pass the rest as `--notes-file`.

**Developer preview, in testing: not yet recommended.** Installing erases the MacBook Pro's internal disk and lowers its security: use a Mac that holds nothing you need.

hao v0.0.1 runs **macOS 27.2.1 (26B131)** on the 13-inch MacBook Pro, Mid 2012 (MacBookPro9,2), an Intel x86_64 Mac. You build it on another Mac with one command and install it over an Ethernet cable, or from a USB installer.

<img src="https://github.com/lythka/hao-patcher/raw/v0.0.1/docs/images/desktop-intel.jpg" alt="macOS 27.2.1 on a 2012 MacBook Pro: About This Mac, Control Center and widgets" width="512" />

<details>
<summary>Release notes</summary>

## Install

### Recommended (not yet tested on hardware): build on another Mac, install over an Ethernet cable

You need another Mac (Intel or Apple silicon, macOS 13 or newer, not one already running hao) and an Ethernet cable
between the two Macs. The MacBook Pro's internal disk (110 GB or more) is erased.

1. In Terminal on the other Mac, run:

   ```sh
   curl -fsSL https://github.com/lythka/hao-patcher/releases/download/v0.0.1/hao | sh -s -- build-image
   ```

   Choose MacBookPro9,2, where the image goes, and **Yes** to install it over the cable; enter your password once.
   hao checks the release's signatures and every download, then builds the image, rebuilding the shared cache for the
   MacBook Pro; this takes several hours.
2. When it says so, connect the cable, restart the MacBook Pro holding **N**, choose **Install macOS Golden Gate**, the
   image and the internal disk, and click Install. When the MacBook Pro shows a code, check that the other Mac shows
   the same one and type `yes` there.
3. The MacBook Pro writes and checks the image, then restarts into Setup Assistant.

### Or: a USB installer

You need another Mac (as above, with about 26 GB free) and a USB drive of at least 64 GB. Both the USB drive and the
MacBook Pro's internal disk are erased.

1. In Terminal on the other Mac, run:

   ```sh
   curl -fsSL https://github.com/lythka/hao-patcher/releases/download/v0.0.1/hao | sh
   ```

   hao checks the release's signatures and every download, then asks which Mac and which USB drive to use. Type the
   drive's name to confirm and enter your password once. Making the USB installer takes about 25 minutes after the
   downloads (more than 20 GB).
2. Plug the USB drive into the MacBook Pro, hold Option while it starts, and choose **EFI Boot**.
3. The installer opens by itself. Choose **Install macOS Golden Gate**, agree to the licence, choose the internal disk
   and click Install. Keep the Mac on power: installing, including rebuilding the system's shared cache for this Mac,
   takes several hours. The Mac then restarts into Setup Assistant.

### If something goes wrong

Run `hao report` on the installed Mac (or click Save Report on the installer's failure page; on the Mac that built the
image, run the line above with `sh -s -- report`), read the file, and attach it to a
[new issue](https://github.com/lythka/hao-patcher/issues/new/choose).

[Install guide](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/install.md) ·
[Every command](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/commands.md)

## What works

TODO(v0.0.1): keep only the rows seen working in the owner's walkthrough of this release (docs/releases/v0.0.1.md);
change or delete the rest.

| Area | What works |
|---|---|
| Startup | Apple logo only, Setup Assistant, account creation, login window |
| Desktop | Menu bar, Dock, Finder, Liquid Glass, Control Center, Spotlight, lock screen |
| Graphics | Accelerated Metal on the Intel HD 4000 through OpenCore Legacy Patcher's Metal; WebGPU, SceneKit, 1080p hardware video |
| Connectivity | Wi-Fi, Ethernet, Bluetooth, AirDrop, AirPlay audio |
| Hardware | Speakers, camera, microphone, keyboard backlight, keyboard and trackpad, sleep and wake, battery, USB 3, SD card |
| Apps | Safari, Maps (3D buildings), Weather (maps), Photos, TV, Calendar, System Settings |
| ARM-only programs | macOS 27's ARM-only programs run on the Intel CPU through hao-runtime |

## What is in this release

- ARM-only Chromium and Electron apps start: hao-runtime handles their own memory allocator, their sampling profiler
  and their page processes, and programs that read their bundle's principal class, keep a custom `argv[0]` across
  `exec` or check their identity early behave as they do on Apple silicon.
- Graphics use OpenCore Legacy Patcher's Metal for the HD 4000.
- The system's shared cache is rebuilt for this Mac during installation, with Swift metadata captured from use and
  Objective-C and Swift optimizations.
- The release is signed: `hao` checks `release.json` and `SHA256SUMS` against the owner's key before it uses any
  file, and every other file against those checksums.

## Experimental: other Intel machines

Two more images are in this release. Both are experimental and unproven: neither has been shown working on this
release.

- The generic image: macOS 27 with software graphics and none of a Mac model's hardware support.
  The generic image is for virtual machines and non-Apple PCs. It is not for Mac hardware: on a Mac, use its model's image (today only the MacBook Pro, Mid 2012).
- The blank image (`hao build-image --profile blank`): only the macOS 27 layer, with no drivers or OpenCore of any
  machine; nothing installs it yet.

Broader preliminary support for other Intel Macs and PCs is planned for v0.0.2.

## Not yet tested on hardware

These are in this release, but no one has used them on a real Mac yet:

- The recommended route: building the image on another Mac and installing it over an Ethernet cable
  (`hao build-image`)
- One SSD that holds both the installer and the built system (`create-installer --with-image`)
- Building the image on the MacBook Pro itself (`hao build-disk`), and installing a built image again
  (`/Volumes/HAO/install --from-bundle`)
- Apple's own shared cache instead of the rebuilt one (`--shared-cache stock`)
- Reading USB drives formatted MS-DOS (FAT): checked in a virtual machine only
- Newer runtime definitions with `hao update` and `hao upgrade`
- Sidecar, AirPlay to Mac and Continuity Camera
- Macs other than the MacBookPro9,2

## Known issues

TODO(v0.0.1): add what the walkthrough saw; drop any line it shows fixed.

- The first start-up after installing stays busy for several minutes.
- Control Center takes several seconds to open the first time after a restart.
- Notification Center shows no widgets.
- Weather's precipitation map does not show its rain colours.
- Freeform quits when it opens a board.
- Setup Assistant's "Hey Siri" training says "Try again" for every phrase: skip it.
- About This Mac has no "Startup disk" row.
- Messages quits while syncing from iCloud.
- App Store: installing an app fails.
- If WindowServer crashes (the screen goes black and the login window does not come back), restart the Mac.
- Some apps still crash or don't work yet: [open issues](https://github.com/lythka/hao-patcher/issues).
- Don't install macOS updates from System Settings.
- Apps you download that are built only for Apple silicon (ARM-only) don't open yet: Finder marks them as not
  supported. They can be prepared by hand with `tools/hao-embed`.
- Programs that generate code while they run (the JavaScript engines in Chromium and Electron apps) are not supported
  yet: such apps run only with `--js-flags=--jitless` (slower JavaScript, no WebAssembly).
- In Chromium-based apps the GPU process does not start on this Mac, so they draw in software.

## Coming in v0.0.2

- macOS 27's own Metal (Metal27) for every app, in place of OpenCore Legacy Patcher's Metal.
- Broader preliminary support for other Intel Macs and PCs.
- Apps you download that are built only for Apple silicon made ready to open when you put them in Applications.

## Security

**Reduced security.** hao is a developer preview with reduced security: it is not as secure as macOS on a supported Mac. System Integrity Protection is partly off, Apple Mobile File Integrity (code-signature enforcement) is relaxed, and the sealed system volume and Secure Boot are off. Pointer authentication (PAC) is not enforced for the ARM code hao translates. Some Apple programs and programs with special permissions can still have code inserted into them, and a program's Apple signature does not show that it was not changed while running. Install it only on a Mac that holds nothing you need to protect.

[Security changes](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/security.md)

## Components


- hao-runtime: `019576f`
- macOS 27.2.1 (26B131), with Intel drivers from macOS 26 (25G342)
- OpenCore Legacy Patcher and OpenCore 1.0.5. This product includes software developed by Dortania and OpenCore
  Legacy Patcher contributors.
- Rebuilt shared cache: 8FF27903

## Verify

[Verify this release](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/verify.md) ·
[Reproduce it](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/reproduce.md) ·
[Progress](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/progress.md)

</details>

## Asset Information

- `hao`: start here: `curl -fsSL https://github.com/lythka/hao-patcher/releases/download/v0.0.1/hao | sh` runs it, and it fetches the rest.
- `hao-v0.0.1.tar`: hao's own files (builder tools, compatibility fixes, hao-runtime); `hao` downloads it. It also
  carries caches made on a running MacBookPro9,2 so the first start-up is faster: Metal shader caches (**MacBook Pro,
  Mid 2012 / Intel HD 4000 only**; other machines compile their own) and icon caches, font registries and a new-user
  template (**any machine, macOS 27.2.1 (26B131) only**). All are for this macOS build alone.
- `release.json`, `SHA256SUMS` and their `.sig` files: every file of the release, its checksum and the owner's signatures.
- `ipxe-v2.0.0-source.tar`: the source of the NetBoot booter (iPXE, GPL-2.0); not needed to install.
