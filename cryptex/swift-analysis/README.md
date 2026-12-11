# swift-analysis

The Swift static toolchain and the Python front end the shared-cache Swift metadata work imports
(`src/cache/shared-cache/src/dyld_rebuild/component_metadata.py` and `metadata_expand.py` load `lib/`).

- `swift-toolchain` (`release/build/build swift-static-toolchain --with llvm-disasm=OUT/llvm-disasm`): upstream Swift Static
  Mirror, Remote Inspection and the demangler from `third_party/swift` (the parts `lib/static_mirror.py` names, with
  `third_party/patches/swift`; `llvm21-compat.patch` fits two header lines to LLVM 21's API), built universal (arm64
  and x86_64) with the `static-mirror/` CMake project against the static LLVM 21.1.8 libraries of the `llvm-disasm`
  build (`third_party/llvm-project-21`), with the compiler and SDK of `release/host-tools/llvm-toolchain/compilers.py`.
  The build is reproducible: the same bytes wherever the output and LLVM folders are.
- `lib/static_mirror.py`: the scanner and resolvers over those tools; `lib/generation_graph.py` turns their type
  expressions into generation requests; `lib/analysis.py` the shared helpers.
- The inventory (`swift-static-scan ARCH BINARY...` for files, `libSwiftMemoryView.dylib`'s `swift_view_inventory`
  for images inside a shared cache) holds the reflection records (field types, associated types, conformances) and
  `type_references`: every name in the images' `__swift5_typeref` sections, read through the reader so symbolic
  references resolve, then remangled (`state` decoded; `symbolic` when the name keeps a reference only the image can
  spell, such as an opaque type's descriptor; `unresolved`). Those names are the generic instantiations an image's
  code asks for by mangled name. Mach-O files with chained fixups in the 64-bit and the arm64e pointer formats (1, 9
  and 12; `third_party/patches/swift/chained-fixups.patch`) are read, so an arm64e app's own binary can be scanned.

The tools load no LLVM when they run (only libSystem and libc++), so they run on any Mac, Intel or Apple silicon.
The output's `llvm/` holds the LLVM headers they compiled against, for the producers that compile against this folder.
