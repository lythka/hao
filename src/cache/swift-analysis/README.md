# swift-analysis

The Swift static toolchain and the Python front end the shared-cache Swift metadata work imports
(`src/cache/shared-cache/src/dyld_rebuild/component_metadata.py` and `metadata_expand.py` load `lib/`).

- `swift-toolchain` (`src/build swift-static-toolchain`): upstream Swift Static Mirror, Remote Inspection and the
  demangler from `third_party/swift` (the parts `lib/static_mirror.py` names, with `third_party/patches/swift`),
  built with the `static-mirror/` CMake project against Homebrew's llvm@22 22.1.8 bottle (row `llvm_22`, unpacked
  into the output). The build is reproducible: the same bytes wherever the output folder is.
- `lib/static_mirror.py`: the scanner and resolvers over those tools; `lib/generation_graph.py` turns their type
  expressions into generation requests; `lib/analysis.py` the shared helpers.

The tools load `/opt/homebrew/opt/llvm@22/lib/libLLVM.dylib` when they run, so running them (not building them)
needs that bottle poured by Homebrew.
