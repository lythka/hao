# golden-gate-control-center-guards

Control Center's modules expand and collapse in steps, and on a slow CPU a step can run after the user has already
dismissed the panel or started another transition. This recipe makes each step check, when it runs, that the state
is still the one it was scheduled from. The panel then fades out after a quick close instead of showing its details
and vanishing, and details no longer expand after the user clicked away.

## Cause

In 27.2.1 (26B131) Control Center's `_BentoTransitionCoordinator` advances a module's expand or collapse one step at a
time: expand begin, start frame, end frame (with the animation), expanded, and the same four for collapse. Each step
is a closure queued with `DispatchQueue.main.async`, and each writes the next `TransitionState` without reading the
current one. A dismissal (or another transition) that the main thread handles between a step's scheduling and its
execution is overwritten by the late step. The window is the main thread's backlog, so it is wide on a CPU as slow as
the MacBookPro9,2's; native Control Center throttled to that speed shows the same behaviour.

## What changes

Only the arm64e slice of `System/Library/CoreServices/ControlCenter.app/Contents/MacOS/ControlCenter` (the slice hao
runs) changes. [src/ccguard.py](src/ccguard.py) writes six guard stubs into the zero padding of `__TEXT` after
`__eh_frame` and sends each step through its stub. A stub saves the step's argument registers, reads the
coordinator's state through its own getter, checks the case tag the step was scheduled from and, where the step
carries a module, that it is the same module, releases the value it read and then either tail-calls the unchanged
step function or returns. Three closures materialise the step's address with ADRP+ADD (their pointer-authentication
signing signs the new address unchanged); three sites call or branch to the step directly. The stubs are also added to
`LC_FUNCTION_STARTS`, since they are functions and hao's ahead-of-time translation takes its entry points from there:
three of them are reached only through the closures' signed pointers. The function-starts blob grows by 16 bytes and
the rest of `__LINKEDIT` moves with it.

The generator refuses unless the slice's LC_UUID (885273CF-C396-3570-834A-4A4048452FD9), every replaced instruction
word, the empty code cave, the step functions' place in `__text` and every load command that points into
`__LINKEDIT` are exactly as written down in it.

## How it is installed

Target step `src/kc-hook.sh`, after hao-runtime (or its variant) embedded the x86_64 stubs and before
[golden-gate-native-identities](../golden-gate-native-identities/README.md). It attaches the build's pristine System
(`golden_gate_userspace`'s `filesystem.dmg`, read-only) and runs `src/cc_guards.py install`:

1. Apple's original must have the pinned sha256, and the installed file must be exactly Apple's slices followed by
   one hao stub that names Apple's arm64e slice, laid out as hao-runtime lays out an embedded program, with an LC_UUID
   that follows hao-embed's rule.
2. The arm64e slice gets the guards and is signed ad hoc with Apple's identifier (`com.apple.controlcenter`), Apple's
   own entitlements blob and the hardened runtime (an ad hoc signature has no platform identifier; the runtime flag
   keeps dyld's environment variables out as the platform binary did). Special slots -1 and -3 are then bound to the
   bundle's Info.plist and resource seal, whose hashes must be the ones Apple's signature binds.
3. The installed stub's `__TEXT,__hao_slice` record is changed to name the new slice, its LC_UUID is recomputed by
   hao-embed's rule, and it is signed again with its own identifier, entitlements and flags and bound to the same two
   files. On 26B131 with the hao-runtime 019576f5 payload this is byte for byte the file hao-runtime's own
   `tools/hao-embed` makes from the guarded slices.
4. The file is written in place (same inode, as hao-install.py embeds) and the record
   `System/Library/CoreServices/golden-gate-control-center-guards.json` names the sha256s, cdhashes and guard
   addresses. A second run on an already guarded file writes nothing.

Code identity: the program is no longer Apple-signed, so golden-gate-native-identities lists it (`@arm64e` in its
`programs.txt`): its stub's cdhash answers `anchor apple` requirement checks as Apple's arm64e slice, kept with the
bundle files its signature binds under `/usr/lib/hao/originals`.

## Declared files

`patch.json` `files` declares the program and the record, both made by the target step (no row: the materialiser
defers them). There is no edit spec: the edit engine's specs describe x86_64 files, and this file's change needs the
stub hao-runtime installs on the target.

## Limits

- One program and one build: another ControlCenter (another LC_UUID) is refused, not guessed.
- The AOT cache of the program is made on the Mac after the first boot, as for every program; it covers the six
  stubs through their function starts.
- A later hao-runtime update keeps this program's stub (hao-install.py keeps a stub that names its arm slice) rather
  than embedding the new payload's.
- Only the late steps are stopped. The time each transition takes and the frames it skips on this hardware are Control
  Center's own main-thread work and are not changed.

## Verify

```sh
python3.14 -I -B -m unittest discover -s patches/golden-gate-control-center-guards/tests
# real inputs: CONTROL_CENTER_ORIGINAL, CONTROL_CENTER_EMBEDDED, CONTROL_CENTER_CONTENTS [, CONTROL_CENTER_REFERENCE]
python3.14 -I patches/golden-gate-control-center-guards/src/cc_guards.py make EMBEDDED ORIGINAL CONTENTS OUT
```

## Validation

NEEDS VALIDATION in a built image. Laptop test 2026-12-03 on a MacBookPro9,2 running 26B131 (dev image with hao-runtime
019576f5's embedded ControlCenter), with this recipe's output for that file (sha256 225a14de) and an AOT cache made
from it (all six guards are entries): Control Center opened and closed from its menu-bar item on first use and again,
fading out each time; a click on the menu bar 100 ms after a module's details were requested closed the panel with a
short fade, first use and again; no crash reports. With golden-gate-native-identities' row for it, `codesign --verify
-R='anchor apple'` on the bundle passes (it fails without). A click on the Control Center item itself while a module's
details are open returns the panel to its main view instead of closing it, the same with Apple's unguarded program.
