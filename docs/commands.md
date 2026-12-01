# Commands

For anyone installing or running hao: what each `hao` command does, where it runs, and its options.

`hao` is the one command you type, on every Mac involved: the Mac that makes the USB installer, the USB installer's
Recovery, and the Mac running macOS 27 with hao. `hao` on its own lists the commands for where it runs, with the hao
and macOS versions; `hao help --all` adds the developer commands; `hao COMMAND --help` gives a command's options.

| Command | Runs on | What it does |
|---|---|---|
| [`create-installer`](#hao-create-installer) | any Mac on its own macOS | makes the USB installer (asks once to erase the drive and prepare startup) |
| [`verify-release`](#hao-verify-release) | anywhere | checks a release is the one the project published |
| [`install`](#hao-install) | the USB installer's Recovery | installs macOS 27 on this Mac |
| [`doctor`](#hao-doctor) | any Mac on its own macOS | checks this Mac is ready to make the USB installer |
| [`status`](#hao-status) | anywhere | one screen about hao on this Mac |
| [`report`](#hao-report) | anywhere | one file with what a developer needs, for a GitHub issue |
| [`verify`](#hao-verify) | a Mac with hao | checks every installed pack file against its manifest |
| [`explain`](#hao-explain) | a Mac with hao, or the Mac that made the installer | where a file comes from and every edit to it |
| [`run`](#hao-run) | a Mac with hao | runs an ARM program with the runtime's diagnostics |
| [`cache build`](#hao-cache-build) | a Mac with hao | builds and verifies the release shared cache; does not activate it |
| [`aot`](#hao-aot) | a Mac with hao | the runtime's ahead-of-time caches |

A command started where it doesn't belong stops and says where it runs (exit code 5).

## hao create-installer

```sh
curl -fsSL https://github.com/lythka/hao-patcher/releases/latest/download/hao | sh -s -- [create-installer] [/dev/diskN] [--model MODEL | --profile FILE] [--unproven] [--dry-run]
```

`hao` is the file the [install command](install.md) downloads and runs; it names one release, and every other file it
takes comes from that release or from the publisher `release.json` pins. Run it as yourself, not with `sudo`, in
Terminal (it asks its questions there): it brings its own Python and build tools, checks the release's files against
`SHA256SUMS` and `release.json` before it runs any of them, and asks for your password once to erase the USB drive and
prepare automatic startup. With no command it runs `create-installer`; `sh -s -- COMMAND` at the end of the line runs
any other command below with the same tools (`sh hao COMMAND` with the file saved as `hao`). Running the `hao` inside
its work folder directly is not supported: it lacks those tools and stops.

A signed release carries `release.json.sig` and `SHA256SUMS.sig`, checked against the release key
`SHA256:HPvLz28RozOa/bJ+7bJ0ha4s27LBEjQ/B3TxSqQCdek`. A release that is not signed has no signature files: `hao`
says so, and the checksums are the only check.

Asks which Mac the installer is for (a proven model, or a profile file from `hao detect`) and which USB drive to use,
and needs its name typed before erasing it. Then it downloads what the release pins (each file checked against its
sha256), prepares the fixes for that Mac, and writes the USB drive: OpenCore and the Recovery on `HAOBOOT`, hao and
the installation files on `HAO`. It ends with what to do on the Intel Mac.

| Option | |
|---|---|
| `/dev/diskN` | the USB drive (asked when left out) |
| `--model MODEL` | the Mac to build for, for example `MacBookPro9,2` |
| `--profile FILE` | a profile from `hao detect`, for a Mac that is not a proven model |
| `--unproven` | go on with a Mac hao has not proven (without it, exit 5); kept in the install record |
| `--dry-run` | ask the questions and show the plan; write nothing |
| `--confirm DISK` | the typed confirmation, given ahead (scripts) |
| `--release FILE` | the release.json to download from (default: the one beside hao) |
| `--cache DIR` | where downloads are kept |
| `--minimum-bytes N` | the smallest USB drive accepted |
| `--keep-kit` | keep the prepared installation files on this Mac (default: removed once the USB installer is written and checked) |
| `--with-image` | an SSD that holds the installer and, after the Intel Mac builds it there, the macOS 27 image: for installing without a second Mac. Needs a larger drive; `--plan --with-image` shows how large |
| `--shared-cache rebuilt\|stock` | with `--with-image`: rebuild the shared cache (the default: faster apps; about 55 GB more free space and extra time) or keep Apple's (smaller, quicker to install); asked when not given |
| `--netboot` | MacBookPro9,2 only: no drive (below) |
| `--bundle DIR` | an image `hao build-image` made. With `--netboot`: its folder or a folder of them (repeatable); without it the MacBook Pro builds its own. For a drive: one image, put on it instead of the installation files |
| `--lan` | with `--netboot`: both Macs on the same router instead of a cable between them |
| `--allow-mac MAC` | with `--netboot --lan`: only this Ethernet address may start from this Mac (repeatable) |

With `--with-image` the Intel Mac, started from the SSD, builds macOS 27 on the SSD itself (the shared cache rebuilt
and checked there; nothing on the Mac's own disks changes), packages it, then asks which disk to install it on, writes
and checks every part of it, and restarts. The SSD needs room for the installer, the image and its package: at least
200 GB for this release with the shared cache rebuilt, 170 GB with Apple's (a 256 GB SSD either way);
`--plan --with-image` prints each part.

### Over an Ethernet cable: `--netboot`

```sh
hao create-installer --netboot [--bundle DIR]... [--lan [--allow-mac MAC]...] [--dry-run]
```

For a MacBook Pro (MacBookPro9,2; the generic image is never offered this way), from the Mac that built its image.
No drive is written: hao asks for your password once, makes the same installer as a network start-up image on this
Mac, and then waits for the MacBook Pro with the images `--bundle` names. It tells you what to do: connect an Ethernet
cable from this Mac to the MacBook Pro (an Ethernet adapter works), restart the MacBook Pro holding N, choose Install
macOS Golden Gate, the image and the disk there and click Install. When the MacBook Pro shows a code, check this Mac
shows the same code and type `yes`. This Mac only offers the images, read-only: the MacBook Pro takes one and checks
every part it writes. hao stops by itself when the MacBook Pro reports the install is done (Ctrl-C stops it
sooner); nothing stays running or installed on this Mac.

Without `--bundle` this Mac serves the installer only, and the MacBook Pro builds its image itself (`hao build-image`
in the installer). hao first downloads every file the release names (as `create-installer` does for a drive) and
offers them with hao and `release.json`, read-only; the MacBook Pro checks each file's sha256, so the cable is all it
needs. It serves until you press Ctrl-C.

## hao verify-release

```sh
hao verify-release [vX.Y.Z | FOLDER]
```

Checks that the release files are the ones the project published: the signatures on `SHA256SUMS` and `release.json`
against the keys hao carries (for a release that is not signed, `release.json` against the published `SHA256SUMS`),
every file present against its sha256 (with the downloads in `~/Library/Caches/hao`), that `release.json` names the
USB installer's Recovery patch set (each recipe by digest, built from rows the release pins), and that the public tag
is the commit `release.json` names. With `vX.Y.Z` it downloads that release's `release.json`, `SHA256SUMS` and their
signatures from hao-patcher's GitHub release first, and checks that `SHA256SUMS` lists `hao` and `hao-vX.Y.Z.tar`; with a folder it checks
the files there, or a USB installer (`/Volumes/HAO`). On the USB installer, plain `hao verify-release` checks that
drive. One line per check: PASS, FAIL, or SKIP with the reason (SKIP means not checked). Any FAIL exits 4: don't go on.

| Option | |
|---|---|
| `--offline` | no network: the tag is not looked up (`vX.Y.Z` needs the network) |
| `--cache DIR` | the downloads to check as well |

## hao doctor

```sh
hao doctor [--for create-installer | ci | release] [--offline]
```

Read only. Checks the Python running hao (the release's own, through `sh hao`), the release's pinned Metal tools,
the macOS version, the free disk against the release's peak, that each download URL answers, and that each
download has a mirror. A failing check names its fix; any failure exits 5. `--for release` also requires the exact Xcode
version and a mirror for every download.

| Option | |
|---|---|
| `--for create-installer \| ci \| release` | the checks for that use (default `create-installer`) |
| `--offline` | skip the network checks |
| `--release FILE` | the release.json to check against (default: the one beside hao) |
| `--cache DIR` | where downloads go (default `~/Library/Caches/hao`) |

## hao install

```sh
/Volumes/HAO/install [/dev/diskN] [--dry-run] [--resume FOLDER] [--no-restart]
```

Run in Terminal in the USB installer's Recovery. Checks this Mac against the release, asks which disk, and needs
`ERASE` typed. Then it installs in the eight steps the [install guide](install.md#during-installation) lists, and ends
with the time it took and the log.

| Option | |
|---|---|
| `/dev/diskN` | the internal disk (asked when left out) |
| `--dry-run` | check the Mac and the disk and show the steps; write nothing |
| `--resume FOLDER` | continue a failed install at the step it stopped in (`/Volumes/HAO/hao-install-DATE`), when that step can run again |
| `--no-restart` | stay in the Recovery when the install is done (default: restart after a 10 s countdown) |
| `--from-bundle FOLDER` | install a macOS 27 image built before (on an SSD made with `--with-image`, `hao-install-DATE/bundle`) without building it again |
| `--model MODEL`, `--profile FILE`, `--unproven` | as for `create-installer` |
| `--confirm WORD` | the typed confirmation, given ahead (scripts) |

## hao status

```sh
hao status [--log json]
```

Read only. hao's release, where it runs, macOS and its build, the Mac, SIP and the boot arguments, the install record
and live patches, the ahead-of-time caches, and the last command that stopped.

## hao report

```sh
hao report [--output FILE]
```

Writes one text file for a GitHub issue: hao's version, this Mac, its `hao detect` profile, the last command's log and
the install record. Serial numbers, hardware UUIDs, computer, user, Wi-Fi and disk volume names, e-mail, IP and
hardware addresses are removed before it is written. From the USB installer, click Save Report on the installer's failure page, which writes into the
drive's `reports` folder; in that Recovery the report also holds the installer's own logs.

## hao verify

```sh
hao verify [ROOT] [--manifests FILE|DIR]...
```

Checks every installed pack file against its manifest and lists the ones that differ (exit code 4 when any does).

## hao explain

```sh
hao explain [PATH | NAME | RECIPE]
```

Where a file comes from (Apple, OCLP, macOS 26 Tahoe or hao) and every edit made to it, with its bytes and its reason.

## hao run

```sh
hao run [-v | -vv] [--interp] [--stats] [--allow-unsigned] PROGRAM [ARGS]
```

ARM-only programs run when you start them as usual; `hao run` is for the runtime's diagnostics: `-v` and `-vv` print
what it does, `--stats` prints counts at exit, `--interp` uses the interpreter only, `--allow-unsigned` runs an
unsigned program. The program's output and exit code are its own. Under `sudo`, `-v` is ignored.

## hao aot

```sh
sudo hao aot                 # build the caches of the programs the release ships; valid ones are skipped
hao aot --status             # valid, missing and stale caches, and the start-up job
sudo hao aot --background    # the same build, detached, at background priority
sudo hao aot --clear         # remove the caches; the start-up job builds them again
```

The runtime's ahead-of-time caches make ARM programs start faster. They are in `/private/var/db/hao`, which every user,
root and the system's services read, so building and removing them needs your password. A start-up job (`hao.aot`)
builds them once after the first start-up and again after each runtime update; `hao status` shows how far it is.

## The shared cache during installation

Rebuilding the shared cache is optional, and the default: `hao build-image` (and `create-installer --with-image`)
asks, or takes `--shared-cache rebuilt` or `--shared-cache stock` ahead. With Apple's shared cache nothing below
happens: the internal disk needs 60 GB instead of 110 GB, and the install is quicker; apps start slower.

`hao install` builds this Mac's shared cache before the first start-up (the step **Building system libraries**). It
needs 55 GB free on the internal disk while it works and 40 GB afterwards; its working files are removed in between.
The step can take hours.

If the install stops while the cache is being built, `--resume` continues it, and a cache already built is checked
again before it is used. Once the cache is being installed, a stopped install starts again from an empty disk. A cache
that does not match stops the install; hao never falls back to another cache without saying so.

## hao cache build

For an installed Intel Mac, build and verify the shared cache pinned by its release:

```sh
sudo hao cache build --release /path/to/release.json --dry-run
sudo hao cache build --release /path/to/release.json
```

The release supplies the offline builder and compressed Swift catalog (about 27 MB combined).
The command reads Apple binaries from this Mac, requires the exact release build and 55 GB free,
keeps the Mac awake, and checks the resulting UUID and every cache file's SHA256. Xcode is not needed.
`--work DIR` chooses a root-owned workspace; each attempt gets a separate folder and a `build.log`.
A failed attempt can be restarted with the same command. A successful attempt prints where the
checked cache is and saves `result.json` in its workspace.

This command **builds and checks only**. It does not activate the cache or change the running system.
Do not copy its output over the running cache.

## Output

Every command takes the same detail levels:

| Flag | Shows |
|---|---|
| `--quiet` | progress and the questions only |
| (none) | each step and its check |
| `-v` | one line per file or fix |
| `--show-edits` | every edit, with its origin, bytes and reason, and the hardware detection |
| `--log json` | one JSON event per line and nothing else |

On a terminal hao draws with [Rich](https://github.com/Textualize/rich): the step being worked on stays at the bottom
with the overall progress, and the run ends with a summary. In a pipe or a log, or with `NO_COLOR` set or
`TERM=dumb`, it prints the same steps as plain lines. Everything the tools hao runs print goes to the command's log
(`~/Library/Logs/hao`, `/Library/Logs/hao` as root, or `logs` on the USB installer), which a failure names.

| Variable | |
|---|---|
| `NO_COLOR` | no colour and no redrawn lines |
| `HAO_THEME=dark\|light` | the colours for the terminal's background (otherwise hao asks the terminal) |
| `HAO_ASCII=1` | ASCII spinners and bars |
| `HAO_RECORD=FILE.svg` | save the finished screen as SVG (or HTML for `.html`) |

## Exit codes

| Code | |
|---|---|
| 0 | done |
| 1 | stopped safely (the report says what was left untouched) |
| 2 | the command line is wrong |
| 3 | not enough space, or the wrong drive |
| 4 | a file did not match its sha256 |
| 5 | refused: the wrong Mac or place, or it needs your password |
