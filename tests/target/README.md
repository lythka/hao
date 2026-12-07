# Target tests

Tests that need a test Mac running a hao image with a rebuilt shared cache
(its guest-record provider and region), so they cannot run in `make check`.

## swmd_identity: admission with translated callers

`swmd_identity.swift` is an arm64e program whose generic type `Box<T>` is used
over its own types: one fixed at launch, and singleton-initialized ones that
become ready before the first later admission pass, while threads race it, and
after the last pass. Eight threads ask for each `Box<T>` and every pointer is
kept: the program fails unless every key had exactly one answer.

Procedure (laptop root access, nothing installed system-wide except the
region file, which is restored):

1. Build the program (`swiftc -target arm64e-apple-macos27.0`, ad hoc sign) and
   copy it with this tree's `build/hao`, `build/libhao.dylib` and
   `build/libhao_identity.dylib` into a temporary folder on the Mac; run it
   through that `hao`, never the system runtime.
2. Capture its records once with an observer build of the same commit (no
   admission), `swmd_identity capture` and a metadata snapshot; convert and
   name them by catalog identity against the cache's native catalog, bound to
   the program's arm64e UUID and cdhash.
3. Build the region file for the booted cache with every app's guest catalog
   plus this one (`make guest-region` in the cache producer), keep the
   installed file, install the new one as
   `/private/var/db/hao/<cache UUID>.region`.
4. `HAO_VERBOSE=1 hao swmd_identity run` as an ordinary user: the launch and
   later-pass summaries show what was admitted and refused; the program
   prints one line per key and `identity: one object per key`.
5. Put the kept region file back.

### First requests (provider version 3)

With a cache family whose provider header is version 3 (the cache's generic
lookup calls the runtime's hook; hao-patcher's witness runtime from
`runtime/20261207-md7-phase-b` on), there are no later passes: launch defers
the generic records and each key is decided at its first request.
`swmd_identity first` makes each singleton argument ready and at once asks
for its `Box` from 8 threads (about 4 s). Procedure as above (the same
capture and records), then:

    HAO_VERBOSE=1 ./hao ./swmd_identity first

Expected: `identity: one object per key`; the launch line ends "the other
generic records at first request" and admits 0 of these records at launch;
at exit, `swmd first requests: ... 5 admitted, 0 refused` (Box<Fixed>,
Box<LateA>, Box<LateC>, Box<LateR>, Box<LateN>; LateR was the record later
passes lost to the app's own threads). On a version 2 cache the program's
`run` mode is the reference.

## swmd_interleave: controlled interleavings with translated and native callers

`swmd_interleave.swift` (arm64e) and `swmd_hold.c` (a native x86_64 library
inserted into the hao process with `DYLD_INSERT_LIBRARIES`, and opened by the
program) make the orders of one key's allocating owner and the later admission
pass deterministic. The library's dyld interposers (which `dlsym` also
returns, so the guest's and libhao's bindings reach them) hold the owner:

- before its provider lookup, in `_dyld_find_pointer_hash_table_entry`, which
  the original `getLibPrespecializedMetadata` calls on the owner before the
  cache's lookup consults the guest provider;
- after a miss, in `swift_allocateGenericValueMetadata`, which the guest's
  instantiation function calls once both lookups missed;

and release it when `swift_getGenericMetadata` is asked for the same key from
the queue `hao.swmd.late`, which the pass does after publishing its map. Four
keys, each `Box` over its own singleton type made ready about a second before
one pass: a translated owner held before the lookup (A) and after a miss (B), a
native owner held before the lookup (C) and after a miss (D). Translated and
native threads ask while the owner is held, every pointer (theirs, the owner's
and the pass's) is kept and must be one object, and the library records every
allocation of the key: A and C must adopt the published record (no
allocation), B and D must keep the owner's object.

Procedure: as for `swmd_identity` (capture with `swmd_interleave capture`,
records for the four `Box` keys), then, as an ordinary user, with the variable
set after any `timeout` (a protected binary drops `DYLD_` variables):

    env DYLD_INSERT_LIBRARIES=$PWD/swmd_hold.dylib HAO_VERBOSE=1 ./hao ./swmd_interleave run $PWD/swmd_hold.dylib

The library also binds the guest's `swift_getGenericMetadata` calls to its
interposer; run once with `HAO_BRIDGE_CHECK=1` with and without it to see the
routes. `tests/guest/swmd_interleave.sh` (`host` mode, in `make check`) runs
the same holds on the host with no provider: a queue with the pass's label
asks instead, and every key ends as the owner's object.
