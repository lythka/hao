# nonmetal-hello-fix

Builds `/System/Library/Frameworks/QuartzCore.framework/Versions/A/libNonMetalHelloFix.dylib`
(`release/build/build nonmetal-hello-fix`), installed by
`patches/system/golden-gate-nonmetal-quartzcore.patch.json`.

macOS 27's `SetupAssistantSupportUI` renders the first-boot cursive "hello" greeting with a
Metal-only shader view that fails to initialize on OpenGL-only GPUs. Co-locating this library inside
`QuartzCore.framework/Versions/A` lets `Language Chooser` and `Setup Assistant` load it under their
Seatbelt profiles and render Apple's `SASCursiveTextPath` vector strokes through CoreGraphics
`CAShapeLayer` while firing all expected `SASBookendCallbackConfiguration` lifecycle callbacks.
