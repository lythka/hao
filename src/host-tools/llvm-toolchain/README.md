# llvm-toolchain

The compiler every helper producer uses instead of Xcode, so that any Mac, Intel or Apple silicon, can rebuild the
pinned helpers from source.

- `llvm-toolchain` (`src/build llvm-toolchain`): clang, lld and the binary tools (ar, libtool, lipo, nm,
  objcopy/strip/install_name_tool, objdump/otool, readobj, size) of LLVM 21.1.8 from `third_party/llvm-project-21`,
  as one universal multicall binary `bin/llvm`, with clang's resource headers (`clang-resource-headers.tar`). The row
  `llvm_toolchain` pins a build made by the row itself, so `src/build llvm-toolchain --check` with
  `HAO_LLVM_TOOLCHAIN` set to the row gives the lock lines on any Mac.
- `compilers.py`: what a producer calls instead of xcrun. `HAO_LLVM_TOOLCHAIN=FOLDER` (a toolchain build or its row)
  makes a prefix of `bin/llvm` (clang, clang++, ld64.lld, lipo and the llvm-* names, clang's default configuration
  `-fuse-ld=lld`); `CC`, `CXX` and `LD` override it one by one; `SDKROOT` names the SDK (a folder, or the tar the
  `sdk` tool packs), whose path is written `/SDK` in what the compiler writes. Without them it is Xcode's, which
  gives the same bytes as before.
- `sdk`: the macOS SDK subset the producers read, packed as one file for a store row (an Apple input, never in git).
  `sdk files` lists what a build read (clang's `CC_PRINT_HEADERS_FILE` log and the link stubs with what they
  re-export), `sdk pack` copies those paths from an SDK folder (Xcode's or the Command Line Tools'), `sdk tar` makes
  the row. Xcode 27's link stubs name the architecture `arm64e.x1`, which LLVM 21's linker refuses; `pack` drops
  those targets and leaves every x86_64 and arm64 line as it is.

```sh
HAO_LLVM_TOOLCHAIN=ROW SDKROOT=SDK.tar python3.14 -I src/build llvm-toolchain --check   # the row builds itself
HAO_LLVM_TOOLCHAIN=ROW SDKROOT=SDK.tar python3.14 -I src/build llvm-disasm --check      # any helper target
```

Besides the two rows a producer needs Python 3.14, CMake, make, git (`third_party/fetch`) and patch; no Xcode.
