# Install

For installing hao on a MacBook Pro (13-inch, Mid 2012) from a release.

> [!WARNING]
> Developer preview. Installation erases the target Mac's internal disk and uses reduced security. Keep a backup and use a Mac that holds nothing you need to protect.

**Reduced security.** hao is a developer preview with reduced security: it is not as secure as macOS on a supported Mac. System Integrity Protection is partly off, Apple Mobile File Integrity (code-signature enforcement) is relaxed, and the sealed system volume and Secure Boot are off. Pointer authentication (PAC) is not enforced for the ARM code hao translates. Some Apple programs and programs with special permissions can still have code inserted into them, and a program's Apple signature does not show that it was not changed while running. Install it only on a Mac that holds nothing you need to protect.

## Requirements

- A Mac, Intel or Apple silicon, running macOS 13 or newer, with internet access and power. A Mac already running hao
  cannot make the installer.
- A USB drive of at least 64 GB; it will be erased.
- On the MacBook Pro, an internal disk of at least 110 GB (a 120 GB SSD is enough); it will be erased.
- About 73 GB free on the build Mac while the USB installer is made, most of it for Apple's two files. hao checks the exact requirement before writing.
- Making the USB installer takes about 25 minutes after the downloads (about 48 GB); installing and rebuilding the shared cache on the MacBook Pro takes several hours. Download speed and the target Mac affect the time.

The release supplies its own Python and builder tools. A release is the GitHub release `vX.Y.Z` of hao-patcher; it
holds `hao`, `hao-vX.Y.Z.tar`, `release.json`, `SHA256SUMS` and, when signed, both signatures
([what each file is](verify.md#what-a-release-holds)). A release that is not signed has no signature files, and
`hao` says so when it runs.

## Make the USB installer

In Terminal, run:

```sh
curl -fsSL https://github.com/lythka/hao-patcher/releases/latest/download/hao | sh
```

That is the newest announced release. For a release still in testing, or any other version, put its version in place
of `latest`: `https://github.com/lythka/hao-patcher/releases/download/vX.Y.Z/hao`. hao works in a folder
`hao-vX.Y.Z` in the folder you run it from, and needs Terminal: it asks its questions there.

hao verifies the release and its downloads, then asks which Mac and which
USB drive to use. Confirm the drive by name. Administrator access is needed to erase
it and prepare automatic startup. Enter your password once; hao keeps that authorization
active until it exits. Keep the work folder;
running the same command again reuses verified downloads.

Keep the finished installer with you until installation. The installer checks every
file on it before it installs.

## Install on the MacBook Pro

1. Plug in the USB installer. Hold Option while starting the Mac and choose **EFI Boot**.
2. A **hao installer** loading message appears, followed by the Apple logo and its
   progress bar. Reading the installer can take a few minutes on a slow USB connection.
   There is no second boot picker. For diagnosis, hold Escape just after selecting EFI Boot.
3. Recovery opens. Choose **Install macOS Golden Gate** and click Continue. You do not need
   to open Terminal or type a command.
4. Agree to the licence, choose the internal disk and click Install. Leave the Mac connected to power
   until the installation finishes, then follow the restart instructions.

## During installation

The installer checks the USB drive before asking to erase the internal disk. It then shows one current step:

1. **Partitioning the disk** — prepare the destination for macOS.
2. **Copying macOS 27** — files and gigabytes copied; after a few seconds of copying, the speed and the time left.
3. **Adding support for this Mac** — install drivers.
4. **Building the kernel** — prepare two kernel collections, or check and copy the supplied collections.
5. **Applying fixes** — adapt macOS for this Mac.
6. **Building system libraries** — prepare the libraries used by macOS and apps. The current activity and elapsed time stay on screen. This step can take hours.
7. **Finishing the system** — check and save the installed system.
8. **Making the disk bootable** — prepare it to start the Mac.

A bar measures the current operation. Operations without a count show their activity and elapsed time.
The footer shows the step number and total time so far, without an overall percentage or predicted finish time.
A completed step stays on screen with its elapsed time. At the end, a ten-second restart countdown appears;
press any key to remain in Recovery. After restarting, follow Setup Assistant.

If installation stops or you cancel it, the internal disk may be incomplete. Start from the USB installer again.
The failure panel names the log. For failures that allow continuing, open Utilities > Terminal and use the saved
work folder recorded in that log:

```sh
/Volumes/HAO/install --resume WORK
```

Replace `WORK` with that folder. The installer checks that the previous attempt and destination still match before continuing.
Without `--resume`, another attempt starts from an empty disk. Never erase the USB installer itself.

## Report a problem

On the build Mac, run the install line again with `sh -s -- report` in place of `sh`. In the installer's
Recovery, when installation stops, click Save Report on the installer's failure page: the report is saved in the USB
installer's `reports` folder. On the installed Mac, run `hao report`. Attach the report to a
[GitHub issue](https://github.com/lythka/hao-patcher/issues/new/choose).

To inspect the build Mac's readiness, end the line with `sh -s -- doctor`.

For troubleshooting only, Utilities > Terminal in the Recovery opens a command line. The manual installer command
is `/Volumes/HAO/install`; it is not part of normal startup.
