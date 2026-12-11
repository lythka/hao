# corespotlight-fix

Standalone build for [golden-gate-corespotlight-compat](../README.md), for use outside the
image pipeline. See the patch README for the root cause and validation state. Run the commands from this folder.

## Build

Requirements: macOS with Xcode command-line tools/SDK, Python 3 and codesign. The SDK provides Apple's link stubs;
no Apple binaries are distributed here.

```sh
python3 patch build --output /absolute/path/to/artifacts
```

Builds with `release/build/build corespotlight` and prints a new artifact directory containing the signed
`corespotlight_compat.dylib` and `build.json`.

## Install

There is no install script. The recipe's declared files (`patch.json`, `edits/`) are made by
`pipeline/materialize.py` and installed from the overlays by an image build or `hao patch`, checked by sha256 and
refused over an unexpected daemon.

## Verify

Run the patch tests as described in the [patch README](../../../patches/golden-gate-corespotlight-compat/README.md#verify).

## License

Original project code is under the repository's [MIT license](../../../LICENSE). Third-party code and Apple
components keep their own terms; see [NOTICE.md](NOTICE.md).

## Revisions
- r1 2026-11-10 Initial public release.
