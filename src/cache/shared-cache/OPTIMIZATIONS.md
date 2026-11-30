# Shared-cache and Swift metadata optimizations: inventory (M0)

Every optimization the Tahoe (25G) and Golden Gate (26B131) images made in or around the x86_64 dyld shared cache,
with where it lives, whether the shipped cache has it, and what becomes of it in the one metadata pipeline
(capture, normalize, library, generate, rebuild, use). Each row ends as **keep** (one owner, one copy), **merge**
(becomes a pipeline stage), **retire** (with the reason), or **candidate** (not built for 27 yet).

Verified 2026-11-30 against the dev beta image built from 88625d23 (image revision f555a7e), whose install-time
build produced the release family: cache UUID 31DA2287, all 36 file hashes equal to `pipeline/cache-rebuild/26B131.json`.
Checks read the installed family, the image's System and Data volumes (read-only) and the build record. FACT means
read or measured that way; INFERRED means reasoned from code or documents. A host check is not proof of runtime use:
"used at run time" is M1's census, and most rows say OPEN there.

## 1. In the cache

| # | Optimization | Where it is made | 31DA2287 (FACT unless marked) | Decision |
|---|---|---|---|---|
| 1 | **Provider fold-in**: OCLP's and hao's replacements of cache images become cache images (Metal, MetalOld, 9 Wi-Fi images, AppleGVA/Core, MultitouchHID, libsystem_kernel/platform/pthread, 2 GPUCompiler libraries, 6 Live Text libraries, libhelloblur) | `features/fold-in-26B131.json`; built by `golden-gate-shared-cache-install`, installed by `golden-gate-shared-cache`'s fold | 26 providers in the installed record; none of them left on System | keep |
| 2 | **Graphics expanded fold** (Tahoe's 42-provider family): HD 4000 GL/Metal/VA drivers, IntelGraphicsShared (libigc, IGIL), GPUCompiler 3802 and 31001, MTLCompiler | `features/graphics-expanded.json`, `metal-compiler.json` (state: WIP, not ported) | not in the family: these load from disk with just-in-time loaders | candidate: no override cost (not stock cache images), only dyld load and bind time for Metal processes |
| 3 | **Interposers as cache patches** (dyld ignores `__interpose` in cache images) | producer step 2 | in (Live Text); `src/metal/live-text/interpose-check` checks it | keep |
| 4 | **Patch table** regenerated for the new image set | producer | 107 MB, as stock | keep |
| 5 | **ObjC tables**: selector, class and protocol perfect hashes; header-infos; image indexes; provider method lists in the stock in-cache form (r90); canonical protocols; category transfer and preattached categories; dyld and libobjc roots | producer (`objc_*`, `image_indexes`) | rebuilt and read back on every build (the build refuses otherwise) | keep. Runtime use (libobjc's preoptimization valid in a process) is OPEN: M1 adds a probe |
| 6 | **ObjC IMP caches** (prebuilt method dispatch caches) | none | stock x86_64 cache: 1,009 classes, every cache empty; family: 1,340, every cache empty | candidate (new path): Apple does not fill them for this cache, so nothing is lost; filling them is new work |
| 7 | **Prebuilt loaders**: dylib loader set and program loader pool | `loader_generation`, `program_pool` (r88/r89) | **on**: 3,961 cached loaders (3.08 MB), loader set 7 MB, program pool 17 MB (stock: 8 MB and 83 MB) | keep. OPEN: why the program pool is a fifth of stock's (r88 matched 2,375 of 2,376 program sets) and whether dyld takes them at launch |
| 8 | **Swift conformance lookups** (type, metadata and foreign-name tables) regenerated from the final sections (r87) | producer, `swift_conformance` | ran in the build ("Rebuild Swift conformance lookups") | keep. Use at run time OPEN (`fastpaths` probe) |
| 9 | **Swift conformance references** repaired for the 26B131 cache | `golden-gate-userspace` edit specs `cache-03`, `cache-06` (`swift-conformance-types`) | 17 + 30 sites present | keep |
| 10 | **Prespecialization switch**: the two reads of `_dyld_shared_cache_some_image_overridden()` become `xor eax,eax`; 113 descriptor-map slots nulled (111 CoreWiFi, 2 WiFiPeerToPeer) | `golden-gate-userspace` (`src/prespecialization-26B131.json`); the rebuild carries the edited source cache | 2 + 113 sites present | keep for now. With the fold-in the flag should read false anyway, and CoreWiFi and WiFiPeerToPeer are now cache images, so the 113 nulled slots send valid entries to the slow path. Retire the slot edits once M1 reads the flag false live |
| 11 | **Conformance-scan patch** (Tahoe): `je` to `jmp` after the override check in `addImageProtocolConformanceBlockCallbackUnsafe` (Tahoe: first Control Center open 2.655 to 1.158 s, one trial) | Tahoe recipe `swift-conformance`; not ported | stock `je` at 0x7ff80376b82d | retire: with the flag false the stock `je` already takes the precomputed-table path. Unsafe if a root returns to a cache path (dyld's table has 452 rows naming CoreWiFi). Confirm the flag in M1 |
| 12 | **Prespecialized metadata catalog**: 99,062 records (11 metatypes), 25,671 protocol witnesses | rows `swift_catalog_expanded` (from `metadata-expand`), `swift_catalog_allocation`, `swift_catalog_replay`; `make swift-filter` makes `swift_metadata_catalog` | the table holds 101,225 keys (stock 2,762, every Apple entry kept). `src/build cache-builder --check` makes 054f97cf and the builder bundle d57be3dc again, byte for byte | merge: generate stage. OPEN: reproducing the expanded catalog (722085c0) from its inputs (M3 gate); native adoption |
| 13 | **Injected witness runtime**: `_getWitnessTable` redirect, `getLibPrespecializedMetadata` entry replaced by a jump to `hao_metadata_lookup` | `tools/swift-witness-runtime.c`, `witness_runtime.py` | entry bytes `e9 7b 00 c3 5e` (stock `55 48 89 e5`); code blob in `.33` | keep. Its `recipe.json` is written under the build's work folder and deleted with it: the pipeline must keep it (M1 needs it for `runtime-probes`) |
| 14 | **Metatype map** (Tahoe r42) | `witness_runtime` metatype family | 11 metatype records in the catalog | merge |
| 15 | **Conformance-normalized metadata map** (Tahoe r73; Tahoe shipped 18,340 keys) | `witness_runtime` metadata family | 22,477 catalog records carry witness arguments; the map's registration is not read back yet (INFERRED present) | merge; read back in M1 |
| 16 | **Witness initializers** (associated witness slots restored to their initializers; fixed Tahoe's Photos crash) | `witness-initializers`; readback audit | the readback requires zero stale slots | keep |
| 17 | **Other in-cache repairs** (not metadata, listed so nothing is lost): trackpad V3 (6 sites), CoreRoutine console uid (2), audio console notification (1; Tahoe's `audiomxd-quiet`), MPSMatrix initializer (1), EndpointSecurity selectors (31), code identity carrier (4), model gates (3) | `golden-gate-userspace` `cache-*.json`; `golden-gate-model-gates-mbp92` | every site present | keep |
| 18 | **Integrity, not speed**: TPRO regions, function variants, slide chains, code signatures, `.map`/`.atlas` | producer and readback | preserved and checked | keep |

## 2. Around the cache

| # | Optimization | Where | f555a7e | Decision |
|---|---|---|---|---|
| 19 | Swift value fast paths, Optional witness repair | hao-runtime `src/swiftvalue.c`; `make catalog-gate` | runtime 497f126 | keep in hao-runtime; catalog entries must keep libswiftCore's Optional witnesses |
| 20 | Walk facts and guest tables (`swiftwalk_gen.inc`, `swiftguest_gen.inc`) | hao-runtime, `generated.lock` | generated against x86_64 cache **954AA5DE**, which is neither stock 262FA161 nor 31DA2287 | keep; hao-runtime checks them against 31DA2287 |
| 21 | AOT caches (`aot-list`, `hao.aot.plist`) | hao-runtime, `hao-runtime-fold-catalog` | installed | keep (guest code speed, orthogonal) |
| 22 | First-boot caches: launchd warm, font registry, icon, shader, user seed, user template | recipes `golden-gate-*` | all six ran | keep |
| 23 | MobileAssets, wallpaper export (status product); root LaunchServices (experiment) | `golden-gate-mobile-assets`, `-wallpaper-export`, `-root-launchservices` (opt-in pack `os-extras`) | not in the beta sets | keep; decide whether the beta takes the two product recipes |

## 3. Tahoe tuning not yet ported

| Tahoe recipe | Measured reason (25G) | On 26B131 | Decision |
|---|---|---|---|
| kernelmanager-helper-warm | 5.31 s queue wait | in `golden-gate-launchd-warm` | keep (ported) |
| audiomxd-quiet | | row 17 | keep (ported) |
| passd-warmup | Terms pane waited 33.4 s on passd's AppleSSE retries; 1.6 s with the poke | passd present; `golden-gate-user-seed` has no poke | measure on 27, then port into user-seed |
| launchd-tuning | icon renders 1631 to 209; about 60 CPU-s of Setup-account agents; KDC 9 to 12 s | only 3 labels disabled by `golden-gate-unsupported-daemons`; no per-user lists, no `krb5kdc` | port selectively after measuring |
| audioaccessoryd-backoff | 12,540 retries per daemon in 60 s; coreaudiod 21 CPU-s | binary has both log strings | measure first |
| appplaceholdersyncd-off | 6 icon-cache purges in one boot | agent present, enabled | port (`plist.set`, LaunchAgent) |
| hide-iphone-mirroring | app that cannot work shown in Dock and search | app, 3 Dock plists, 40 searchTerms files | port |
| smc-notification-lock | one Tahoe deadlock; its r2 hung the kernel | AppleSMC unmodified | not now; no report on 27 |
| swift-conformance | row 11 | | retire |

## 4. Tools: one copy per job

The copies in the Tahoe image builder are older parents of `src/cache/shared-cache` (many byte-identical; the rest
predate the prespecialization ABI of macOS 27) and retire. The survivors:

| Stage | Survivor | Also folded in |
|---|---|---|
| capture | `swift-runtime-graph` (dtrace, complete keys and results), `swift-capture` (native constructions), `swift-live-capture` (Remote Mirror); on the target the inventory daemon shipped by `dev-capture` | the research dtrace profiler's guest-vs-native classification and libhao callback probes |
| normalize | `swift-capture` normalize | the inventory classifier and key harvester (the library's intake) |
| library | the research metadata library, pinned as an input | the 25G332 to 26B131 keymap, already merged as a seed |
| generate | `metadata-expand`, `metadata-dependencies`, `metadata-reconcile`, `witness-initializers`, `swift-select`, `swift-filter`, `swift-conformance`, `prespecialization-overrides` | `catalog_graph.py` (a store-only script) becomes a subcommand, with its argument-count filter |
| rebuild | `make` (producer), `src/build cache-builder` | |
| use | `runtime-probes`, `verify-capture`, `swift-witness` replay, `fastpaths`, `swift-coverage`, `tools/prespecialization-adoption.py`; hao-runtime `make catalog-gate` stays in hao-runtime | `catalog-counts --readback` (per-table counts against `optimizations.json`) becomes part of the readback |

hao-runtime's `HAO_SWIFT_KEYS` recorder stays in hao-runtime: it sees only the types the value walk looks up, in
translated processes, with their walk verdict; the daemon sees every process. Nothing collects its records yet:
the dev pack should set `hao_swift_keys=1` and the harvest should take its lines.

## 5. Open checks this inventory hands to M1

- Override flag false in Control Center, Dock and SystemUIServer (decides rows 10 and 11).
- Prebuilt loaders taken at launch; the program pool's size against stock (row 7).
- ObjC preoptimization valid in a process (row 5); conformance tables used (row 8).
- The normalized map's registration read back (row 15).
- `runtime-probes --runtime-recipe` with the kept witness-runtime recipe (row 13); then the Control Center census.
