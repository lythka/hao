# oclp-hardware

Builds the MacBookPro9,2 hardware overlay (input row `oclp_hardware`) from OCLP's
support files, and applies it to an offline Golden Gate System/Data pair. The system
stays Darwin 27; the overlay adds the legacy Intel graphics, wireless and audio
components that OCLP selects for this model.

## Inputs

- [OCLP 3.0.0-rc.5](https://github.com/dortania/OpenCore-Legacy-Patcher/releases/tag/3.0.0-rc.5),
  integrated by [`release/host-tools/oclp-integration`](../oclp-integration/README.md).
- [PatcherSupportPkg 2.0.5 Universal-Binaries.dmg](https://github.com/dortania/PatcherSupportPkg/releases/tag/2.0.5)
  (SHA256 `1c290781bc726759ff37a110ffcb7182a6c6fd3d8ebce112d134d482c8de52a3`), and
  its expanded root, read-only.
- OCLP's matching `payloads/Tools/RSRRepair`.

Universal-Binaries supplies hardware support, not all Tahoe donors; see
[Tahoe donors](../../../docs/inputs.md#tahoe-donors).

## Build and apply

```sh
python3.14 -I release/host-tools/oclp-hardware/oclp-hardware build \
  --psp-root /path/to/expanded-support \
  --psp-archive /path/to/Universal-Binaries.dmg \
  --rsr-repair /path/to/RSRRepair --out /path/to/new-hardware-artifact \
  [--profile release/host-tools/oclp-hardware/profiles/mbp92.json]
```

The artifact holds the selected files, an install map, its own installer and a
`build.json` with input and output hashes, modes and symlinks. The installer needs
only the artifact:

```sh
python3.14 -I /path/to/new-hardware-artifact/install-tools/apply apply \
  --artifact /path/to/new-hardware-artifact \
  --system-root /Volumes/OfflineSystem --data-root /Volumes/OfflineData \
  --report /path/to/new-application-report.json
```

Run it as root in a maintenance macOS, after the Tahoe framework bases and KDK
drivers are installed; it refuses the running root. Mounting, kernel collections
and snapshots are left to the image build.

## How it works

`profiles/mbp92.json` lists the nine OCLP patch sets selected for MacBookPro9,2 and
their file operations in order (`--profile` selects another model's reviewed map under
`profiles/<target>.json`, and `release/make-on-mac` routes `assembly["inputs"]["hardware"]`
automatically). Entries may specify `exclude_paths` to omit incompatible donor subpaths during extraction
(used by `profiles/mbp82.json` when merging Mojave `10.14.3` `OpenGL.framework` so Tahoe's
`CVMCompiler` and LLVM `32023` bitcode remain intact while `disk/image` routes `libGLVMPlugin.dylib`
to Apple's `libGLVMPlugin32023.dylib`). Entries with `"operation": "Remove System Volume"` delete
incompatible stock bundles on the offline System volume (reporting `removed` only when at least one
target existed), and optional `symbol_rebinds` entries rebind undefined Mach-O kext symbols in place
and ad-hoc re-sign the bundle (used by `profiles/mbp82.json` to rebind High Sierra
`IOAcceleratorFamily2.kext`'s `__ZN9IOSurface19getIndexedTimestampEy` to Tahoe
`IOSurface.kext`'s `const`-qualified `__ZNK9IOSurface19getIndexedTimestampEy`). `lib/` holds OCLP's own volume and file-operation code, ported with local imports
(`provenance.json` names the upstream files and their hashes).

## Model table (models.json)

`models.json` is OCLP's model data for every Intel Mac (124 models from `datasets/smbios_data.py`: board id, CPU
generation, stock GPUs, Wi-Fi, Bluetooth) and, per model, the hardware items and patch sets OCLP's own
`sys_patch` detection selects for that stock hardware on the donor build (Darwin 25.6, 25G332), with each patch set's
file operations. `oclp-models` makes it with OCLP's Python on the pinned source; nothing in it is written by hand:

```sh
PY -I release/host-tools/oclp-hardware/oclp-models --source OCLP_SOURCE --site SITE \
  --revision fd83bda09bdebc6d128287f5c599b5e0d679b8de --out release/host-tools/oclp-hardware/models.json \
  --check-profile release/targets/mbp92.json
```

`--check-profile` also runs the detection on the MacBookPro9,2's recorded hardware (its target's
`oclp_hardware_profile`) and stops unless both it and the stock row select `profiles/mbp92.json`'s nine patch sets in
order. `hao detect --compose` (`tools/hao/src/compose.py`) composes a target for any model from this table; see
[docs/design/generalize.md](../../../docs/design/generalize.md).

## Verify

```sh
python3.14 -I -B -m unittest discover -s release/host-tools/oclp-hardware/tests
```

`tests/test_models.py` checks `models.json`; with `OCLP_SOURCE`, `OCLP_PYTHON` and `OCLP_SITE` set it extracts the
table again and requires the same bytes.

The fixtures cover input hashes, file semantics, application order and use of the
standalone installer.

OCLP is BSD 4-Clause licensed; see [LICENSE.txt](LICENSE.txt).
