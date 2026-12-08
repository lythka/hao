# golden-gate-fat-kext-mount

DiskArbitration mounts FAT (msdos) and exFAT volumes with the kernel drivers (`msdosfs.kext`, `exfat.kext`)
instead of through FSKit and LiveFS. A FAT mount through FSKit never finishes on this image: fskitd blocks in
`mount()` in the lifs kext, diskarbitrationd waits on fskitd and never goes idle, and everything that waits for
DiskArbitration idle waits with it. Examples are Setup Assistant (mbsystemadministration's RAM disk attach),
`diskutil mount` of the EFI partition, and a FAT USB stick.

## What it changes (Data volume)
| Path | Change |
|---|---|
| `Library/Preferences/FeatureFlags/Domain/FSKit.plist` | `msdosUseFSKitModule` `Enabled` false |
| `Library/Preferences/FeatureFlags/Domain/DiskArbitration.plist` | `FSKitModulesProbe` `Enabled` false |
| `Library/Preferences/SystemConfiguration/com.apple.DiskArbitration.diskarbitrationd.plist` | `DAMountMethod` = `kext` |

The build's Data volume has none of these files before this recipe, so each file is fixed: the bytes that `plutil`
writes, root:wheel 0644. They are declared in `patch.json`, and the overlays install them. The recipe has no
script. They are seeds: the owner of the Mac can edit or remove them.

## Why
- lifs.kext in the BootKC is Tahoe's (737.160.1.701.1, from the donor). fskitd, fskit_helper, LiveFS and the FSKit
  msdos and exfat modules are Golden Gate's (974.40.12). Golden Gate's lifs.kext has no x86_64 binary.
- 26B131 diskarbitrationd, when it loads `/System/Library/Filesystems`, skips `msdos.fs` when the feature flag
  `FSKit/msdosUseFSKitModule` or `DiskArbitration/FSKitModulesProbe` is enabled. It skips `exfat.fs` when
  `DiskArbitration/FSKitModulesProbe` is enabled. Both flags are `FeatureComplete` (on) in
  `/System/Library/FeatureFlags/Domain`, so FAT and exFAT go to the FSKit modules. These are `os_feature_enabled`
  flags, not DiskArbitration preferences. `init_featureflags` reads them, with the overrides in
  `/Library/Preferences/FeatureFlags`, once at boot. An override takes effect at the next boot.
- With the flags off, `msdos.fs` and `exfat.fs` probe the volume. Both list `FSImplementation` `[UserFS, kext]`.
  diskarbitrationd mounts with UserFS (LiveFS over lifs, the same hang) unless the preference `DAMountMethod` names
  another implementation that the bundle lists. `kext` selects the kernel driver.
- `ntfs.fs` lists only UserFS, so this recipe does not change NTFS.

## Verify
`python3.14 -I -B -m unittest discover -s patches/golden-gate-fat-kext-mount/tests` checks the declared files.

On the image: `log show --last boot --predicate 'process == "diskarbitrationd"' | grep Skipping` prints nothing.
`diskutil mount` of a FAT or exFAT volume returns at once, `mount` shows `msdos` or `exfat`, and
`kmutil showloaded | grep -E 'msdos|exfat'` lists the kext. fskitd stays in state `S`.

## Validation

No hardware boot is recorded for this recipe; the release notes list FAT drives as checked in a virtual machine only.
