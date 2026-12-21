# nonmetal-skylight

Builds the macOS 27 non-Metal `SkyLight` compatibility wrapper
(`release/build/build nonmetal-skylight`), installed by
`patches/system/golden-gate-nonmetal-skylight.patch.json`.

Re-exports OCLP's `SkyLight` wrapper (staged as `SkyLght2` with `_CG9M_ResolveQuartzCore` pointed at
`QuartzCor2`) and adds:
- `SLEvent*LocalToDesktopTransform` ABI compatibility stubs (`CATransform3DIdentity`).
- `WindowServer` `remote_region::event_routing_location` vtable hook correcting inverted-Y hit-testing.
- `WindowServer` `CompositorSW` NULL-buffer blitter guard preventing Fast User Switch `SIGSEGV` crashes.
- A 180-second `WindowServer` `IOAccelerator` late-attach watchdog so boots from slower external USB
  media recover hardware OpenGL (`GL9MSetup`) automatically once the GPU kext publishes `IOAcceleration`.

## Known Issues (MacBookPro8,2, 26B131)

- **Control Center and menu bar sliders:** Control Center can be finicky to expand, and adjusting volume or display brightness sliders in either GPU mode (`--gpu dgpu` or `--gpu igpu`) causes Control Center or the menu bar to crash.
- **Pop-up hit-testing alignment:** Touch and click targets for certain pop-ups do not align with their drawn positions in some windows.
- **iGPU brightness control:** Interactive display brightness changes are inactive when booted in `--gpu igpu` mode (lid-close and display-sleep GMUX backlight blanking/wake are handled by `NonMetalAccelFix`).
