# Install

For installing hao on a MacBook Pro (13-inch, Mid 2012) from a signed release kit.

> [!WARNING]
> Developer preview. Installation erases the target Mac's internal disk and uses reduced security. Keep a backup and use a Mac that holds nothing you need to protect.

## Requirements

- A Mac, Intel or Apple silicon, running macOS 13 or newer, with internet access and power. A Mac already running hao
  cannot make the installer.
- A USB drive of at least 64 GB; it will be erased.
- About 26 GB free on the build Mac, plus the release's builder tools. hao checks the exact requirement before writing.
- Allow roughly 30–60 minutes to prepare the drive and several hours to install and rebuild the shared cache. Download speed and the target Mac affect the time.

The release supplies its own Python and builder tools. Use a release that contains
`hao`, `hao-<RELEASE>.tar`, `release.json`, `SHA256SUMS`, and both signatures
([what each file is](verify.md#what-a-release-holds)). The first preview, v0.0.1-beta.1, is
not signed and has no signature files.

## Make the USB installer

Replace `<RELEASE>` with the exact release name from the hao-assets release page:

```sh
curl -fsSL https://github.com/lythka/hao-assets/releases/download/<RELEASE>/hao -o hao && sh hao
```

hao verifies the release and its downloads, then asks which Mac and which
USB drive to use. Confirm the drive by name. Administrator access is needed to erase
it and prepare automatic startup. If that authorization expires during the build,
hao asks for your password again before preparing startup. Keep the work folder;
running the same command again reuses verified downloads.

Keep the finished installer with you until installation. Its manifest detects
changed files before installation.

## Install on the MacBook Pro

1. Plug in the USB installer. Hold Option while starting the Mac and choose **EFI Boot**.
2. A **hao installer** loading message appears, followed by the Apple logo and its
   progress bar. Reading the installer can take a few minutes on a slow USB connection.
   There is no second boot picker. For diagnosis, hold Escape just after selecting EFI Boot.
3. Recovery opens a window titled **hao installer** automatically. You do not need
   to open Terminal or type a command. It briefly waits for the USB drive, checks
   its files, then asks which internal disk to use.
4. Choose the internal disk and confirm. Leave the Mac connected to power while
   installation and the shared-cache rebuild finish, then follow the restart instructions.

## During installation

The installer checks the USB drive before asking to erase the internal disk. It then shows one current step:

1. **Partitioning the disk** — prepare the destination for macOS.
2. **Copying macOS 27** — completed files and logical file bytes, measured MB/s, and estimated time left for this copy.
3. **Adding support for this Mac** — install drivers.
4. **Building the kernel** — prepare two kernel collections, or check and copy the supplied collections.
5. **Applying fixes** — adapt macOS for this Mac.
6. **Building system libraries** — prepare the libraries used by macOS and apps. The current activity and elapsed time remain visible; the validated builder does not report per-library counts. This step can take hours.
7. **Finishing the system** — check and save the installed system.
8. **Making the disk bootable** — prepare it to start the Mac.

A bar measures the current operation. Operations without a count show their activity and elapsed time.
The footer shows the step number and total time so far, without an overall percentage or predicted finish time.
A completed step stays on screen with its elapsed time. At the end, a ten-second restart countdown appears;
press any key to remain in Recovery. After restarting, follow Setup Assistant.

If installation stops or you cancel it, the internal disk may be incomplete. Start from the USB installer again.
The failure panel names the log. For failures that allow continuing, use the saved work folder recorded in that log:

```sh
/Volumes/HAO/install --resume WORK
```

Replace `WORK` with that folder. The installer checks that the previous attempt and destination still match before continuing.
Without `--resume`, another attempt starts from an empty disk. Never erase the USB installer itself.

## Report a problem

On the build Mac, run `sh hao report`. In Recovery, run `/Volumes/HAO/report`;
on the installed Mac, run `hao report`. Attach the report to a
[GitHub issue](https://github.com/lythka/hao-patcher/issues/new/choose).

To inspect the build Mac's readiness, run `sh hao doctor`.

For troubleshooting only, Recovery's Utilities > Terminal remains available. The
manual installer command is `/Volumes/HAO/install`; it is not part of normal startup.
