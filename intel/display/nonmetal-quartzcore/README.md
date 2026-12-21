# nonmetal-quartzcore

Builds the macOS 27 non-Metal `QuartzCore` compatibility wrapper
(`release/build/build nonmetal-quartzcore`), installed by
`patches/system/golden-gate-nonmetal-quartzcore.patch.json`.

Re-exports Tahoe 26's `QuartzCore` (staged alongside it as `QuartzCor2`), provides 13 new macOS 27
trace/hit-test/filter C symbols and `CACornerRadiiUnset`, registers 14 dynamic Objective-C fallback
methods on `CALayer`, `CADisplay`, `CAContext`, `CASDFKeyFillHighlightEffect`, and `CASDFLayer`, and
lazily `dlopen`s `libNonMetalHelloFix.dylib` inside `Language Chooser` and `Setup Assistant`.

## Hardware Validation & Notes (MacBookPro8,2, 26B131)

- Verified with `SkyLght2` (`_CG9M_ResolveQuartzCore` -> `QuartzCor2`) and `OpenGL.framework` `libGLVMPlugin32023.dylib` CVM shader compilation on `AppleIntelHD3000GraphicsGLDriver` and `AMDRadeonX3000GLDriver`.
- See `intel/display/nonmetal-skylight/README.md` for known non-Metal Control Center slider and pop-up hit-target limitations.
