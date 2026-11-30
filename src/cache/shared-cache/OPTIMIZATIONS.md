# Shared-cache and Swift metadata optimizations: inventory (M0)

What makes every process faster through the x86_64 dyld shared cache, mechanism by mechanism: what Apple's cache
does, what the rebuilt family (31DA2287) does, and where coverage stops. Each row ends as **keep**, **merge** (becomes a
stage of the metadata pipeline: capture, normalize, library, generate, rebuild, use), **retire**, **candidate** (not
built for 27) or **n/a** (does not apply to an x86_64 macOS cache).

Verified 2026-11-30 against the dev beta image built from 88625d23 (image revision f555a7e): its install-time build
produced 31DA2287 with all 36 file hashes equal to `pipeline/cache-rebuild/26B131.json`. Stock means Apple's 26B131
x86_64 cache (262FA161). FACT means read from those caches, the image or Apple's published dyld source
(`third_party/dyld`); INFERRED means reasoned. A cache that holds an optimization does not prove a process uses it:
"used" is M1's census, and most rows are OPEN there.

The rebuild runs Apple's own cache builder (dyld-1378, `toolchain/`), so every pass that builder makes for x86_64 is
made for the rebuilt family too. The work in this folder is what the builder cannot do alone: fold providers in,
keep Apple's tables valid for the new image set, and add Swift metadata.

## 1. dyld: loading and binding (every process)

| Mechanism | Stock | 31DA2287 | Decision |
|---|---|---|---|
| Libraries in the cache instead of on disk (no file open, no per-process load or bind) | 3,945 images | 3,961: the 26 OCLP and hao replacements are folded in and gone from disk | keep |
| Override flag (`_dyld_shared_cache_some_image_overridden`) false, so Swift prespecialization and conformance tables stay valid | true on a hao image without the fold | INFERRED false: no folded image's disk copy remains (only Apple-silicon AGX drivers and dyld itself sit at cache paths) | keep; read it live (M1) |
| Prebuilt loaders for cache libraries | 8 MB set | 7 MB set, 3,961 loaders | keep; use OPEN |
| Prebuilt loader sets for programs (launch closures) | 83 MB pool | 17 MB pool | keep. OPEN: why a fifth of stock, which programs have a set, and whether dyld takes them |
| Patch table, exports trie, function variants, TLV keys, symbol tables | present | present (patch table 107 MB, as stock) | keep |
| Interposers turned into cache patches | n/a | Live Text interposers | keep |
| Stub elimination, loads-from-constants | off: Apple's builder runs them for arm64 only (`ARM64_BR26`, `adrp`) | off | n/a |
| Prewarming ranges | none (none in Apple's macOS 27 arm64e cache either) | none | n/a |

## 2. Code every process loads that is not in the cache

dyld opens, maps and binds each of these in every process that loads it, with no prebuilt loader.

| Code | Who loads it | In 31DA2287 | Decision |
|---|---|---|---|
| HD 4000 Metal, GL and video drivers (`AppleIntelHD4000Graphics{MTL,GL,VA}Driver`, `AppleIntelIVBVA`, IntelGraphicsShared: libigc, IGIL) | INFERRED: every process that opens a Metal or GL device: WindowServer and every app that draws through Core Animation | no | candidate (see 6.1) |
| OCLP's 3802 Metal compiler (MTLCompiler, libMTLCompilerHelper, GPUCompiler 3802 libLLVM/libGPUCompiler/Impl, libMTLIntelCompilerPlugin) | `MTLCompilerService`, one process per compile job | no (Tahoe's shipped 19-provider family had these six) | candidate (see 6.1) |
| hao's runtime (`/usr/lib/hao/libhao.dylib` and its companions) | every translated process | no | candidate: a cache image cannot be replaced on its own, and each runtime release would need a new cache UUID |

## 3. Objective-C runtime (every ObjC process)

| Mechanism | Stock | 31DA2287 | Decision |
|---|---|---|---|
| Selector uniquing and table | present | rebuilt for the new image set, read back in dyld's and libobjc's views | keep |
| Class and protocol tables, canonical protocols | present | rebuilt, read back | keep |
| Header-infos, image indexes, loader links | present | rebuilt, read back | keep |
| Method lists: sorted, relative, in the stock in-cache form | present | providers' lists converted (r90: 13,676 methods once had wrong types) | keep |
| Preattached categories, category transfer to providers | present | rebuilt | keep |
| Preoptimization valid in a process (libobjc trusts the tables instead of fixing classes up at load) | INFERRED off in any process with an overridden image | OPEN: not measured | keep; probe in M1 (roadmap OA8) |
| IMP caches (prebuilt per-class dispatch caches) | none: 1,009 classes, all empty | none: 1,340, all empty | n/a (see 6.2) |

## 4. Swift runtime (every Swift process)

| Mechanism | Stock | 31DA2287 | Decision |
|---|---|---|---|
| Conformance lookup tables (type, metadata and foreign-name hash tables, the `swiftOpts` root) | present | regenerated from the final image sections and checked with Apple's reader (r87) | keep; use OPEN (`fastpaths` probe) |
| Conformance scan at image load (`addImageProtocolConformanceBlockCallbackUnsafe`) | scans every image's `__swift5_proto` when the override flag is true | stock code; with the flag false it takes the precomputed-table path | keep stock. Retire Tahoe's `je`-to-`jmp` patch (unsafe if a root returns to a cache path) |
| Prespecialized generic metadata (`libswiftPrespecialized.dylib`, pointer-keyed table) | 2,762 Apple entries | 101,225 keys: Apple's kept plus 99,062 catalog records | merge: generate stage. Native adoption OPEN |
| Prespecialization switch | off when the flag is true | both reads forced on, and 113 descriptor slots nulled for CoreWiFi and WiFiPeerToPeer (`golden-gate-userspace`) | keep the switch edits as insurance; restore the 113 slots once M1 reads the flag false (both libraries are cache images now) |
| Protocol witness tables | none | 25,671 in a hao witness map; `_getWitnessTable` consults it first | merge |
| Metatypes | none | 11 in a hao metatype map (Tahoe r42) | merge |
| Conformance-normalized metadata lookups (Tahoe r73: 18,340 keys) | none | INFERRED present: 22,477 catalog records carry witness arguments; registration not read back yet | merge; read back in M1 |
| Associated witness slots initialized (fixed Tahoe's Photos crash) | n/a | readback requires zero stale slots | keep |
| The lookup itself (`hao_metadata_lookup`, entered from `getLibPrespecializedMetadata`) | n/a | entry is `jmp` into it; code in `.33` | keep. Its `recipe.json` is deleted with the build's work folder: the rebuild stage must keep it (M1 needs it) |
| Generic classes; types whose arguments are tuples, functions, existentials or other run-time-made metadata | n/a | not generated (only structs, enums and their witnesses) | candidate (M5): see section 9 |

## 5. Translated (guest) code

ControlCenter, Dock, Apps and SystemUIServer run as arm64e code under hao; their own types live in a guest image and
cannot be in the x86_64 cache. These levers belong to hao-runtime, listed here so the pipeline feeds them:

| Mechanism | Where | Decision |
|---|---|---|
| Guest-closure metadata (1,638 of Control Center's 2,914 run-time builds; section 9) | candidate B2: per-app prewarm from recorded keys; B1: cheaper native-to-guest callbacks | candidate (M5); the pipeline's captures are its input |
| AOT translation caches (`aot-list`, `hao.aot.plist`) | hao-runtime; installed on f555a7e | keep |
| Swift value walk tables (`swiftwalk_gen.inc`, `swiftguest_gen.inc`) | hao-runtime; generated against x86_64 cache 954AA5DE, neither stock nor 31DA2287 | keep; hao-runtime rechecks against 31DA2287 |
| Guest `objc_msgSend` to a native method (about 380 ns, mostly a `class_getInstanceMethod` per message) | hao-runtime (PERFORMANCE.md) | candidate: the dispatch lever x86_64 IMP caches cannot be (6.2) |

## 6. Why two candidates were not built

**6.1 Graphics drivers and the Metal compiler.** On 2026-11-14 the fold-in was chosen as option B: fold the images
dyld found *overridden* on disk, and the libraries they load, to turn the override flag off. The drivers and the 3802
compiler stack are not stock cache images, so they never set the flag and fell outside B. Nothing rejected them.
Tahoe's shipped family had the six compiler libraries (`features/metal-compiler.json`). Its 42-provider
`graphics-expanded` family was built but never validated: the video drivers' open, close and lifetime behaviour
as cache images stayed open, and the feature file still says WIP. What folding them gains is load and bind time in
every graphics process, not the override flag. Measure dyld's time for those images in WindowServer and one app
(M1) before deciding.

**6.2 IMP caches.** Apple's builder skips them for every architecture but arm64 (`NewSharedCacheBuilder.cpp`,
`estimateIMPCaches`: "Only arm64* are supported by the runtime"), and it needs Apple's internal
`objcOptimizations` profile. x86_64 libobjc's `objc_msgSend` does not read them (INFERRED from that comment). So
this is not a cache feature we left out: it would mean changing libobjc. The dispatch cost that shows on this
machine is the guest-to-native crossing (section 5).

## 7. Tools: one copy per stage

The copies in the Tahoe image builder are older parents of this folder (many files byte-identical, the rest from
before macOS 27's prespecialization ABI) and retire.

| Stage | Survivor | Folded in |
|---|---|---|
| capture | `swift-runtime-graph` (dtrace: complete keys and results), `swift-capture` (native constructions), `swift-live-capture` (Remote Mirror); on the target, the inventory daemon the `dev-capture` recipe ships | the research dtrace profiler's guest/native classification and libhao callback probes |
| normalize | `swift-capture` normalize | the inventory classifier and key harvester |
| library | the research metadata library, pinned as an input | the 25G332-to-26B131 keymap (already a seed) |
| generate | `metadata-expand`, `metadata-dependencies`, `metadata-reconcile`, `witness-initializers`, `swift-select`, `swift-filter`, `swift-conformance`, `prespecialization-overrides` | `catalog_graph.py` (store-only) as a subcommand, with its argument-count filter |
| rebuild | `make`, `src/build cache-builder` (`--check` makes 054f97cf and d57be3dc again, byte for byte) | |
| use | `runtime-probes`, `verify-capture`, `swift-witness` replay, `fastpaths`, `swift-coverage`, `tools/prespecialization-adoption.py`; hao-runtime keeps `make catalog-gate` | `catalog-counts --readback` (per-table counts) into the readback |

hao-runtime's `HAO_SWIFT_KEYS` stays in hao-runtime (walk lookups in translated processes, with verdicts); the
daemon sees every process. Nothing collects its records yet: dev images should set `hao_swift_keys=1` and the
harvest should take its lines.

## 8. Open checks for M1

- The override flag in Control Center, Dock, SystemUIServer and WindowServer (section 1, the 113 slots in 4).
- Prebuilt loaders and program sets taken at launch; the program pool's size (section 1).
- ObjC preoptimization valid in a process (3); conformance tables used (4); the normalized map read back (4).
- dyld time spent on the drivers and compiler libraries outside the cache (2, 6.1).
- `runtime-probes --runtime-recipe` with the kept witness-runtime recipe, then the Control Center census from launch.

## 9. Control Center coverage (first reading)

Warm ControlCenter, 30 s, three opens, every `swift_getGenericMetadata` call traced (39,954 calls, 3,384 distinct
results). Each result is classed by where its descriptor and every argument live, following arguments that are
themselves traced results. Guest metadata is anything in the arm64 images hao maps (vmmap), not only dyld's list.

| Class | Results | What covers it |
|---|---|---|
| Served from the cache | 470 | 421 by the prespecialized table (61 Apple entries, **360 catalog entries**), 49 static |
| Built; whole closure in the cache, struct or enum | 270 | the catalog, today: these keys were never captured. No built key was in the table, so nothing missed a lookup |
| Built; whole closure in the cache, generic class | 117 | the catalog, once the generator makes class metadata |
| Built; an argument is heap metadata of unknown origin, no guest type | 646 | resolve first (below); then the catalog with more kinds |
| Built; generic class and unknown heap argument | 243 | as above, plus classes |
| Built; depends on a ControlCenter type, by descriptor or argument (alone 315, with a class 127, with unknown heap 1,082, all three 114) | 1,638 | not the x86_64 cache, by construction: a hao-side per-app answer (B2 prewarm or snapshot) |

"Unknown origin" covers 784 distinct heap arguments that no traced call made. On a warm process most are likely
generic metadata built before the trace started (INFERRED); the rest come from the runtime's other entry points
(tuples, functions, existentials, metatypes, foreign and ObjC class wrappers). A capture from launch with those
entry points traced (M2) names each one.

## Appendix: specific in-cache repairs (not metadata; kept so nothing is lost)

All present in 31DA2287 (FACT, every site): trackpad V3 (6), CoreRoutine console uid (2), audio console notification
(1), MPSMatrix initializer (1), Swift conformance references (17 + 30), EndpointSecurity selectors (31), code identity
carrier (4) from `golden-gate-userspace`; model gates (3) from `golden-gate-model-gates-mbp92`. Tahoe's launchd and
daemon tuning (passd, launchd disabled lists, audioaccessoryd, appplaceholdersyncd, iPhone Mirroring, SMC) is not
cache work and is tracked with the first-boot seeds.
