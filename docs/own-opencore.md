# Your own OpenCore: what macOS 27 needs

For a PC, or a Mac with a hand-made OpenCore, installed with `hao create-installer --opencore EFI`
([commands](commands.md#hao-create-installer)). This path is **not proven**: each item below is something a real machine
needed, with the machine it was measured on. Most came from the first PC, a Surface Book (1st generation, Skylake,
2026-12-03); where an item is specific to that machine it says so.

hao keeps your ACPI, Booter, DeviceProperties, SMBIOS and UEFI sections as they are
([what hao adds](design/generalize.md#2-bring-your-own-opencore)). So the items under
[Your config](#your-config) are yours to set, and hao cannot set them for you.

## Find out where it stops

- **Use OpenCore's DEBUG build until macOS boots.** The RELEASE build compiles its error messages out. A driver that
  fails to load fails silently, and the boot then stops somewhere later that tells you nothing. Set
  `Misc -> Debug -> Target` to 65 (log to a file on the EFI partition) and `AppleDebug` true.
- **Boot verbose:** add `-v keepsyms=1 debug=0x100` to boot-args. A failed boot often ends in an orderly
  "Killing all processes ... MACH Reboot"; the line that says why scrolls past a few seconds earlier. Film the screen
  from the moment you choose macOS in the picker, not from when it restarts.
- After a failed boot, the OpenCore log (`opencore-*.txt` on the EFI partition) shows the boot-args and the kexts
  that were really used.

## Your config

| Symptom | Cause and fix | Measured on |
|---|---|---|
| OpenCore's DEBUG log: `OpenRuntime.efi`, `HfsPlus.efi`, ... fail with Access Denied (RELEASE shows nothing, then the boot stops) | The firmware refuses unsigned drivers, even with Secure Boot off. `UEFI -> Quirks -> DisableSecurityPolicy` true. | Surface Book 1 (Microsoft firmware) |
| Stops right after `EXITBS:START`, no kernel text | Firmware with a memory attributes table (the DEBUG log says `MAT support 1`). Use Dortania's quirk set for that case: `SetupVirtualMap`, `RebuildAppleMemoryMap`, `SyncRuntimePermissions`, `ProvideCustomSlide`, `AvoidRuntimeDefrag` on; `EnableWriteUnprotector`, `DevirtualiseMmio`, `ProtectUefiServices` off. | Surface Book 1 |
| Some USB devices missing | Without a USB map macOS uses at most 15 ports of a controller. Add a map (e.g. USBToolBox with UTBDefault, or one made for the machine). | Surface Book 1 |
| Trackpad works, keyboard does nothing | A kext built for I2C touchpads (VoodooI2C) claimed a keyboard that is a USB device sharing one HID interface with the trackpad. Leave VoodooI2C out; macOS's own driver then takes both. | Surface Book 1 (keyboard base 045e:07cd) |
| After the install, OpenCore's picker counts down to the USB installer or the Recovery, not macOS | `hao install` makes macOS OpenCore's default entry when your config has `UEFI -> Quirks -> RequestBootVarRouting` on (Dortania's default). With it off, hao leaves the default alone: choose macOS in the picker. | Surface Book 1 |
| Apple's boot screens are small on a high-density panel | Set NVRAM `4D1EDE05-38C7-4A6A-9CC6-4BCCA8B38C14:UIScale` to `02`. This scales the boot screens only; the Recovery and the desktop stay at 1x until there is a graphics driver. | Surface Book 1 (3000x2000) |

## macOS 27 on a newer CPU

| Symptom | Cause and fix | Measured on |
|---|---|---|
| Verbose shows `root_hash mismatch`, `Failed to authenticate root hash`, `graftdmg: 80` and `failed to write ignition failure key`, then the machine restarts | hao modifies macOS's OS cryptex, so its root hash differs from Apple's. CryptexFixup lets APFS accept it, but on a CPU with AVX2 (Intel Haswell and later, AMD Ryzen) it does nothing unless boot-args contain `-crypt_force_avx`. hao adds it. An installer made before 2026-12-04 lost it during `hao install`: add it yourself there. | Surface Book 1 (Skylake): without it every boot restarted |
| The same restart on some boots even with `-crypt_force_avx` | Not understood yet. On test: an OpenCore kernel patch that makes APFS accept the cryptex on every boot, without depending on CryptexFixup. hao will add it for own-OpenCore installs once it holds. | Surface Book 1: one boot passed, the next failed |

## Without a graphics driver

macOS 27 has no driver for most Intel GPUs, so the screen runs on the firmware framebuffer (no Metal, one resolution)
unless hao has a driver path for the machine. On the Surface Book that is `-igfxvesa` in boot-args.

| Symptom | Cause and fix | Measured on |
|---|---|---|
| Skylake GPU presented as Kaby Lake (`AAPL,ig-platform-id` 00001659, `device-id` 16590000, `-disablegfxfirmware`, no `-igfxvesa`): the driver loads, then WindowServer crashes in a loop with `Failed to create MetalDevice` | The kernel side works: Tahoe's Kaby Lake framebuffer and accelerator load, and `system_profiler` shows the GPU. But Tahoe keeps the Metal driver's code (`AppleIntelKBLGraphicsMTLDriver`) in its own shared cache. The bundle on macOS 27's System has no binary, so Metal has no driver to load. Leave `-igfxvesa` in until hao ships that driver. | Surface Book 1 (HD 520), 2026-12-03 |
| OCLP's Skylake driver (OCLP root patch set `12.5`, its Metal driver from `12.5-25`) linked into the system kernel collection: the boot panics in `AppleIntelFramebufferController::getUnifiedMemorySize` (AppleIntelController.cpp) | Not solved: adding `framebuffer-unifiedmem` did not get it to the desktop either. Keep `-igfxvesa`. | Surface Book 1 (HD 520), 2026-12-03 |
| First boot: black screen, the pointer moves | Setup's language screen ("hello") draws only through Metal. The generic image skips it; an own-OpenCore image does not yet. Over SSH: `touch /private/tmp/.skipHello` and `killall "Language Chooser"`, on every boot until Setup is done. | Surface Book 1 |

## The machine

| Symptom | Cause and fix | Measured on |
|---|---|---|
| No network in the Recovery through a dock (DHCP fails, `netstat -i` shows 0 packets in) | The dock's Ethernet only sends. Use a USB Ethernet adapter in the machine's own USB port. | Surface Book 1 with Surface Dock (RTL8153) |
| Powers on and straight off, even for the firmware setup | Empty battery: the Recovery has no power management. Keep the machine on power while testing. | Surface Book 1 |

## Report what you find

`hao report` writes a redacted text file for a GitHub issue. Say which item above you hit, or what was new, and attach
the OpenCore log and a photo or video of the last screen.
