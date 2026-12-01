# golden-gate-dyld-internal

Makes dyld, and only dyld, count as an Apple-internal install, so the `ic_csr_internal=1` boot-arg can go.

## Why
macOS 27's x86_64 dyld loads on-disk roots of shared-cache images (OCLP's Metal wrapper and MetalOld, which replace
27's Metal on the HD 4000) only when `dyld4::SyscallDelegate::internalInstall()` is true, i.e. when
`csr_check(CSR_ALLOW_APPLE_INTERNAL)` succeeds. Until hao-opencore r52 the `ic_csr_internal=1` boot-arg made
IntelCommpage report that bit to every process. os_variant then made the whole system an Apple-internal build:
mobileassetd asked Apple's internal asset server, so Spotlight's ranking models, Siri and language assets never
downloaded (Spotlight listed apps below web results).

## What it changes
`usr/lib/dyld` (hao-runtime's replace/dyld, installed by hao-runtime earlier in the set), x86_64 slice only:

| Where | Before | After |
|---|---|---|
| `dyld4::SyscallDelegate::internalInstall() const` + 9 | `call _csr_check` (E8 rel32) | `xor eax,eax; nop dword [rax]` (31 C0 0F 1F 00) |

`edits/dyld.json` declares it (literal, anchored at the symbol, the call's offset masked; one match or it refuses) and
an ad-hoc signature with hao-runtime's identifier `com.apple.darwin.ignition`; `patch.json` `files` declares the file.
`pipeline/materialize.py` makes it on the build Mac (signed there ad hoc), and the image build installs it from the
overlays at the recipe's turn in set order, checked by sha256, with the declared mode, owner and flags (root:wheel 0755
`restricted`). The overlay installer refuses the edit if the dyld it finds differs from the one the materialiser
started from. The shared cache rebuild accepts the host-signed dyld by code identity
(`pipeline/cache-rebuild/26B131-inputs.json` `code_identity`). hao-opencore r52 refuses an image whose dyld lacks the
edit, and `hao patch` treats an edited dyld as loading on-disk roots (`tools/hao/src/livepatch.py`).

## Verify
```sh
python3.14 -I -B -m unittest discover -s patches/golden-gate-dyld-internal/tests   # HAO_DYLD=PATH: a real dyld
```
On the laptop: `sysctl kern.bootargs` has no `ic_csr_internal`; OCLP's Metal still loads (`vmmap` of WindowServer shows
`MetalOld.dylib`); `log show --predicate 'process == "mobileassetd"'` names the public asset server; Spotlight finds
Terminal as its top hit.

## Validation

Laptop 2026-11-19, a MacBookPro9,2 with image 8305fdd (26B131, built from fb6542df with r4): the boot-args have no `ic_csr_internal`; OCLP's Metal loads (GPU text recognition and the argument-buffer probes pass); mobileassetd used only Apple's public asset hosts (gdmf.apple.com, mesu.apple.com, updates.cdn-apple.com); Spotlight finds Terminal first. On a release-EFI image of the same day (csr-active-config 0x803) a csr_check of CSR_ALLOW_APPLE_INTERNAL from a normal process is refused, as user and as root, so only dyld counts as internal. The "InternalBuild" : "true" that mobileassetd sends on auto-asset requests is Apple's own: it marks every request that allows the same version, and stock macOS 27.2 (26B123) sends it on the same requests (evidence patcher-20261119-stock-26B123-mobileasset-internalbuild: 44 of 44 auto-asset requests that allow the same version, and no other).

## Revisions
- r6 2026-11-27 The hook is gone; the files install from the overlays (patch.json and edits/ are the recipe).
- r5 2026-11-19 Validated r4 on hardware (Validation). Nothing it installs changes.
- r4 2026-11-17 Status product (was experiment): it ships in the release profiles. Declaration only; `validated` stays false until a boot proves the re-cut. Nothing it installs changes.
- r3 2026-11-17 Declares its scope (`requires`, docs/requires.md): edits the 26B131 runtime's dyld. Nothing it installs changes.
- r2 2026-11-16 Declares its pack (base): recipe layout format pass; its pack decides the machines (applies.models dropped); nothing it installs changes.
- r1 2026-11-13 internalInstall() answers true in dyld only (owner chose this over the boot-arg, 2026-11-13).
