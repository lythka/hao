# Swift metadata in a translated process

How Swift type metadata, witness tables and conformances work when an ARM64 program runs under hao against the
native x86_64 Swift runtime, what a metadata request costs, and how prespecialized metadata in the shared cache
applies. Code paths are in this repository; the boundary itself is described in [architecture](architecture.md).

## One Swift runtime

A translated process has one Swift runtime, the native x86_64 `libswiftCore` from the shared cache. hao does not
translate it and keeps no ARM copy of it.

- **Guest records are registered with it.** dyld never loads a guest image, so the native runtime would not see
  its Swift sections. `src/bridge/swift/swift.c` hands each guest image's `__swift5_protos`, `__swift5_types` and
  `__swift5_proto` records to the runtime's registration entry points, the same ones static linking uses. The
  records are relative pointers and stay valid wherever the image is mapped.
- **Where metadata lives.**
  - The native runtime builds the metadata it instantiates: generic and resilient types, a guest's included, from
    the guest's patterns, plus singleton and foreign initialization.
  - Metadata the compiler emitted statically (a non-generic guest type's metadata, its value witness table, its
    witness table patterns) stays in the guest image's data, and the native runtime reads it there.
  - Both use the 64-bit Swift metadata layout, which is the same on ARM64 and x86_64. What differs is the layout
    of some values (extra inhabitants, multi-payload enum tags, Optional over a guest enum), which
    `src/bridge/swift/swiftvalue.c` and `src/bridge/swift/swiftvalue/` convert at the boundary.
- **Lookups are native.** Type lookup by mangled name, conformance lookup and generic instantiation all run in
  the native runtime, for requests from both sides.

## Guest functions that metadata names

Swift metadata names functions through 32-bit relative pointers inside the guest image:
- type metadata accessors;
- the instantiation and completion functions of generic metadata patterns, and singleton/foreign initialization;
- generic witness-table instantiators and resilient witnesses;
- associated type and conformance accessors, and symbolic references to accessor functions in mangled names;
- layout-string functions;
- class vtable and override entries;
- the `@main` entry point.
The native runtime calls these directly. A relative pointer cannot reach hao's code cache, which can lie anywhere
in the address space.

Before an image's records are registered, `src/bridge/swift/swiftmeta.c` walks the metadata ABI from each descriptor. It
rewrites every such field whose target is a function start in the same image (`LC_FUNCTION_STARTS`) to point at
a thunk in an island mapped within ±2 GB of the image. Absolute slots (value witness tables, witness table
patterns) get a plain thunk address instead. A call through either enters the guest through the callback bridge
like any other native-to-guest call.

Kinds whose signature the metadata ABI fixes get exact entries (`swiftmeta.c`, `kinds`):
- metadata accessors and prespecialized accessors;
- instantiation and completion functions, and witness-table instantiators;
- destroyers and resilient-class relocation;
- symbolic-reference functions, enum-tag and layout-string accessors;
- value witnesses.
Witnesses and vtable entries get the signature of their protocol requirement or method where one is known.

Two kinds of field keep the fault path, and both are counted: a field the walk cannot resolve is left alone, and
so is a field whose island cannot be placed within 2 GB (logged). A call through such a field reaches the
non-executable guest page and takes the fault path. That path converts the arguments the same way, at the cost of
a kernel round trip.

## Witness tables and conformances

A guest conformance is registered like any other. When the native runtime instantiates a witness table for it,
the table's slots are entry points of the guest's witnesses (island entries for relative witnesses, thunks for
the pattern's absolute slots), so native protocol dispatch (SwiftUI calling a
guest view's `body`, a value witness copying a guest value) enters translated code through the bridge.
Conformances of native types to native protocols never leave native code.

## What a metadata request costs

A generic metadata request (`swift_getGenericMetadata` and the other metadata entry points) is a native call.
Its cost depends on who makes it, and on whether the type's closure (the generic type and every type argument,
recursively) lies entirely in the native shared cache or includes a guest-defined type:

| Requester | Closure | Already instantiated (hit) | First request (miss) |
|---|---|---|---|
| native framework | shared cache only | native lookup | native instantiation |
| native framework | includes a guest type | native lookup | native instantiation + callbacks into guest accessors and instantiation functions |
| guest code | shared cache only | one guest-to-native call + native lookup | one guest-to-native call + native instantiation |
| guest code | includes a guest type | one guest-to-native call + native lookup | one guest-to-native call + native instantiation + callbacks |

- A hit re-requests a type that already exists. UI code makes many more hits than misses, so the per-call
  crossing for guest requesters matters on warm paths.
- A miss on a guest closure is where hao costs more than a native process. Each guest accessor, instantiation
  function or witness-table instantiator the runtime calls is a native-to-guest callback that then runs
  translated code.
- The split between the four rows depends on the program. It has not been measured on Intel hardware; this
  page gives the structure, not numbers.

## Prespecialized metadata

### Persistent guest metadata

The runtime has no metadata recorder and no captured-call replay. Persistent
guest metadata comes only from the shared-cache family: a guest-record region
holds one entry per application build, either in `<cache UUID>.region` or,
when no such file exists, inside the cache family itself. The file is read from
the first of `/Library/Apple/usr/lib/hao/aot` (live updates; readable inside
App Sandbox and `system.sb` profiles), `/private/var/db/hao` and the image's
`/usr/lib/hao/aot` that holds a valid one for the loaded cache. With
`HAO_VERBOSE=1` the process names the file it admitted (path, device, inode,
size) and each earlier candidate it could not read; a refused entry names the
check that refused it (`swmd region: entry refused: ...`) and, for a record
whose key does not fit, the record, its family and its constructor. No per-application metadata file is read; the earlier `UUID.swmd`
companions are retired, and the installer removes any it finds.

`../cryptex/swift/hao/swmd_region.h` defines the region, `../cryptex/swift/hao/swmd_graph.h` an
entry: a dependency graph of complete metadata, witness and auxiliary objects
with keys, relocations and data, bound to the guest's UUID and verified
cdhash. The region names the native images it refers to by UUID; the process
admits it only when they are the images of the cache it mapped. The family's
sidecar names the cache's metadata provider, which is checked in place.

Admission (`src/bridge/swift/swmd_graph_runtime.inc`, `src/bridge/swift/swmd_admit.c`) checks every
object privately, publishes one provider map with every value empty, then
sets each value only once everything it names is registered and Swift's own
cache answers the request with exactly that object. Refused objects and
their dependents stay unregistered and Swift constructs those types as usual.
Record storage lives for the process lifetime.

Launch admission runs before the app's image is registered with Swift or
Objective-C and before any of its code, so every family may be published
then. A guest type argument must be a struct or enum emitted complete in the
image; a class is never taken as complete at launch (its metadata is complete
only once the runtimes registered it).

Records refused because a guest argument was not yet complete are offered
again by later passes at about 2, 6, 15 and 40 seconds, on one serial queue,
while the app's threads run. A later pass also accepts a non-generic struct,
enum or class argument whose singleton metadata initialization completed,
read from its descriptor's metadata cache (`src/bridge/swift/swmd_ready.c`; a class with
a resilient superclass is unsupported). It publishes generic records only:
they are registered through Swift's generic metadata cache, whose single
allocating owner per key is the only requester that consults the provider,
so an object the app already built wins and the candidate is withdrawn
before anyone got it. Witness tables and auxiliary objects (metatypes,
tuples, function types, existentials) are answered by the provider directly,
outside any Swift cache; publishing one late could replace an object the app
already holds, so later passes refuse them and everything that names them.
The passes are a bounded retry, an optimization: a type completing after the
last pass keeps being built by the runtime.

With a version 3 provider (`../cryptex/swift/hao/swmd_provider.h`) there are no later
passes: generic records are decided at their key's first request. Launch
admission then admits only witness and auxiliary records and the generic
records they name, and defers every other generic record without touching it
(`hao_swmd_admit_defer`). The cache's generic metadata lookup, entered from
Swift's `getLibPrespecializedMetadata` on the allocating owner of a key Swift
is about to build, calls the provider's `miss` hook once its tables missed; a
Swift cache hit never reaches it. The hook (`graph_miss`,
`hao_swmd_admit_request`) normalizes the request's descriptor and type
arguments (cache offset, guest offset, or an admitted record's object), finds
the record through a key index built at the first call, and decides it once:
its objects' dependencies must be canonical (a witness or auxiliary object
published at launch or with its host, below; a generic one asked of Swift without blocking, which its
own owner's hook decides), its checks must pass now (arguments ready: fixed,
singleton-complete, or foreign canonical), and the request's witness
arguments must have the record's conformances. The index holds records by
constructor and type arguments, so records differing only in conformance share
a slot chain: each candidate's complete key is compared, an accepted one's too,
before it answers. An admitted object is returned
to the owner, which makes it canonical as it does a catalog object; a refused
one is never offered again and Swift builds the type. No lock is held across a
Swift call, dependency requests never wait for a completion, and records on a
reference cycle are refused, so the hook cannot make two owners wait for each
other. 
A witness or auxiliary record launch could not try, because a generic record its
key names was not ready, is decided together with that record, its host. Nobody
can ask for a key that holds the host's address before the host is returned, so
its owner sets the values of these companions first (their provider entries
are published at launch, empty) and no answer is ever replaced. A companion
that is refused leaves the host admitted, and Swift builds that table. While it
holds the host's key the owner may ask Swift for objects a companion names, so
hosts are ordered together with what their companions name and a companion that
would close a cycle is refused. A record keyed directly by a guest type that was
not ready at launch has no host and stays refused.

What "ready" means depends on what the record holds. A witness table, a metatype
and a function type hold a guest type's address and nothing of its layout, so
they are admitted, at launch too, once that address cannot change: a fixed value
type, or a type initialized in place (`hao_swmd_singleton_in_place`). Every other
record needs the type complete: fixed, its initialization finished, or, for a
class without initialization, realized by the Objective-C runtime, which is when
Swift's own accessor counts it complete (`hao_swmd_class_realized`; never at
launch).

A guest copy of imported C metadata is a ready argument only when
Swift's own uniquing, called by the app, answered that copy complete: hao
observes the guest's `swift_getForeignTypeMetadata` answers (`src/bridge/abi/objc.c`,
`src/bridge/swift/swmd_ready.c`) and never calls it itself. Region entries are found with
their hash checked, so admission does not hash an entry a second time;
launch work for deferred records is a structural check, and the entry hash
remains proportional to the entry's size. With packs (below), pack
objects are never deferred: they and what they name are admitted at launch,
so a deferred record with packs finds Swift's uniqued pack pointers in its
request already known as this entry's pack objects, and its first request is
compared word for word (shape lengths, packs and witness words by identity).

#### Parameter packs

A generic struct with a type pack (`struct Tup<each T>`, SwiftUI's
`TupleContent`) is keyed by Swift as one length word per shape class, then
each argument, a pack argument being a pointer to its elements, then each
witness table or witness-table pack. Entries holding such records are graph
version 3 in a region of record version 3; a region without them stays
version 2. Version 3 adds a pack object (key: the allocator, then the
elements; data: the count, then the elements) and a length key word.
`src/bridge/swift/swmd_pack.c` checks a record's key against its descriptor's pack layout
word for word.

Two relations are involved and they differ. Swift's pack interner
(`swift_allocateMetadataPack`, `swift_allocateWitnessTablePack`) keeps one
never-freed allocation per kind and exact sequence of element pointers, and
instantiated metadata stores its answer. Swift's generic cache compares keys
more broadly: metadata packs by their elements, witness tables (also inside
witness packs) by conformance equivalence. Two different witness tables of
one conformance therefore make equal cache keys but different interned
packs, and the first requester decides which pack word the one metadata
object holds. A pack object's value is the interner's answer for the
record's relocated elements, never its own storage: hao passes the
allocator an untagged copy (an input already tagged "on heap" would be
returned unchanged, since the tag states lifetime, not membership) and
checks the answer has that count and those elements. It is obtained when
every element is final (a static image reference, or an object an earlier
map registered), otherwise in the registration step after its elements
registered and before anything naming it has a value, which then gets the
interned word. The interner assumes valid elements and does not canonicalize
them; that remains the element admission rules' job, so a candidate that
could still be withdrawn never reaches it. A pack interned over final
elements stays in Swift's table even if every record naming it is refused
later: a legitimate pack, not evidence that anything was admitted. The
claim is therefore narrow: an
admitted record's pack word is exactly the allocation Swift's interner
returns in this process for that kind and those elements.

Registration through Swift's cache makes one object canonical for the key;
it does not validate the copied body (a prespecialized answer is returned
complete, before ordinary instantiation). Field offsets, value witnesses and
the other contents rest on capture, relocation, the shape checks and native
behaviour comparison, which the host tests show for their shapes only. A
pack record's provider entry compares every word by identity (a witness-pack
word is never read as a table): registration, which passes exactly its
words, finds it; any other first requester (an on-stack pack, an equivalent
but different witness table) misses and Swift builds as usual, after which
registration withdraws the candidate. The rule only narrows matches; once
registered, Swift's cache answers every equivalent key with the record.

While the step settles a pack, the keys of the records naming it are already
in the published map and change: correct only because every map lookup
(`hao_swmd_provider_find`, which the cache's lookup shares) loads an entry's
value with acquire and skips an empty one before it reads the key words, and
the words are rewritten before the release store of the dependent's value.
A lookup that read key words first would race. Pack objects answer no lookup
and are not in any published map, so a later pass that only re-interns packs
over registered elements publishes and retains nothing.

Pack objects need no guest key, but they do not lend one: a pack carries its
elements' guest-key bit (a guest type, or an accepted record that has the
bit), and a record over packs still needs a guest reference of its own or
through such an element. A record of a cache descriptor over a pack of cache
types or over the empty pack is refused (no guest key), as every native-only
key is; native pack records need a native table that does not exist yet.
Enums cannot have packs; classes over packs and value generics are refused.

The ABI basis is Swift's [metadata layout](https://github.com/swiftlang/swift/blob/main/include/swift/ABI/Metadata.h)
and [cache implementation](https://github.com/swiftlang/swift/blob/main/stdlib/public/runtime/Metadata.cpp).
Host tests cover the entry and region formats and the admission order with
forced refusals (`tests/host/swmd_graph.c`, `swmd_region.c`, `swmd_admit.c`),
and later passes against a model of Swift's generic cache with requests held
at barriers: one object per key in every interleaving, late witness and
auxiliary refusals, repeated passes, singleton readiness, and packs: a pass
held between publication and each pack's settling, an element losing
registration (its candidate never reaches the interner), the owner held
before and after its lookup for a record over packs, and witness tables of
one conformance at different addresses (`swmd_late.c`). `swmd_admit.c` checks
that a pack keeps its elements' guest-key bit and stays out of the map.
`swmd_real.c` drives the same admission against the host's real Swift
runtime, on arm64 and on x86_64 under Rosetta: Swift's generic cache
consults a prespecializations library from each entry's allocating owner, the
call site the cache provider uses on the target, and the test keeps that
library's map equal to the provider. With the app's owner held before its
lookup, after a miss, or during completion, one object answers every request;
compiled types with in-place initialization show the readiness check false
before and true after their first access, and records naming them are
refused, then admitted, with behaviour equal to a run without admission.
`swmd_real.c` also compiles the runtime's own guest-record code and runs its
argument check while a type's initialization is held inside the Swift
runtime: a pass before release refuses, a pass after it admits.
Admission against an installed cache's provider runs only on the target:
`tests/target/swmd_identity` is a translated program asking from several
threads for records admitted at launch and by a later pass, refused because
it built them first, and never ready; it requires one object per key.
`swmd_late.c` and `swmd_real.c` also cover first requests (provider version
3): the model's owner and, on the host's real runtime, Swift's own owner reach
the provider and its hook (the prespecializations data names a table Swift
passes to `_dyld_find_pointer_hash_table_entry`, which the test interposes the
way the cache's lookup is entered), through the runtime's own `graph_admit_entry`
and hook: deferred records, a record argument, a dependency registered on the
same thread, an argument still initializing at the first request (refused for
good), eight first requesters, witness and foreign arguments, cycles, and
behaviour equal to a run without admission (`swmd_packs.c` runs its pack
records the same way: launch admits the packs, the records over them are
decided at their first requests; Foundation's `Predicate` records over a
cache-only and an empty pack are refused for no guest key, at launch and at
their first requests, and over a guest element admitted). It prints the costs: launch
against 10x and 100x records and regions of up to 1000 apps, and per call on
Swift's hit path, on the hook without a record, and per decision.
`tests/target/swmd_interleave` fixes the order there: a native library
inserted into the process holds a key's allocating owner, translated or
native, before its provider lookup or after a miss, until the later pass asks
for that key, which it does after publishing it. Translated and native
threads ask meanwhile; the owner held before its lookup must adopt the
published record, the one held after a miss must keep its own object, and
every request must get the same object. `guest/swmd-interleave` runs the
same holds on the host, where no provider answers.
`tests/host/swmd_packs.c` writes a version 3 entry for compiled pack types
(a struct over a pack whose element is another record, a witness-table
pack, a generic nested in a pack context) and admits it with the runtime's
own graph code against the real Swift runtime, arm64 and x86_64: accessors
with on-stack packs, a mangled-name lookup and the provider all get the
record; its packs equal the allocator's and an ordinary sibling's; the app's
object first wins; a later pass reuses every record; threads asking first
while a pass admits get one object; nine forced refusals (count, element,
guest readiness, shape length, a pack word elsewhere, allocator, pack kinds,
a class, version 2); behaviour equals a run without admission.

Generic class instantiations are generic records too. A class record is
Swift's whole allocation in unrealized form (prefix, header, members, then the
pattern's metaclass and RO data), copied into writable memory and checked word
by word against its descriptor, pattern and superclass before publication
(`src/bridge/swift/swmd_class.c`), including the instance layout Swift's completion
computes (RO instanceStart and instance size, the metadata's instance size,
alignment and address point). The stored properties of a class follow its
superclass's: the field offset vector is recomputed from the sizes and
alignments in the record's ivar list, whose names, types and offset pointers
must be what Swift's completion writes when it clones the pattern's list. The
field types' sizes are the capture's, as a value record's are (the entry is bound
to the app and the cache). Completion also stores the offset of a field no
argument moves into that field's global variable; registration does the same
where the global differs. Classes with async or dynamic methods, run-time
metadata initialization, or a resilient, generic or Objective-C superclass are
refused. A class that names no superclass (actors among them) has Swift's root
object class, and its fields start after the heap object header. The
superclass must be static metadata in an image the process loaded. The runtime
symbols the check compares are resolved as one set by launch admission before
the first-request hook is stored, never on a requesting thread (owners of
different keys check concurrently). Before its
value is set, admission registers the copy with the Objective-C runtime in
place (`objc_readClassPair`, as Swift's own completion does for a class it
instantiates); the class stays unrealized and lazily named until first use. A
candidate withdrawn afterwards stays registered, unrealized and unnamed, never
listed or found by name. With first-request admission (provider version 3) a
class record is deferred at launch like any generic record and decided when
Swift's allocating owner misses: checked, registered with the Objective-C
runtime, then returned to that owner (`swmd_real`'s `first-class` case;
`first-class-launch` admits it at launch with a version 2 provider). Class records come only from entries whose graph
header sets feature bit 0 (`HAO_SWMD_GRAPH_CLASSES`); a runtime refuses an
entry with a feature bit it does not know, so older runtimes refuse such an
entry for that app and keep ordinary construction. `tests/host/swmd_class.sh`
(arm64 and x86_64) checks the storage classes and a library generic class as
Swift makes them, copies, mutants and each refused kind, then uses records
registered and published through Swift's prespecialization hook: collections,
bridging, casts, conformances, stored fields, a Swift subclass of a record, an Objective-C
runtime subclass the object is moved to and back, `Mirror`, weak references
and deinit, the same as an ordinary run. `swmd_real.c` builds a
`_ContiguousArrayStorage` record as the producer writes one (local, cache and
guest relocations) and admits it through the runtime's own preparation, class
check, registration and enrollment: admitted first, the app's object first,
the owner held before its lookup and after a miss (held in its own
registration), and mutated records (class flags, RO instanceStart) refused;
behaviour equals a run without admission. Its `order-*` cases hold the
candidate's own `objc_readClassPair` (provider version 2 at launch and in a
later pass, version 3 at the first request and as a launch dependency): while
held no provider map, cache lookup or hook answers the class or the record
naming it and the admitting or requesting thread has not returned; a null or
other class answered for the runtime refuses it (`class-register`), Swift
builds the type and nothing naming it is published. `first-class-cold` and
`first-class-many` request two class keys at once in a fresh process with every
`dlsym` observed: both admitted, none resolved on a requesting thread. Its `kinds` case copies a tuple, a function type, an existential,
a metatype and an Objective-C class wrapper as Swift's runtime made them into
records and runs the runtime's own shape check: each is accepted with its
exact key, and a changed key word, kind word or constructor is refused; an
existential with a superclass constraint is refused.

### Shared-cache prespecialization

The Swift runtime can be given metadata computed ahead of time. The shared cache carries a prespecialization
library (`libswiftPrespecialized`) whose map holds complete metadata for chosen generic instantiations, keyed by
the generic descriptor and its arguments (pointer keys) or by mangled name. `swift_getGenericMetadata` consults
that map before it instantiates. On a match it returns the stored object and skips instantiation.

Under hao:
- **The map is consulted natively for every requester.** A guest request reaches the same native
  `swift_getGenericMetadata`, with the same native argument metadata pointers, and so hits the same entries. No
  hao code is involved in the lookup.
- **Only closures entirely in the shared cache can be prespecialized.** A guest-defined type's descriptor and
  metadata live in the guest image: an ARM64 file outside the x86_64 shared cache, mapped at a different address
  in each process. A cache entry cannot point at it. A native app's own types are in the same position, so
  prespecialization covers framework types (SwiftUI, Combine, Foundation and standard library instantiations over
  them), not the program's own.
- **Requirements a cache with prespecialized metadata must meet for hao:**
  - Optional values cross the boundary through `src/bridge/swift/swiftvalue.c`, which recognizes libswiftCore's own Optional
    value witnesses to repair an outer nil. A prespecialized Optional must use those witnesses (or swiftvalue
    must know its own). Otherwise its nils cross unrepaired.
  - The swiftvalue fast paths compare metadata and witness pointers with native libswiftCore symbols. Entries with
    other witnesses fail those checks closed: correct, but slower.
  - Interface units and value contracts are keyed by a library's LC_UUID. A cache that changes libswiftCore's code
    without changing its UUID is a different input. Generated tables and contracts record the UUID of the shared
    cache they were generated for (`generated.lock`), and they have to be regenerated for a changed cache.

## Checking a cache with prespecialized metadata

`make catalog-gate CACHE=DIR [BASE_CACHE=DIR [ACCEPT_EDITS=RECIPE.json]] [UNITS=DIR]` (`tools/hao_catalog_gate.py`) checks the three
requirements above on an x86_64 cache before hao runs on it. It reads the catalog of `libswiftPrespecialized`
(`_swift_prespecializationsData`, versions 1.x): its string-keyed map, the pointer-keyed hash table libswiftCore
searches (+24, in dyld's Swift table format, offsets from the cache base) and the flat pointer-keyed list whose key
symbols give the names. A rebuilt cache may add entries to the table only, so every entry of either is checked.
1. **Optional witnesses (fails closed).** Each prespecialized Optional's value witnesses (slots 0-7 and 11-13)
   must be the generic ones in the instantiation pattern of `$sSqMn` in the same cache, which every run-time
   Optional shares. Any other witness is listed with the image that holds it.
2. **Fast paths (a count).** Value types whose witness table is not one of libswiftCore's exported tables and
   whose witnesses are not all in libswiftCore's `__TEXT` cannot match the pointer checks; they take the general
   path.
3. **Bound inputs (fails closed).** Every cache-derived table in `generated.lock` must name the cache's UUID.
   Every value contract whose x86_64 image is in the cache must name its UUID and its anchors must still hash to
   the pinned values. With `UNITS`, every interface unit must match an image. With `BASE_CACHE` (the cache the
   inputs were made for), an image whose UUID is unchanged but whose `__TEXT` differs fails every unit and
   contract bound to it. With `ACCEPT_EDITS`, a reviewed list of cache edits (address, bytes before and after),
   an image changed only inside those edits passes, and the gate names the edits. When `CACHE` is a rebuilt
   family (its cache UUID differs from `BASE_CACHE`'s), the builder places and links every image again, so bytes
   are not compared: an image must keep its LC_UUID, its `__TEXT` size and every export's offset from its base.
   The cache-derived tables and value contracts still name the old cache and fail until they are regenerated
   and re-proved for the new one.

On the 26B131 cache (262FA161), which already carries Apple's catalog: 2762 entries (1574 structs, 1188 classes,
no Optionals or enums); gate 1 passes trivially; 505 structs miss the fast paths (their witnesses are in SwiftUICore,
the concurrency library and others); gate 3 passes (9 cache tables, the Optional<Data> contract's 4 anchors,
1896 units). `host/catalog-gate` tests each failure on a synthetic cache.

With the two libswiftCore edits that keep prespecialized metadata on (the calls to
`_dyld_shared_cache_some_image_overridden()` in its prespecialization setup replaced by a zero) and the 113
name-to-descriptor slots that point into libraries loaded from disk nulled, on the same cache: all gates pass with
`ACCEPT_EDITS` set to that edit list; without it, gate 3 fails libswiftCore's interface unit, as it should for
changed code under an unchanged UUID.

## Recording the Swift keys a program meets

The value walk looks each Swift type it meets up in its facts table (`src/gen/swiftwalk_gen.inc`). hao counts every
metadata it looks up once per process, by the table's answer and by where the metadata lies, and `--stats` prints
the counts (`hao-swift-keys: met=N same=N ... none=N ...; cache=N guest=N heap=N`). With `HAO_SWIFT_KEYS=1`
(a printing switch, honoured in guarded processes too) or the boot argument `hao_swift_keys=1` (every process),
each one is also written once where hao's diagnostics go:

    hao-swift-key {"v":1,"process":P,"key":K,"row":R,"where":W,"kind":N,"size":N,"stride":N,"flags":N,"xi":N,"x86_cache":U}

- `key`: the table key, the mangled name without `$s` and with private contexts' addresses removed (the key
  `hao-swift-audit` records use);
- `row`: `same`, `dynamic`, `convert` or `refuse` (a native row), `guest`, `guest-incomplete` or `guest-optional`
  (a guest-defined type's row, `src/gen/swiftguest_gen.inc`), `none` (no row), `layout` (a row whose size, stride,
  flags or XI count is not the live type's), `identity` (a SAME row the identity check declined), `other-cache`
  (the table is for another x86_64 cache);
- `where`: `cache` (inside a section of a shared cache image that is not zero-fill: static or prespecialized
  metadata), `guest` (a guest image's type) or `heap` (made at run time; libswiftCore's first allocations, in
  its zero-fill initial pool inside the cache range, count here);
- no address and no path.

`tools/hao_swift_keys.py LOG...` reads these records and `hao-swift-audit` records from logs and reports
coverage: keys with a row against keys looked up, the uncertified ones, keys under another cache that
`--walk-table src/gen/swiftwalk_gen.inc` lists, and keys by where their metadata lay; with `--cache` (read as
`hao_catalog_gate.py` does) or `--catalog-names`, which heap keys a catalog names. `--tsv` writes one row per key,
`--specs` the keys without a row and those of uncertified values as walk-facts generator input. Limits: only
types the walk looks up are recorded (values crossing a native boundary that need certifying), not every
metadata request; conformances are seen only as the existential types that carry them.

## Where prespecialized metadata comes from

Prespecialized metadata is part of the x86_64 shared cache the image installs. hao-runtime neither builds nor
loads a catalog. A cache with prespecialized metadata is an input like any other cache: it is identified by its
UUID, its contents are generated for one macOS build, and its artifact is pinned by hash in the image's inputs.
Apple-derived bytes are not stored in the repositories: they are reproduced from a recipe and checked against
the pinned hashes.
