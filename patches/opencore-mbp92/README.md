# opencore-mbp92

The MacBookPro9,2's part of the image's OpenCore (pack `mbp92`): the base EFI partition that OCLP's build for this model
gives, and its early Tahoe display and wired-network kexts. Its script runs just before
[hao-opencore](../hao-opencore/README.md).

## How it works

`apply.sh` runs `src/early_kexts.py`, which injects the Tahoe drivers listed in `src/early-kexts.txt` (Capri
framebuffer, HD 4000, BCM5701 Ethernet, the same set as [rec-display-ethernet](../rec-display-ethernet/README.md)) and
their dependencies, in OSBundleLibraries order, into `EFI/OC/Kexts` and `Kernel.Add`, only when neither the Boot nor the
System collection has them. Drivers already in the System collection stay there: injecting a second copy makes the
kernel discard the collection's copy while other drivers still call into it.

On every recorded build all three are in a collection, so this step adds nothing.

## The base EFI partition

`pipeline/stages/build-efi.py` makes it on the build Mac from the pinned OCLP source (row `oclp_source`) with the settings
of the target's `efi_build`, and the `boot-and-esp` layer copies it to the partition before any recipe. `patch.json`
`files` declares every file of it (entries with `"layer": "boot-and-esp"`, each with what it is for): OpenCore, its
drivers, tools and pictures, the PCI table and each kext. `build-efi.py` changes three things in what OCLP made, and
[edits/config.json](edits/config.json) declares the two in the configuration:

- every OpenCore binary is the pinned OpenCore release's (row `opencore_release`), not the one OCLP bundles;
- `#Revision` names the OCLP source and the OpenCore release;
- `Misc.BlessOverride` loses the standard Windows path, which OpenCore finds by itself.

Why each setting of the configuration is on is in hao-opencore's `src/config-reasons.json` and this target's
`platform_data`. Four things on the partition do nothing: the RSRHelper, KDKlessWorkaround and I210 Ethernet kexts, which
hao-opencore turns off, and RestrictEvents' debug symbols with two `.DS_Store` files from OCLP's archives. They stay
because hao keeps the rest of the partition as OCLP makes it.

## Verify

- `python3.14 -I -B -m unittest discover -s patches/opencore-mbp92/tests`.
- The build log prints `Tahoe driver already supplied by collection or EFI:` for each of the three, or
  `Early Tahoe injection:` with the kext's version and sha256.
- `python3.14 -I -B -m unittest discover -s pipeline/tests -k base_layers`: every file of a recorded partition is declared.

## Validation

The fb6542df image builds print `Tahoe driver already supplied by collection or EFI:` for the framebuffer, HD 4000 and Ethernet drivers. Laptop 2026-11-19, a MacBookPro9,2 with image 8305fdd (26B131, built from fb6542df with r5): boots to the desktop; a hands-free install of the fb6542df release kit on a second MacBookPro9,2 boots with the network up. The sleep/wake panic (#79) stays open.

## Revisions
- r7 2026-11-27 Its script is a target step that does only target work (the EFI config and the kernel collections are made on the target). Nothing it installs changes.
- r6 2026-11-19 Validated r5 on hardware (Validation). Nothing it installs changes.
- r5 2026-11-17 HIDProxyKernelMatch.kext removed (r4): on hardware the Bluetooth HID-proxy devices stay stuck terminating under the kernel HID driver too, so the kext changed nothing. Five sleep/wake cycles woke without a panic with or without it (#79 stays open: the panic needs EHC1 to go to Off).
- r4 2026-11-17 Adds HIDProxyKernelMatch.kext (codeless) to Kernel.Add: the Bluetooth HID-proxy devices go to the kernel HID driver, so EHCI can power off on wake (fixes #79).
- r3 2026-11-17 Status product (was experiment): it ships in the release profiles. Declaration only; `validated` stays false until a boot proves the re-cut. Nothing it installs changes.
- r2 2026-11-17 Declares its scope (`requires`, docs/requires.md): this Mac's display and Ethernet kexts. Nothing it installs changes.
- r1 2026-11-16 New: hao-opencore's early Tahoe kext step (src/early_kexts.py, src/early-kexts.txt and its test), unchanged, in pack mbp92.
