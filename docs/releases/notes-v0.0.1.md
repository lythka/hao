TODO(v0.0.1): this file is the text for the GitHub release page of v0.0.1. Before publishing, resolve every line
that starts with TODO(v0.0.1) and delete it (including this one), then pass the rest as `--notes-file`.

Run **macOS 27.2.1 (Golden Gate)** on a 2012 13-inch MacBook Pro (MacBookPro9,2), an Intel x86_64 Mac, installed
from another Mac over an Ethernet cable or from a USB installer. The first release you can install yourself. Developer preview, for a test
Mac only.

macOS 27 does not support Intel Macs, so hao builds it in layers: macOS 27's own system, the Intel drivers macOS 26
still ships, legacy hardware support from OpenCore Legacy Patcher, compatibility fixes, and
[hao-runtime](https://github.com/lythka/hao-runtime), which runs macOS 27's ARM-only programs on the Intel CPU.

<img src="https://github.com/lythka/hao-patcher/raw/v0.0.1/docs/images/desktop-intel.jpg" alt="macOS 27.2.1 on a 2012 MacBook Pro: About This Mac, Control Center and widgets" width="512" />

## Install

TODO(v0.0.1): the recommended route below is not yet tested on hardware; drop its label once tonight's install
proves it, or lead with the USB installer if it does not.

**Recommended (not yet tested on hardware): build on another Mac, install over an Ethernet cable.** You need a Mac,
Intel or Apple silicon, with macOS 13 or newer (not one already running hao), and an Ethernet cable to the MacBook Pro.

1. In Terminal on that Mac, run:

   ```sh
   curl -fsSL https://github.com/lythka/hao-patcher/releases/download/v0.0.1/hao | sh -s -- build-image
   ```

   Choose MacBookPro9,2, where the image goes, and Yes to install it over the cable; enter your password once. It
   downloads what the release names and builds the image, rebuilding the shared cache; this takes several hours.
2. When it says so, connect the cable, restart the MacBook Pro holding N, choose Install macOS Golden Gate, the image
   and the internal disk, and click Install. Check that both Macs show the same code and type `yes` on the build Mac.
3. The MacBook Pro writes and checks the image, then restarts into Setup Assistant.

**Or a USB installer**, with a USB drive of at least 64 GB and about 26 GB free:

1. Run `curl -fsSL https://github.com/lythka/hao-patcher/releases/download/v0.0.1/hao | sh`. Choose the Mac and the
   USB drive, type the drive's name to confirm, and enter your password once. Making the installer takes about 25
   minutes after the downloads (more than 20 GB).
2. Plug the USB drive into the MacBook Pro, hold Option while it starts, and choose **EFI Boot**.
3. The installer opens by itself. Choose the internal disk and confirm. Keep the Mac on power: installing, including
   rebuilding the system's shared cache for this Mac, takes several hours. The Mac then restarts into Setup Assistant.

[Install guide](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/install.md)

**Installing erases the MacBook Pro's disk and lowers its security.** Use a Mac that holds nothing you need, and
don't install macOS updates from System Settings.

## What works

TODO(v0.0.1): keep only rows seen working on the v0.0.1 install from the published page (docs/releases/v0.0.1.md);
change or delete the rest. The rows below are the README's current table, not yet checked on this release.

| Area | What works |
|---|---|
| Startup | Apple logo only, Setup Assistant, account creation, login window |
| Desktop | Menu bar, Dock, Finder, Liquid Glass, Control Center, Spotlight, lock screen |
| Graphics | Accelerated Metal on the HD 4000 through OpenCore Legacy Patcher's Metal, WebGPU, SceneKit, 1080p hardware video |
| Connectivity | Wi-Fi, Ethernet, Bluetooth, AirDrop, AirPlay audio |
| Hardware | Speakers, camera, microphone, keyboard backlight, keyboard and trackpad, sleep and wake, battery, USB 3, SD card |
| Apps | Safari, Maps (3D buildings), Weather (maps), Photos, TV, Calendar, System Settings |
| Speed | The shared cache is rebuilt for this Mac during installation: Maps opens in about 15–22 s instead of 60–70 s |

<p>
<img src="https://github.com/lythka/hao-patcher/raw/v0.0.1/docs/images/gallery/maps-3d-buildings.jpg" alt="Maps satellite view with 3D buildings on the HD 4000" width="49%">
<img src="https://github.com/lythka/hao-patcher/raw/v0.0.1/docs/images/gallery/weather-temperature-map.jpg" alt="Weather temperature map on the HD 4000" width="49%">
</p>

## Newer definitions

`hao update` shows whether newer definitions for the runtime are available; `hao upgrade` installs them without
reinstalling macOS ([commands](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/commands.md#hao-upgrade)).

## Not yet tested on hardware

These ways in are in this release, but no one has installed with them on a real Mac yet.

TODO(v0.0.1): remove any line tonight's install proved.

- One SSD that holds both the installer and the built system (`create-installer --with-image`)
- The recommended route: building the image on the build Mac and installing it over an Ethernet cable
  (`hao build-image`, then `create-installer --netboot`)
- Building the image on the MacBook Pro itself (`hao build-image` in the installer, `hao build-disk`), and installing a built image again
  (`/Volumes/HAO/install --from-bundle`)
- Apple's own shared cache instead of the rebuilt one (`--shared-cache stock`)
- Macs other than the MacBookPro9,2, and the generic image for them (software graphics)
- The blank image (`hao build-image --profile blank`): macOS 27 for Intel with no drivers or OpenCore of any machine;
  experimental, never built or started, and nothing installs it
- Installing newer definitions with `hao upgrade`

[Every command and its options](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/commands.md)

## Known issues

TODO(v0.0.1): add what the walkthrough saw; drop any line it shows fixed.

- The first start-up after installing stays busy for several minutes; Control Center can take minutes to appear.
- Setup Assistant's "Hey Siri" training says "Try again" for every phrase: skip it.
- About This Mac has no "Startup disk" row.
- Notification Center shows no widgets.
- Messages quits while syncing from iCloud.
- App Store: installing an app fails.
- Sidecar, AirPlay to Mac and Continuity Camera are not checked.
- If WindowServer crashes (the screen goes black and the login window does not come back), restart the Mac: a
  restarted WindowServer can wait forever for devices that never settle.
- Some apps still crash or don't work yet: [open issues](https://github.com/lythka/hao-patcher/issues).

## Coming in a later release

- macOS 27's own Metal (Metal27) for every app, in place of OpenCore Legacy Patcher's Metal.

## Report a problem

On the installed Mac, run `hao report`. If the installer stopped, click Save Report on its failure page: the report
is saved in the USB drive's `reports` folder. On the Mac that made the installer, run the install line with
`sh -s -- report` in place of `sh`. Read the file, then attach it to a
[new issue](https://github.com/lythka/hao-patcher/issues/new/choose).

<details>
<summary>Details</summary>

TODO(v0.0.1): say whether the release is signed; fill the hao-runtime commit from release.json (`"hao_runtime"`).

- This release is not signed; `hao` says so and checks every file against the release's checksums.
- Components: OpenCore 1.0.5, hao-runtime TODO(v0.0.1)
- [Verify this release](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/verify.md) · [Reproduce it](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/reproduce.md) · [Progress](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/progress.md) · [Security](https://github.com/lythka/hao-patcher/blob/v0.0.1/docs/security.md)

</details>
