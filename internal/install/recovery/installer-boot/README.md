# Installer startup

These assets start the installer's session in the Recovery, with no window: the user sees the Recovery and
Install macOS Golden Gate (patches/rec-reinstall) only. They do not install macOS or change the target disk.

`build` produces a deterministic tar containing an x64 EFI loading-message driver, the session script, an icon, a
launch agent and third-party notices (`NOTICE.md`, shipped in the tar). Build with EDK II `edk2-stable202508` headers
(the `third_party/edk2` submodule, or `--edk2 DIR`) and LLVM clang/lld-link:

```sh
python3.14 -I third_party/fetch edk2
python3.14 -I src/installer/installer-boot/installer-boot \
  --clang /path/to/clang --lld-link /path/to/lld-link --output /path/to/installer-boot.tar
# or: python3.14 -I release/build/build installer-boot --with clang=/path/to/clang --with lld-link=/path/to/lld-link
```

The EFI driver uses OpenCore **1.0.5**, protocol revision 6. Its no-key callback
prints after OpenCore sets up its console, without adding a boot entry or claiming
a key. Escape/0 retains OpenCore's built-in picker. Recheck the ABI and startup
ordering before changing the OpenCore pin.

`prepare SOURCE ASSETS OUTPUT` requires root. It modifies only a writable copy
of the supplied Recovery image, preserves the source, mounts the named system
volume explicitly, writes root-owned startup files, and emits a compressed DMG.
Agent validation of image changes runs in the builder VM, never on the host.
The ordinary create-installer path requests administrator access for this step.

The Aqua launch agent runs the session once, as the Recovery's root user, with no window and no Terminal. The
session waits up to 60 s for the installer drive (its hao and kit are what Install macOS Golden Gate runs); with no
drive it fetches hao from the NetBoot server this Recovery started from, checked against the release's SHA256SUMS
before anything in it runs. Every message goes to `/private/var/log/hao-installer-session.log`, which `hao report`
includes (the installer's failure page saves that report). It never restarts itself through launchd KeepAlive.

Tests use fixtures; boot and physical Mac acceptance are separate evidence:

```sh
python3.14 -I -B -m unittest discover -s src/installer/installer-boot/tests
python3.14 -I -B -m unittest discover -s tools/hao/tests
```
