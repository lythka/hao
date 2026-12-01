# Contributing to hao-runtime

Fix shared causes, not single programs: a change should follow from the ABI,
instruction or OS behaviour it implements, never from an application name,
UUID or instruction address. Compare every behaviour with native ARM execution
of the same code. Equal ABI carriers do not establish value, ownership,
callback or concurrency correctness.

## Build

```sh
make -j8                      # build/libhao.dylib, build/hao, build/hao-stub
make B=build/macos-26.0       # macOS 26 deployment target, separate directory
```

## Tests

Run `make check` for every runtime change: `make test`, then `make
oracle-asan` and `make test-guest`. `make test` alone is the quick gate. It runs:

- `unit`: instruction decoding, condition mapping, ABI layout, the Mach-O
  loader and interface-unit parser (under ASan/UBSan), growable maps and option
  parsing.
- `oracle`: randomized data-processing, SIMD, memory and block sequences run
  natively on ARM and through hao, compared state by state, single-precision
  fused multiply-add on adversarial operands (FPSR flags included), plus
  16-byte atomicity checks.
- `aot`: AOT cache trust rules, format checks and the cache policy unit test.
- `bridgetest`, `async-contract-test`, `legacy-dyld-test`,
  `indexed-mulhigh-test`: the native bridge table, async provider packaging,
  legacy dyld fixups and indexed multiply-high.
- `forktest`, `jitlocktest`: `fork` while other threads hold runtime locks;
  the code cache and thunk areas under contention.
- `tools/check_x86.sh`: hao's x86 encoder against the system assembler.

`make test-guest` runs every other test script that runs unattended on a
development host (`tests/check.list`: the guest, host, Objective-C, tools,
translate and release tests and `fuzz-smoke`) in parallel, each with a
timeout and its own temporary output directory, and prints one PASS, FAIL,
SKIP or XFAIL line per script. It fails on any failure and on any skip that
`tests/expected-skips.txt` does not list. [tests/README.md](tests/README.md)
lists every script, what it needs and what it measured.

Further targets:

| Command | Covers |
|---|---|
| `make oracle-asan` | the oracle checks with the interpreter, JIT and x86 encoder under ASan and UBSan (in `make check`) |
| `make fuzz`, `make fuzz-smoke` | parser fuzzing ([tests/fuzz/README.md](tests/fuzz/README.md)) |
| `python3.14 tools/check_distribution.py` | every tracked file is in `releases/runtime-files.txt` |

The scripts under `tests/guest/`, `tests/host/`, `tests/objc/` and
`tests/translate/` each describe their usage in their header. Most build an
ARM64 reference and an ARM64e guest, run the guest under JIT, interpreter and
AOT, and compare the output with the native run. Without `OUT`, a script
works in a new `mktemp -d` directory.

A passing runtime suite does not establish that an application or a system
image works; those are tested on the target system.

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
- The scripts that use a test switch (`HAO_LIBVAL_USER`, `HAO_SIGRETURN_USER`,
  `HAO_AOT_LIMIT_KB`, `HAO_BRIDGE_ABORT`, `HAO_NO_JIT_MEMORY`,
  `HAO_CODE_ALIAS`, `HAO_FORK_NOEXEC`, `HAO_AOT_LIST_DIR`, `HAO_AOT_FREE_MB`, `HAO_CRASH`,
  `HAO_SWIFT_WALK_FACTS`, `HAO_STRICT`) need a build compiled with
  `-DHAO_TEST_SWITCHES`; a release build ignores them. `HAO_STRICT=1` turns
  every report hao continues past (uncertified Swift values, UNKNOWN routes,
  `HAO_BRIDGE_CHECK` mismatches) into a `hao-strict v1` line and exit status
  86 (`docs/security-model.md`).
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
- The report-only list (`src/swiftvalue_report.inc`): boot an image with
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

- Ad-hoc sign every x86_64 executable you build (`codesign -s - BIN`);
  unsigned ones can hang in exec.
- Put a timeout on every guest run (`timeout -s KILL 60 ...`).
- Never launch GUI applications, app extensions or XPC services on the
  development host; they run on the target system.
- Never run APFS mutation tools (`newfs_apfs`, `apfs_*`) on the development host.
- Do not commit Apple binaries, credentials or files over 1 MB. Fixtures are
  built from source in this repository.
- Add every new file to `releases/runtime-files.txt`.
- Commit messages say what changed and why, and end with a `Tested:` line
  describing the checks that actually ran.
