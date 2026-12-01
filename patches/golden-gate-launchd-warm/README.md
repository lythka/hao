# golden-gate-launchd-warm

Starts Apple LaunchDaemons that the boot waits on with launchd, at Interactive priority, instead of on demand at
background priority, by editing each job's plist and its entry in launchd's job cache. One recipe owns these launchd
edits; the jobs are the ones `patch.json` declares, each with its spec in `edits/`:

| Job | Keys set | Who waits for it |
|---|---|---|
| `com.apple.kernelmanager_helper` | `RunAtLoad=true`, `POSIXSpawnType=Interactive` | kernelmanagerd, for the load report of each kext OpenCore injects |
| `com.apple.mbsystemadministration` | `KeepAlive={PathState: {/private/var/db/.AppleSetupDone: false}}`, `POSIXSpawnType=Interactive` | loginwindow, before Setup Assistant's first pane |
| `com.apple.familycontrols` (parentalcontrolsd) | `RunAtLoad=true` | mcxalr's app launch check, from the first login on |

Every other key stays Apple's. Formerly `golden-gate-kernelmanager-helper-warm` (r1); the kernelmanager_helper part
follows an earlier Tahoe recipe of the same kind and pairs with
[hao-opencore](../hao-opencore/README.md) r44's `auxKCAtBoot=false`.

## Root cause

### kernelmanager_helper

Measured (laptop test 2026-11-12, image 8f5ddce (26B131), log `machTimestamp` s after the kernel; 27.2's kernelmanagerd 514.40.8):
- For every kext the kernel loads that is in none of the collections it knows, kernelmanagerd asks
  kernelmanager_helper for a load report, on the thread that serves the kernel's requests. Those are the 9 kexts
  OpenCore injects (Lilu, RestrictEvents, BlueToolFixup, CryptexFixup, KDKlessWorkaround, RSRHelper,
  AirportBrcmFixup, AMFIPass); the helper answers "Did not find identifier" for each, every boot.
- In 8f5ddce the helper was already running then, because kernelmanagerd had spawned it 20 s earlier to build an
  Aux KC (which fails on this OS): the 9 answers take 0.04 s (68.89-68.93) and IOKit quiet follows at 69.46.
- With hao-opencore r44 that build is skipped, so the first load report (Lilu) would spawn the helper. Its start
  took 10.1 s in 8f5ddce (launchd spawn 48.20, "Starting userland kernel management helper" 50.24, listening 58.34),
  under hao and at the job's background priority (`POSIXSpawnType Adaptive`; a kernel upcall donates no importance).
  The same was measured on Tahoe (5.3 s queue wait; X86PlatformPlugin, AppleHDA and autofs wait behind it, then
  IOKit quiet, WindowServer and the Language Chooser).

26B131's job plist is byte-identical to Tahoe 25G332's (sha256 2de9e533...): same label, path and keys.

### mbsystemadministration

Measured (laptop test 2026-11-12, image a007b23 (26B131)): loginwindow asks Setup Assistant's root service
`/System/Library/CoreServices/Setup Assistant.app/Contents/Resources/mbsystemadministration` (Mach service
`com.apple.mbsystemadministration`) before it shows Setup. launchd spawns it then, "because ipc" at 66.90; it is
listening at 71.09 and the Language Chooser appears at 71.74. That is 4.4 s of the second boot and 4.7 s of the first
in which the screen waits for one daemon's start. The program is arm64e only, so it runs under hao.

26B131's job (sha256 34d524fb...) and its program: no `RunAtLoad`, no `KeepAlive`,
`POSIXSpawnType Adaptive`, `EnableTransactions false`, `EnablePressuredExit false`, so launchd never stops it.
`-[MBSAServer init]` sets `shouldTerminateWhenIdle` to YES; the program exits ("No more connections,
mbsystemadministration will exit...") only when its last client connection goes away. `-[MBSAServer startServer]`
logs "Starting MBSystemAdministration...", gets an Admin framework authorization and resumes its two listeners; the
account, session and reboot work happens only on a client's request.

Who needs it: Setup Assistant, which runs while `/private/var/db/.AppleSetupDone` is missing (every image is
generalized without it, see `src/installer/ssdimg/generalize.py`; Setup writes it when it creates the account). On a set-up
system nothing asks for it at boot. Started unconditionally (`RunAtLoad`), it would start on every boot and, with no
client ever connecting, stay resident until shutdown. So the job gets launchd's own condition instead:
`KeepAlive` `PathState` `/private/var/db/.AppleSetupDone` = false starts it at load while the file is missing and does
not start it once it exists. Apple uses the same shape for 26B131's cryptexd (`/private/var/run/com.apple.security.cryptexd/init`
false, with Mach services) and configureLocalKDC (`/var/db/.configureLocalKDC` false). After Setup it is started on
demand as before (per-user Setup after the first login still reaches it through its Mach service).

### familycontrols (parentalcontrolsd)

Measured (laptop test 2026-12-01, a v0.0.1 release candidate image (26B131), first login after a push; log times):
- At the first login Screen Time installs its per-user profile "ManagedSettings User Settings" (one payload,
  `com.apple.familycontrols.contentfilter`; 4 installs 02:23:05-37). That turns on the MCX app launch check for the
  user: kext `mcxalr` "Management ENABLED for uid: 501" at 02:23:55, after ManagedClient waited 15 s for it. From then
  on the kernel asks before each exec of that user; the user-space `mcxalr` asks parentalcontrolsd
  (`_FCMIGAppCanLaunch`), and on no answer in time it denies.
- 02:24:07.66 chronod launches the Home widget (`HomeWidget.appex`, a default desktop widget). parentalcontrolsd
  was not running: launchd spawned it on demand at 02:24:12.3 (job `com.apple.familycontrols`, no `RunAtLoad`,
  `ProcessType Adaptive`). At 02:24:13.989 `mcxalr`: "FCIsAppAllowedToLaunchExt -- _FCMIGAppCanLaunch timed out.
  Returning false."; the kernel: "mcxalr{5} ** Denying execute for uid=501 path=.../HomeWidget"; launchd:
  "posix_spawn ... Permission denied". ParentalControls.app (`com.apple.familycontrols.useragent`) then showed
  "You don't have permission to use the application "HomeWidget."" with Always Allow / Allow Once / OK, the first
  thing on the desktop after Setup. The same launch at 02:24:41 succeeded; Screen Time restricts no app.
- On a later boot of the same image (no profile install) launchd spawned parentalcontrolsd "because ipc" at login
  (2.3 min after the kernel) and it stayed up (12 min later: 0.38 s of CPU in all). It does not exit when idle
  (`EnablePressuredExit false`).

So the job gets `RunAtLoad`: started with launchd it is running minutes before the first login turns the check on,
and answers the first one. It keeps Apple's `ProcessType Adaptive` (background priority until a client's request
raises it), so its start does not compete with the boot. A Setup-only condition (`PathState` on
`.AppleSetupDone`, as mbsystemadministration) does not cover it: the first login can come after Setup has written
the file (that image: `.AppleSetupDone` 02:17, boot 02:20, login 02:21). 26B131's job: sha256 6248c847...

## How it works

The recipe edits each job plist and launchd's job cache `System/Library/xpc/launchd.plist` (binary; each job's entry is
keyed by its plist path and carries the same keys). The edits are declared as `plist.set` in
[edits/kernelmanager-helper-job.json](edits/kernelmanager-helper-job.json),
[edits/mbsystemadministration-job.json](edits/mbsystemadministration-job.json),
[edits/familycontrols-job.json](edits/familycontrols-job.json) and
[edits/launchd-job-cache.json](edits/launchd-job-cache.json), and `patch.json` declares the four files root:wheel
0644 `restricted`, as [golden-gate-userspace](../golden-gate-userspace/README.md) installs its disabled hybridsearchd
job. `pipeline/materialize.py` makes them on the build Mac, and the image build installs them from the overlays at the
recipe's turn in set order, checked by sha256, with the declared mode, owner and flags. It must come after
golden-gate-userspace, which also edits the job cache (the ledger chain apple -> golden-gate-userspace -> this
recipe); the installer refuses an edit whose input file differs from the one the materialiser started from.
`tests/test_edits.py` checks the keys each spec sets and the engine's output. No input row. To add a job: add its plist
to `patch.json` `files` with a spec, and its edits to the cache spec.

- kernelmanager_helper keeps `EnablePressuredExit`: launchd may stop it under memory pressure when it holds no
  transaction, and relaunches it on the next message, as today.
- mbsystemadministration under `KeepAlive`: if it exits while Setup is not done (its last client went away), launchd
  starts it again (after its 10 s throttle) instead of on the next request; with no client it then stays up, so this
  does not loop. Once `.AppleSetupDone` exists an exit is final until the next request.
- parentalcontrolsd under `RunAtLoad`: on a set-up system it was started at each login anyway and stays up, so
  the cost is its start moving from login to boot, at background priority.
- Cost: the first two starts move to launchd start, into the busiest part of the boot, on 4 logical CPUs. On Tahoe
  kernelmanagerd's Aux activation came 0.8 s later with the helper started this way. mbsystemadministration's start (4.2 s under
  hao at 66.90) then overlaps the rest of the boot instead of the idle screen before Setup; on a set-up system it
  costs nothing.

## Verify

- `python3.14 -I -B -m unittest discover -s patches/golden-gate-launchd-warm/tests`; with `LAUNCHD_WARM_SYSTEM`
  set to a read-only 26B131 System volume, the real-input test checks the recorded outputs (kernelmanager_helper job
  9c54029c..., mbsystemadministration job 1e78a418..., familycontrols job 95bfa0b7..., cache after
  golden-gate-userspace 3431d2b0...).
- `hao verify` on the image checks the four installed files against the manifest.
- On the laptop: `plutil -p` of each job plist shows its keys. In the boot log launchd spawns kernelmanager_helper
  near kernelmanagerd's start (not "because ipc" at the first load report); the helper is listening before
  kernelmanagerd's "Received kext load notification: as.vit9696.Lilu", and the 9 "Did not find identifier" answers
  follow their notifications within milliseconds.
- Before Setup (first boot, generalized image): launchd spawns mbsystemadministration at its bootstrap, not "because
  ipc", "Starting MBSA listener" precedes loginwindow's first connection, and the Language Chooser follows
  loginwindow's request without the 4 s gap; `launchctl print system/com.apple.mbsystemadministration` lists the
  path-state condition.
- After Setup (`/private/var/db/.AppleSetupDone` present): no mbsystemadministration process after boot
  (`pgrep -fl mbsystemadministration` empty) until something asks for it.

- First login after a push (fresh account): launchd spawns parentalcontrolsd at its bootstrap (not "because ipc"),
  before the login; no "_FCMIGAppCanLaunch timed out" and no "mcxalr ... Denying execute" line; no
  "You don't have permission to use the application" dialog on the desktop.

## Validation

Laptop 2026-11-22, a MacBookPro9,2: the dev-beta image c3c0a5b (26B131, built from 7459d3e6 with r6; profile dev-beta-v0.0.1: the beta set plus dev-access) was pushed, booted to Setup and used (Maps, System Settings, Weather, Control Center). Its QEMU first boot passed in 490 s with the shared cache rebuilt in place and checked against the release (UUID 31DA2287, 36 files). Known issues, not this recipe's: first boot is slow (load above 400 for several minutes) and Setup's Transfer pane leaves its selection ring on "From a Mac".

## Revisions
- r9 2026-12-01 Adds com.apple.familycontrols (parentalcontrolsd) `RunAtLoad`: at the first login mcxalr's app launch check timed out on its on-demand start and denied the Home widget.
- r8 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r7 2026-11-22 Validated r6 on hardware (Validation). Nothing it installs changes.
- r6 2026-11-17 Status product (was experiment): it ships in the release profiles. Declaration only; `validated` stays false until a boot proves the re-cut. Nothing it installs changes.
- r5 2026-11-17 Declares its scope (`requires`, docs/requires.md): launchd job edits used on both builds. Nothing it installs changes.
- r4 2026-11-16 Declares its pack (base): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r3 2026-11-13 Documentation only: measurements are cited as laptop tests on an image. Nothing installed changes.
- r2 2026-11-12 Renamed from golden-gate-kernelmanager-helper-warm and made a job list; adds com.apple.mbsystemadministration (KeepAlive PathState while .AppleSetupDone is missing, Interactive), which loginwindow waits for before Setup (4.4-4.7 s in a007b23).
- r1 2026-11-12 New: kernelmanager_helper RunAtLoad, Interactive (job plist and launchd job cache), so the helper is ready for the OpenCore kexts' load reports once hao-opencore r44 skips the boot-time Aux KC build that used to start it.
