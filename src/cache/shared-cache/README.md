# shared-cache

Rebuilds the x86_64 dyld shared cache of macOS 27 with libraries from the disk folded in as cache images
("providers"), with the ObjC tables, Swift prespecialized metadata, patch table and code signatures regenerated for
the new image set. On a hao image, OCLP and hao replace some of the cache's libraries on disk (Metal, Wi-Fi, video
decode, multitouch, Live Text). dyld then treats those cache images as overridden: it loads the disk copies, turns off
Swift prespecialization for the processes that load them and cannot use conformance caching. Folding the replacements
into the cache removes those overrides.

The tool reads Apple's cache and libraries from the user's own image and writes a new cache family next to it. It
ships as code only: no Apple binary, cache or library is part of this repository, and the family it writes is an
Apple-derived file that stays on the user's Mac.

Whether a rebuilt family works is shown only by booting an image that installs it; a passing build and readback do not
show it.

## Requirements

- A Mac with Apple silicon or an Intel Mac, and Python 3.14 (`python3.14` on the `PATH`).
- The artifacts pinned by `llvm_disasm` and `shared_cache_*` in `pipeline/inputs/common`. The decoder and host
  serializers are universal; target probes are x86_64. Rebuilding a cache needs no Xcode or SDK.
- To produce those helper artifacts: CMake, make, the published dyld/Swift/LLVM sources, the row `llvm_toolchain`
  (clang and lld 21, universal) and the build Mac's macOS 27.2 SDK, checked against the row `macos_sdk`
  (`src/host-tools/llvm-toolchain`); no other Xcode use, on an Intel Mac or Apple silicon. Only the `witness-consumer` fixture and `witness-template` still need Xcode.
- The macOS 27 26B131 system to rebuild, mounted read-only: the System volume (or its snapshot), the OS and App
  cryptexes and the Data volume. A hao image built with `tools/hao` has all four.
- About 30 GB free: the work folder holds about 21 GB during a build (removed at the end), the family about 7 GB.

## Build

```sh
# The fold-in family: the 26 providers of features/fold-in-26B131.json, Apple's Swift entries kept,
# no prebuilt loader sets (dyld uses its just-in-time loaders).
python3.14 -I -B src/cache/shared-cache/make \
  --system SYSTEM --os OS_CRYPTEX --app APP_CRYPTEX --data DATA \
  --features fold-in-26B131 --no-swift-catalog --no-prebuilt-loaders \
  --work NEW_WORK --output NEW_FAMILY
```

`features/fold-in-26B131.json` is the fold of a release image (OCLP's Metal: its wrapper, MetalOld, the two
GPUCompiler 31001 libraries and libhelloblur); the release's `pipeline/cache-rebuild/26B131.json` names it.
`features/fold-in-metal27-26B131.json` is the same fold for an image with the opt-in pack `metal27`
(golden-gate-metal27): Metal27, its shim and the MTLCompiler 32023/32024 stand-ins instead of OCLP's wrapper, MetalOld
and libhelloblur (25 providers).

`SYSTEM`, `OS_CRYPTEX`, `APP_CRYPTEX` and `DATA` are the mount points of the image's System, OS cryptex, App
cryptex and Data volume. Instead of the four, `make IMAGE` mounts a disk image (`IMAGE` a `.img`, or a folder with
`target.img`) read-only itself; an image repository (a folder with `image.json`) is exported first with
`tools/bin/ssdimg` (`SSDIMG` names another copy). `NEW_WORK` and `NEW_FAMILY` must not exist.

Before writing, the build checks that the volumes of `NEW_WORK` and `NEW_FAMILY` have about 30 GB free (plus the
image's size when an image repository is exported into `NEW_WORK`) and stops otherwise; `SHARED_CACHE_DISK_CHECK=COMMAND` adds a site check, run as `COMMAND check --need GB --who shared-cache
--what TEXT`, whose non-zero exit stops the build too. When the family is written, `NEW_WORK/build` (the
intermediates, about 21 GB) and an exported `source.img` are removed; `--keep-work` keeps them.

A provider's bytes come from the System given, at the path its feature names. A feature file may instead name a
file outside the System for a provider (`"sources": {"NAME": {"path": FILE, "sha256": HASH}}`), for example a
library built after the image; the hash is checked before the build.

`--swift-catalog CATALOG` adds Swift prespecialized metadata from a catalog that `make swift-capture` made for the
same Mach-O build (it is captured on the target, a 26B131 x86_64 system); its entries go into libswiftCore's
pointer-keyed table next to Apple's. Without it (`--no-swift-catalog`) Apple's entries are kept as they are.

## Outputs

`NEW_FAMILY` holds:

- `dyld_shared_cache_x86_64` and its subcaches (`.01` ... `.33`), `.atlas` and `.map`: the family, signed.
- `retired-roots.txt`: the providers' install paths. The image that installs the family removes these files from
  the disk (or keeps them; then dyld still loads the disk copies).
- `provider-provenance.json`: each provider's source (system or file), install path and sha256.
- `optimizations.json`: what the readback of the final family found: images, ObjC roots and header-infos, Swift
  keys (retained and added) and relocated pointers.
- `build.json`: the generator's revision, source-content SHA256, optional checkout commit label, date, and the
  path and sha256 of every input. It names the build machine's paths; it stays with the family.

The build refuses, rather than guesses, when an input does not fit: an import no image defines, a provider outside
the given System without a pinned source, an interpose section left in the family, a table that does not read back.
The refusal names the image and symbol.

## How it works

1. **Providers.** Each provider is read from the System (or its pinned source) and laid out like a cache image.
   Every image that depended on the cache image it replaces is bound to the provider's exports; a symbol the
   provider lacks gets dyld's missing-symbol marker (a non-weak import), null (a weak import) or keeps its old
   target (an ObjC class reference whose old class bytes stay in the cache), and anything else stops the build.
2. **Interposers.** dyld ignores `__interpose` in cache images, so each interpose tuple of a provider becomes cache
   patches: every use of the original that the cache's patch table lists is retargeted to the replacement, while the
   interposer's own calls through keep the original. The section is zeroed and renamed `__ipose_applied`.
3. **Cache.** Apple's cache builder (built from dyld-1378 by `toolchain/toolchain`) lays out the new family. The ObjC
   selector, class and protocol tables, header-infos and image indexes are rebuilt for the new image set; Swift's
   prespecialized tables are rebuilt with Apple's entries kept and any catalog entries added.
4. **Readback.** The signed family is read back independently of the writer: image list, loader fields, ObjC roots
   in both dyld's and libobjc's views, every Swift key and every relocated pointer. `optimizations.json` records it.

`src/metal/live-text/interpose-check FAMILY RUNTIME` checks step 2 on a family through `ipsw`, independently of this
tool.

## Other commands

`make` takes a subcommand instead of an image as its first argument for the Swift metadata work: `swift-capture`
(prepare a capture bundle for the target, or normalize a capture into a catalog), `inventory`, `swift-select` and `swift-filter`
(list, subset and filter a catalog: `swift-filter` drops what a native replay found changed), `prespecialization-overrides` (edit libswiftCore and dyld so prespecialization stays on
with overridden images, the alternative to folding them in), `fastpaths`, `metadata-expand`, `swift-coverage` and
the probes listed in `make`. Each prints its usage with `--help`.

## Census and capture from launch

What one process asks the Swift runtime for, and what the cache serves of it. Host steps are Python; the target
needs only `/bin/sh`, `sed`, `dtrace` and `vmmap` (SIP allowing dtrace, 0x20, and task_for_pid, 0x4).

- `make capture-plan CACHE BUNDLE [--runtime-recipe RECIPE] [--seconds N]` (host) reads the installed family and
  writes a bundle: `capture.d.template` (dtrace), `profile.json`, `bundle.env` and `capture.sh`. It traces every
  metadata-producing entry point the family's libswiftCore exports, with its result: generic and prespecialized
  metadata, tuples, function types, existentials (plain and extended), metatypes and existential metatypes,
  foreign types, ObjC class wrappers, singletons, fixed arrays, opaque types and their conformances, witness tables
  and conformance queries, associated types and conformances, mangled-name lookups, and class and value metadata
  initialization. Addresses come from the family's symbols; a pure jump thunk moves the probe to its target, so
  calls from inside the runtime are seen too. Return sites are the returns at the entry's stack depth, reached by
  following direct branches, tail jumps and jump tables, never into data-in-code. The injected witness runtime's
  wrappers are entered only with its recipe (default: `swift-runtime-recipe.json` beside CACHE). `profile.json`
  names every entry point whose results cannot be read (`untraced_entries`) and every dynamic tail jump.
- `capture.sh` (target, root) binds the template to this boot's cache slide (from its own `vmmap`), starts tracing
  before the process's first request (`--mode wait`: `dtrace -W NAME`; `--mode stop`: stopped at exec, then
  grabbed; `--mode attach --pid PID` for a warm process), restarts the launchd service (`--relaunch`), and writes
  `trace.txt`, `vmmap.txt`, `images.txt` and `meta.json` (process, pid, scenario, mode, image revision, cache UUID,
  slide, OS build, SIP). `--hao-env HAO_BRIDGE_STATS` (or `HAO_SWIFT_KEYS`) sets that switch in the user's launchd
  domain for the launch and keeps hao's log lines from the capture window (`hao-process.log`). The trace checks the
  mapped cache's UUID at the bound address (`I` line). `--bind-only --template FILE` binds another template of the
  same cache, such as `runtime-probes`' `runtime.d`.
- `make census --capture DIR --family CACHE [--stock STOCK] --output OUT.json` (host) summarizes the trace and
  classes every generic result: served by the prespecialized table (Apple's entries or the catalog's) or by static
  metadata, or built: whole closure in the cache (struct or enum, or class), made from other entry points' results,
  an argument of unknown origin, or a guest type (an arm64 image hao maps, from `vmmap`). Each built key lists its
  blockers, and each heap argument the entry point that made it; `heap-unknown` is a value no traced constructor
  made (made before the trace began, or seen only through a lookup). `--trace JSON --vmmap FILE [--images FILE]`
  takes an already summarized trace (schema 1, `swift_getGenericMetadata` only, is accepted). The text report is
  written beside the JSON. Beside the Swift classes it reports the cache features the process used
  (`census_features.py`): a launch loader set in the cache for its program, images mapped from disk and any
  overridden cache image, the capture's counters of calls into dyld's selector, class, protocol, conformance and
  prespecialized tables, selector, class and protocol results inside the cache (preoptimized) or made at run time,
  Swift conformance queries, and hao's refusals for the process.

- `make census-requests --family CACHE --stock STOCK --output OUT CAPTURE...` (host) turns the built struct and enum
  keys whose whole closure is in the cache into a request graph of Apple's stock cache for `make metadata-expand
  --request-graph` (each argument a static metadata reference, or the constructor of the traced request or table
  key that made it; keys naming a folded provider are dropped with their reason). `tools/coverage-run` drives the
  whole growth from a folder of captures: census, requests, metadata-expand with the target runner (the native
  construction and replay run on the x86_64 target against the stock cache), swift-filter, a gate (the pinned
  catalog unchanged, every added record constructed and replayed natively), the builder bundle and the rebuild.
  `capture.sh --open APP --user UID` opens an app as that user once dtrace waits (process names may hold spaces).

In the pipeline driver: `make swiftmeta capture --plan CACHE --output OUT` makes the bundle (OUT/bundle),
`make swiftmeta capture --run RUN --output OUT` stores a `capture.sh` output folder with its tags from `meta.json`,
`make swiftmeta normalize --family CACHE` classes each trace with the census, and `make swiftmeta use --census RUN`
adds the census to the runtime probes. `make swiftmeta pack --rebuild REBUILD --output BUNDLE` packs a rebuilt family
for a dev image (tools/hao/src/cacheloop.py: the family as clones, the fold code, `cache-loop.json`, the `cache-loop`
launcher) with this capture bundle for it in `BUNDLE/capture`. `BUNDLE/cache-loop install`, as root from the dev
image's Recovery, puts the family into its OS cryptex with golden-gate-shared-cache's `fold_cryptex` (no image
build), and `cache-loop revert` puts the image's own back; `pipeline/swaps.py record-cache` records each in the swap
ledger. It refuses an image without the dev pack and a family made from another source cache.

On the target (hold its lock first; `TARGET` is its address):

```sh
python3.14 -I src/cache/shared-cache/make capture-plan FAMILY/dyld_shared_cache_x86_64 BUNDLE
scp -r BUNDLE root@TARGET:/private/var/root/swiftmeta-bundle
ssh root@TARGET /private/var/root/swiftmeta-bundle/capture.sh --process ControlCenter \
    --relaunch gui/501/com.apple.controlcenter --user 501 --hao-env HAO_BRIDGE_STATS \
    --scenario "cold launch" --image-rev REV --seconds 120 --out /private/var/root/swiftmeta-runs/cc-cold-1
scp -r root@TARGET:/private/var/root/swiftmeta-runs/cc-cold-1 RUNS/
python3.14 -I src/cache/shared-cache/make census --capture RUNS/cc-cold-1 \
    --family FAMILY/dyld_shared_cache_x86_64 --stock STOCK/dyld_shared_cache_x86_64 --output RUNS/cc-cold-1/census.json
```

A trace with `B` and `P` lines but no `I` line or records means `-W` enabled no probes: use `--mode stop`. If dtrace
refuses the program's size, raise `kern.dtrace.dof_maxsize`.

`runtime-probes` (catalog hit and miss per request) on the same target, with the family's runtime recipe:

```sh
python3.14 -I src/cache/shared-cache/make runtime-probes FAMILY/dyld_shared_cache_x86_64 DYLD PROBES \
    --swift-catalog CATALOG --runtime-recipe FAMILY/swift-runtime-recipe.json
# target: bind with capture.sh (or PROBES/bind-runtime-probes PROBES/runtime.d UUID PID), then trace a running process
BUNDLE/capture.sh --bind-only --template PROBES/runtime.d --out BOUND
dtrace -q -p PID -s BOUND/runtime.d -n 'tick-60s { exit(0); }' -o probes.txt 2> probes.err
# host
python3.14 -I src/cache/shared-cache/make summarize-runtime PROBES/profile.json probes.txt probes.json --stderr probes.err
```

## Verify

```sh
python3.14 -I -B -m unittest discover -s src/cache/shared-cache/tests
```

The host suite (about 470 tests, a few seconds) uses synthetic Mach-O and cache fixtures; it needs no Apple data.
Tests that need a real cache, a built toolchain or a target runtime skip unless their variables are set:
`CACHE_TOOLCHAIN` (a `toolchain/toolchain` output), `SHARED_CACHE_STORE` (a store with saved catalogs),
`SWIFT_WITNESS_RUNTIME_TOOLCHAIN`, `SWIFT_WITNESS_CONSUMER_BUNDLE`.

The fold-in build is reproducible: built from a fresh clone, with toolchains for arm64 and for x86_64, it gives the
same family byte for byte apart from `build.json` (date, commit, revision and paths).

## Validation

NEEDS VALIDATION: no family built by this revision has been booted yet. A boot of an image that installs it (a
rebuilt-cache set) is the check; a build and its readback are not.

### Recapturing a rebuilt cache

The witness recorder and the dependency replays (`tools/inline-hook.h`) follow bounded relative or absolute entry
redirects before installing a temporary hook, so a rebuilt cache's prespecialized wrapper and its fallback are
preserved. Cyclic, deep (8) or unreadable redirects refuse. `tests/inline-hook.cpp` exercises argument forwarding,
original calls and restoration on native x86_64 with the pinned Gum devkit. An inventory or saved request graph does
not need the static-analysis frontend to write its provenance. Isolated replay does not establish installed adoption.

## Licences

See the repository's [NOTICE.md](../../../NOTICE.md). The frida-gum header, Swift's Remote Mirror headers, dyld,
AvailabilityVersions and LLVM are `third_party/` submodules pinned by commit (`third_party/fetch frida-gum swift dyld
AvailabilityVersions llvm-project-21` before a producer runs); Apple's open-source headers in
`toolchain/added-source` and the patch against dyld keep their own licences, as stated in each file. Frida's licence,
which the bundle needs for the Frida-linked relocator and runtime object, is in `licenses/`. So is the APSL source
notice ([`licenses/dyld-APSL-NOTICE.txt`](licenses/dyld-APSL-NOTICE.txt)) that the generator and the three serializers,
which link dyld's code, also carry in their `__TEXT,__apsl_notice` section; the bundle has dyld's licence as
`licenses/dyld-APPLE_LICENSE`. The rest is covered by the repository's MIT license.

## Rebuild Swift conformance lookups

Cache builders can regenerate type, metadata and foreign-name lookups from the
final image sections and ObjC identities. The normal build does this before
loader finalization. Each key is checked with Apple's runtime table reader;
Python separately checks all values and duplicate chains.

```sh
# Inspect a family and emit regenerated table blobs (no cache writes).
python3.14 -I src/cache/shared-cache/make swift-conformance --cache CACHE --output NEW_DIRECTORY
# Emit a signed family from a pinned bootstrap manifest.
python3.14 -I src/cache/shared-cache/make swift-conformance --manifest MANIFEST --output NEW_DIRECTORY
```

The writer comes from its verified input row. `--writer` selects an explicit compiled
adapter. `--replay-existing` with `--cache` calibrates serialization against the
existing records instead of scanning sections.

The signed stage preserves table addresses and refuses tables larger than their
original reservations. It updates subcache UUIDs, the main UUID directory and
signatures; the normal producer subsequently rebuilds external sidecars. A stage
output alone is not a deployable artifact. Existing runtime override gates remain
in force; host lookup checks do not establish boot success or a speedup.

### Portable helpers

`llvm-disasm/llvm-disasm OUTPUT` (or `src/build llvm-disasm`) builds the universal LLVM decoder. Both Python architectures use the same verified
`llvm_disasm` row; `SHARED_CACHE_DISASM` remains an explicit override. Its artifact includes the LLVM license.

The rebuild verifies helper hashes before use. An absent row permits compilation only with `--developer-build`;
a missing or corrupt pinned file always refuses. Developer compilation also needs the relevant source toolchains
(`--toolchain` or `CACHE_TOOLCHAIN` for dyld). It never runs implicitly on an installed Mac.

| Former Xcode dependency | Replacement and input rows |
| --- | --- |
| Host C++ serializers and cache-builder objects | `helpers/helpers`; `shared_cache_generator`, `shared_cache_objc_writer`, `shared_cache_swift_table_writer`, `shared_cache_swift_conformance_writer` |
| Target C/ObjC probes, capture and reflection reader | `helpers/helpers`; `shared_cache_objc_probe`, `shared_cache_bind_runtime_probes`, `shared_cache_swift_*`, `shared_cache_witness_probe`, `shared_cache_witness_v4`, `shared_cache_witness_v5` |
| Swift/C++ witness consumer and graph/replay fixtures | `consumer-helpers/consumer-helpers`; `shared_cache_witness_consumer`, `shared_cache_witness_graph`, `shared_cache_dependency_*` |
| Per-cache witness runtime link | `shared_cache_witness_template`: Python places checked address fields and relocations, preserving the platform linker's bytes |
| Runtime relocator and target object | `runtime-helpers/runtime-helpers`; `shared_cache_relocate`, `shared_cache_runtime_object` |
| `dwarfdump --uuid` | Python reads the x86_64 Mach-O `LC_UUID` |
| `swift-demangle` | `swift-demangle/swift-demangle`; `shared_cache_swift_demangle`, a universal upstream Swift demangler |
| SDK discovery and private-framework search paths | Used only by explicit artifact producers |
| System Git shim used for build records | Python reads checkout HEAD and hashes source; `git_dirty: null` means Git cleanliness was not queried |

Profile-dependent probes read generated data files beside their executables or candidate, instead of compiling
profile values into code. `runtime-helpers/runtime-helpers` takes the two pinned Frida devkits. `consumer-helpers/consumer-helpers` takes
those target headers, a prepared Swift source toolchain, LLVM headers and the runtime object. Each producer's
`--help` lists its inputs. `helpers/helpers` takes arm64 and x86_64 outputs from `toolchain/toolchain` (which replays `toolchain/plan.json`,
what xcodebuild runs, recorded by `toolchain/xcode-plan`); the resulting
executables include the builder code, so cache rebuilding does not need its source or object tree.

`arch-gate --help` lists the explicit witness inputs. The gate rebuilds under arm64 and x86_64 Python, denies Xcode
on the x86_64 leg, and requires both UUIDs and all 36 file hashes to match the reference with no refused tool calls.
It retains commands, logs, hashes and elapsed times, then removes the generated families. This checks host output
identity; installed-image acceptance is separate. Metallib build and test tools are unchanged.

## Revisions
- r98 2026-11-30 `make swiftmeta pack`: a rebuilt family as a cache-loop bundle for a dev image (cache, fold code,
  launcher) with its census capture bundle; the family is installed from the image's Recovery, no image build.
- r97 2026-11-30 `make capture-plan` and `tools/swiftmeta-capture.sh`: a from-launch capture of every
  metadata-producing Swift runtime entry point, bound on the target with /bin/sh. `make census` classes a trace
  against the installed family. `runtime-probes` reads 26B131 dyld's 32-bit override field.
- r96 2026-11-20 Use a universal decoder and pinned serializers, probes and Swift helpers; place the witness runtime
  in Python and verify cross-host cache identity with an Xcode-denying gate. Rosetta Python is a build host.
- r95 2026-11-20 The decoder follows the process architecture: x86_64 Python (Intel or Rosetta) uses the
  llvm_disasm row, arm64 Python uses Xcode's libLTO. r94 loaded the x86_64 row on arm64 and failed 6 host tests.
- r94 2026-11-20 Build a pinned, redistributable x86_64 LLVM decoder with llvm-disasm/make. Decoding uses
  SHARED_CACHE_DISASM, then the verified llvm_disasm input row when present, then Xcode's libLTO.
- r93 2026-11-20 toolchain/make applies source.patch with --forward --batch: a DYLD_SOURCE already patched in place
  stops the build instead of being silently un-patched (patch took such hunks as reversed).
- r92 2026-11-20 tools/prespecialization-adoption.py: on a running target, checks that the Swift runtime reads the
  family's generated prespecialization map and finds entries in it.
- r91 2026-11-20 macOS 27: the witness workers (swift-witness-graph, swift-dependency-replay, swift-witness-consumer) hook through tools/inline-hook.h (frida-gum's x86 relocator and writer, a trampoline written RW then made RX) instead of GumInterceptor, whose unwind broker recursed until the stack overflowed before the first record. normalize_graph finds owned rows through an index, not a scan per reference (a 155k-constructor witness capture took hours, now minutes). dependency-replay REPLAY_CONTINUE=1 (diagnostic) lists every record whose initialization changes identity in one run; the verdict still fails on any.
- r90 2026-11-18 Folded providers' small method lists are written in the stock in-cache form (0xe000000f): types are offsets from the selector base, and their strings are copied into the selector pool, which lies in range of it. They were entry-relative (0xc000000f), and 27's libobjc reads every in-cache small list base-relative, so 13,676 methods returned other strings as their types (sharingd and WiFiAgent aborted). The assembly now reads every rewritten list back that way and refuses a method whose types differ from its source.
- r89 2026-11-18 The program loader pool reserves twice the source pool plus 4 KiB per provider class plan (was 64 KiB). The 64 KiB term reserved 196 MB for a 66,118-record Swift catalog, against a final pool of 17.9 MB. The fresh metadata region then fit no free gap within legacy_objc_root's +-2 GiB, and the build refused. A pool past its reserve is still refused (build_pool).
- r88 2026-11-18 Prebuilt loaders in 27's layout (26B131): a TLV pre-keyed flag at +0x2c bit 4, an 11-bit regionsCount, +0x26 left 0, versionHash 0x9593b355 (source.patch, read_set). The generator maps 27's 568-byte cache header. Main executables no longer get the treat-as-weak operator binds (27 resolves them at launch), and a Catalyst program takes iOSSupport twins first. A cached dylib that links nothing but names an umbrella gets that umbrella as its dependent. Regenerated from stock 262FA161: the cached set and 2375 of 2376 program sets match byte for byte (open: one weak link satisfied only by a cache alias).
- r87 2026-11-18 Regenerate Swift conformance lookups from final image sections before loader finalization; verify keys with Apple’s reader and update signatures and UUID references.
- r86 2026-11-18 No prebuilt loaders: the dylibs loader-set address is the cache base, not 0. 26B131's dyld calls validHeader on it without a null check, and 0 faulted launchd at boot; at the base it reads the header magic and falls back to JIT loaders.
- r85 2026-11-15 Disk guard: a build checks free space on its work and output volumes (and an optional site check
  command) before writing, and removes its intermediates when the family is written (`--keep-work` keeps them).
- r84 2026-11-15 First public revision: folds the on-disk replacements of a 26B131 x86_64 cache into a new signed
  family (providers, interposers as cache patches, ObjC and Swift tables, readback); the toolchain builds on Apple
  silicon and Intel from Apple's dyld-1378 and AvailabilityVersions-157.2.
