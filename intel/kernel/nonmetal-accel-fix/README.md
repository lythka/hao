# nonmetal-accel-fix

Builds `NonMetalAccelFix.kext` v1.0.14 (`release/build/build nonmetal-accel-fix`), installed onto the
OpenCore EFI partition after `Lilu.kext` by `patches/efi/golden-gate-nonmetal-accel-fix.patch.json`.

Bridges Darwin 27 (`26B131`) / Tahoe `IOSurface.kext` (`393.5.11`) with OCLP's legacy High Sierra
`IOAcceleratorFamily2.kext`, `AMDRadeonX3000.kext` (TeraScale 2), `AppleIntelHD3000Graphics.kext`, and
`AppleIntelSNBGraphicsFB.kext` (Sandy Bridge):
- Installs extended shadow vtables for `IOSurfaceRoot` and `IOSurface` so unmapped legacy slots log and
  return safely instead of jumping out of bounds.
- Synthesizes `IOSurfaceCreationProperties` (`IOSurfaceIsDisplayable`, `IOSurfacePixelCastingAllowed`)
  when legacy `IOAcceleratorFamily2` queries Tahoe `IOSurface` instances.
- Patches Tahoe `IOSurface` struct field offsets across `IOAcceleratorFamily2`, `AMDRadeonX3000`, and
  `AppleIntelHD3000Graphics`.
- Guards re-entrant `IOSurface::processorDataUpdated` / `IOSurfaceDeviceCache::processorDataUpdated` calls
  invoked inside `IOIntelAccelerator::deviceCacheControl` texture eviction so `Gen6Accelerator` does not
  self-deadlock on Tahoe's non-recursive `IOSurface` lock.
- Fixes cold-iGPU `AppleIntelSNBGraphicsFB` pipe allocation (`0xe304` `fBootDisplay` override NOP and
  `getFBFromPipe` bounds guard) and, when `-igpudemux` is set, defers 8-bit LPC GMUX DDC (`0x728`),
  display/DP (`0x710`/`0x740`), and 24-bit backlight (`0x774..0x777`) switching to `LightUpLVDS`,
  `doSetPowerState`, `hwSetPanelPower`, and vtable `setPowerState` with `AAPL00,DualLink` synthesis.

## Hardware Validation (MacBookPro8,2, 26B131 / 25G342)

Verified live on an Early 2011 15-inch `MacBookPro8,2` (`i7-2635QM`, Intel HD Graphics 3000 + Dual-Link LVDS):
- `NonMetalAccelFixStatus`: `v1.0.14 rootVT=1 surfVT=1 hdMD1=0 hdMD2=0 hdP1=0 hdDCC=0 pdu=0/0 snbBD=0 snbPG=0 dl=1 gmux=3 vt=255 unmapR=0(0x0) unmapS=0(0x0)`
- `WindowServer` maps `SkyLght2`, `QuartzCor2`, and `AppleIntelHD3000GraphicsGLDriver` with Dual-Link LVDS scanout, hardware cursor tracking, lid-close GMUX backlight blanking/wake, and zero kernel panics or `CVMCompiler` crashes.

## Known Limitations

- In `-igpudemux` (`--gpu igpu`) mode, LPC GMUX `0x774..0x777` brightness is captured at boot and toggled across display/lid sleep (`state < 2`) and wake, while interactive macOS display brightness adjustments do not yet update GMUX PWM.
