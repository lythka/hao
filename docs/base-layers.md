# Base layers: what is on the image before and after the recipes

A recipe ([patches/README.md](../patches/README.md)) is a change we made and can take back on its own. The base is what the
image is made of: macOS 27 itself, and the Intel parts of macOS 26 (Tahoe) without which no Intel Mac starts it. The base
is not patched: each root is another system's, whole and unchanged, so it is listed here and not as recipes. This page covers
everything the layers of [building.md](building.md#layer-order) put on the image that no recipe declares;
`pipeline/tests/test_base_layers.py` fails when the code or the pinned donors have something else.

What OCLP installs is not base: it is support for particular hardware, chosen by pack, and recipes declare it
(`oclp-metal-3802`, `oclp-intel-hd4000`, `oclp-wireless-modern`, `oclp-audio-modern`, `opencore-mbp92`).

This page is for macOS 27.2.1 (26B131) with Tahoe 26.7.3 (25G342).

## golden-system and golden-finalize

| Put on the image | From | Why |
|---|---|---|
| The whole System volume | 27's `filesystem.dmg` (row `golden_gate_userspace`) | It is macOS 27 |
| The Data volume's first contents (`System/Library/Templates/Data`) and the firmlinks of `usr/share/firmlinks` | 27's own | As Apple's installer makes them |
| `System/Library/Extensions` | Tahoe's whole tree (row `tahoe_extensions_donors`), then the Intel kexts of the Tahoe Kernel Debug Kit over it (row `kdk`) | 27 has no Intel kernel extension. The installer's tree has the resources, the KDK the Intel programs |
| `System/Library/Kernels/kernel` | The Darwin 27 x86_64 kernel (row `darwin27_kernel`) | Declared by `darwin27-kernel`; installed here because the hardware layer reads its version |
| The native roots below | Tahoe's (row `tahoe_native_donors`) | 27 has no Intel code for them |

### Tahoe native roots

`pipeline/unpack/donor-inputs` chose them: it starts from `src/host-tools/tahoe-donors/recipes/intel-donors.json`, checks each
root in 27 and takes Tahoe's only where 27 has no Intel code, or where the root belongs to Tahoe's kexts. Each replaces
27's root whole. The reasons are from that check on 26B131.

| Root | Why it is Tahoe's |
|---|---|
| `System/DriverKit` | DriverKit's runtime with the x86_64 library cache: 27 has none, and driver extensions need it |
| `System/Library/Accounts/DataclassOwners/FreeformDataclassOwner.bundle` | 27 has no Intel code in it |
| `System/Library/Accounts/DataclassOwners/PassbookDataclassOwnerPlugin.bundle` | 27 has no Intel code in it |
| `System/Library/Accounts/Notification/AOSKitNotificationPlugin.bundle` | 27 has no Intel code in it |
| `System/Library/Audio/Plug-Ins/RemoteInput/AudioAppleSiriRemoteInput.bundle` | 27 has no Intel code in it |
| `System/Library/CoreServices/PlatformSupport.plist` | The list of Macs the boot loader accepts: 27's names no Intel Mac |
| `System/Library/CoreServices/UAUPlugins/NetAuthAccountUpdater.bundle` | 27 has no Intel code in it |
| `System/Library/CoreServices/UAUPlugins/PCSAccountUpdater.bundle` | 27 has no Intel code in it |
| `System/Library/CoreServices/UAUPlugins/UAULoginItemsAndTALUpdater.bundle` | 27 has no Intel code in it |
| `System/Library/CoreServices/UAUPlugins/UserAccountUpdater8021XPlugin.bundle` | 27 has no Intel code in it |
| `System/Library/CoreServices/WiFiMigratorPlugin.bundle` | 27 has no Intel code in it |
| `System/Library/CoreServices/boot.efi` | The Intel boot loader: 27 has none |
| `System/Library/DriverExtensions` | Driver extensions (Tahoe's set, whole: they belong to Tahoe's kexts); 27 has no Intel code in 15 of its 22 programs |
| `System/Library/Filesystems/NetFSPlugins/ftp.bundle` | 27 has no Intel code in it |
| `System/Library/HIDPlugins` | Keyboard, trackpad and other input plug-ins; 27 has no Intel code in 14 of its 39 programs |
| `System/Library/LaunchDaemons/com.apple.diskimagesiod.plist` | Belongs to Tahoe's disk image service and its kext |
| `System/Library/LaunchDaemons/com.apple.diskimagesiod.ram.plist` | Belongs to Tahoe's disk image service and its kext |
| `System/Library/LaunchDaemons/com.apple.diskimagesiod.spb.plist` | Belongs to Tahoe's disk image service and its kext |
| `System/Library/OpenDirectory/Modules/ActiveDirectory.bundle` | 27 has no Intel code in it |
| `System/Library/OpenDirectory/Modules/NetLogon.bundle` | 27 has no Intel code in it |
| `System/Library/OpenDirectory/Modules/proxy.bundle` | 27 has no Intel code in it |
| `System/Library/PrivateFrameworks/CoreWiFi.framework/Versions/A/CoreWiFi` | The library Tahoe's airportd was built with, cut out of Tahoe's shared cache (golden-gate-userspace puts a compatibility library before it) |
| `System/Library/PrivateFrameworks/DeviceToDeviceManager.framework/PlugIns/awdl_d2d.bundle` | AirDrop discovery: 27's plug-in is arm64e only, so the Intel mDNSResponder could not load it |
| `System/Library/PrivateFrameworks/DiskImages2.framework/Versions/A/XPCServices/diskimagescontroller.xpc` | Belongs to Tahoe's disk image service and its kext |
| `System/Library/PrivateFrameworks/SkyLight.framework/Versions/A/Resources/CursorAsset` | 27 has no Intel code in it |
| `System/Library/PrivateFrameworks/SkyLight.framework/Versions/A/Resources/CursorAsset_base` | 27 has no Intel code in it |
| `System/Library/PrivateFrameworks/SkyLight.framework/Versions/A/Resources/WindowServer` | WindowServer, which draws the screen (golden-gate-userspace gives it 27's identity); 27 has no Intel code in it |
| `System/Library/Spotlight/RichText.mdimporter` | 27 has no Intel code in it |
| `System/Library/SystemConfiguration/CaptiveNetworkSupport.bundle` | 27 has no Intel code in it |
| `System/Library/SystemConfiguration/EAPOLController.bundle` | 27 has no Intel code in it |
| `System/Library/UserEventPlugins/EAPOLMonitor.plugin` | 27 has no Intel code in it |
| `System/Library/UserEventPlugins/com.apple.cts.plugin` | 27 has no Intel code in it |
| `System/Library/UserEventPlugins/com.apple.nsurlsessiond.plugin` | 27 has no Intel code in it |
| `System/Library/UserEventPlugins/com.apple.opendirectory.matching.plugin` | 27 has no Intel code in it |
| `System/Library/UserEventPlugins/com.apple.rapport.events.plugin` | 27 has no Intel code in it |
| `System/Library/UserEventPlugins/com.apple.rcdevent.matching.plugin` | 27 has no Intel code in it |
| `System/Library/UserNotifications/Bundles/com.apple.universalcontrol.notifications.displays-preferences.bundle` | 27 has no Intel code in it |
| `System/Library/UserNotifications/Bundles/com.apple.wifi.usernotifications.autohotspot.bundle` | 27 has no Intel code in it |
| `System/Library/UserNotifications/Bundles/com.apple.wifi.usernotifications.diagnostics.bundle` | 27 has no Intel code in it |
| `System/Library/UserNotifications/Bundles/com.apple.wifi.usernotifications.join.bundle` | 27 has no Intel code in it |
| `System/Library/UserNotifications/Bundles/com.apple.wifi.usernotifications.recommend.bundle` | 27 has no Intel code in it |
| `usr/libexec/airportd` | The Wi-Fi daemon; 27 has no Intel code in it |
| `usr/libexec/diskimagesiod` | The disk image service: it works with Tahoe's IOHDIXController.kext |
| `usr/standalone` | Firmware and boot resources for Intel Macs; 27 lacks 6 of its files |

27 has Intel code for the other roots that file names, on disk or in its shared cache, so they stay 27's:
`Metal.framework`, `OpenCL.framework`, `AppleGVA.framework`, `AppleGVACore.framework`, `GPUCompiler.framework`, `IO80211.framework`, `MTLCompiler.framework`, `WiFiPeerToPeer.framework`.

## boot-and-esp

| Put on the image | From | Why |
|---|---|---|
| Preboot, the volume group's folder | Tahoe's Intel boot files (row `tahoe_boot_donors`) | 27 has none for Intel. The cryptexes, kernel collections and version files are made by `golden-gate-userspace` and `darwin27-kernel` |
| Recovery, the volume group's folder | Tahoe's Recovery (row `tahoe_recovery_donors`) | The same |
| The EFI partition | `pipeline/stages/build-efi.py` | Declared by the target's recipe: `opencore-mbp92`, `opencore-generic` or `opencore-user` |

## snapshot

After the last `oclp-hook` recipe, as an installer ends:

| Change | Why |
|---|---|
| Preboot updated for the System volume (`diskutil apfs updatePreboot`), `boot.efi` blessed and the boot snapshot made (`bless`), or left to the Mac the image is installed on | The Mac starts from the snapshot |
| Preboot: `System/Library/CoreServices/SystemVersion.plist`, `boot/System/Library/CoreServices/SystemVersion.plist`, `cryptex1/current/SystemVersion.plist` copied again from System | `updatePreboot` may have changed them; `golden-gate-userspace` declares them |
| Preboot, in `System/Library/CoreServices`: `.root_uuid` and `.disk_label.contentDetails` written; System: `.disk_label` and `.disk_label_2x` removed | The startup picker shows the volume's name as text |
| `.Spotlight-V100` removed | The build Mac's Spotlight may have started an index, which is not part of the image |

Files the kit holds without an owner (`_unknown`, 99) get root:wheel, and holes in the cryptex images
(`cryptex1/current`) are filled with the same bytes; no content changes.

## On the Mac an image is written to

`tools/hao/src/waydown.py` sets the firmlinks and takes the boot snapshot when the build left them, sets the startup disk
(`bless --setBoot`, in the Mac's NVRAM) and writes the install record, which `hao-command` declares.
