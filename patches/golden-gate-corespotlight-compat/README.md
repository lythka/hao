# golden-gate-corespotlight-compat

Adds `-[CSSearchQueryContext compiledRankingFactsConfiguration]` to Darwin 27.0's x86_64 CoreSpotlight, loaded into
the native `corespotlightd` and `managedcorespotlightd`, which call it for every Spotlight query. Without it both
daemons crash on every query.

## Root cause

`corespotlightd` and `managedcorespotlightd` are universal and run natively. SpotlightDaemon's
`-[SPCoreSpotlightTask _makeSIQueryWithQueryString:queryContext:]` sends `compiledRankingFactsConfiguration`, but
26A428's x86_64 CoreSpotlight (the Rosetta slice) lacks that method; only the arm64e build has it. The query raises
"unrecognized selector", and libdispatch's callout unwind information then makes libunwind fault instead of
aborting cleanly. Each crash also starts a ReportCrashService that costs about 20 s of CPU, so the daemon's restart
loop keeps the machine busy. Both slices have the `_compiledRankingFactsConfiguration` ivar and
`-rankingFactsConfiguration`; x86_64 `_CSRankingModelConfiguration` has no `-compile`.

26B131 (27.2.1) is the same: its x86_64 CoreSpotlight 2465.1.9 (UUID `534B9EB3-36F4-3D46-9640-3E5181279147`) still
lacks the getter and has the `NSDictionary` ivar `_compiledRankingFactsConfiguration`, `_CSRankingModelConfiguration`
still has no `-compile`, and the x86_64 SpotlightDaemon still references the selector. The library looks the class
and ivar up by name, so the same artifact serves both builds.

## How it works

`src/shims/corespotlight/corespotlight_compat.m` builds `corespotlight_compat.dylib` (x86_64, links Foundation and CoreSpotlight). At
load it adds the getter only when the class lacks it, mirroring the arm64e code: with a ranking configuration it
returns `[configuration compile]` (nil where x86_64 has no `-compile`, which selects default ranking); otherwise the
ivar. If Apple ships the method, the library does nothing.

The recipe (after `golden-gate-userspace` in set order) appends `LC_LOAD_DYLIB /usr/lib/corespotlight_compat.dylib`
to the x86_64 slice of both daemons (other slices unchanged), re-signs each ad hoc with its identifier, entitlements
and flags (no hardened runtime, so no library validation), and installs the dylib. The two daemon edits (and the
installed library) are declared in `edits/corespotlightd.json`, `edits/managedcorespotlightd.json` and `patch.json`
`files`: one required `LC_LOAD_DYLIB` (timestamp 2, versions 1.0.0) and an ad-hoc signature with each daemon's own
identifier; `tests/test_edits.py` proves the engine writes the same bytes as `src/add_load_dylib.py`.
`pipeline/materialize.py` makes the files on the build Mac (the daemons signed there ad hoc), and the image build
installs them from the overlays at the recipe's turn in set order, checked by sha256, with the declared mode, owner
and flags (root:wheel 0755 `restricted`). The overlay installer refuses an edit over a daemon other than the one the
materialiser started from. The shared cache rebuild accepts the host-signed daemons by code identity
(`pipeline/cache-rebuild/26B131-inputs.json` `code_identity`).

## Build

```sh
python3.14 -I src/build corespotlight --artifact /path/to/artifacts
```

Needs Xcode clang/SDK and codesign. Produces `corespotlight-DATE-HASH12/` with the ad-hoc-signed
dylib and `build.json`; point input row `corespotlight_compat_shim` at the dylib. [src/shims/corespotlight](../../src/shims/corespotlight/README.md) wraps
the same build and an offline installer for use outside the image pipeline.

## Verify

```sh
CORESPOTLIGHT_SYSTEM=/path/to/26A428/SystemRoot \
  python3.14 -I -m unittest discover -s patches/golden-gate-corespotlight-compat/tests

python3.14 -I -B -m unittest discover -s patches/golden-gate-corespotlight-compat/tests
# CORESPOTLIGHT_CORESPOTLIGHTD / CORESPOTLIGHT_MANAGEDCORESPOTLIGHTD=PATH: edit specs also run on Golden Gate's own daemons
```

The getter test runs the dylib under Rosetta on an Apple silicon Mac (whose x86_64 CoreSpotlight lacks the getter
too): the method is absent before loading and present after, returns nil for a fresh context and the ivar's value
when set. The load-command test edits the 26A428 daemons from `CORESPOTLIGHT_SYSTEM` (skipped when unset) and checks
that only the x86_64 slice changes. On the target, the unified log has `corespotlight-compat: added ...` and both
daemons keep their PIDs with no new crash reports.

## Validation
Laptop 2026-11-11, image 4d1c48c (26B131): Spotlight queries run through corespotlightd and mds and return results.
Earlier: The host getter and donor Mach-O tests pass and the dylib builds with `-Werror`; installation in
a built image and stable daemons on the MacBookPro9,2 are not yet proven.

## Revisions
- r10 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r9 2026-11-17 Status product (was experiment): it ships in the release profiles. Declaration only; `validated` stays false until a boot proves the re-cut. Nothing it installs changes.
- r8 2026-11-17 Declares its scope (`requires`, docs/requires.md): shim rows for both builds. `proven_on` records the laptop boot of 2026-11-11. Nothing it installs changes.
- r7 2026-11-16 Declares its pack (base): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r6 2026-11-12 Declare install attributes in patch.json `files` (root:wheel 0755 and `restricted` on both daemons and the library), as the hook sets them, so overlays carry them; the hook is unchanged. Keeps r4's validation: what it installs is unchanged (validated_digest).
- r5 2026-11-12 Declare the daemons' load command and the installed library in edits/*.json and patch.json files; the hook is unchanged. Keeps r4's validation: what it installs is unchanged (validated_digest).
- r4 2026-11-11 Checked against 26B131: the getter is still missing and the ivar unchanged; the 26A428 artifact serves it unchanged.
- r3 2026-11-10 Initial public release.
