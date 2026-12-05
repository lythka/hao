# hao

## For users

1. On any Mac, run the one command from the [install guide](../../docs/install.md):
   `curl -fsSL https://github.com/lythka/hao-patcher/releases/latest/download/hao | sh`.
   It asks which Mac the installer is for and which disk is the USB drive, asks you to type the drive's name and your
   password, then downloads and checks everything and writes the USB installer.
2. Plug the USB installer into the Intel Mac, hold Option while it starts, and choose **EFI Boot**.
3. If something fails, run the same line ending in `sh -s -- report` and attach the file it writes to a GitHub issue. It holds no serial
   number, user names or Wi-Fi names.

| You need | |
|---|---|
| An Intel Mac | proven: MacBookPro9,2 (MacBook Pro 13-inch, Mid 2012) |
| A USB drive | at least 64 GB; everything on it is erased |
| An internet connection | for Apple's and the project's files, each checked by size and sha256 |
| A Mac to make the USB installer on | any Mac with macOS 13 or newer; the command brings its own Python and tools |

On the Intel Mac, the USB installer's Recovery opens the **hao installer** window, which runs `/Volumes/HAO/install`;
if something fails, the window's R choice writes the report onto the USB installer (`HAO/reports`).

## For developers

The user commands of the hao builder (workflow plan, step 9a on): `hao patch` (live updates and revert), `hao explain`,
`hao inspect`, `hao report`, and the builder and installer commands below (`detect`, `fetch`, `verify`,
`build-image`, `build-disk`, `create-installer`, `install`).

In a release (no `.git`: the downloaded kit, the USB installer, the installed Mac) the developer options are left
out of `--help` (`argparse.SUPPRESS`, `frontdoor.checkout`), and so are `hao doctor`'s mirror rows, `hao status`'s
Update row and pack names, and create-installer's profile-file choice; the options still work.

Every command has the five detail levels of the console mockups (`src/console_ui.py`): `--quiet` (progress and the one
question), default (one line per step with its check), `--show` (one line per file or repair), `--show-edits` (origin
and reason of each change), `--log json` (every event as a JSON line). A failed check stops the command with what
happened, why it matters, what was left untouched and what to do next (exit 1).

On a terminal the output has the mockups' colours: green check marks and `sha256 ✓`, cyan progress, bold step
headers, pack names and the banner, dim notes and paths, yellow warnings, notes and "will be erased", red `✗` and
`STOPPED`, and origin tags (Apple grey, Tahoe orange, OCLP purple, hao teal). The colours are 256-colour values that
read on the Recovery's white Terminal as well as a dark one; a terminal without 256 colours gets the 8 basic ones.
There is no colour when the output is not a terminal (a pipe, a file, the USB installer's log), when `NO_COLOR` is set to
anything, when `TERM=dumb`, or with `--log json`, and the events kept for a record never hold colour codes.

`create-installer` has three steps, not the mockups' four (Download, Unpack, Prepare packs, Write the USB installer):
nothing is unpacked on the user's Mac yet. The kit comes from `--kit` or from this checkout's store, so the
mockups' Unpack step (decoding the installers, extracting the Tahoe donors) is not there. It comes back when the
kit is made from the downloads on the user's Mac (plan steps 12/13).

### The builder and installer commands

```sh
hao detect [--out mac.json]                     # on the target: model, board id, GPU/Wi-Fi/audio, patch sets, packs
hao fetch RELEASE.json [--cache DIR] [--verify] [--host-check] [--assets-from DIR|URL]
hao verify [ROOT] [--manifests OVERLAY_DIR|MANIFEST]...
hao build-image REPO (--model MacBookPro9,2 | --profile NAME) [--overlay-system ROOT] [--dry-run]   # NAME: an image profile, e.g. generic
sudo hao build-image [--target mbp92|generic] [--to DIR] [--inputs-from DIR|URL]   # asks what is not given: the image bundle
sudo hao build-image BUNDLE --here --bundle --model MacBookPro9,2   # the same, every answer given (developers)
sudo hao create-installer --bundle BUNDLE                          # the drive carries that bundle instead of the kit
sudo hao build-disk /dev/diskN --model MacBookPro9,2 [--dry-run]     # output (b): an external SSD
sudo hao create-installer [/dev/diskN] [--model M | --profile F] [--dry-run]  # output (a): the USB installer
hao install /dev/diskN [--dry-run] [--resume WORK]   # on the target, from the USB installer's Recovery
hao report [--output FILE]                      # one text file for a GitHub issue
```

- **detect** (`src/detect.py`, read-only) reads `sysctl`, `ioreg` (board id, PCI devices). Patch sets come from the
  model's recorded OCLP profile (`src/host-tools/oclp-hardware/profiles`), else from `data/detect-rules.json` (PCI ids of the
  proven laptop's devices only; an unknown GPU, Wi-Fi or audio device is named in a note). Packs follow from
  `packs/*.json` (`pipeline/patches.py select_packs`); `any_intel` packs only on an Intel Mac. The profile file is what
  `--profile` takes; `--model` builds the same profile from the recorded one without the Mac. `--profile NAME` (no
  `/`, no `.json`) names an image profile instead (`pipeline/profiles/NAME.json`, e.g. `generic`: software graphics,
  docs/building.md "Choosing a profile").
- **fetch** runs `tools/acquire` on a release.json: its downloads (Apple's and third-party files) and its assets (our
  own files and archives) go into the content-addressed cache (default `~/Library/Caches/hao`), each checked by size
  and sha256. `--verify` checks only, `--assets-from DIR|URL` takes the assets from a staged folder or mirror first,
  `--host-check` runs `tools/acquire/host-check` first.
- **verify** (`src/verify.py`, read-only) checks every file of the pack manifests (sha256, mode, owner, flags) under
  ROOT (default `/`); manifests come from overlay folders or `ROOT/private/var/db/hao/manifests`.
- **build-image** resolves the Mac, the release assembly of its target (`TARGET-GOLDEN`, or `--assembly`) and the
  recipes per pack, then runs `pipeline/golden-run` (builder VM; every build installs from the overlays, `--overlay-system` is checked to be the assembly's build). It builds
  every pack the target detects; a profile with other packs is refused (golden-run has no pack choice yet). It stops
  while a fix proven by a live swap on the laptop is in no recipe (`pipeline/swaps.py`, below the list);
  `--allow-unresolved-swaps` builds anyway.
- **build-image** without REPO asks which patch set (MacBookPro9,2 or generic) and where the bundle goes (this Mac's
  the hao-images folder in the home folder, a mounted external drive, or the installer's own drive), then builds as below; `--target`, `--to`
  answer ahead (create-installer --with-image passes its drive as `--to`). `--inputs-from` is a folder of assets or a
  server offering one with its `assets.json` (`hao assets index`), fetched into `TO/hao-inputs`, every file checked:
  the installer booted over NetBoot builds from the build Mac's server onto a drive attached to the target. NetBoot
  delivery is offered for MacBookPro9,2 only.
- **build-image --here --bundle** is the build Mac's half of an install: the same assembly (`golden-assemble.sh`,
  golden-image.py's image target) as root on an everyday macOS, which leaves to the target what it cannot do there
  (`--finish firmlinks,snapshot`: fl needs AMFI relaxed, and the boot snapshot must hold the firmlinks). Then
  `ssdimg bundle --image --finish` makes the bundle (BUNDLE, a new folder whose name the NetBoot server can offer)
  with the one finish manifest `FINISH.json` (`src/waydown.py`, its `system` key from build.json's `finish`; sha256 in
  its IMAGE) and removes the image file. The
  target writes it with `ssdinstall` and runs the finish. Which other steps an everyday macOS refuses is the Phase 0
  spike's question: `pipeline/buildmac-split.json` lists every step, its needs and what is measured.
- **build-disk** and **install** (`src/builder.py`) resolve the same plan and check the disk with `src/disks.py`
  (ssdinstall's checks: whole, physical disk, not the running system's or the inputs', big enough; `external` for
  build-disk, `internal` for install), then ask for the typed confirmation (`--confirm` gives it ahead). Then they
  build from the relocatable kit (`pipeline/kit.py`, workflow plan step 16): build-disk stages it
  (`golden-run --stage-kit`, or takes `--kit`), install takes the USB installer's (`--kit`, required); both run
  `pipeline/stages/golden-assemble.sh` onto the disk, where golden-image.py's DiskTarget checks it again under the
  same policy, and build-disk keeps the sealed cryptex images for the next build (`golden-run --collect-kit`).
  Before staging anything they need what the builder VM gives the assembly: root, SIP's filesystem protection off
  (`CSR_ALLOW_UNRESTRICTED_FS`) and AMFI relaxed (`amfi_get_out_of_my_way=1`, or the NetBoot Recovery's
  `amfi=0x80`), because the build makes firmlinks with an ad hoc entitled tool. The installer's Recovery starts that
  way; on a Mac's everyday macOS they stop before writing and say so. Our dev host never runs them against its own
  disks: they run in the builder VM or on the laptop.
  When an install stops, the console names its step; at `boot-and-esp` or `hardware` it also gives the command to
  continue there: `--resume WORK` (the failed install's folder) keeps the disk and the steps it completed, and is
  confirmed with RESUME.
- **create-installer** (`src/installer.py`) is the user's one command. It asks, one question at a time with
  numbered choices: which Mac (the release's proven models, the first by default; this Mac through `hao detect`,
  offered on an Intel Mac; or a profile file), which disk is the USB drive (`diskutil list external physical`, each
  checked by `src/disks.py`: internal disks, the running system's and disk images are never listed; a drive under
  60 * 10^9 bytes, what one sold as 64 GB holds at least, or one holding hao's folder or its cache is listed with
  the reason and cannot be chosen), and the disk's name typed. The disk argument, `--model`/`--profile` and
  `--confirm diskN` answer ahead; `--dry-run` asks and shows the plan. Then: Download (everything `release.json`
  beside `hao`, or `--release FILE`, pins, through `tools/acquire` into `--cache`), Prepare packs (the profile's
  packs and recipes, and the kit: `--kit DIR`, else staged now with `golden-run --stage-kit` from the checkout's
  store), Write the USB installer (`src/stick.py`). The USB installer: the EFI partition diskutil makes, with the target's
  OpenCore as OCLP installs it (the target's ESP row, else the kit's own ESP; its Bootstrap also as
  `EFI/BOOT/BOOTX64.EFI`), its config changed by `opencore_config`, the change the NetBoot Recovery gets too
  (`write_netrec`, which `create-installer --netboot` calls),
  with the Recovery selected automatically and no log file; `HAOBOOT`
  (FAT32) with `com.apple.recovery.boot/BaseSystem.dmg` (the donor build's Tahoe BaseSystem, row `unpack`, or
  `--basesystem FILE`, with installer-boot's startup files and the recovery set's file-only recipes installed by
  `src/installer/installer-boot/prepare --recipes`; the recipes that need the root-patched System or a rebuilt
  Recovery kernel collection are left out); `HAO` (Mac OS Extended) with
  `hao/` (the tracked files), `kit/` (identical files of 64 MB or more hard-linked: the userspace payload is in two
  hooks), `install` and `report` (run hao with the kit's CPython), `release.json`, `stick.json` (what was written,
  with sha256s) and `reports/`. `--image FILE [--image-size BYTES]` (development) writes a sparse raw USB installer image
  instead, with no disk question or confirmation (startup preparation still needs administrator access); `src/vm/qemu-vm start --usb-disk FILE` boots it as a USB
  drive. Not built yet: the kit made from the downloads on the user's Mac (plan steps 12/13). Its console events
  are kept as a log (below). `sudo python3 tools/hao/src/stick.py rewrite-boot diskN [--opencore-log]` writes only
  the EFI partition and `HAOBOOT` of a USB installer again (OpenCore from the kit on its `HAO`); `HAO` is not
  touched, and OpenCore's old logs move to `HAO/reports/`.
- **report** (`src/report.py`) writes one text file (default `hao-report-DATE.txt` in the current folder; under
  sudo it belongs to the user who ran sudo): hao's release and commit, `sw_vers`, model, CPU, memory, SIP and boot
  arguments, the `hao detect` profile, the last command log, the install record
  (`/private/var/db/hao/install-record.json`) and the live patch records. Removed first: the serial number and
  hardware UUID, computer and host names, login and full names (home folders become `USER`), Wi-Fi names, e-mail,
  IP and hardware addresses, and volume names in `/Volumes` paths but the USB installer's `HAO` and `HAOBOOT`. create-installer, build-disk and install keep their console events, and any crash, as
  `COMMAND-DATE.json` in `/Library/Logs/hao` (as root) or `~/Library/Logs/hao` (`HAO_LOGS` overrides; the newest 30
  are kept); a stop of theirs points to `./hao report`.

### The way down and the SSD that builds on itself

`src/waydown.py` is the one way down every install ends with: a bundle (`ssdimg bundle`, one format) onto the disk the
user picks and confirms on the target (pull), written and verified chunk by chunk by `ssdinstall` + `ssdpush-agent`,
then the one finish, driven by the bundle's `FINISH.json` (schema in the module: start-up disk, install record,
restart; hashed in `IMAGE`). The direct `hao install` runs the same finish after its assembly. For the installer's
screens it is also a program run with the kit's CPython: `waydown.py sources [DIR...]`, `disks BUNDLE`,
`install BUNDLE /dev/diskN --confirm ERASE [--restart]` and `finish BUNDLE /dev/diskN`, printing JSON events
(`write.step`, `write.progress` with `bytes`, `total`, `rate` and, while checking, `chunks`, then `write.done`,
`startup-disk`, `install-record`, `done` or `stopped`).

`create-installer --with-image` writes the same drive as the USB installer (EFI, `HAOBOOT`, `HAO` filling the rest),
refuses one smaller than `space.build_drive()` (the installer's content, the image the size of the assembly, never less
than `install_disk()`'s minimum, the build's measured copies, the measured bundle, a margin: 200 GB for 26B131), and
puts `ssdinstall` and the x86_64 agent, checked against `src/outputs.lock`, in `HAO/ssdtools`. Its `install` launcher
passes the internal `--build-on-drive` (hidden; `hao build-image` takes it over): `builder.build_bundle` assembles into golden-image.py's `ImageTarget`
(`HAO/hao-install-DATE/local/target.img`, the shared cache rebuilt inside it), runs `ssdimg bundle --image` (no
repository, no git; under the kit's Python 3.12 the chunks are stored zstd frames of raw blocks) and `bundle-check`,
removes the image file, then calls the way down. `--from-bundle FOLDER` runs the way down alone.

### hao cache install, revert, status (developers: a checkout, or a cache-loop bundle)

A rebuilt shared-cache family onto a dev image's internal disk without an image build (`src/cacheloop.py`). On the
host, `make swiftmeta pack` (src/cache/shared-cache) makes the bundle; on the laptop, as root from its NetBoot
Recovery, `BUNDLE/cache-loop install` (or `hao cache install --family BUNDLE` in a checkout) checks the image (the dev
pack, the folded cache's record, the provider bytes it retired, the source cache, space), keeps the image's os.dmg
once (a Preboot clone) and its manifests, builds the new sealed OS cryptex with golden-gate-shared-cache's
`fold_cryptex`, fills its holes (golden-image's `allocate_cryptex_images`) and rewrites the cache entries of the
manifests `hao verify` reads. Its record, `Data/private/var/db/hao/cache-loop/current.json`, goes into the swap ledger
(`pipeline/swaps.py record-cache`). It warns when the family drops an install name of the image's family (the runtime
payload must then be rebuilt) and when hao-runtime's install.json names another cache (hao-install.py refuses until
`revert`). `revert` puts the image's os.dmg and manifests back. A release has neither the command nor the bundle.

The live loop does the same without the Recovery, the way a macOS update does: `cacheloop.py stage --live --bundle
BUNDLE` builds the new sealed OS cryptex beside the live one (APFS clones of `cryptex1/current`, folded) while the Mac
is in use; `apply --live --restart` swaps it in with two atomic renames and the manifests (the running system keeps
the image it booted with) and restarts; a one-shot launch daemon then runs `confirm --live`, which keeps the family
when the booted cache is the applied one and otherwise puts the previous images and manifests back and restarts. A boot
that never reaches macOS still needs the Recovery's `revert`.

### hao patch

Applies pack overlays (one pack's final files + `manifest.json` with each file's sha256, mode, owner and flags) to
a folder root, or to the running Mac (`--live`):

- writes only files whose full sha256 differs from the overlay's, and checks each before (unchanged since
  planning) and after (the written file has the manifest's sha256)
- sets each file's mode, owner and flags as the manifest says, also on a file whose content is already right
  (`attrs`); owners are `user:group` by name (looked up in ROOT's own `private/etc/passwd` and `group`, then
  this system's) or by number (`248:248`, as `tar --numeric-owner` keeps them); flags are chflags names
  (`restricted`, `schg`, `uchg`, `sunlnk`, `hidden`, `nodump`). Folders it creates get the manifest's `dirs`
  mode and owner (a cache folder owned by a system account), else root:wheel 0755; every missing `dirs` folder
  is created, empty ones too (a tar's folder entries, as `tar -x` makes them), and gets its `mtime` once the
  files inside it are written
- owners and system flags need root: without root they are left as they are and the record says which
  (`not_set`), so a run as a normal user is never a proof of attributes
- backs up every replaced file and records every new one (before writing it), so `--revert` restores replaced
  files and their attributes and removes files and (empty) folders the patch added, and a failure part way puts
  back everything already written (record state `rolled-back`)
- takes a lock of its own (`STATE/lock`)
- live, it writes nothing of `installer`-phase packs, nor any file only the installer can make take effect:
  kernel collection members (`System/Library/Extensions`, `Library/Extensions`, the KCs, the kernel), images of
  the dyld shared cache (from the `.map` beside the running system's cache), the cryptex, Preboot, the booter
  and the EFI partition. They are listed as needing Recovery; `--installer` applies them (installer or on-disk
  Recovery). A cache image is written live when dyld loads on-disk roots: the installed dyld carries
  golden-gate-dyld-internal's edit, or (older images) the system reports `CSR_ALLOW_APPLE_INTERNAL` (0x10,
  `ic_csr_internal=1`). dyld then loads the file at its path instead of the cache's copy (an on-disk root, as
  OCLP's Metal wrapper is), so it takes effect like any other file
- the target-side steps of `deferred.json` (beside the overlays, or `--deferred`) are reported in their order
  after the writes: `needs-recovery`, or `not-run` (live-capable, but hao has no live runner for any yet);
  `stale` marks one made from the installed files (native-identities) when the patch wrote files
- the same detail levels as the edit engine: `--quiet`, default, `--show`, `--log json`

```sh
python3.14 -I tools/hao/hao patch OVERLAY... --root ROOT --dry-run
python3.14 -I tools/hao/hao patch OVERLAY... --root ROOT
python3.14 -I tools/hao/hao patch --list --root ROOT
python3.14 -I tools/hao/hao patch --revert --root ROOT [--id hao-YYYYMMDD-HHMMSS]
```

State (records and backups) defaults to `ROOT/private/var/db/hao`.

#### The running Mac (`--live`)

For an Intel Mac booted through OpenCore with SIP's filesystem protection and authenticated root off (csr
`0x2` and `0x800`). Every system command goes through `src/macos.py`'s `Host`; the tests answer them from
laptop-shaped `diskutil` fixtures and check the exact sequence.

```sh
sudo hao patch --probe [--log json]                      # read-only: volumes, snapshots, SIP, which steps work
sudo hao patch OVERLAY... --live --dry-run               # read-only plan against the running system
sudo hao patch OVERLAY... --live --i-have-a-backup       # write, snapshot; takes effect at the next boot
sudo hao patch --revert --live --i-have-a-backup         # boot the snapshot that ran before
sudo hao patch --list --live
```

1. The System and Data volumes come from `diskutil info -plist /` (booted snapshot, container, volume group),
   `diskutil apfs list -plist` (roles) and `listSnapshots` (the System volume is the one of the group that holds
   the booted snapshot), never from the device name.
2. It refuses unless it runs as root on x86_64, SIP allows both, nothing else (softwareupdate, OCLP,
   another patcher) has the System volume mounted, and no live patch or revert happened since this boot.
3. It plans against the running system, mounts the System volume read-write (`mount -o nobrowse -t apfs`) at
   `/private/var/run/hao-live-system`, checks the plan again against it, and takes a named snapshot
   (`apfs_systemsnapshot -s hao-pre-ID`).
4. System paths are written to the mounted volume (they arrive with the reboot); paths under a firmlink
   (`/usr/share/firmlinks`: `private/`, `Library/`, ...) to the Data volume, at once.
5. `bless --mount MNT --create-snapshot` (as the image build makes its snapshot; `--bless oclp` gives OCLP's
   Intel form with `--folder .../CoreServices --bootefi`); the new snapshot's name is recorded, with the one
   booted before. Running processes and launchd jobs that use a written file are listed (best effort, `lsof`).

Revert restores the files on the volume and tags the snapshot booted before the patch as the next boot's root
(`apfs_systemsnapshot -r NAME`), else the `hao-pre` snapshot, else blesses a new snapshot of the restored volume.
`bless --last-sealed-snapshot` is no option: an image hao built has no sealed snapshot. Nothing to write means no
mount, no snapshot and no record. State is `/private/var/db/hao`.

Not proven yet: the live backend refuses to write without `--i-have-a-backup` until the step 9a laptop run
(`laptop/run-9a.sh`, steps in its header) proves it, including whether the snapshots survive a boot.

Not done yet:

- **Deferred steps.** Overlays come from `pipeline/materialize.py`. What only the target can make (kernel
  collections, the cryptex, HaoExec's stamp, native-identities after the overlays) is listed in order in
  `deferred.json`; hao reports those steps and runs none yet.
- **Signing on end users' Macs.** Replaced files load on the dev image because it boots with
  `amfi_get_out_of_my_way=1`. That is open for the owner.

## Verify

```sh
python3.14 -I -B -m unittest discover -s tools/hao/tests
```

The validated cache-install recipe bundles `src/cachebuild.py`, `src/console.py` and
`src/safety.py`. Keep those support files unchanged with that recipe. The CLI uses
`cachebuild_ui.py` and `console_ui.py`; installation progress observes the recipe’s
existing output from outside its payload.
