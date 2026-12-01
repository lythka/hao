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

Install choice (owner, 2026-11-30): the rebuild is optional and all or nothing, rebuilt by default. `hao
build-image` asks: the rebuilt family with its fold payload (`golden-gate-shared-cache-install` +
`hao-runtime-fold-catalog`), or Apple's cache with the stock payload (`hao-runtime`); the two are profiles paired by
`stock_cache`. Choosing parts of the rebuild (one fold, not another) comes later: it needs the runtime to build its
cache-bound parts (units, AOT) for the user's own family on the user's Mac.

## 2. Code every process loads that is not in the cache

dyld opens, maps and binds each of these in every process that loads it, with no prebuilt loader.

| Code | Who loads it | In 31DA2287 | Decision |
|---|---|---|---|
| HD 4000 Metal, GL and video drivers (`AppleIntelHD4000Graphics{MTL,GL,VA}Driver`, `AppleIntelIVBVA`, IntelGraphicsShared: libigc, IGIL) | INFERRED: every process that opens a Metal or GL device: WindowServer and every app that draws through Core Animation | no | candidate: the Metal driver and its four shims built, not booted (6.1); GL, VA, IGIL stay out |
| OCLP's 3802 Metal compiler (MTLCompiler, libMTLCompilerHelper, GPUCompiler 3802 libLLVM/libGPUCompiler/Impl, libMTLIntelCompilerPlugin) | `MTLCompilerService`, one process per compile job | no (Tahoe's shipped 19-provider family had these six) | candidate: built, not booted (6.1) |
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
| The lookup itself (`hao_metadata_lookup`, entered from `getLibPrespecializedMetadata`) | n/a | entry is `jmp` into it; code in `.33` | keep. The build now keeps its recipe beside the family (`swift-runtime-recipe.json`, `swift-recipe.json.gz`, hashed in `build.json`); `make swiftmeta use` passes it to `runtime-probes` |
| Objective-C class wrappers (`swift_getObjCClassMetadata`) | n/a | none: 13,220 of the 11-20 refusals stop first at one | built on the host: capture, records in the constructor-keyed table, redirect at the constructor, readback (KINDS.md). Native verification and a family with it OPEN |
| Existentials (`swift_getExistentialTypeMetadata`) | n/a | none: 16,060 of the 11-20 refusals stop first at one | built on the host as wrappers are, key encoded as KINDS.md says. Native verification and a family with it OPEN |
| Generic classes | 1,188 of Apple's 2,762 entries are generic classes, in an unrealized ObjC form | none of ours | built on the host: records in Apple's own form, realized by ObjC on first message (CLASSES.md). Refused for now: resilient superclasses, run-time-initialized chains, descriptors with compiler prespecializations, constructed witness arguments. Native verification and a family with it OPEN |
| Function types (8 entries) | n/a | none: 7,488 of the 11-20 refusals stop first at one | built on the host: a redirect per entry, scalar key words as cache offsets (KINDS.md). Native verification and a family with it OPEN |
| Tuples (`swift_getTupleTypeMetadata`) | n/a | none: 6,267 of the 11-20 refusals stop first at one | built on the host: each record is the whole 26B131 cache entry (112 bytes before the metadata, read from the binary) with its own label text (KINDS.md). Native verification and a family with it OPEN |

## 5. Guest code

On 26B131 many of Apple's programs are arm64e only and run under hao: the runtime's AOT list names 969 of them
(ControlCenter, Dock, Apps, SystemUIServer, Calendar, Books and their extensions). Their own types and classes live
in arm64 images that hao maps itself, so the x86_64 cache cannot hold them. Every guest binary is Apple's fixed code
for the OS build, identified by its code hash, so whatever the x86_64 cache computes once for all processes can be
computed once per guest binary. Key it by code hash, the x86_64 cache UUID and the runtime version, and build it at
install time, the way AOT caches already are. The pipeline's captures and generator feed these; the load hooks and
formats are hao-runtime's.

| Work done in every launch today | Precomputed form | Status |
|---|---|---|
| Translating arm64 code (JIT) | AOT caches per code hash (`aot-list`, `hao.aot.plist`) | exists: built by a job after the first boot; each process copies its code (a mapped, shared mode is present but off) |
| Mapping guest images, applying fixups and binds (`macho.c`) | a load plan per image, as dyld's prebuilt loaders | candidate; cost not measured |
| Binding guest calls to native functions | interface units (`/usr/lib/hao/if`) and a bind table per image | partly: interface units exist; the first-call check cost 4.1 s of a Control Center first open before e2b7ad9 |
| Registering guest ObjC classes with native libobjc (no preoptimization) | selector, class and category data per image | candidate |
| Guest `objc_msgSend` (5a) | inline dispatch; a record per class, selector and IMP | candidate; hao-runtime takes it after v0.0.1 |
| Walking each guest Swift descriptor and writing callback thunks (`swiftmeta.c`) | thunk tables per image | candidate |
| Instantiating guest generic metadata (1,638 of Control Center's 2,914 run-time builds; section 9) | a metadata snapshot per image, relocated at load and served through the same lookup hook as the catalog (B2); cheaper callbacks (B1) | candidate (M5) |
| Conformance lookups over registered guest records | a conformance table per image | candidate; cost not measured |
| Swift value walks across the boundary | walk tables (`swiftwalk_gen.inc`, `swiftguest_gen.inc`) | exists; generated against x86_64 cache 954AA5DE, neither stock nor 31DA2287: hao-runtime rechecks |

Measure each from launch (M2, hao's `--stats`, `hao_bridge_stats`, `hao_perf`) before building it, and build the
costly ones first.

### 5a. Guest Objective-C dispatch (validated 2026-11-30 against hao-runtime origin/main f35218a)

Every `objc_msgSend` from translated code leaves translated code (`trap_msgsend`, `src/objc.c`):

- **To a guest method:** `object_getClass` and `class_getMethodImplementation`, then translated code resumes at
  the method. No call-site cache. Dock hover sweep: 907k such exits in 19.6 s.
- **To a native method:** the same lookup, then `class_getInstanceMethod` (a method-list search) for the type
  encoding on every message, enum-argument conversion, the variadic and forwarding checks, then the bridge. Only
  the parsed signature is cached (`hao_sig`). Host figure about 380 ns a message, two thirds the encoding lookup
  (development host under Rosetta; not measured on the Intel laptop).

Two parts, in this order:
1. **A per-(class, selector, IMP) record for native targets:** encoding, parsed signature, variadic and
   forwarding results and enum-argument rule. An IMP change is a new key. It needs no knowledge of libobjc's
   internals; build and measure it first.
2. **Inline dispatch in translated code:** at each `objc_msgSend` call site, native libobjc's own cache probe (on
   26B131 x86_64: buckets at `cls+16`, mask at `cls+24`, `imp ^ cls`), then a map from IMP to translated entry.
   libobjc keeps its cache coherent through swizzles, categories and `class_addMethod`. The layout is objc4's
   private one, so the probe is enabled only by a layout check at startup and falls back to today's trap
   otherwise, never by build number alone.

## 5b. Bootstrap: no Apple-silicon builder

The rebuild must be reproducible from an Intel Mac running the target OS, with nothing that only an Apple-silicon
host provides:

- Host stages (normalize, library, generate, rebuild, readback) are Python and pinned universal helpers; arm64
  and x86_64 Python give the same bytes (`arch-gate`), with no Xcode.
- Every stage that runs x86_64 code against the target's Swift or ObjC runtime (capture, native construction,
  replay, verification) runs on an Intel Mac with the target OS, or the x86_64 QEMU guest. It never depends on
  Rosetta. Runs made on an Apple-silicon host under Rosetta are accepted only when the same step also runs on the
  target.
- Compiled helpers build for x86_64 on an Intel Mac from pinned source (`src/build`), as well as on Apple silicon.

Where each stage runs today, what it needs and the open gaps: [BOOTSTRAP.md](BOOTSTRAP.md).

## 6. Why two candidates were not built

**6.1 Graphics drivers and the Metal compiler.** On 2026-11-14 the fold-in was chosen as option B: fold the images
dyld found *overridden* on disk, and the libraries they load, to turn the override flag off. The drivers and the 3802
compiler stack are not stock cache images, so they never set the flag and fell outside B. Nothing rejected them.
Tahoe's shipped family had the six compiler libraries (`features/metal-compiler.json`). Its 42-provider
`graphics-expanded` family was built but never validated: the video drivers' open, close and lifetime behaviour
as cache images stayed open, and the feature file still says WIP. What folding them gains is load and bind time in
every graphics process, not the override flag. Measure dyld's time for those images in WindowServer and one app
(M1) before deciding.

Candidate (2026-11-30): `features/graphics-in-26B131.json`, with fold-in-26B131: Tahoe's six compiler libraries,
the HD 4000 Metal driver, its `libigdmd`, and the four shims it links (argbuf, framebuffer, planes, MetalOld
selectors). All are MH_DYLIB with no `__interpose`. Out: the VA drivers (MH_BUNDLE, which the builder refuses; a
video session opens and closes them), the GL driver and iCBE, `libIGIL-Metal` (compat's sampler-query option and
argbuf's pass wrapper read its symbol tables and local symbols), `libGPUCompilerImplLazy`, and
`libhaoMetalCompilerCompat` (its `dlsym` interposer must stay a disk image of `MTLCompilerService`). Built on a host
by the install-time command from a pre-install view of the image of record. The same views and command reproduced
31DA2287 and its 36 hashes. Result: UUID 7F58B8E6, 3,973 images and cached loaders (12 more), 48 files, Swift and
ObjC readback as 31DA2287 apart from 8 more header-infos. Read back from the family: argbuf's AIR hook finds its one
`PassManager::run` slot in the plugin's own `__DATA`, and the patch table reaches MTLCompiler 3802's `dlsym` slot for
compat's interposer. Not booted: the image recipe, measurements and checks are pending (M1).

**6.2 IMP caches.** No macOS process reads them, on either architecture (validated 2026-11-30):

- Apple's builder makes them for arm64 only (`NewSharedCacheBuilder.cpp` `estimateIMPCaches`: "Only arm64* are
  supported by the runtime"), from Apple's internal `objcOptimizations` profile.
- objc4 (tags 950 and 951.7, and main) sets `CONFIG_USE_PREOPT_CACHES 0` for every macOS target and only
  `CONFIG_USE_PREOPT_CACHES_BUILD_ONLY 1`.
- x86_64 `objc_msgSend` in the 26B131 cache loads buckets from `cls+16` and the mask from `cls+24` and compares
  `{selector, imp ^ cls}` pairs: no branch to a preoptimized lookup (FACT, disassembly).
- macOS 27's arm64e `objc_msgSend` (now in `libobjcMsgSend.dylib`) has no such branch either, although Apple's
  arm64e cache fills about 2,180 of 3,161 classes' IMP caches (FACT). They are built, not used.
- In the stock x86_64 cache and in 31DA2287, 7,239 of 7,240 classes and metaclasses of libobjc, Foundation,
  AppKit, CoreFoundation and SwiftUI point their method cache at `_objc_empty_cache` (FACT).

So filling them would gain nothing without a new libobjc. Native processes fill their method caches on first use
like every Intel Mac. The dispatch costs particular to this machine are in translated code (section 5a).

## 7. Tools: one copy per stage

`make swiftmeta STAGE` drives the stages below and writes a manifest per stage (inputs, outputs and tool source by
sha256); a stage whose tool does not exist yet refuses by name.

The copies in the Tahoe image builder are older parents of this folder (many files byte-identical, the rest from
before macOS 27's prespecialization ABI) and retire.

| Stage | Survivor | Folded in |
|---|---|---|
| capture | `swift-runtime-graph` (dtrace: complete keys and results), `swift-capture` (native constructions), `swift-live-capture` (Remote Mirror); on the target, the inventory daemon the `dev-capture` recipe ships | the research dtrace profiler's guest/native classification and libhao callback probes |
| normalize | `swift-capture` normalize | the inventory classifier and key harvester |
| library | the research metadata library, pinned as an input | the 25G332-to-26B131 keymap (already a seed) |
| generate | `metadata-expand`, `metadata-dependencies`, `metadata-reconcile`, `witness-initializers`, `swift-select`, `swift-filter`, `swift-conformance`, `prespecialization-overrides` | `catalog_graph.py` (store-only) as a subcommand, with its argument-count filter |
| rebuild | `make`, `src/build cache-builder` (`--check` makes 054f97cf and d57be3dc again, byte for byte); `make swiftmeta rebuild` reproduced 31DA2287, 36 of 36 files, on this host | |
| use | `runtime-probes`, `verify-capture`, `swift-witness` replay, `fastpaths`, `swift-coverage`, `tools/prespecialization-adoption.py`; hao-runtime keeps `make catalog-gate` | `catalog-counts --readback` (per-table counts) into the readback |

hao-runtime's `HAO_SWIFT_KEYS` stays in hao-runtime (walk lookups in translated processes, with verdicts); the
daemon sees every process. Nothing collects its records yet: dev images should set `hao_swift_keys=1` and the
harvest should take its lines.

## 8. Open checks for M1

- The override flag in Control Center, Dock, SystemUIServer and WindowServer (section 1, the 113 slots in 4).
- Prebuilt loaders and program sets taken at launch; the program pool's size (section 1).
- ObjC preoptimization valid in a process (3); conformance tables used (4); the normalized map read back (4).
- dyld time spent on the drivers and compiler libraries outside the cache (2, 6.1).
- Guest `objc_msgSend` counts by kind and time per message, Control Center and Dock (5a).
- `runtime-probes --runtime-recipe` with the kept witness-runtime recipe, then the Control Center census from launch.

## 9. Control Center coverage (first reading)

Warm ControlCenter, 30 s, three opens, every `swift_getGenericMetadata` call traced (39,954 calls, 3,384 distinct
results). Each result is classed by where its descriptor and every argument live, following arguments that are
themselves traced results. Guest metadata is anything in the arm64 images hao maps (vmmap), not only dyld's list.

| Class | Results | What covers it |
|---|---|---|
| Served from the cache | 470 | 421 by the prespecialized table (61 Apple entries, **360 catalog entries**), 49 static |
| Built; whole closure in the cache, struct or enum | 270 | the catalog, today: these keys were never captured. No built key was in the table, so nothing missed a lookup |
| Built; whole closure in the cache, generic class | 117 | the catalog: class records in Apple's form ([CLASSES.md](CLASSES.md)); the target capture recipe covers 68 distinct roots; the rest need constructed witness arguments or arguments made outside the trace |
| Built; an argument is heap metadata of unknown origin, no guest type | 646 | resolve first (below); then the catalog with more kinds |
| Built; generic class and unknown heap argument | 243 | as above, plus classes |
| Built; depends on a ControlCenter type, by descriptor or argument (alone 315, with a class 127, with unknown heap 1,082, all three 114) | 1,638 | not the x86_64 cache, by construction: a hao-side per-app answer (B2 prewarm or snapshot) |

"Unknown origin" covers 784 distinct heap arguments that no traced call made. On a warm process most are likely
generic metadata built before the trace started (INFERRED); the rest come from the runtime's other entry points
(tuples, functions, existentials, metatypes, foreign and ObjC class wrappers). A capture from launch with those
entry points traced (M2) names each one. KINDS.md ranks those kinds by what they block in the 11-20 generation
and assesses each for a prebuilt, canonical form.

`make census` reproduces this table from the 11-30 trace (every count above, and the 784). `make capture-plan` and
`tools/swiftmeta-capture.sh` make the capture from launch with every entry point and its result (README, "Census
and capture from launch"); it has not run on the target yet.

## Appendix: specific in-cache repairs (not metadata; kept so nothing is lost)

All present in 31DA2287 (FACT, every site): trackpad V3 (6), CoreRoutine console uid (2), audio console notification
(1), MPSMatrix initializer (1), Swift conformance references (17 + 30), EndpointSecurity selectors (31), code identity
carrier (4) from `golden-gate-userspace`; model gates (3) from `golden-gate-model-gates-mbp92`. Tahoe's launchd and
daemon tuning (passd, launchd disabled lists, audioaccessoryd, appplaceholdersyncd, iPhone Mirroring, SMC) is not
cache work and is tracked with the first-boot seeds.
