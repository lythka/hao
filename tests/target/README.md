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
