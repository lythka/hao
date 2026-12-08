# Tests

```sh
make help                       # the gates; `make check` is the one for a runtime change
tests/check.sh --list [WORD]    # every entry of tests/check.list and what it checks
make B=build-ts TEST_SWITCHES=1 all && B=$PWD/build-ts tests/check.sh NAME...   # some entries
```

Each script's header says what it compares, its options and its known limits; `tests/check.sh`'s says how results and
skips are read. Most scripts build an arm64 reference and an arm64e guest and require the same output from native
arm64, the JIT, `--interp` and an AOT cache.

## What you need

An Apple silicon Mac with Rosetta (the arm64 references run natively, hao's x86_64 code under Rosetta), Xcode's clang and
swiftc with arm64e, Python 3.14 and `timeout` in `PATH`. No test needs root or the network, and none launches a GUI
application, app extension or XPC service.

Some cases use inputs that are not in this repository. Without one they print a `SKIP` line that
`tests/expected-skips.txt` does not accept, so the run fails instead of passing with cases unrun:

| Input | Used by | What to supply |
|---|---|---|
| `HAO_FS` | `guest/cli` (Apple-signed `ls`, trusted cdhash list), `tools` (MenuBarAgent bundle) | the path of a mounted macOS 27 System volume (read-only is enough) |
| `KC` | `tools` stamp cases | a BootKernelExtensions.kc of the target kernel |
| `PROFILE` | `host/sigpolicy` profile cases | a sandbox profile to check |

## Adding a test

Compare with native arm64, and see the test fail without the change. One minimal program is enough for a difference
between the two systems: put it in `tests/guest/gap/` and run it with `tests/guest/gapfixture.sh`. `host/repo-rules`
fails when a script is not listed, has no header or is missing from `releases/runtime-files.txt`.

## Not run by the gate

Tests for a Mac running a hao image ([target/README.md](target/README.md), `tests/guest/arm-app.py`,
`tests/guest/debugger-snapshot/laptop-accept.sh`, `tests/xcode-fixtures/run-demo.sh`), the scalar FP timing
`tests/guest/fpscalar_stable.sh` and the Rosetta diagnostic `tests/host/mapjit_fork.c`.
