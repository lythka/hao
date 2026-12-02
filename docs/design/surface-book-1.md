# Surface Book (1st generation): the first PC target

Status: started for v0.0.2. Nothing built or booted. The MacBookPro9,2 stays the golden target
([generalize.md](generalize.md#the-golden-rule)); nothing here changes its sets or gating.

## The machine

| Part | What it is | macOS support today (community reports) |
|---|---|---|
| CPU | Intel Core i5-6300U / i7-6600U (Skylake, SSE4.2 + POPCNT: hao-runtime runs) | yes |
| Graphics | Intel HD 520 (Skylake GT2), 3000x2000 panel | through WhateverGreen on macOS 11 |
| Discrete GPU | NVIDIA GeForce in the keyboard base (some configurations) | no: disabled |
| Wi-Fi / Bluetooth | Marvell AVASTAR | no: a USB Wi-Fi adapter or USB Ethernet is needed |
| Keyboard, trackpad | I2C HID in the keyboard base (VoodooI2C, VoodooI2CHID) | yes, including detach and attach |
| Touchscreen, pen, cameras, microphone | | no |
| Firmware | Microsoft UEFI (not Apple's): no OCLP model, no SMBIOS of a Mac | OpenCore with SMBIOS MacBookPro13,1 |

## Starting point and its licence

The community configuration github.com/RuaGulu/Surface-Book-Hackintosh (OpenCore, macOS 10.15 to 11.4, SMBIOS
MacBookPro13,1; Lilu, WhateverGreen, AppleALC, VirtualSMC, CpuTscSync, VoodooI2C) is licensed CC BY-NC-ND: no
derivatives. It is a reference for facts only (which kexts, which ACPI devices need patching, which quirks). Nothing
from it is copied into this repository or a release: no config.plist, SSDT or EFI file. What we ship is written here
from those facts and from each kext's own pinned source (third_party/), or is the user's own OpenCore.

## Path

1. **Own OpenCore first** (already in this line: `hao create-installer --opencore EFI`, target `own-MODEL`). A
   Surface Book owner with a working OpenCore gets blank plus their EFI with only what macOS 27 needs merged in. Its
   graphics are software rendering until step 3; Wi-Fi needs an adapter; both are named on screen.
2. **A reviewed target** `pipeline/targets/surfacebook1.json`: model and board data recorded from a real machine
   (`hao report` from it), `efi_build` for our own OpenCore build with pinned kexts, `platform_data` for the OS-layer
   recipes. A platform pack `surface-book` detected by board/vendor id, never by the Mac model it pretends to be.
3. **Graphics:** HD 520 on macOS 27. Open question: which Skylake graphics stack can serve Golden Gate's userspace.
   Tahoe (our donor) has no Skylake GPU drivers; OCLP's Skylake root patches target older macOS. Measure before
   choosing: OCLP where it has the pieces, ours only for what macOS 27 needs ([generalize.md](generalize.md)).
4. **Input:** VoodooI2C/VoodooI2CHID on the Darwin 27 kernel, linked into the kernel collections like every other
   kext (kc-binder), with their pinned source and licence lines in NOTICE.md.

5. **Discrete GPU** (owner, 2026-12-02): null-moth's NVIDIA driver is the basis for dGPU support. Its licence,
   pinned source and which macOS and GPU generations it covers are to be checked before anything is built on it.
6. **Touch** (owner, 2026-12-02): macOS 27 is expected to carry a touch mode for Apple's touchscreen MacBook. The
   Surface Book's touchscreen should drive that mode, not a third-party touch-to-mouse layer: find what 27 has
   (frameworks, HID event paths, the panel's expected digitizer) in Golden Gate's own System first.

## Proof

Same bar as every target: a build, a QEMU first boot of the composed set where it applies, and a boot on the
hardware, reported separately. Until then the target is unproven and needs `--unproven`.

## Open questions

- Which Surface Book configurations the owner's test unit has (dGPU or not; RAM; SSD).
- Skylake graphics on 27 (above).
- Whether the I2C keyboard base survives sleep and detach under the Darwin 27 kernel.
