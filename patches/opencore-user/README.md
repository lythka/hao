# opencore-user

A machine's own OpenCore stays theirs (pack `user-opencore`): for a PC, or a Mac with a hand-made OpenCore, made with
`hao create-installer --opencore EFI` ([layout](../../docs/layout.md#composed-targets)).

## How it works

`pipeline/stages/build-efi.py` base `user` makes the image's base ESP from the user's EFI folder: the release's
OpenCore binaries, and only what macOS 27 needs merged into their `config.plist` (`tools/hao/src/byo_opencore.py`,
`tools/hao/data/opencore-merge.json`). It keeps their configuration as it was in `EFI/OC/config-yours.plist`.
[hao-opencore](../hao-opencore/README.md) then binds the kernel repairs, IntelCommpage and HaoExec as on every image,
and sets `boot-args` and the NVRAM Delete list whole. Right after it, `apply.sh` runs `src/merge_back.py`:

| What | Result |
|---|---|
| `boot-args` | every argument of theirs, in their order, then each of hao's whose name they do not set, then `-crypt_force_avx` unless set (CryptexFixup needs it on an AVX2 CPU; hao-opencore's arguments do not carry it) |
| NVRAM Delete | theirs and hao's, each once |
| ACPI, Booter, DeviceProperties, PlatformInfo, UEFI, Kernel Block/Emulate/Force | checked: byte for byte theirs, or the step fails and nothing is written |

`patch.json` declares what hao adds to their EFI folder (three kexts they may lack and the kept copy of their
configuration) and [edits/config.json](edits/config.json) what it changes in the configuration. Their own files are not
listed: they are theirs.

hao-opencore's reasons check accepts their elements because golden-run names their source in the kit's target data
(`unreviewed_base`: "your own OpenCore, kept as it is").

## Verify

- `python3.14 -I -B -m unittest discover -s patches/opencore-user/tests`

## Validation

Not booted: no machine with its own OpenCore has installed an image yet.
