# Bootstrap without an Apple-silicon builder (audit, 2026-11-30)

The rule is in [OPTIMIZATIONS.md section 5b](OPTIMIZATIONS.md#5b-bootstrap-no-apple-silicon-builder): host stages
are Python 3.14 and pinned universal helpers; every stage that runs x86_64 code against the target's runtime runs on
an Intel Mac with 26B131 or the x86_64 QEMU guest, never under Rosetta. This file says, per stage, where each piece
runs today and what stops it on an Intel Mac. **FACT** = run or read for this audit; **INFERRED** = not run.

## Stages

| stage | command | runs where | needs | Intel 26B131 ok? | gap |
| --- | --- | --- | --- | --- | --- |
| catalog inputs: request graphs, native constructor capture, expansion, native replay verification | the private Swift metadata recorder | host, and an x86_64 Mac with the stock 26B131 cache for the native phases | its own pinned workers | **yes** (FACT: the 11-20 capture and replay ran on the MBP9,2) | outputs pinned here as rows `swift_catalog_expanded`, `swift_catalog_allocation`, `swift_catalog_replay` |
| catalog filter | `make swift-filter`, `release/build/build cache-builder` | host | Python only | **yes** (FACT: re-run gives the catalog of row `swift_metadata_catalog`) | none |
| fold-in family build | `make --features ... [--swift-catalog]` | host | Python; pinned universal `generator`, `objc_writer`, `swift_table_writer`, `swift_conformance_writer`, `llvm_disasm`; `hdiutil` | **yes** (README and `arch-gate`: x86_64 Python with Xcode denied gives the same family; INFERRED for Intel hardware) | none |
| witness runtime | `make` with a catalog (`witness_runtime.prepare`, `witness_template`) | host | pinned `relocate` (universal), `runtime_object`, `witness_template` | **yes** (INFERRED from slices) | none |
| runtime probes | `verify-capture`, `runtime-probes`, `summarize-runtime` | target, x86_64 | pinned x86_64 probes (`objc_probe`, `bind_runtime_probes`) | **yes** (INFERRED) | none |
| dyld toolchain | `release/build/build dyld-toolchain-arm64`, `dyld-toolchain-x86` | build Mac | `toolchain/plan.json` replayed with the pinned clang/lld (row `llvm_toolchain`) and the build Mac's SDK (checked against row `macos_sdk`); `xcode-plan` (Xcode) only re-records the plan | **yes** (FACT: Xcode denied on PATH; INFERRED for Intel hardware) | closed: G4 |
| host serializers and probes | `release/build/build helpers` | build Mac | both dyld toolchains, the pinned clang/lld, SDK and llvm-* binary tools | **yes** (FACT: Xcode denied) | closed: G4, G8 |
| relocator, runtime object | `release/build/build runtime-helpers` | build Mac | the pinned clang/lld (arm64 and x86_64 slices), Frida devkits (rows) | **yes** (FACT: runtime.o is Xcode's bytes, d7561231) | closed: G4 |
| witness template | `release/build/build witness-template` | build Mac | ld64's `-segaddr` (lld has none); not used by the rebuild beyond the pinned row | no | G4 (rest) |
| demangler | `release/build/build swift-demangle` | build Mac | the pinned clang/lld, static toolchain source, the `llvm-disasm` LLVM 21 build | **yes** (FACT: Xcode denied) | closed: G4, G5 |
| LLVM X86 decoder | `release/build/build llvm-disasm` | build Mac | CMake, make, the pinned clang/lld and SDK, `third_party/llvm-project-21` | **yes** (FACT: Xcode denied) | closed: G4 |

Every pinned helper row used by the rebuild has an x86_64 slice (FACT, `lipo -archs`): the consumers of the
rows need no Xcode on an Intel Mac. Only the producers of the rows do.

## Gaps

Since 2026-12-05 the recorder stages (request generation, capture, expansion, native replay, their workers and
the consumer-helpers build) are the private recorder's; the gaps below that name them are kept as their record.

- **G1 (closed).** The native phases ran through a private SSH runner. `tools/metadata-target-runner` replaces it:
  it copies a phase's files into a packet (`PHASE-ID`, ID the SHA256 of `packet.json`, so the same inputs make the
  same packet) with a POSIX `run.sh`, and either runs it over `METADATA_TARGET_SSH` or, with
  `METADATA_TARGET_EXCHANGE`, leaves it for any transport and exits 75; metadata-expand stops with the packet's
  name and replays the result on the next run. Both runners write the host identity to `BUNDLE/runner.json`;
  metadata-expand records it in `build.json` and refuses Apple-silicon hardware or a translated process
  (`--allow-rosetta`, `METADATA_TARGET_ALLOW_ROSETTA=1`: development only). `metadata-local-runner` is for running
  metadata-expand on the target itself.
- **G2 (closed).** metadata-expand required `--toolchain`, `--dyld-toolchain`, `--devkit` and `--llvm` on every
  path, though with `--request-graph` and pinned helpers it only hashed them. They are now needed only for
  analysis (`--toolchain`) and `--developer-build`.
- **G3 (closed).** `swift-static-toolchain` is built universal against the static LLVM 21.1.8 libraries of the
  `llvm-disasm` build (`third_party/llvm-project-21`; LLVM is built once, there), with
  `third_party/patches/swift/llvm21-compat.patch` (two header lines that used LLVM 22 API). The tools load only
  libSystem and libc++. FACT: on a Swift fixture and its 11 type names, `swift-static-scan`, `swift-reflection-dump`
  and `swift-type-graph-json` give the bottle build's bytes, arm64 and x86_64 (Rosetta). The row `llvm_22` is unused.
- **G4 (closed for the rebuild's helpers).** `release/host-tools/llvm-toolchain` builds clang, lld and the binary tools of
  LLVM 21.1.8 as one universal binary (row `llvm_toolchain`); `compilers.py` gives every producer its compiler,
  linker, tools and SDK (`HAO_LLVM_TOOLCHAIN`, `CC`/`CXX`/`LD`, `SDKROOT`; Xcode's when none is given, same bytes as
  before). `dyld-toolchain` replays `toolchain/plan.json`, what xcodebuild runs (recorded by `toolchain/xcode-plan`):
  FACT, with Xcode's clang the replay gives every lock line of both dyld toolchains, so xcodebuild is not needed.
  The SDK is the build Mac's own, packed on demand and checked against the SHA256 in the row `macos_sdk` (owner
  decision below). Three
  upstream-versus-Apple-clang differences are handled: clang's default configuration in the prefix (`-fcommon`,
  `-Wno-error=undef-prefix`, `-fuse-ld=lld`), `third_party/patches/llvm-project-21` (float.h answers the SDK's
  `__need_infinity_nan`; strip keeps the string pool aligned, which dyld 27 requires of a library), and compiler-rt's
  sanitizer headers in the resource tar. Still Xcode-only, and outside the rebuild: `witness-consumer` (a Swift
  fixture needs `swiftc`) and `witness-template` (ld64's `-segaddr`; lld has none). Their rows stay as pinned;
  `runtime.o`, the template's input, is Xcode's bytes from the pinned clang (d7561231).
- **G5 (closed).** `consumer-helpers` and `swift-demangle` compile against the static toolchain folder, whose `llvm/`
  now holds the LLVM 21 headers and generated Config headers of the `llvm-disasm` build; no bottle. FACT:
  `swift-demangle` from the pinned toolchain prints the same text as the 11-20 row for 99,062 catalog type names,
  arm64 and x86_64.
- **G6 (closed: pinned as a raw input).** The request graph of 722085c0 came from unpinned inputs and a script
  outside the repository, and its `inputs` field was set afterwards to the inventory's identity. `requests.json`
  (a03c51e1) is the row `swift_catalog_requests`; its sources and the merge stay unpinned (a new request graph would
  need them as a `make` subcommand).
- **G7 (open).** `make --swift-recipe ... --swift-runner` and `make swift-capture --runner` use the one-argument
  runner contract (`RUNNER BINARY`, names on stdin); the target runner speaks `RUNNER PHASE BUNDLE`. The shipped
  rebuild uses `--swift-catalog`, so this path is not on the release path.
- Every native phase needs the target to run Apple's stock cache 262FA161: the workers refuse another cache UUID.
  A hao image with a rebuilt family is not a capture target.

- **G8 (closed).** With the pinned compiler (row `llvm_toolchain`) and SDK (row `macos_sdk`'s hash) the helper bytes,
  LC_UUID included, do not depend on the build Mac: FACT, `release/build/build runtime-helpers dyld-toolchain-arm64
  dyld-toolchain-x86 swift-demangle consumer-helpers helpers --check` under x86_64 Python and the x86_64 slice of
  clang/lld (Rosetta) gives all 32 lock lines that the arm64 build wrote. lld derives the UUID from the output's
  bytes, and every path the compiler writes (output, SDK, toolchain prefix) is mapped. Xcode-made lock lines are
  replaced by the toolchain's (`swift-class-graph` included).

## The compiler and SDK (owner decision, 2026-11-30)

The helpers build on any Mac from `third_party` source, the row `llvm_toolchain` and the build Mac's own macOS SDK,
with Xcode denied on `PATH` (FACT: no tool call refused in any build or in the rebuild below). Pending on Intel
hardware or the x86_64 QEMU guest, from a checkout with the toolchain row linked into `store/` and Xcode 27.2 or the
Command Line Tools for it installed (Python 3.14, CMake, make, git and patch; no other Xcode use):

```sh
third_party/fetch llvm-project-21 swift dyld AvailabilityVersions frida-gum
export HAO_LLVM_TOOLCHAIN=$(python3.14 -I pipeline/lock.py path pipeline/inputs/common llvm_toolchain)
release/host-tools/llvm-toolchain/sdk check            # this Mac's SDK packs to the row macos_sdk
python3.14 -I release/build/build llvm-toolchain llvm-disasm runtime-helpers dyld-toolchain-arm64 dyld-toolchain-x86 --check
python3.14 -I release/build/build swift-static-toolchain --check --with llvm-disasm=build/llvm-disasm
python3.14 -I release/build/build swift-demangle helpers --check --with swift-toolchain=build/swift-static-toolchain \
  --with llvm-disasm=build/llvm-disasm \
  --with arm-toolchain=build/dyld-toolchain-arm64 --with x86-toolchain=build/dyld-toolchain-x86
```

- The compiler is no Apple input: `llvm-toolchain` builds itself to the same bytes (FACT: the build made by the row's
  build gives bin/llvm ffc2a7a1 again; the chain started from Xcode 27.2's clang, and two rebuilds reach the fixed
  point).
- The SDK is Apple's, and the owner's decision is that each build Mac packs it from its own SDK: nothing Apple's is
  stored or shared by the project. The row `macos_sdk` pins only the SHA256 (dba94874) of the macOS 27.2 subset the
  builds read (`release/host-tools/llvm-toolchain/sdk-files-27.2.txt`, 2,107 files: headers clang logged, the link
  stubs and what they re-export, the header dyld's config script reads; the `arm64e.x1` targets LLVM 21's linker
  refuses dropped from the stubs). With `HAO_LLVM_TOOLCHAIN` and no `SDKROOT`, `compilers.py` packs it from
  `HAO_SDK_SOURCE`, Xcode's or the Command Line Tools' SDK of that version into a temporary folder (about 5 s) and
  checks it; another SDK stops the build with the version expected and where to get it. `SDKROOT` still overrides
  (no check). No input-free SDK works: the producers read Foundation, CoreFoundation, CoreServices, Security and
  libc++ headers, which have no open-source equivalent at this version. FACT: packed on demand from this Mac's Xcode
  27.2 SDK, `release/build/build runtime-helpers dyld-toolchain-arm64 dyld-toolchain-x86 helpers --check` gives every lock line
  whose source did not change since; `runtime.o`, `swift-graph` and `swift-class-graph`, whose sources the kinds work
  changed (7d49867f), get new lock lines. INFERRED: the Command Line Tools' 27.2 SDK packs to the same bytes.
- Rows re-pinned after the rebuild of 31DA2287 (UUID and 36 of 36 hashes equal, 508 s, no Xcode): `llvm_disasm`,
  `shared_cache_generator`, `shared_cache_objc_writer`, `shared_cache_swift_table_writer`,
  `shared_cache_swift_conformance_writer`, `shared_cache_relocate`; and `shared_cache_swift_demangle` (G5). The target-side rows (probes, collector,
  replays) keep their Xcode bytes until a native run checks the toolchain's (artifacts
  `store/artifacts/{helpers,consumer-helpers}-20261130-*`); the lock lines are the toolchain's.

## Reproducing the expanded catalog (M3)

Chain: request graph -> native capture -> catalog (`swift_catalog_expanded`) -> allocation and verification bundle
(`swift_catalog_allocation`) -> native replay (`swift_catalog_replay`) -> `make swift-filter` ->
`swift_metadata_catalog`. The steps before `make swift-filter` are the private recorder's; this repository
reproduces `swift_metadata_catalog` byte for byte from the three pinned rows (`release/build/build cache-builder`), and from
the Mac Catalyst partition's two rows when they are pinned (README, "Census, capture and native verification").
