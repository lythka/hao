# Surface Book (1st generation): the first PC target

Status: started for v0.0.2. A hao USB installer boots its Recovery on the test unit (2026-12-03, with the owner's own
OpenCore; see [Measured on the test unit](#measured-on-the-test-unit-2026-12-03)). Nothing installed yet. The MacBookPro9,2 stays the golden target
([generalize.md](generalize.md#the-golden-rule)); nothing here changes its sets or gating.

## The machine

| Part | What it is | macOS support today (community reports) |
|---|---|---|
| CPU | Intel Core i5-6300U / i7-6600U (Skylake, SSE4.2 + POPCNT: hao-runtime runs) | yes |
| Graphics | Intel HD 520 (Skylake GT2), 3000x2000 panel | through WhateverGreen on macOS 11 |
| Discrete GPU | NVIDIA GeForce in the keyboard base (some configurations) | no: disabled |
| Wi-Fi / Bluetooth | Marvell AVASTAR | no: a USB Wi-Fi adapter or USB Ethernet is needed |
| Keyboard, trackpad | one USB HID device in the keyboard base (045e:07cd, measured 2026-12-03) | macOS's own USB HID drivers; never VoodooI2C (below) |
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
4. **Input:** the keyboard base is USB HID (measured): macOS's own drivers, nothing injected. VoodooI2C must not be
   loaded on this machine (it takes the keyboard's interface, below). Precision-touchpad gestures need a driver
   that matches only that collection: open.

5. **Discrete GPU** (owner, 2026-12-02): null-moth's NVIDIA driver is the basis for dGPU support. Its licence,
   pinned source and which macOS and GPU generations it covers are to be checked before anything is built on it.
6. **Touch** (owner, 2026-12-02): macOS 27 is expected to carry a touch mode for Apple's touchscreen MacBook. The
   Surface Book's touchscreen should drive that mode, not a third-party touch-to-mouse layer: find what 27 has
   (frameworks, HID event paths, the panel's expected digitizer) in Golden Gate's own System first.

## Graphics plan: UI on the HD 520, the GTX 965M for offload (owner, 2026-12-02)

What OCLP has (pinned source 3.0.0-rc.5, `sys_patch/patchsets/hardware/graphics/`):
- `intel_skylake`: Monterey 12.5's Skylake kexts and bundles, Metal driver "12.5-25" on Tahoe: OCLP runs this GPU on
  macOS 26. Graphics subclass **Metal 31001** (shared with AMD GCN), not the 3802 path the HD 4000 uses, so it needs
  a 31001 counterpart of our metallib work and of pack `metal-3802`.
- `nvidia_webdriver` (Fermi, Maxwell, Pascal): NVIDIA's 10.13 web driver 387.10.10.10.40.140 with OCLP's non-Metal
  stack (OpenGL only). `detect.py` strips non-Metal GPUs whenever a Metal GPU is present, so OCLP never applies it
  beside the HD 520, and a non-Metal stack cannot draw macOS 27's UI.

Plan:
1. **The display and the UI on the HD 520** (Metal 31001), the integrated GPU the panel is wired to.
2. **The GTX 965M as a headless, removable Metal device**, as macOS treats an eGPU or a Mac Pro compute GPU: apps
   that choose a GPU (`MTLCopyAllDevices`, `isHeadless`, `isLowPower`, `isRemovable`) get it for rendering and compute
   off screen; the base's detach is the eGPU unplug path (`MTLDeviceWasRemovedNotification`). The web driver's own
   Metal plugin (GeForceMTLDriverWeb, 10.13) targets a Metal runtime eight years older than 27's: the Metal driver is
   the open question, null-moth's driver its starting point (licence, Maxwell/GM204 coverage, headless use).
   Licence: the anathema project (github.com/riftaway7-code/anathema, MIT) describes NullMoth's NVIDIA driver as under
   a "separate noncommercial license". A noncommercial driver cannot ship in a hao release; at most the user adds it
   themselves (an opt-in user pack). Read its exact terms before anything builds on it.
3. Until 2 works, the dGPU is disabled (ACPI or device property) so it draws no power and confuses nothing.

Reference (owner, 2026-12-02): the InsanelyMac ASUS G750JW guide (Sierra 10.12.3, Clover, `nvda_drv=1`, iMac14,2):
its GTX 765M is **Kepler** and drives the panel itself (the HD 4600 "is physically bypassed": no Optimus), so it
works with Apple's own Kepler driver, which OCLP's `nvidia_kepler` patch set still restores as Metal 3802 on newer
macOS. The Surface Book differs on both counts (Maxwell, and the panel on the iGPU), so the guide shows what a muxless
offload GPU lacks rather than a route for it; its NVIDIA notes are not reused.

To confirm on the machine: that the panel is wired to the Intel GPU only (no mux), the 965M's PCI ids, and how the
base's detach is signalled (ACPI) to the OS.

## Boot and install plan: NetBoot (owner, 2026-12-02)

The internal NVMe SSD is installed over the network, as the MacBookPro9,2's recommended route is
(src/installer/netboot). That chain is: firmware NetBoot -> TFTP `snponly.efi` (our iPXE, the firmware's own network
driver) -> ProxyDHCP gives `boot.ipxe` -> chain `${smbios/product}/boot.ipxe` -> sanboot
`SRV/http/<product>/netrec.img` (OpenCore + Recovery, FAT) over HTTP -> the Recovery's installer pulls the image
bundle after the two-screen handshake -> writes the internal disk. Only the first hop is Apple's (BSDP); the rest is
already keyed by the SMBIOS product name, which on this machine is "Surface Book".

0. **Firmware** (Surface UEFI, Volume Up + power): Secure Boot off; network boot (IPv4 PXE) enabled and first, or
   the alternate boot sequence. The Surface Book has no Ethernet port: a USB Ethernet adapter whose PXE the Surface
   UEFI supports (Microsoft's Surface Ethernet Adapter is the documented one).
1. **PXE -> iPXE** (server change, small): netboot-server.py answers BSDP, iPXE and plain DHCP today, not a UEFI PXE
   client. Add the ProxyDHCP answer for `PXEClient:Arch:00007`/`00009` (x86-64 UEFI) with `snponly.efi`, offered only
   for MAC addresses given with `--pc` (no PC on a LAN is ever offered a boot it did not ask for). Proven first in QEMU
   (OVMF's PXE) with the same server, then on the Surface Book.
2. **`Surface Book/netrec.img`**: our OpenCore for the Surface (written here from public facts, pinned kexts:
   Lilu, VirtualSMC, WhateverGreen for the panel's GOP, a USB map; no VoodooI2C) and the generic
   Recovery, which boots on non-Apple firmware (QEMU-proven). The Recovery shows on the firmware framebuffer. Input:
   OpenCore's picker uses the Surface UEFI's own keyboard input (OpenUsbKbDxe/KeySupport only if that fails); in the
   Recovery and the installed system the kernel needs a driver, and OpenCore injects it (`Kernel -> Add` applies to
   every macOS it boots, kernel collections included): the base's keyboard is USB HID (measured 2026-12-03), so
   nothing beyond a USB map. A USB keyboard is only a fallback.
3. **The image**: built on the build Mac by `hao build-image` for the Surface target (blank + its platform pack, or
   blank + the user's own OpenCore), served as an `ssdimg bundle`; the Recovery's installer writes the internal NVMe
   (256 GB) and its ESP with the Surface's OpenCore.
4. **First boot** from the internal SSD through that OpenCore; software rendering until the Skylake 31001 path lands.

Open: which USB Ethernet adapter the unit has (Surface UEFI PXE support; its macOS driver for use after install), the
SSD model (NVMe controller quirks), and whether the Surface UEFI's PXE accepts a ProxyDHCP reply (some firmwares
want the boot file in the router's own DHCP reply; the direct-cable mode, where the server is the DHCP server,
covers that case).

## Drivers from the Surface Laptop 3 configurations (owner, 2026-12-02)

References: github.com/jlempen/Surface-Laptop-3-OpenCore (MIT; Ventura to Tahoe) and github.com/jc-bao/surface-laptop3-macos
(no licence shown). Both target Ice Lake, so their graphics and Wi-Fi choices do not carry over. Every kext we use comes
from its own upstream, pinned in third_party/, never from these EFI folders.

- **BigSurface** (github.com/Xiashangning/BigSurface, GPL-3.0): keyboard and touchpad, buttons, battery, light sensor,
  and touch and stylus (linux-surface's IPTS ported, with the IPTSDaemon user-space daemon and an `SSDT-SURFACE`).
  It lists the Surface Pro 4 (same generation as the Surface Book 1) but not the Book 1; linux-surface's IPTS supports
  the Book 1. Candidate for touch and pen; one configuration disabled its touchscreen for throttling and overheating
  (2025), so measure CPU and temperature with it on.
- Applies as is: Lilu, WhateverGreen, AppleALC, VirtualSMC (SMCProcessor, SMCSuperIO), RestrictEvents,
  HibernationFixup, NVMeFix (the internal NVMe), CPUFriend with a data provider for this CPU, a USB map made for this
  machine; SSDTs of the PLUG, PNLF, EC-USBX and GPRW kinds (no AWAC: Skylake keeps the legacy RTC).
- Does not apply: itlwm/AirportItlwm (Intel cards only; nothing drives the Marvell AVASTAR), the Ice Lake graphics
  setup and the Tahoe root patching for it.

## Measured on the test unit (2026-12-03)

Surface Book 1 only. Booted from a hao USB installer (beta.203, generic release) with the owner's own OpenCore 1.0.5,
into hao's Tahoe 25G342 Recovery; read with OpenCore's DEBUG log and, once it was up, over SSH.

- **The firmware refuses OpenCore's drivers.** With Secure Boot off in Surface UEFI, every driver OpenCore loads
  (OpenRuntime, HfsPlus, ...) fails LoadImage with Access Denied. The RELEASE build hides it (its error messages are
  compiled out), so the Booter quirks and HFS+ were silently absent; only the DEBUG build halts and says so.
  `UEFI -> Quirks -> DisableSecurityPolicy` fixes it.
- **Booter quirks.** The DEBUG log reports a memory attributes table (MAT support 1). macOS (Tahoe's and Sonoma's
  Recovery alike) stopped right after `EXITBS:START`, with no kernel output, until SetupVirtualMap,
  RebuildAppleMemoryMap and SyncRuntimePermissions were on and EnableWriteUnprotector, DevirtualiseMmio and
  ProtectUefiServices off. Two other sets (an older Surface Book set, a Surface Laptop 3 set) stopped there.
- **USB.** Without a USB map macOS keeps 15 ports of the controller; a map (USBToolBox with its default map) is needed.
- **Keyboard and trackpad.** One USB device, 045e:07cd "Surface Keyboard", with one HID interface carrying keyboard,
  mouse, consumer, vendor and precision-touchpad collections. VoodooI2C's precision-touchpad HID driver claims that
  interface (it outbids Apple's IOHIDEventDriver), so the trackpad works and the keyboard gets no driver. Without
  VoodooI2C, Apple's driver takes the whole interface.
- **Display.** No macOS 26/27 driver for the HD 520; with `-igfxvesa` the panel runs on IONDRVFramebuffer (display
  vendor 0x756e6b6e, product 0x717) with one mode, 3000x2000 at 1x. A display override with HiDPI scale-resolutions
  adds no mode on that framebuffer, so 2x needs a real HD 520 driver. Apple's boot screens are 2x with NVRAM
  `4D1EDE05-38C7-4A6A-9CC6-4BCCA8B38C14:UIScale` = 2.
- **Network.** The Surface Dock's GigE (Realtek RTL8153) only sends in the Recovery (`netstat`: 0 packets in, 127 out),
  so DHCP fails. Nothing on the dock's USB gave a working network. A USB Ethernet adapter in the Surface Book's own
  USB port works (DHCP address at once).
- **SSH.** The Recovery has `/usr/sbin/sshd` but no `ssh-keygen`; `/tmp` and `/Library` are RAM. sshd started by hand
  with a host key made elsewhere let the developer's Mac log in as root (patches/rec-dev-ssh does this for dev sticks).
- **Power.** The Recovery has no power management and drains the battery fast; with an empty battery the machine
  powers on and straight off, even for Surface UEFI. Keep it on power during tests.

## Proof

Same bar as every target: a build, a QEMU first boot of the composed set where it applies, and a boot on the
hardware, reported separately. Until then the target is unproven and needs `--unproven`.

## The test unit (owner, 2026-12-02, from its box)

Surface Book with the NVIDIA base: Intel Core i7 (Skylake; the i7 model's CPU, the i7-6600U, with Intel HD 520), 8 GB
RAM, 256 GB SSD, **NVIDIA GeForce GTX 965M 2 GB** (Maxwell, GM204) in the keyboard base. The 965M base is the 2016
"Performance Base" model of the first-generation Surface Book. To confirm on the machine (`hao report`): the exact
CPU and the GPU's PCI ids.

- Disk: 256 GB is enough for macOS 27 (hao needs 110 GB or more).
- dGPU: Maxwell has had no macOS driver since NVIDIA's web drivers for 10.13. null-moth's driver (path step 5) is
  the only route; its Maxwell/GM204 coverage is the first thing to check.

## Open questions

- Skylake graphics on 27 (above).
- Whether the USB keyboard base survives sleep and detach under the Darwin 27 kernel.
- A driver for the precision touchpad that leaves the keyboard collection to macOS.
- Why the Surface Dock's Ethernet only sends in the Recovery.
