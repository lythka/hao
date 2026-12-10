# Contributing to hao-runtime

Fix shared causes, not single programs: a change should follow from the ABI,
instruction or OS behaviour it implements, never from an application name,
UUID or instruction address. Compare every behaviour with native ARM execution
of the same code. Equal ABI carriers do not establish value, ownership,
callback or concurrency correctness.

## Build and test

`make help` lists the targets. Run `make check` for every runtime change; `make test` alone is the quick gate. `make
B=build/macos-26.0` builds for macOS 26 in its own directory. [tests/README.md](tests/README.md) says what the tests need
and how to run or add one.

A passing runtime suite does not establish that an application or a system image works; those are tested on the target
system.

## Debugging

- `build/hao -v` (or `-vv`) logs loading, binding and the guest signature
  verdict; `--stats` prints translation statistics at exit; `--interp` runs
  without the JIT, which separates translator bugs from runtime bugs.
- `HAO_FLAGS` sets the same switches for a process hao starts indirectly
  (`v`, `V`, `i`, `s`, `u`). Which switches a process honours depends on its
  tier (`docs/security-model.md`): debug as an ordinary user, because a root
  process honours only the engine and printing switches (`HAO_VERBOSE=1`,
  `HAO_INTERP=1`, ...; not `HAO_FLAGS`, so not `-v` either), and a set-ID
  process none.
- The test switches (`test_switches` in `src/aot/aot_policy.c`) need a build compiled with `TEST_SWITCHES=1`; a release build
  ignores them. `HAO_STRICT=1` turns every report hao continues past (uncertified Swift values, UNKNOWN routes,
  `HAO_BRIDGE_CHECK` mismatches) into a `hao-strict v1` line and exit status 86 (`docs/security-model.md`).
- `HAO_BRIDGE_CHECK=1` reports native-boundary mismatches, such as unbalanced
  native frames and results that differ from the signature. `HAO_NX_STATS=1`
  groups, by native caller and guest target, the native-to-guest calls that
  arrived by faulting on a non-executable guest page, and prints them at exit.
- On a target system, the boot arguments `hao_crash=1` and `hao_nx_stats=1`
  send the same diagnostics to the console and `/private/var/log/hao`
  (`HAO_CRASH=1` does what `hao_crash=1` does, in a test build).
- A Swift value survey of a whole system needs a survey build of libhao
  (`make B=build-survey SURVEY=1`; a release build ignores the switch, says
  so once and refuses) on an image booted with `hao_crash=1
  hao_swift_value_audit=1`. Every process then lets a Swift value hao would
  refuse go on to native code (accepting the memory corruption that refusal
  prevents: such an image is for listing, not for use) and writes one
  `hao-swift-audit {JSON}` line per refused (type, reason) to the owner-only
  `/private/var/log/hao/console.log` (a user's processes: their directory
  under it; a sandboxed process: private unified-log records, `log show
  --predicate 'subsystem == "com.hao"'`). A record names types by their
  facts-table keys (mangled, private contexts' addresses removed), the
  layout, offset and depth, the keys above the type, the boundary (`reason`,
  `class`), the guest caller and native witness by image UUID and offset,
  and the native function the guest was calling (`callee_symbol`: its
  Swift call map row's symbol, its exported name or the `...Tq` method
  descriptor whose implementation it is; `callee_image`, `callee_offset`),
  never an address or a path (`swiftvalue.c` `audit_record`).
  `HAO_SWIFT_VALUE_AUDIT=1` does the same for one program in a survey or
  test build.
- The report-only list (`src/bridge/swift/swiftvalue_report.inc`): boot an image with
  `hao_crash=1 hao_swift_value_report=1`, so that every uncertified Swift
  value is reported and goes on with its `hao-swift-audit` records, collect
  the `console.log` files under `/private/var/log/hao`, and run
  `python3 tools/hao_sv_reportlist.py --merge LOG...`. Without the boot
  argument an uncertified value of a type not on the list is refused.
- `HAO_DIAG_TIME=1` (boot argument `hao_diag_time=1`) starts each diagnostics
  line with `@SECONDS ` on the mach clock, the clock of the kernel's and the
  unified log's timestamps, and prints one `phase NAME at S s (+MS ms)` line per
  startup step: exec, front, diag, bridge, jit, thunks, load, bound, then
  `registered`/`aot` per image, and main. From diag on, each phase line is
  followed by `usage NAME cpu_user_ms=U cpu_sys_ms=S pageins=P read_kb=R`: the
  process's CPU time, page-ins and disk reads since the previous usage line
  (the first counts from the exec), so a phase's wall time splits into CPU
  and waiting.

## Conventions

`host/repo-rules` (in `make check`) checks the file allowlist, file sizes, sources missing from the build, unlisted tests,
fixes keyed on a program or image, dead references and commit messages. It cannot check these:

- Ad-hoc sign every x86_64 executable you build by hand (`codesign -s - BIN`); unsigned ones can hang in exec.
- Put a timeout on every guest run (`timeout -s KILL 60 ...`).
- Never launch GUI applications, app extensions or XPC services on the development host; they run on the target system.
- Never run APFS mutation tools (`newfs_apfs`, `apfs_*`) on the development host.
- Do not commit Apple binaries or credentials. Fixtures are built from source in this repository.
- The generators of `src/*_gen.inc` are not in this repository; never edit a row by hand.
- A commit's `Tested:` line names the checks that actually ran.
