# llvm-toolchain

The compiler every helper producer uses instead of Xcode, so that any Mac, Intel or Apple silicon, can rebuild the
pinned helpers from source.

- `llvm-toolchain` (`release/build/build llvm-toolchain`): clang, lld and the binary tools (ar, libtool, lipo, nm,
  objcopy/strip/install_name_tool, objdump/otool, readobj, size) of LLVM 21.1.8 from `third_party/llvm-project-21`,
  as one universal multicall binary `bin/llvm`, with clang's resource headers (`clang-resource-headers.tar`). The row
  `llvm_toolchain` pins a build made by the row itself, so `release/build/build llvm-toolchain --check` with
  `HAO_LLVM_TOOLCHAIN` set to the row gives the lock lines on any Mac.
- `compilers.py`: what a producer calls instead of xcrun. `HAO_LLVM_TOOLCHAIN=FOLDER` (a toolchain build or its row)
  makes a prefix of `bin/llvm` (clang, clang++, ld64.lld, lipo and the llvm-* names, clang's default configuration
  `-fuse-ld=lld`); `CC`, `CXX` and `LD` override it one by one; `SDKROOT` names the SDK (a folder, or the tar the
  `sdk` tool packs), whose path is written `/SDK` in what the compiler writes. Without them it is Xcode's, which
  gives the same bytes as before.
- `sdk`: the macOS SDK subset the producers read (`sdk-files-27.2.txt`), packed on each build Mac from its own SDK;
  the row `macos_sdk` pins only its SHA256, so nothing Apple's is stored or shared. `compilers.py` packs it on demand
  (with `HAO_LLVM_TOOLCHAIN` and no `SDKROOT`) and stops, naming the SDK version expected and where to get it, when
  this Mac's SDK packs to other bytes; `sdk check` does the same alone. `sdk files` lists what a build read (clang's
  `CC_PRINT_HEADERS_FILE` log and the link stubs with what they re-export), `sdk pack` and `sdk tar` make the
  subset by hand. Xcode 27's link stubs name the architecture `arm64e.x1`, which LLVM 21's linker refuses; `pack`
  drops those targets and leaves every x86_64 and arm64 line as it is.

```sh
release/host-tools/llvm-toolchain/sdk check                                # this Mac's SDK packs to macos_sdk
HAO_LLVM_TOOLCHAIN=ROW python3.14 -I release/build/build llvm-toolchain --check   # the row builds itself
HAO_LLVM_TOOLCHAIN=ROW python3.14 -I release/build/build llvm-disasm --check      # any helper target
```

Besides the toolchain row and the macOS 27.2 SDK (Xcode 27.2 or its Command Line Tools) a producer needs Python 3.14,
CMake, make, git (`third_party/fetch`) and patch; nothing else from Xcode.
