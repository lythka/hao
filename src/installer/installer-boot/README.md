# Installer startup

These assets start the existing Rich CLI in Recovery's Terminal. They do not
install macOS, change the target disk, or replace the CLI with another UI.

`build` produces a deterministic tar containing an x64 EFI loading-message driver,
an ad-hoc-signed x64 foreground helper, a Terminal profile, two session scripts,
an icon, a launch agent and third-party notices (`NOTICE.md`, shipped in the tar). Build with EDK II
`edk2-stable202508` headers (the `third_party/edk2` submodule, or `--edk2 DIR`), LLVM clang/lld-link, and Xcode's
clang/codesign:

```sh
python3.14 -I third_party/fetch edk2
python3.14 -I src/installer/installer-boot/installer-boot \
  --clang /path/to/clang --lld-link /path/to/lld-link --output /path/to/installer-boot.tar
# or: python3.14 -I src/build installer-boot --with clang=/path/to/clang --with lld-link=/path/to/lld-link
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

The Aqua launch agent imports a profile into Recovery's writable preferences and
executes Terminal. The command runs directly as the session's shell, so no prompt
or command is echoed. A bounded helper brings Terminal above Recovery's utilities
window. The session waits visibly for the drive, prevents duplicate installations,
and leaves failures readable. It never restarts itself through launchd KeepAlive.

Tests use fixtures; boot and physical Mac acceptance are separate evidence:

```sh
python3.14 -I -B -m unittest discover -s src/installer/installer-boot/tests
python3.14 -I -B -m unittest discover -s tools/hao/tests
```
