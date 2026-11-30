# Bootstrap without an Apple-silicon builder (audit, 2026-11-30)

The rule is in [OPTIMIZATIONS.md section 5b](OPTIMIZATIONS.md#5b-bootstrap-no-apple-silicon-builder): host stages
are Python 3.14 and pinned universal helpers; every stage that runs x86_64 code against the target's runtime runs on
an Intel Mac with 26B131 or the x86_64 QEMU guest, never under Rosetta. This file says, per stage, where each piece
runs today and what stops it on an Intel Mac. **FACT** = run or read for this audit; **INFERRED** = not run.

## Stages

| stage | command | runs where | needs | Intel 26B131 ok? | gap |
| --- | --- | --- | --- | --- | --- |
| request generation (static scan, type trees, cache view) | `make metadata-expand --binary/--inventory/--dependencies`, `make swift-cache-resolve`, `swift-analysis/lib` | host | `src/build swift-static-toolchain`: arm64-only tools that load `/opt/homebrew/opt/llvm@22/lib/libLLVM.dylib` (row `llvm_22` is the `arm64_golden_gate` bottle) | **no** (FACT: `lipo -archs` arm64 on all six outputs; Homebrew prefix is Apple silicon's) | G3 |
| request merge for 722085c0 | a one-off script over three unpinned request sources and the metadata library list | host, arm64 | the static toolchain's `swift-type-graph-json` | **no** (same tool) | G3, G6 |
| expansion host part (normalize, bind, catalog, allocation, verification bundle) | `make metadata-expand --request-graph R --saved-capture C` | host | Python 3.14; pinned `swift_table_writer`, `witness_graph`, `dependency_replay`, `llvm_disasm` | **yes** (FACT: same bytes under arm64 and x86_64 Python; INFERRED for Intel hardware, whose Python is the same x86_64 build) | closed: G2 |
| native constructor capture | `metadata-expand --runner R` phase `capture` (`swift-capture < names.tsv`) | target, x86_64, stock cache 262FA161 | pinned `shared_cache_witness_graph` (x86_64, links only libSystem, libc++, libresolv) | **yes** (FACT: 11-20 capture ran on the MBP9,2 over SSH, not Rosetta) | closed: G1 |
| native replay verification | phase `verify` (`dependency-replay candidate.bin loads.txt`) | target, as above | pinned `shared_cache_dependency_replay` (x86_64) | **yes** (FACT: the 11-20 replay ran on the MBP9,2) | closed: G1 |
| catalog filter | `make swift-filter`, `src/build cache-builder` | host | Python only | **yes** (FACT: re-run gives the catalog of row `swift_metadata_catalog`) | none |
| fold-in family build | `make --features ... [--swift-catalog]` | host | Python; pinned universal `generator`, `objc_writer`, `swift_table_writer`, `swift_conformance_writer`, `llvm_disasm`; `hdiutil` | **yes** (README and `arch-gate`: x86_64 Python with Xcode denied gives the same family; INFERRED for Intel hardware) | none |
| witness runtime | `make` with a catalog (`witness_runtime.prepare`, `witness_template`) | host | pinned `relocate` (universal), `runtime_object`, `witness_template` | **yes** (INFERRED from slices) | none |
| target probes and witness bundles | `make swift-witness`, `verify-capture`, `runtime-probes`, `swift-capture --runner` | target, x86_64 | pinned x86_64 probes; bundles carry their own `run.sh` | **yes** (INFERRED) | G7 (`--swift-runner` takes the older one-argument contract, not the target runner) |
| dyld toolchain | `src/build dyld-toolchain-arm64`, `dyld-toolchain-x86` | build Mac | `xcodebuild`, the macOS SDK | **no** (FACT: this host's Xcode 27 `xcodebuild`, `clang`, `ld`, `lipo` are arm64-only) | G4 |
| host serializers and probes | `src/build helpers` | build Mac | both dyld toolchains, `xcrun clang`, `lipo`, `strip` | **no** (Xcode) | G4 |
| relocator, runtime object | `src/build runtime-helpers` | build Mac | `xcrun clang` (arm64 and x86_64 slices), Frida devkits (rows) | **no** (Xcode) | G4 |
| witness consumer, collector, replays | `src/build consumer-helpers` | build Mac | `xcrun clang++`, `xcrun swiftc`, the static toolchain's source, generated headers and the arm64 bottle's LLVM headers | **no** | G4, G5 |
| demangler | `src/build swift-demangle` | build Mac | `xcrun clang++`, static toolchain source, the `llvm-disasm` LLVM 21 build tree | **no** | G4, G5 |
| LLVM X86 decoder | `src/build llvm-disasm` | build Mac | CMake, `xcrun clang`, the SDK, `third_party/llvm-project-21` | **no** (Xcode) | G4 |

Every pinned helper row used by the rebuild has an x86_64 slice (FACT, `lipo -archs`): the consumers of the
rows need no Xcode on an Intel Mac. Only the producers of the rows do.

## Gaps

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
- **G3 (open).** The static toolchain is built against Homebrew's arm64 llvm@22 bottle and runs only where that
  bottle is poured. Fix: build `static-mirror/` against static LLVM libraries from `third_party/llvm-project-21`
  (as `llvm-disasm` does, universal) with no runtime LLVM path. `swift-type-graph-json` needs only LLVM Support and
  Demangle, the link `swift-demangle` already makes universal.
- **G4 (open).** Every producer calls Xcode, and Xcode 27 has no x86_64 slice, so no helper row can be rebuilt on an
  Intel Mac today. Fix: a compiler and SDK pinned as input rows (a toolchain with an x86_64 slice, e.g. LLVM clang
  and lld from `third_party`, or an older universal Xcode) and producers that take `CC`, `CXX` and `SDKROOT`
  instead of `xcrun`. `dyld-toolchain` also needs `xcodebuild` replaced by a CMake or direct build. Owner decision.
- **G5 (open).** `consumer-helpers` and `swift-demangle` take headers from the static toolchain folder, including
  the arm64 bottle's `llvm/Config` headers. They need only the patched Swift source, two generated Config headers
  and LLVM headers, which `third_party` provides without the bottle.
- **G6 (open).** The request graph of 722085c0 came from unpinned inputs and a script outside the repository, and
  its `inputs` field was set afterwards to the inventory's identity. Either pin `requests.json` (a03c51e1) as a raw
  input, or pin its sources and make the merge a `make` subcommand.
- **G7 (open).** `make --swift-recipe ... --swift-runner` and `make swift-capture --runner` use the one-argument
  runner contract (`RUNNER BINARY`, names on stdin); the target runner speaks `RUNNER PHASE BUNDLE`. The shipped
  rebuild uses `--swift-catalog`, so this path is not on the release path.
- Every native phase needs the target to run Apple's stock cache 262FA161: the workers refuse another cache UUID.
  A hao image with a rebuilt family is not a capture target.

- **G8 (open).** `src/build helpers --check` cannot pass with this host's Xcode (clang-2100.4.1.1, ld-27106.1), even
  for unchanged sources: rebuilt `swift-graph`, `swift-capture` and `swift-conformance-probe` have every section
  byte-identical to the 11-20 lock lines but another LC_UUID, so another SHA256 (FACT, 2026-11-30). A rebuild is
  deterministic on one host (same bytes twice, independent of the source path), and a source edit that changes no
  section (macro-guarded code) leaves the UUID as well; the linker build enters the UUID. A compiler pinned as an
  input row (G4) closes it; until then compare sections, not file hashes. `helpers/swift-class-graph`'s lock line
  was made with this host's Xcode and has no input row yet: the next helpers artifact cut adds one.

## Reproducing the expanded catalog (M3)

Chain: request graph -> `names.tsv` -> native capture -> catalog (`swift_catalog_expanded`) -> allocation and
verification bundle (`swift_catalog_allocation`) -> native replay (`swift_catalog_replay`) -> `make swift-filter`
-> `swift_metadata_catalog`.

| piece | sha256 | kind | status (2026-11-30) |
| --- | --- | --- | --- |
| request graph `requests.json` | a03c51e1 | host, arm64 only (G3) | FACT: re-made byte for byte from its four sources (static requests a004b253, 25G332 key map 3b6d8c4e, metadata list a53a07d0, empty catalog 03810323) once `inputs` is set to the inventory identity (b9cdffc8) |
| capture request `names.tsv` | 402daf51 | host | FACT: re-made byte for byte by metadata-expand |
| raw capture `capture.jsonl` | 8dff0928 | native | not reproducible by nature: absolute addresses (cache slide, heap). Must be pinned as a raw input with its worker identity (11-20 worker d5bcffc6, a developer build; the pinned `witness_graph` is 548c41cd) and its one attempt (exit 0) |
| catalog `expanded-catalog.json` | 722085c0 | host | FACT: re-made byte for byte from the pinned-to-be capture, arm64 and x86_64 Python, 55 s |
| allocation `allocation.json` | 7b281194 | host | FACT: re-made byte for byte (also `payload.bin` 66b621a5, `candidate.bin` 1c175b0f, `loads.txt` 6cb6407b) |
| replay `replay.jsonl` | bcc4ea9d | native | contains no addresses (largest integer is a record index), so a re-run may give the same bytes: pending on the target. 11-20 ran a developer build (a2565b65) with `REPLAY_CONTINUE=1`; the pinned `dependency_replay` is b4bd815b |
| filtered catalog | d803b828 (uncompressed `swift_metadata_catalog`) | host | FACT: `make swift-filter` re-makes it (18 identity failures, 18 dropped) |

So the chain is reproducible from an Intel Mac once `requests.json` (or its sources, G6) and `capture.jsonl` are
pinned: every other piece is a deterministic host step or a native replay whose output has no addresses. A fresh
capture gives a new raw file; whether it normalizes to the same catalog is the open native check below.

Pending on the target (stock-cache 26B131, x86_64), with the packets metadata-expand prepared:

```sh
# Replay (11-20: under a minute). The packet: verify-e762ce2cceaa772a (pinned dependency-replay, REPLAY_CONTINUE=1).
sh verify-e762ce2cceaa772a/run.sh && cmp verify-e762ce2cceaa772a.result/stdout.jsonl replay.jsonl
# Fresh capture (11-20: about 30 min). The packet: capture-2d57d810e9ec69b1 (pinned witness-graph, names.tsv 402daf51).
sh capture-2d57d810e9ec69b1/run.sh
# Back on any host, with the .result folders in EXCHANGE: NEW/catalog.json from the fresh capture, to compare with
# 722085c0 (the run then stops at its own verify packet, which needs no REPLAY_CONTINUE).
METADATA_TARGET_EXCHANGE=EXCHANGE python3.14 -I -B src/cache/shared-cache/make metadata-expand \
  --cache STOCK_CACHE/dyld_shared_cache_x86_64 --catalog EMPTY_CATALOG --inventory LIBRARY_INVENTORY \
  --request-graph REQUESTS --runner src/cache/shared-cache/tools/metadata-target-runner --output NEW
```

With `METADATA_TARGET_SSH="ssh -i KEY root@ADDR"` instead of `METADATA_TARGET_EXCHANGE`, the same command sends,
runs and fetches each packet itself (`-p PORT root@127.0.0.1` for the QEMU guest).
