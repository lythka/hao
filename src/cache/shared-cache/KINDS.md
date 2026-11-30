# Metadata from other runtime entry points

Swift makes some metadata through entry points other than `swift_getGenericMetadata`: tuples, function types,
existentials, metatypes, existential metatypes and Objective-C class wrappers. The catalog held none of these
before this work, so it refused every generic type that has one as an argument. This file ranks these kinds by
how many catalog keys they block. It then says, kind by kind, whether a prebuilt object can be made canonical on
26B131. Sections 3 to 6 describe the kinds built: Objective-C class wrappers, existentials, function types and
tuples.

FACT means read from the 11-20 generation record, from the 26B131 x86_64 libswiftCore bytes (in the installed
family 31DA2287 and in stock 262FA161), or from upstream Swift at the pinned commit (`third_party/swift`
caab90f7). INFERRED means reasoned.

## 1. What each kind blocks (11-20 generation)

The 11-20 catalog generation (`metadata-expand`) took 371,478 constructor requests. It included 264,404 of them,
found 6,408 compiler-provided and refused 100,666. For each refused root, the generator records the first
dependency that blocked it and that dependency's metadata kind.

| Kind (metadata kind) | Roots it blocks first | Distinct root names | Names with no other non-class blocker (INFERRED) | Distinct blocking objects |
|---|---|---|---|---|
| Existential (0x303) | 16,060 | 7,108 | ~6,980 | 4,326 |
| Objective-C class wrapper (0x305) | 13,220 | 4,683 | ~4,500 | 2,576 |
| Class (0): the classes workstream | 10,672 | 5,163 | ~4,150 | 4,662 |
| Function (0x302) | 7,488 | 3,114 | ~1,890 | 1,810 |
| Tuple (0x301) | 6,267 | 4,756 | ~3,780 | 3,774 |
| Extended existential (0x307) | 64 | 32 | 31 | 17 |
| Foreign class, foreign reference | 0 | 0 | 0 | 10 |

The worker stops at a node's first unsupported argument, so the first-blocker counts (FACT) are upper bounds on
what one kind alone unblocks. The sole-blocker column is an estimate. It is made by scanning each root's mangled
name for markers of the other kinds (with identifiers stripped) and its demangled spelling for function types.
Classes are left out of that scan because they are another workstream's. Metatypes do not appear in the table:
the generator already captures them (11 records ship in 31DA2287).

Control Center has 889 built results that are blocked only by heap arguments of unknown origin
(OPTIMIZATIONS.md section 9). The warm trace records only the pointers of those arguments, not their kinds, so
it cannot rank them. A capture from launch with these entry points traced will name them.

## 2. Feasibility on 26B131

A prebuilt object is canonical only if every path that makes its kind returns that object, and if the catalog
records that use it as an argument point at the same object. Each kind is uniqued in a libswiftCore map of its
own. The question for each kind is therefore which code writes that map. Scanning the 26B131 libswiftCore text
for RIP-relative references to each map, and for direct calls to each insertion function, gives this (FACT):

| Kind | Map | Code that touches the map | Entry points that reach the insertion |
|---|---|---|---|
| Objective-C class wrapper | `ObjCClassWrappers` | `swift_getObjCClassMetadata` only | `swift_getObjCClassMetadata`, which 16 runtime callers (casts, the demangler's `createObjCClassType`, `swift_getObjectType`, error bridging) also reach through its entry |
| Existential | `ExistentialTypes` | `swift_getExistentialTypeMetadata` only | that entry; the demangler, `_getSimpleProtocolTypeMetadata` and NSError casting call it |
| Function | `FunctionTypes` | its `getOrInsert` only | 8 entries: `swift_getFunctionTypeMetadata`, `0`, `1`, `2`, `3`, `GlobalActor`, `Differentiable`, `swift_getExtendedFunctionTypeMetadata` |
| Tuple | `TupleTypes` | `swift_getTupleTypeMetadata`, its `getOrInsert`, `swift_checkMetadataState`, `awaitSatisfyingState`, `blockOnMetadataDependency` | `swift_getTupleTypeMetadata` (`2` and `3` call it) |
| Extended existential | `ExtendedExistentialTypes` | `swift_getExtendedExistentialTypeMetadata_unique` | that entry |

The 26B131 runtime reads prespecialization data version 1.4: it has no map for these kinds (FACT: none of
upstream's `getLibPrespecialized{Function,Tuple,ObjCClassWrapper}…` lookups exist in the binary).
`swift_getObjCClassMetadata` goes straight from its Swift-class check to the map. Upstream added maps for
function types (minor version 6), tuples (7), foreign types (8) and Objective-C class wrappers (9). hao's
injected lookup supplies the same thing at the same places, as it already does for witness tables and metatypes:
a `jmp` at the constructor's entry goes to a lookup that consults a dyld pointer-hash table in the cache first,
then falls through to the relocated original. `_dyld_find_pointer_hash_table_entry` takes only keys inside the
shared cache. Each kind's key must therefore be a list of cache addresses.

**Objective-C class wrapper: built (section 3).** The key is the class alone, and an image-backed class is a
cache address. Upstream's `ObjCClassCacheEntry` fixes the wrapper's contents: value witnesses `$sBOWV`, kind 0x305
and the class. `swift_checkMetadataState` treats the kind as always complete (`forOtherMetadata`), so the
prebuilt object needs no cache entry around it.

**Existential: built (section 4).** The compiler sorts the protocol list ("a globally stable ordering"), and
the key compares the protocols by pointer; 26B131's constructor does not sort (FACT: no sort call in its body).
Objective-C protocols come from `objc_getProtocol` or from fixed-up protocol references, so they are canonical
protocol objects. The key `(classConstraint, superclass?, protocols…)` holds a scalar and a pointer that may be
null, so it is encoded: the constructor entry plus `(Any ? 1 : 0) | (superclass ? 2 : 0)` as the first word (still
a cache address, still disjoint from other constructors), then the superclass if present, then the protocol
references. A reference tagged with its low bit stays inside the cache. Static value witnesses cover Error,
`AnyObject`, opaque existentials with 0 or 1 witness tables and class existentials with up to 2. For more witness
tables the runtime builds the table on the heap; the record then carries its own copy, which is safe because
nothing compares a value-witness table's identity (INFERRED). A superclass constraint is often an Objective-C
class wrapper, which becomes another record.

**Extended existential: not built.** 64 roots. `swift_getExtendedExistentialTypeMetadata` first uniques a
non-unique shape in a second map (`ExtendedExistentialTypeShapes`), and the metadata's value witnesses come from the
shape, so a prebuilt object needs two redirects and prebuilt shapes. Not worth it at this count.

**Function: built (section 5).** 26B131 inlines the FunctionTypes insertion into all eight entries, so each entry
gets a redirect (redirecting the private insertion would depend on a private key layout). The key carries every
field the runtime's `FunctionCacheEntry::Key` compares, so a hit is exact. The flags, parameter flag words,
differentiability kind and extended flags are scalars: dyld's table accepts any key word inside the cache, so a
scalar is the cache offset `base + value`. The extended entry first normalizes `throws(Never)` and
`throws(any Error)` as the runtime does; other typed throws are never prebuilt.

**Tuple: built (section 6).** A tuple's metadata sits inside its `TupleCacheEntry`; `swift_checkMetadataState`
and `blockOnMetadataDependency` find the entry by subtracting 112 from the metadata (FACT, read from the binary by
`witness_runtime.tuple_entry_prefix`). A prebuilt tuple is therefore that whole entry: the state word (Complete,
4), one word, the embedded value-witness table and the header word pointing at it. The rehearsal checks that the
runtime's own state check reads it as complete. The second argument of `swift_getTupleTypeMetadata` is
`TupleTypeFlags` (count in the low 16 bits, NonConstantLabels above). Labels are compared as strings and name
resolution makes them on the heap, so the record carries its own copy, and the key holds the labels' length and
32-bit FNV-1a hash; the redirect compares the text before serving.

**Metatypes: the policy check is dropped.** On 26B131, `libPrespecializedImageLoaded` writes Disabled (4) into
the policy mode when a newly loaded image overrides a cache image. The shipped metatype redirect (31DA2287) serves
its table only while the mode is 2. After such a load, `swift_getMetatypeMetadata(T)` would therefore build a heap
metatype while earlier callers still hold the prebuilt one: two identities for the same type. Upstream's own rule
is that "metadata where the prespecialized table is used as a top-level cache must not be gated on
imageOverridden". On hao images the two override reads return false (`prespecialization_overrides`), so this
cannot happen there (INFERRED). `hao_metatype_lookup` now consults its table in every mode, like the wrapper and
existential redirects; the configuration keeps its policy fields, unread. This takes effect only in a family built
from this source; 31DA2287 keeps the gated redirect.

## 3. Objective-C class wrappers

- **Capture.** `swift_graph_capture_objc_wrapper` (`tools/swift-witness-graph.cpp`) is called from the
  generator's `capture()` (`tools/swift-graph.c`) next to the metatype capture. It requires an image-backed
  class, cache-backed value witnesses, and `swift_getObjCClassMetadata(class)` to return the same object. Its
  owner is the class's image. `prepare_argument` checks the same identity for exact-key replays.
- **Normalize and serialize.** `swift_kinds.py` holds the constructor-keyed kinds. Its exporter
  `objc_class_wrapper` writes a 32-byte record (address point at +16) with two relocations: `$sBOWV` and the
  class. The record's key is `[constructor entry, class]`, and the class is encoded by image, section and offset,
  never as a dependency. Parents reference the record as an owned argument. Wrappers share the
  constructor-keyed table with metatypes (the table registered as `swift_metatype_table`), because the first key
  word makes the kinds disjoint.
- **Lookup redirect.** `hao_objc_wrapper_lookup` (`tools/swift-witness-runtime.c`) is placed by
  `witness_runtime.recipe(..., objc_wrappers=True)` at `swift_getObjCClassMetadata`. It looks the class up in
  the table and otherwise calls the relocated original. It has no policy fields: a wrapper must keep its identity
  for the life of the process.
- **Readback.** The installed readback (`swift_installed.records`) requires kind 0x305 and the class at +8. The
  final-family check counts the whole constructor-keyed table. Native replay (`tools/swift-dependency-replay.cpp`,
  record kind 3) checks the constructor's identity, the name round trip through the demangler, and
  `swift_getObjCClassFromMetadata`. A runtime replay also checks that the wrapper is still served with the mode
  forced to Disabled. `replay_summary` refuses an incomplete `objc_wrapper_summary`.
- **Tests.** `tests/test_objc_wrapper_graph.py` uses fixtures. With `SWIFT_WITNESS_RUNTIME_TOOLCHAIN` set it also
  compiles the redirect, and with `SWIFT_RUNTIME_TEST_CACHE` set it relocates the entry of a real 26B131 family.
  `tests/swift-exact-dependencies.c` checks the replay identity.

## 4. Existentials

- **Capture.** `swift_graph_capture_existential` (`tools/swift-witness-graph.cpp`) requires image-backed
  protocol references (pointer part), the constructor to return the same object for the same arguments, and a
  captured superclass when it is not image-backed. A heap value-witness table is exported for copying when every
  witness function is image-backed. `prepare_argument` re-checks the identity.
- **Records.** `swift_kinds.existential` writes the metadata (kind, flags and count word, superclass, protocols)
  with an optional value-witness copy after it, in the constructor-keyed table under the encoded key.
- **Lookup redirect.** `hao_existential_lookup` at `swift_getExistentialTypeMetadata` builds the same key from its
  arguments (at most 63 words after the first, dyld's limit) and otherwise calls the relocated original. No
  policy fields. Any and `AnyObject` never reach the table.
- **Readback and replay.** The installed readback requires kind 0x303 and the trailing words equal to the key.
  Replay record kind 4 checks constructor identity, the name round trip and the flags, superclass and protocols
  read back from the metadata; a runtime replay also serves it with the mode disabled.
- **Limit seen in the rehearsal.** Under Rosetta, roots whose existential names an Objective-C protocol were
  refused because the protocol object `objc_getProtocol` returned was not inside an image (45 of 320 resolved
  roots). Whether the target process uses the cache's preoptimized protocols decides this there; it is the open
  ObjC preoptimization check of OPTIMIZATIONS.md section 3.

## 5. Function types

- **Capture.** `swift_graph_capture_function` checks identity through `swift_getExtendedFunctionTypeMetadata`
  (it takes every field), refuses typed throws and heap value witnesses, captures result, parameters and global
  actor as edges, and exports the metadata's whole extent.
- **Records.** `swift_kinds.function_type` reads the trailing objects (`function_layout`), builds the key
  (`{'scalar': value}` words decode to `base + value`) and relocates result, parameters and global actor.
- **Redirects.** `hao_function{,0,1,2,3,_differentiable,_global_actor,_extended}_lookup`, one per entry, all keyed
  on the `swift_getFunctionTypeMetadata` entry. The runtime code reservation is now 16 KiB: the linked runtime
  is two pages and every redirect adds a relocated entry.
- **Replay (kind 5).** Identity, the name round trip, and every other entry that can express the type returns the
  same object.

## 6. Tuples

- **Capture.** `swift_graph_capture_tuple` requires the entry state Complete with no other bits, the value
  witnesses embedded at entry + 16, image-backed witness functions, and the constructor and
  `swift_checkMetadataState` both returning the object; it exports the entry from metadata − 112 and the label text.
- **Records.** `swift_kinds.tuple_type`: the entry, the metadata and the label copy; address point 112.
  `witness_runtime.recipe(tuples=True)` refuses a runtime whose profiled entry prefix differs.
- **Redirect.** `hao_tuple_lookup` (swiftcall, returns a metadata response, Complete) at `swift_getTupleTypeMetadata`.
- **Replay (kind 6).** Identity, the runtime's state check on the prebuilt entry, the name round trip.

**Imported types in replays.** An imported (foreign) type has one canonical metadata per process, chosen among
duplicate image templates by load order. When the replaying process chose another template, building a function
type or tuple by name gives a different, equally valid key. The replays accept exactly that difference (both
native APIs agree the recorded argument stands for the resolved one) and count it as `argument_aliases`.

## 7. What a family needs before it carries these kinds

The pinned runtime object, witness template, witness-graph worker and replay helpers predate these redirects.
`witness_runtime.recipe` refuses an object without the redirect a kind needs. Rebuild `runtime-helpers` and
`consumer-helpers` from this source and pin them. Then capture on the target and generate a catalog. The new
family has a new UUID, so it goes in by agreement with the runtime lane (OPTIMIZATIONS.md section 4).

## 8. Native verification (Intel target running 26B131)

Prepare both bundles on any host. Run each on the target with the explicit local adapter
`tools/metadata-local-runner`:

```sh
# 1. capture bundle: names.tsv from a generic-values recipe of the roots to unblock, plus the witness-graph worker
python3.14 -I -B src/cache/shared-cache/make swift-capture FAMILY RECIPE.json CAPTURE --prepare-only --base-catalog CATALOG
cp WITNESS_GRAPH_WORKER CAPTURE/swift-capture
#    on the target:
tools/metadata-local-runner capture CAPTURE > capture.jsonl 2> capture.stderr
# 2. normalize (wrappers, existentials, function types and tuples become records), allocate, build the replay
python3.14 -I -B src/cache/shared-cache/make swift-capture FAMILY RECIPE.json OUT --captured capture.jsonl --base-catalog CATALOG
python3.14 -I -B src/cache/shared-cache/make swift-witness graph-materialize FAMILY OUT/catalog.json ALLOC --address ADDRESS
python3.14 -I -B src/cache/shared-cache/make swift-witness graph-replay-prepare ALLOC OUT/catalog.json TOOLCHAIN DEVKIT VERIFY --llvm LLVM
#    on the target:
tools/metadata-local-runner verify VERIFY > verification.jsonl
# 3. verdict: every record resolved, named and read back
python3.14 -I -B src/cache/shared-cache/make swift-witness graph-replay-summarize ALLOC/allocation.json verification.jsonl summary.json
```

On the development host the same chain ran under Rosetta against stock 262FA161, with 150 roots that the 11-20
generation had refused because of a wrapper. 82 roots were included and 60 wrappers were exported. The replay
completed with 0 failures, and all 60 wrappers resolved and read back. The runtime replay served the wrappers
with the mode disabled. A second rehearsal took 400 roots the 11-20 generation had refused because of an
existential: 320 resolved, 246 were included, with 117 existential, 13 metatype and 380 generic records; replay
0 failures, all 117 existentials resolved by name with their layout read back, and the runtime replay served
existentials and metatypes with the mode disabled. With the merged worker, 400 roots refused at a function type
gave 73 function records (all eight entries agree; one imported-type alias) and 400 refused at a tuple gave 239
tuple records whose entries the runtime's own state check reads as complete; both replays had 0 failures and
served every kind with the mode disabled. These runs are development rehearsals; the target run is the proof.
