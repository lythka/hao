# Generalizing hao to other Intel Macs and PCs

Status: pieces 1, 2, 3 and 6 are wired into the v0.0.1 user path (below; [blank and composed
targets](../layout.md#blank-image)); 4 and 5 are design only. Nothing composed has been built or booted yet.

Goal: people other than the developers try hao on their own Intel Mac or PC, and either it works, or it degrades
to something that still boots, or it says plainly why not, before anything is erased. Each try ends in a report that
improves the next release.

## The golden rule

**The MacBookPro9,2 (13-inch, Mid 2012) is the golden target.** Everything is proven on it first. Generalization
never changes its target, its sets, its behaviour or its release gating:

- `compose()` returns the reviewed `pipeline/targets/mbp92.json` and `src/host-tools/oclp-hardware/profiles/mbp92.json`
  byte for byte for a MacBookPro9,2 (`tools/hao/tests/test_compose.py`, class `Golden`).
- The same test composes the 9,2 again with the golden rule switched off, from OCLP's table alone, and requires the
  same OCLP patch sets (in order, with their file operations), board id, GPU family, EFI settings, packs and the
  generated set of every profile whose target is `mbp92`. A change to OCLP's table, the packs or the composer that
  would move the 9,2 fails here.
- Release profiles keep naming `mbp92` (and `generic`); a composed target is never a release profile's target until
  it has its own boot proof, the same rule every recipe follows (`proven_on`).

## Where we start

| What | Today |
|---|---|
| Targets | `mbp92` (reviewed: recorded IORegistry, ESP, OCLP profile) and `generic` (software graphics, non-Apple firmware) |
| Packs | `detect` by any Intel, OCLP patch sets or board id; GPU packs exist only for the HD 4000 (`metal-3802`, `intel-hd4000`) |
| Detection | `hao detect`: a recorded OCLP profile for the model, else PCI rules that know only the 9,2's devices |
| EFI | `stages/build-efi.py` already builds OCLP's OpenCore for any model name (`base: oclp`) |
| OCLP | the pinned 3.0.0-rc.5 source with ssd-target's `Computer.from_profile` (OCLP's own detection on recorded hardware) |

What OCLP's data says about all 124 Intel models in its table, run through OCLP's own detection (the table below is
the composer's output, `hao detect --model M --compose DIR`):

| Result | Models | What they are |
|---|---|---|
| proven | 1 | MacBookPro9,2 |
| composed | 30 | the other Ivy Bridge Macs (MacBookAir5,x, Macmini6,x, MacBookPro10,2, iMac13,3), whose packs exist; and the Macs Tahoe supports natively (2017 and later, T2 Macs), for which OCLP selects no patch set |
| partial | 48 | Sandy Bridge, Haswell, Broadwell, Skylake, NVIDIA and AMD GPUs: no GPU pack yet, so graphics would run in software; some legacy Wi-Fi |
| unsupported | 45 | Core 2 (Yonah, Conroe, Penryn): no SSE4.2 or POPCNT, which hao-runtime requires |

## 1. Detect, then compose a target

**Decision:** a target is composed from OCLP's data, not written by hand per model. Our own data is only what OCLP
lacks for macOS 27.

- **OCLP's table, extracted once per OCLP pin.** `src/host-tools/oclp-hardware/oclp-models` runs with OCLP's Python on
  the pinned source and writes `models.json`: per model the board id, CPU generation, stock GPUs, Wi-Fi, Bluetooth,
  and the hardware items with the patch sets OCLP's `sys_patch` detection selects for that stock hardware on the
  donor build (Darwin 25.6, 25G332), plus each patch set's file operations. The extractor runs OCLP's real hardware
  classes (`present`, `native_os`, the Metal/non-Metal strip, `patches()`), never the host probes. It checks itself:
  on the 9,2's stock data and on its recorded IORegistry both selections equal `profiles/mbp92.json`, and the file
  operations are byte-identical.
- **Compose.** `tools/hao/src/compose.py` (`hao detect --compose DIR`, or `--model M` without the Mac):
  1. a model with a reviewed target gets it verbatim (golden rule);
  2. non-Apple firmware (a PC, a VM) or a model OCLP does not know gets `generic`;
  3. otherwise a composed target: model, board id, GPU families, CPU facts (the Mac's own `machdep.cpu` features when
     probed, else what the CPU generation guarantees), `efi_build` `base: oclp` with the 9,2's settings (none are
     model-specific; a test keeps them equal), `platform_data` empty; and a composed OCLP profile with the kept patch
     sets and their operations.
- **Coverage decides what is kept.** An OCLP hardware item (a GPU, a Wi-Fi card) is kept only if every patch set it
  needs belongs to a detectable pack; otherwise it is deferred and left out of the profile. An image never carries
  half of a hardware stack. This is also piece 6's default.
- **Packs follow** from the kept patch sets and the board id (`patches.py select_packs`), as for the 9,2 today. A
  model pack (OpenCore extras like the 9,2's early kexts and HID-proxy kext) stays optional: OCLP's model build
  already holds the model's USB map and quirks.

Next steps (not done): build the hardware overlay row for a composed model (`oclp-hardware build` from the composed
profile: the support-package `entries` are resolved then); let `golden-run` and `hao build-image` take a composed
target folder (`--targets DIR`, `patches.py` reading the OCLP profile beside it); run OCLP's detection on the Mac's
own hardware profile in the installer Recovery (ssd-target's `from_profile` needs OCLP's Python there) so upgraded
cards (Mac Pro, iMac MXM) are classified as they are, not as stock.

Open question for the Tahoe-native Macs (2017+): their GPUs need Tahoe's own drivers from the donor; the image takes
the Tahoe kexts golden-finalize installs, which were chosen for the 9,2. Which of Tahoe's GPU drivers the donor layer
installs for them is unverified.

## 2. Bring your own OpenCore

What real machines needed beyond hao's merge (firmware, quirks, input, the cryptex check): [own-opencore.md](../own-opencore.md).

**Decision:** for a PC (or a Mac with a hand-made OpenCore) hao merges only what macOS 27 needs into the user's own
OpenCore and never touches what makes their machine boot.

- **Kept as theirs** (`tools/hao/data/opencore-merge.json` `protected`, checked byte for byte after every merge):
  `ACPI` (SSDTs and patches), `Booter`, `DeviceProperties`, `PlatformInfo` (SMBIOS), `UEFI`, `Kernel.Block`,
  `Kernel.Emulate`, `Kernel.Force`, and every kext, quirk and boot argument of theirs.
- **Added by hao**, each with its reason (from `patches/hao-opencore` and `patches/opencore-generic`):
  Lilu, CryptexFixup and AMFIPass when absent (theirs kept); hao's boot arguments, read from hao-opencore's own edit
  spec so both stay one list, appended and never replacing one of theirs, plus `-crypt_force_avx` (inert without
  AVX2); SIP 0x803 unless their value already allows those bits; NVRAM Delete of `boot-args` and `csr-active-config`;
  `DisableLinkeditJettison`; `SecureBootModel` Disabled.
- **Bound at install:** the kernel repairs, the AMFI dyld-policy patch, IntelCommpage and HaoExec depend on the kernel
  collection `hao install` links (`kc.bind`, `hao.stamp`). The dry run lists them; install adds them.
- **Implemented now:** `hao create-installer --opencore EFI --dry-run` reads the EFI folder, prints the change list,
  what install will add and (at `--show-edits`) a unified diff of the configuration. Without `--dry-run` it refuses
  (exit 5) and touches nothing.
- **Next:** `hao install` takes the merged configuration as its ESP base instead of OCLP's model build (a
  `efi_build` `base: user` that copies their EFI folder), then hao-opencore's target step binds into it as today. The
  installer stick boots with the user's OpenCore too (the stick's ESP from their folder plus hao's Recovery entry).

## 3. Pre-install compatibility check

**Decision:** before any erase, the installer Recovery runs `hao doctor --target` on the machine itself and prints one
plain verdict. Its facts are the same as compose's, so the verdict and the image agree.

| Check | Source | Verdict when it fails |
|---|---|---|
| CPU instruction set: SSSE3, SSE4.1, SSE4.2, POPCNT | `machdep.cpu.features` (the requirement of `patches/hao-runtime`) | stop: "this CPU cannot run macOS 27 programs through hao" |
| AVX2 present | leaf 7 features | note: `-crypt_force_avx` is set; the AV1 encoder fix stays off |
| GPU stack | compose: kept graphics item → OCLP Metal (3802) pack; Tahoe-native → donor drivers; none → software | "graphics: accelerated (HD 4000)" / "graphics: software rendering" |
| Wi-Fi / Bluetooth | compose: kept networking item → its pack | "Wi-Fi: not supported, use Ethernet" |
| Firmware | `firmware-vendor` | Apple: OCLP's EFI; other: generic + `--opencore` |
| Disk | internal disk size, the installer's existing check | stop below 110 GB |

Output: three lines (verdict, what works, what will not) and `--show` for the table. Exit 0 proceed, 5 refuse (only
for the CPU and disk rows; a missing GPU or Wi-Fi pack is a warning, never a refusal).

## 4. Self-service user packs

**Decision:** a user pack uses the same pack and overlay engine as hao's own packs, so `hao patch` applies and
reverts it offline or live with nothing new to learn; it can only add files, kexts and plist edits.

```
my-pack/
  pack.json          {"format": 1, "name", "description", "detect": {...}, "phase": "installer" | "live-capable",
                      "layer": "user", "kind": "gpu" | "wifi" | ..., "files": [...], "requires": {...}}
  files/...          the files it installs (paths under System or Data)
  kexts/NAME.kext    OpenCore kexts (Kernel.Add, after Lilu when it names it)
  edits/NAME.json    edit specs (tools/edit-engine: expected bytes, new bytes, reason)
```

- `hao patch --pack DIR [--live | --root R]` materialises it with `pipeline/materialize.py` into an overlay and applies
  it like any other; `--revert` restores the snapshot or the recorded originals. Live only for `live-capable`.
- A user pack may not edit a file another pack declares unless that pack is named in `requires` (the ledger rule),
  and may not name a `dev` layer or a release profile.
- Every user pack carries `sha256` lines for its files and is checked on apply; `hao report` lists the user packs
  installed, so a report says what was changed.
- A community repository (`hao-packs`) holds reviewed packs with their proof (`proven_on`, as recipes), one folder
  each. hao never downloads from it on its own: the user names the pack.

## 5. `hao report --compat` and the compatibility matrix

**Decision:** one command gives an anonymous hardware fingerprint plus the result and opens a pre-filled issue; the
public matrix is generated from those issues.

- `hao report --compat`: the compose result (model, board id, CPU generation and features, GPU and Wi-Fi ids,
  support level, packs, deferred items), the hao release, the install route and how far it got (from the install
  record and the boot markers hao already logs), and the user's checklist answers. No serial, UUID, user, host or
  network names (the redaction of `hao report`).
- It prints a `https://github.com/lythka/hao-patcher/issues/new?template=compatibility.yml&...` link with the fields
  filled from the report (the template is `.github/ISSUE_TEMPLATE/compatibility.yml`, shipped with v0.0.1); nothing is
  sent by hao.
- `docs/compatibility.md` is generated from issues labelled `compatibility` (model, release, result, what works,
  link), by a maintainer script at release time; a model reaches "works" only with a report from a released build.

## 6. Graceful degradation defaults

**Decision:** unknown hardware leaves a working, plainer machine, never a half-patched one.

| Situation | Default |
|---|---|
| GPU with no pack (or partly covered) | its OCLP patch sets are left out; WindowServer's software compositor draws (as the generic image) |
| Wi-Fi with no pack | left out; Ethernet works; `hao detect` names the card and points to user packs |
| Unknown model, PC, VM | the `generic` target, with the user's own OpenCore on a PC |
| CPU without SSE4.2/POPCNT | refused before erase |
| A pack's recipe whose `requires` is unmet | skipped by `patches.py plan`, as today |

Each default is said once on screen by `hao detect` and the installer, and is in the report.

## What is implemented (v0.0.1)

| Piece | Files | Tests |
|---|---|---|
| Blank: the OS layer alone | `pipeline/profiles/blank.json`, `pipeline/sets/blank.txt`, `pipeline/assemblies/blank-26B131.json` | `pipeline/tests/test_blank.py` |
| OCLP model table | `src/host-tools/oclp-hardware/oclp-models`, `models.json` | `src/host-tools/oclp-hardware/tests/test_models.py` |
| Compose, fit to the release's overlays, write | `tools/hao/src/compose.py` (`compose`, `fit`, `materialize`, `verdict`), `pipeline/composed/` (git-ignored) | `tools/hao/tests/test_compose.py` |
| Composed targets in the pipeline | `pipeline/patches.py` (`target_file`, `oclp_profile`, `set_path`), `pipeline/ledger.py`, `pipeline/golden-run` (`composed_paths`, `unreviewed_base`) | `pipeline/tests/test_composed.py` |
| The user path | `tools/hao/src/builder.py` (`composed`, `mac`), `installer.py` (`ask_mac`, `own_opencore`), `hao detect` (verdict) | `tools/hao/tests/test_compose.py` `UserPath`, `test_installer.py` |
| Own OpenCore | `pipeline/stages/build-efi.py` base `user`, `compose.compose_own`, pack `user-opencore`, `patches/opencore-user` | `tools/hao/tests/test_byo_opencore.py`, `patches/opencore-user/tests` |

Not done: a build or boot of any composed target; hardware overlays for patch-set lists no reviewed target has
(they are deferred instead); OCLP's detection on the Mac's own hardware (upgraded cards are classified as stock);
pieces 4 and 5.
