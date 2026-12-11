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
  (`release/host-tools/llvm-toolchain`); no other Xcode use, on an Intel Mac or Apple silicon. Only the `witness-consumer` fixture and `witness-template` still need Xcode.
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

`--swift-catalog CATALOG` adds Swift prespecialized metadata from a catalog (row `swift_metadata_catalog`: the binary catalog of CATALOG-FORMAT.md, which `release/build/build cache-builder` converts from the JSON `make swift-filter` makes of the recorder's rows; the user-path builder reads only the binary, this command also the JSON) for the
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

`make` takes a subcommand instead of an image as its first argument: `swift-filter` (drop from a catalog what a
native replay found changed, and everything that refers to it), `guest-region` (the guest-record region file for an
installed family; `--class-records` packs generic class records, for a runtime that admits them; its report, version
2, gives per catalog why each record is left out and names each missing dependency by portable identity, below),
`swift-conformance`, `witness-initializers`, `prespecialization-overrides` (edit libswiftCore and
dyld so prespecialization stays on with overridden images, the alternative to folding them in), `swift-discover`,
and the runtime probes (`runtime-probes`, `summarize-runtime`, `verify-capture`). Each prints its usage with `--help`.

`provider-abi` checks the Swift metadata provider ABI this producer shares with hao-runtime: the vendored
`tools/hao/swmd_provider.{h,c}` (compiled into the witness runtime) and the region, region file, graph-entry header
and sidecar layouts `dyld_rebuild/guest_region.py` writes must equal the runtime's, as recorded field by field
(offsets, sizes, macros, prototypes, function bodies; comments are not ABI) in `tools/hao/runtime-abi.json`.
`pipeline/ci` runs it (check `provider-abi`) and fails naming each differing field. When hao-runtime changes one of
those files, compare with `make provider-abi --runtime CHECKOUT --ref REF`, update the vendored copy or
guest_region.py, then record the new runtime with `--write` in the same commit.

## Census, capture and native verification

The Swift metadata recorder (capture from launch, census, request graphs, expansion, and the native construction
and replay that verify each record on an x86_64 Mac) is private. This producer consumes its pinned outputs only:
the rows `swift_catalog_expanded`, `swift_catalog_allocation` and `swift_catalog_replay`, which `make swift-filter`
(run by `release/build/build cache-builder`) turns into `swift_metadata_catalog`, and guest catalogs for `--swift-guest-catalog`
and `make guest-region`. Types whose images only a Mac Catalyst process loads (the `/System/iOSSupport` frameworks
of Weather, Maps and the other Catalyst apps) are replayed in a Catalyst process: their layout and replay are the
rows `swift_catalog_allocation_maccatalyst` and `swift_catalog_replay_maccatalyst` (both or neither), passed to
`make swift-filter --partition`; a record is kept only when every replay holding it passed it.

Guest catalogs may carry parameter-pack records (`metadata-pack`, `witness-pack`; hao-runtime docs/swift-metadata.md,
"Parameter packs"): a pack generic's key keeps Swift's argument layout, its shape-class lengths as `count` words and
each pack argument as the pack record. Only `make guest-region --pack-records` (spec key `guest_pack_records` for
`pipeline/guest-region`) carries them, for a runtime that reads version 3: a pack only for a record that names it,
the entry as graph version 3, the region as record version 3. Otherwise packs and what names them are left out and
the region stays version 2, byte for byte. Native (cache) pack records are not produced: Swift's pack uniquing table
lives in each process.

`make guest-region` prints its report on stdout (`pipeline/guest-region` keeps it as `report.json` beside the region
file). Version 2 keeps the counts of version 1 (`records`, `selected`, `left_out`, `classes`, `bytes`,
`native_images`) and adds, per catalog (`dyld_rebuild/guest_records.left_out_report`):

- `left_out_by_reason`: every left-out record once, by its first reason: `native-only` (nothing in it depends on the
  app: the native catalog's to prebuild), `unsupported kind`, `packs off`, `classes off`, `native key` (contents
  depend on the app, the key does not), `owned with addend`, `owned record missing`, `another app`, `unnamed cache
  object` (a source-cache offset no native catalog row names), `catalog record not installed`, `pack not named`, or
  `dependent` (left out only because a record it owns is);
- `missing`: the root causes, each by portable identity (a native-only record: kind, mangled name, key in image,
  catalog and record references, and its id in the catalog; a cache object: cache UUID, offset and the records
  naming it; a catalog record: its identity; a record the region cannot carry: kind, name, reason), with `blocks`
  (left-out records it keeps out), `blocks_app` (those whose key depends on the app), `only`/`only_app` (those it
  alone keeps out). Native-only records that keep nothing out are only counted;
- `left_out_records`: `[record id, reason, [indices into missing]]` for every left-out record that is not
  native-only.

The private recorder's metadata loop turns the native-only roots into native requests (dependency closure).

`runtime-probes` (catalog hit and miss per request) on the same target, with the family's runtime recipe:

```sh
python3.14 -I src/cache/shared-cache/make runtime-probes FAMILY/dyld_shared_cache_x86_64 DYLD PROBES \
    --swift-catalog CATALOG --runtime-recipe FAMILY/swift-runtime-recipe.json
# target: bind to this boot's cache slide, then trace a running process
PROBES/bind-runtime-probes PROBES/runtime.d UUID PID > runtime.bound.d
dtrace -q -p PID -s runtime.bound.d -n 'tick-60s { exit(0); }' -o probes.txt 2> probes.err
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
`SWIFT_WITNESS_RUNTIME_TOOLCHAIN`.

The fold-in build is reproducible: built from a fresh clone, with toolchains for arm64 and for x86_64, it gives the
same family byte for byte apart from `build.json` (date, commit, revision and paths).

## Validation

NEEDS VALIDATION: no family built by this revision has been booted yet. A boot of an image that installs it (a
rebuilt-cache set) is the check; a build and its readback are not.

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

`llvm-disasm/llvm-disasm OUTPUT` (or `release/build/build llvm-disasm`) builds the universal LLVM decoder. Both Python architectures use the same verified
`llvm_disasm` row; `SHARED_CACHE_DISASM` remains an explicit override. Its artifact includes the LLVM license.

The rebuild verifies helper hashes before use. An absent row permits compilation only with `--developer-build`;
a missing or corrupt pinned file always refuses. Developer compilation also needs the relevant source toolchains
(`--toolchain` or `CACHE_TOOLCHAIN` for dyld). It never runs implicitly on an installed Mac.

| Former Xcode dependency | Replacement and input rows |
| --- | --- |
| Host C++ serializers and cache-builder objects | `helpers/helpers`; `shared_cache_generator`, `shared_cache_objc_writer`, `shared_cache_swift_table_writer`, `shared_cache_swift_conformance_writer` |
| Target C/ObjC probes | `helpers/helpers`; `shared_cache_objc_probe`, `shared_cache_bind_runtime_probes`, `shared_cache_swift_conformance_probe` |
| Per-cache witness runtime link | `shared_cache_witness_template`: Python places checked address fields and relocations, preserving the platform linker's bytes |
| Runtime relocator and target object | `runtime-helpers/runtime-helpers`; `shared_cache_relocate`, `shared_cache_runtime_object` |
| `dwarfdump --uuid` | Python reads the x86_64 Mach-O `LC_UUID` |
| `swift-demangle` | `swift-demangle/swift-demangle`; `shared_cache_swift_demangle`, a universal upstream Swift demangler |
| SDK discovery and private-framework search paths | Used only by explicit artifact producers |
| System Git shim used for build records | Python reads checkout HEAD and hashes source; `git_dirty: null` means Git cleanliness was not queried |

Profile-dependent probes read generated data files beside their executables or candidate, instead of compiling
profile values into code. `runtime-helpers/runtime-helpers` takes the two pinned Frida devkits. Each producer's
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
