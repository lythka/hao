# Contributing to hao-patcher

Bug reports and pull requests are welcome. Please describe the macOS build, the
hardware and the exact image recipe you used, because most problems depend on all
three.

## Development setup

Maintainers work on an Apple silicon Mac with the Xcode command-line tools, Python 3.14 and QEMU (for boot
tests); building images there uses the builder VM and the inputs in [docs/inputs.md](docs/inputs.md), and building
our own assets from source needs Xcode 27. Users need none of this: a release builds its USB installer with `hao`,
without Apple silicon or a virtual machine ([the builder path](docs/builder-path.md)).

## Tests

Host tests use fixtures and never start a VM or touch a disk:

```sh
python3.14 -I -B -m unittest discover -s pipeline/tests
python3.14 -I pipeline/patches.py check
```

Each tool and patch with a `tests/` folder (or a `test.sh`) documents its own
command in its README; run the suites for the code you change. Then build an image
and boot it in [QEMU](src/vm/qemu-vm/README.md) before you test it on hardware.

## Changing a fix

A fix is a recipe in `patches/` plus the source that builds its inputs.
[patches/README.md](patches/README.md) describes the format. In short:

- A recipe is identified by the digest of what it installs (`pipeline/patches.py digest NAME`): there is no
  revision to bump, and a README or test change changes nothing.
- A change to what it installs drops its proof: the `proven_on` entries name the old digest. A maintainer adds an
  entry with the new digest after a boot test.
- Keep version-specific data (OS builds, models, hashes) in input rows, targets and
  `patch.json`, not in pipeline code.

## Worked example: one recipe change, clone to pull request

This replays commit `f2e7a11e`, which added one launchd service to
[golden-gate-unsupported-daemons](patches/golden-gate-unsupported-daemons/README.md).
On Macs without a Secure Enclave, `com.apple.prngseedd` exits at once and launchd restarts it about every 10 s.
None of these steps need the store, a VM or a Mac to test on.

**1. Edit the recipe**: one line in `patches/golden-gate-unsupported-daemons/src/disabled-daemons.txt` (the label
and its reason, with the evidence), and a sentence in the README saying why the label is there.

**2. Run the recipe's own suite and the format check:**

```sh
python3.14 -I -B -m unittest discover -s patches/golden-gate-unsupported-daemons/tests
python3.14 -I pipeline/patches.py check
python3.14 -I pipeline/patches.py manifest    # docs/MANIFEST.md shows each recipe's digest; the tests compare it
```

If you add a recipe to a profile (`pipeline/profiles/NAME.json`) or remove one from it, also regenerate that profile's set:
`python3.14 -I pipeline/patches.py set pipeline/profiles/NAME.json pipeline/sets/NAME.txt`.

**3. Check what needs testing again.** After you commit, `python3.14 -I pipeline/patches.py diff HEAD~1 HEAD` lists
the recipes whose digest changed: here only `golden-gate-unsupported-daemons`. Another recipe in the list means your
clone was stale or you changed something else. A README-only commit lists nothing.

**5. Commit, then run CI.** `pipeline/ci` runs every check a push must pass: the format, sets, edit specs, the release
matrix, hygiene and every test suite. It checks out the committed tree in a temporary worktree, so commit first:

```sh
git commit -am "golden-gate-unsupported-daemons: disable prngseedd (no SEP)

Tested: unsupported-daemons tests; patches.py check; pipeline/ci"
python3.14 -I pipeline/ci                  # about 80 s; ends "ci: COMMIT PASS: N checks, 0 failed"
python3.14 -I pipeline/ci --list           # the checks it runs
python3.14 -I pipeline/ci --only layout    # one check while you iterate (--here: uncommitted tree)
```

Maintainers run the same command on your pull request.

**6. Open the pull request.** Say which suites and CI you ran and what still needs a boot. A boot-only change
(here: the service stays off and nothing else respawns) stays unproven until a maintainer's boot test on the model
and macOS build it targets adds a `proven_on` entry with the new digest.

## Rules

- Never commit Apple binaries, IPSW or installer contents, kernels, caches or files
  larger than 1 MB. Store them under `store/` and record their SHA256 in an input row.
- Never run APFS formatting or mutation tools (`newfs_apfs`, `apfs_*`) on the host;
  they run only inside the builder VM.
- Ad-hoc sign every x86_64 binary you build before running it (`codesign -s - FILE`).
- Never launch GUI applications built for the target on your host.
- Third-party source is a `third_party/` submodule pinned by commit (shallow, with a `NAME.sparse`), or a small
  vendored folder; each has a row in `third_party/components.tsv`, from which `third_party/notice` writes
  `NOTICE.md`'s table. Changes against upstream go in `third_party/patches/NAME`.
- The repository is public: `pipeline/tests/test_private_references.py` fails on paths into private repositories or home folders.

## Commit messages

Say what changed and why, and end with a `Tested:` line that says what you
actually ran.
