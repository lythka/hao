# rec-dev-ssh: root SSH in the installer's Recovery (dev USB installers only)

**Dev only.** Pack `dev` (opt-in, layer dev), status `dev`, set `pipeline/sets/dev-recovery.txt` only. It is never in
`recovery.txt`, the set that ships: `patches.py check` refuses a dev recipe there, and `installer_problems` refuses a
dev-layer recipe in a release's installer set. It exists so a developer can drive a test machine's Recovery (install,
logs, live tests) over the network instead of reading its screen.

## What it installs

Into the Recovery's BaseSystem (`stages/rec-files.py`, root:wheel):

- `usr/local/hao-dev-ssh/ssh_host_ed25519_key` (0600): row `test_host_key`, the same test host key dev images use
  (`dev-access`).
- `usr/local/hao-dev-ssh/authorized_keys` (0600): row `test_authorized_key`, the developer's public key.
- `usr/local/hao-dev-ssh/sshd_config`: root by key only, no passwords, `UsePAM no`, `StrictModes no`, pid file in `/tmp`.
- `System/Library/LaunchDaemons/local.hao.dev-ssh.plist`: launchd runs `sshd -D` at boot, on port 22.

## Why the host key comes with the stick

Measured in the Tahoe 25G342 Recovery (2026-12-03, a Surface Book): `/usr/sbin/sshd` is there, `ssh-keygen` is not,
the system volume is read only and `/private/var` and `/Library` are RAM. So the Recovery cannot make a host key at
boot. It is made on the build Mac: both rows are class `dev-local` (`pipeline/release-classes.json`), never published.
A dev candidate cut lists them and the Mac that writes the dev USB installer uses its own store copy.

The same config, started by hand in that Recovery, let the developer's Mac log in as root by key. This recipe has not run
from a USB installer yet.

## Network

The Recovery brings up an Ethernet interface with DHCP by itself. The machine needs a USB Ethernet adapter that macOS
has a driver for (on the Surface Book: in the machine's own USB port).

## Verify

`python3.14 -I -B -m unittest discover -s patches/rec-dev-ssh/tests`; from the developer's Mac, `ssh root@ADDRESS` into the
Recovery logs in by key.

## Validation

Not run from a USB installer yet (above).
