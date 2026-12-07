# Generic classes in the prespecialized table (M5, design)

Can the catalog serve generic class instantiations, as prebuilt bytes in the x86_64 cache, on 26B131's
runtime? **Yes.** Apple's own table already does: 1,188 of its 2,762 entries are generic classes, and
Objective-C realizes them lazily in each process. A catalog class record copies that form exactly. FACT
means read from the stock cache (262FA161), the installed family (31DA2287), libobjc's x86_64 code, the
pinned Swift source (`third_party/swift`) or a run; INFERRED means reasoned.

## Evidence

- **Apple ships classes (FACT).** Stock table: 1,574 struct keys (values in libswiftPrespecialized
  `__DATA_CONST,__const`) and 1,188 generic class keys (values in `__DATA,__data`, writable). 31DA2287
  keeps the same 1,188.
- **Their form (FACT, all 1,188).** Unrealized: the data word is the class RO data with the Swift bit (2);
  the class and metaclass caches are `_objc_empty_cache` with mask 0; RO flags 0x80 (metaclass 0x81); both
  RO names null and the metaclass RO points back at the class (lazy naming); no ivar layouts or
  protocols; 707 method lists in libswiftCore `__objc_methlist`; 179 ivar lists whose offset pointers
  name the metadata's field offset slots; layout-string word 0. 209 have another table entry as
  superclass, with the metaclass superclass equal to that entry's metaclass. No Swift ancestor (2,861
  links) needs singleton or foreign metadata initialization.
- **Swift returns them as complete (FACT, source).** `GenericCacheEntry::allocate` returns
  `getLibPrespecializedMetadata`'s result with `PrivateMetadataState::Complete`: no completion function,
  no `swift_initClassMetadata2`, no `objc_readClassPair`. The table lookup is gated only by the
  image-override flag, as for values.
- **Objective-C accepts unregistered classes (FACT, 26B131 libobjc x86_64 disassembly).**
  `lookUpImpOrForward` → `realizeAndInitializeIfNeeded_locked` → `realizeClassMaybeSwiftMaybeRelock` →
  (Swift-stable class without a Swift initializer in its RO) `realizeClassWithoutSwift`. None has a
  known-class check; the only fatal paths are a realized class whose data is not a malloc block and bits
  outside the ISA mask.
- **Used live (FACT, warm Control Center trace on the Intel target):** 49 `swift_getGenericMetadata` calls
  returned Apple class entries from libswiftPrespecialized `__DATA`.
- **Dev check (FACT, Rosetta on a 26B131 host with the stock cache; development only):** 26 Apple class
  entries requested by exact key in a fresh x86_64 process came back from the table unrealized; `+self`
  realized each, and `class_getSuperclass`, `class_getInstanceSize` and every ivar offset agreed with
  the Swift metadata. Freshly instantiated generic classes were also still unrealized after Swift
  completed them: a record in this form is the state Swift itself hands to Objective-C.

## Runtime obligations of a class record

1. **Writable memory, copied per process.** Objective-C writes the data words on realization, fills the
   caches, may copy the RO data, slides ivar offsets into the field offset vector, and the lazy namer
   stores the name into the RO data. The `swift_metadata` reservation is a data mapping (rw, no const
   flag), as Apple's `__DATA,__data` is.
2. **Unrealized Objective-C state.** isa = the record's metaclass; class data = class RO | 2 (bit 63
   clear); metaclass data = metaclass RO; both caches `_objc_empty_cache`, 0. RO flags as Swift's
   pattern made them.
3. **Lazy name.** Both RO names null and the metaclass RO's non-metaclass pointer = the class. Swift's
   lazy class namer (`objc_setHook_lazyClassNamer`) makes the `_TtGC…` name on demand; no string is
   stored.
4. **Superclass chain complete without accessors.** The superclass is a static class (Objective-C, or
   Swift without singleton or foreign initialization) or another record in the table; the metaclass
   superclass is the superclass's metaclass and the metaclass isa its root metaclass. Nothing runs an
   ancestor's accessor when the table serves the subclass.
5. **Members as Swift completed them.** Key arguments, every ancestor's vtable slots (code or, for async
   and callee-allocated coroutine methods, descriptors), field offsets; the ivar list Swift cloned, with
   each offset pointer at its field offset slot and its name and type strings copied into the record
   (as Apple copies them into libswiftPrespecialized: in the cache they can lie in coalesced strings
   that belong to no image section).
6. **Complete closure.** No completion function runs, so arguments, superclass and witness tables must be
   complete and canonical, and every class record in a closure (superclasses included) must be in the
   table under its own key, so a later lookup returns the object the subclass points at.
7. **One identity per key.** `swift_getCanonicalSpecializedMetadata` handles compiler-emitted static
   specializations (class flags 8 and 16) and inserts a descriptor's canonical prespecializations on
   first use. A record must not carry those flags, and a key must not also have a compiler canonical
   prespecialization.

8. **Completion's one effect outside the record: field offset globals.** A generic class's completion also stores
   each field's offset into that field's global offset variable when the field's offset does not depend on generic
   arguments and the global differs (Metadata.cpp `initGenericObjCClass`; IRGen ConstantDirect and NonConstantDirect
   access, GenClass.cpp `getFieldAccess`), and code reaches such a field through the global, not the metadata. IRGen
   names each global in the pattern RO data's ivar entry (`buildIvar`; null for fields reached through the offset
   vector). A record runs no completion, so the registration does it: after `objc_readClassPair`, before the record
   is marked registered, it writes each listed global that does not already hold the record's offset
   (swift-class-registration.h; the producer lists them per record, `swift_class.field_offset_writes`,
   `swift_dependency_install.class_globals`). A global outside writable data (`__DATA`, `__DATA_DIRTY`) that would
   need a write refuses the class. Without it, `Regex<Substring>.Program.ProgramBox` (global still at its static 0)
   stored its `MEProgram` over its own isa and refcount (the 2026-12-07 hardware crashes in
   `Regex.Program.__deallocating_deinit`). Apple's 1,178 entries have no such globals.

## Record and generator

`src/dyld_rebuild/swift_class.py`. A record is Swift's allocation (layout-string, destroyer and
value-witness prefix; header; members; the pattern's extra data: metaclass object, class RO, metaclass
RO), then the ivar list and its strings; the address point is Swift's (24). Roles come from the class
descriptor and pattern in the cache (`class_members`, `class_layout`), never from a word's value; a
nonzero word with no role refuses the record. Normalization resets what Objective-C wrote (caches, data
words, names) and relocates: in-record pointers as `local`, a generic superclass as `owned`, its metaclass
as `owned` plus `addend`. `check_record` reads an installed record back against obligations 2 to 7; it
passes on Apple's 1,178 non-resilient entries in both caches.

Capture is the private recorder's. Its class collector also accepts class descriptors in `@generic`
constructors and exact keys, and after each class root sends `+self` and reports what Objective-C sees
(`class_realized` lines).

Witness arguments built at run time (conditional conformances such as `[Int]: Hashable`, imported
classes' conformances) need the recorder's constructor collector. It reads class generic headers
through the ABI's per-kind accessors; the witness tables become protocol-witness records and the class's
argument slots point at them (dependency catalog, schema 4).

Descriptors with compiler canonical prespecializations (`_SetStorage`, `_DictionaryStorage`,
`_ContiguousArrayStorage`; 707 of Apple's entries) are admitted per key: the capture reads the
descriptor's list (after the vtable and override table: 588 entries in the 26B131 libraries checked, each
pointing back at its descriptor) and refuses a key that has a static canonical object. The node then
carries `canonical_list: checked`, which the generator requires for such descriptors.

Refused for now, each reported per root: resilient superclasses and negative immediate members (bounds
known only at run time: 10 of Apple's entries), singleton or foreign initialization anywhere in the
chain, packs and values.

## The native catalog path (2026-12-07)

**Accepted (2026-12-07).** `swift_class.NATIVE_CLASS_RECORDS_ACCEPTED` is True since a test Mac ran the development family
440D83A1 (1,336 class records, field offset globals refused at the time) with 0 crashes: a family may carry hao-added
class records. Set False, `swift_dependency_install.prepare` refuses a catalog holding one again, and the recorder's
`coverage-run --classes` stops before the builder bundle, pinned rows and family.

**Registration before return.** Swift runs no completion for a prespecialization hit, so it never calls
`objc_readClassPair` for one. The producer lists every hao-added class record (not Apple's entries) in the witness
runtime's data page (`MetadataRuntime.classes`: sorted addresses, one state word each, `objc_readClassPair`,
`sched_yield`, `pthread_self`, `dyld_image_header_containing_address`, objc_image_info {0, 0} as Swift's own `swift_instantiateObjCClass`; `witness_runtime.recipe(classes=)`), and installs the metadata redirect
whenever the list is non-empty. `hao_metadata_lookup` passes every hit through `hao_class_ready`
(`tools/swift-class-registration.h`): a listed record is returned only after it was registered in this process
(once; its listed superclass record first; other threads wait), and a record whose registration failed is never
returned (0: Swift constructs the key). A superclass that is not listed must lie in an image the process loaded; a
lookup that re-enters on the registering thread is refused, not waited for. The runtime object marks this with `hao_class_registration`; the recipe
refuses class records without it. `tests/test_class_registration.py` runs it against the real Swift and Objective-C
runtimes on arm64 and x86_64 and through the compiled redirect (held registration: nothing returned; refusal: 0 for
the record and its subclass, for good), and four mutants of the header each fail it.

Only the lookup of the class record itself (or a listed subclass) registers it, so nothing else may embed one:
`swift_class.class_edge_violations` (a record naming a class record other than as a class record's superclass) is
left out with its dependents by swift-filter (`class_edge`) and refused by `swift_metadata.prepare`, and
`guest_records.entry` leaves out a guest record naming a native class record (`native_class`). The entry point
never downgrades a class-carrying catalog to the legacy table path; `class_registration` lists every class row inside
the build's allocation (aliases once), exempts Apple's own entries only by their source-table keys, and refuses a
superclass that is neither listed, Apple's nor image-backed.

**Development family (never shippable).** To exercise the registration table in a real family and on a target before
acceptance: a development builder bundle (`package-user-inputs --development-helper runtime-object=... --development-helper
witness-template=...`: the source-built runtime that registers class records; `DEVELOPMENT.json` at its root) and
`cachebuild.host_build(development=True)` (the producer's `make --development-class-records`, accepted only from such a
bundle). The family's build.json carries `development`; `host_build` keeps it only (no spec, no pin), `keep` and
`family_store.seed` never store it, `family_store.check_entry` refuses it as an install input, a normal build refuses a
development bundle, and release-cut refuses a development bundle as an asset. `make class-registration FAMILY` reads the
built table back (every record unrealized and writable, states and owners 0 and writable, image info {0, 0}, the
runtime's fields, the redirect). The recorder's `coverage-run development` (or `all --classes --development-classes`)
drives it.

Everything else is checked before a record enters the catalog (the recorder's `coverage-run --classes`):
- **Layout-string slot.** Swift never writes a class's layout-string word unless its descriptor has a layout string
  (`initializeClassMetadataFromPattern`); the record holds 0 there (Apple's entries do), whatever the allocator left
  in the capture. A class with a layout string is refused.
- **Native equality in the replay.** The recorder's replay compares each class record word for word with Swift's own
  second construction of its key in the replay process (the descriptor's instantiation and completion functions,
  outside the metadata cache), then realizes it and reads it back through Objective-C (superclass, instance size,
  ivar offsets, its lazy name looked up by `objc_lookUpClass`). Its `class_check` lines are the evidence:
  `swift_filter.classify` rejects a class record (`abi_family: generic-class` in the layout, `swift_kinds.abi_tag`)
  without a passing one (`class_check`), with everything that refers to it.
- **Installed readback.** `swift_installed.records` requires `check_record` of every installed class record (and
  the installed replay repeats the native comparison against the installed family).
- **Field offset globals (obligation 8).** `generic_class` refuses a class whose field offset global needs a write
  outside writable data (left out with its dependents); `check_record` reports a global the registration table does not
  set, so `make class-registration FAMILY` fails such a family. The replay cannot see it: its own construction runs
  the completion, which writes the global.
- **Object lifecycle.** With `SWIFT_CLASS_CATALOG`, `tests/test_class_registration.py` serves a catalog's
  `_StringProcessing` class records through the compiled redirect and registration and makes, uses and destroys real
  `Regex` objects (`tests/swift-class-lifecycle.c`, `.swift`) with the field offset globals the registration sets:
  they must match plain Swift, and without those writes a record that needs one must not survive.

## Pending on the target

- **Capture Control Center's classes.** Recipes from the warm trace against 31DA2287, both checked the same
  way on the host:
  - class probe: 68 roots (59 exact keys, 9 through 16 constructors);
  - constructor collector: 160 roots (59 exact keys, 101 through 260 constructors that carry type arguments
    only; witness keys are rebuilt in the process). Left out: 396 have an argument made outside the trace,
    15 a guest descriptor.

  The recorder captures them on the Intel Mac (or x86_64 QEMU guest) running that family, with the shipped
  dependency catalog as the base for the collector's capture.
- **Installed check.** After a family is built with class records: the exact-key verification recipe
  (`swift_graph.verification_recipe(catalog, profile)`) run through the same binary; each root must return
  its installed address and report `class_realized` with `self`, `superclass`, `instance_size` and
  `ivar_offsets` true.
