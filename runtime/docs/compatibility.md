# Compatibility

hao targets the ARM64 and ARM64e code that macOS 27 ships, running on the
x86_64 libraries and kernel of an Intel Mac.

## Supported

**Instructions.** Base A64 integer, branch, load/store and system
instructions; LSE atomics, exclusive and acquire/release (including RCpc)
forms, with 16-byte atomicity through CMPXCHG16B; scalar and vector floating
point in half, single and double precision with FPCR rounding modes, FZ, DN
and FPSR exception flags; integer SIMD, including saturating, widening,
narrowing and dot-product forms; AES, SHA-1, SHA-256, SHA-512, EOR3 and PMULL.
arm64e pointer-authentication instructions are accepted: signing and
authentication leave pointers unchanged, and XPAC strips as the hardware does.

**Execution modes.** JIT, interpreter and AOT caches run the same instruction
semantics. Instructions without a native translation run through the
interpreter as a helper from translated code.

**Loading.** Chained fixups and legacy dyld info streams (rebase, bind, weak
and lazy binds), ARM-only dylibs and bundles loaded by guests or by native
`dlopen`/`NSBundle`, re-exports, interposing, thread-local variables and
initializers. C++ and Objective-C exceptions and `longjmp` unwind across guest
and native frames.

**Native libraries.** Guest code calls the native x86_64 frameworks directly.
The bridge converts arguments, results, variadic calls, structures and HFAs,
C++ standard library types with differing layouts, Objective-C messages and
blocks, and Swift calls described by mangled names, metadata and interface
units.

**Callbacks.** Native code calls guest blocks, function pointers, Objective-C
method implementations, Swift value witnesses, closures, protocol witnesses
and async continuations. Signals are delivered to guest handlers with ARM
register state.

**Swift.** Classes, structures, enums with supported layouts, generics,
existentials, key paths, actors, task groups and async/await across the
boundary, with runtime-sized values handled where the layout is proven.

## Known limitations

**Instructions**
- SVE, SME and SM3/SM4 are treated as undefined instructions.
- FPCR.AH, FIZ and NEP (FEAT_AFP) are RES0: hao does not advertise FEAT_AFP,
  so a write to them is ignored and they read back 0. Newer Apple silicon
  keeps them and changes some FP results.

**Execution**
- Only code in loaded guest images is translated. ARM64 code a program
  generates at run time (a JIT writing to `MAP_JIT` or heap memory) does not
  run: a call into memory the guest mapped or made executable with `mmap` or
  `mprotect`, or into memory that is not executable on the host, stops the
  program with a `bridge: REFUSED` diagnostic. Executable memory the guest
  creates by other means (`mach_vm_*`) is not recognised, and a call there
  runs as x86_64 code, as does a first call made from a guest signal handler
  or a native call through a pointer to such code.
- Raw `svc` system calls pass to the kernel, except: `sigaction`,
  `sigprocmask` and `__pthread_sigmask` take the same path as the libc calls
  (a trampoline in a raw `sigaction` is not called; hao runs the handler as
  libc's trampoline would), and `bsdthread_create`, `bsdthread_register` and
  `sigreturn` fail with `ENOTSUP` and a diagnostic.

**Loading**
- Lazy binds are resolved eagerly; `dyld_stub_binder` is not implemented.
- Threaded binds, text relocations and strong-definition coalescing are refused.
- Guest images are not unloaded after `dlclose`.

**Native boundary**
- Private APIs without a type description are bound by inference from the
  guest's code or left UNKNOWN; their values and ownership are not proven.
- Untyped C function exports of guest bundles are not callable from native code
  through `dlsym`.
- Some Swift value layouts (foreign nominal types, frozen or generic payload
  enums outside the proven cases) are refused rather than guessed.

**Identity**
- A routed program runs under hao's identity and without its entitlements;
  embedding preserves them ([security model](security-model.md)).

**Performance**
- Translated code is slower than native ARM code; sustained heavy workloads
  are not yet tuned.

## Apps with their own entitlements (Xcode and similar)

An arm64-only app that is not signed by Apple and carries entitlements does not
start through hao's launcher: LaunchServices reports "incorrect executable
format", and hao refuses with "claims entitlements hao cannot grant; embed it
with tools/hao-embed". Such an app is embedded once, so that each of its
programs starts under its own path, signing identifier and entitlements:

```sh
cp -R /Applications/Xcode.app ~/Xcode.app
python3 tools/hao-embed --scan ~/Xcode.app > programs.txt
python3 tools/hao-embed --in-place $(cat programs.txt)
```

- Each arm64-only program gets an x86_64 slice: hao's stub, signed ad hoc with
  the program's own signing identifier and entitlements. The program's arm64
  code is not changed; hao checks it against the record the stub carries.
- Embedding relinks the stub, so it needs Apple's linker for macOS 27 (the
  Command Line Tools or Xcode). On an Intel Mac that runs macOS 27 under hao,
  embed the app on a Mac that has them, with the same app version, and copy
  the embedded files over.
- The stubs' ad hoc signatures run on Macs set up with hao's boot
  configuration, as the macOS images hao is built into are.
- For a local installation on Intel, `--arm-app-member /absolute/Installed.app/Contents/…`
  selects the ARM slice of that executable and binds the selection to its installed path.
  Prepare each app-owned executable separately, including nested apps and helper tools.
  The outermost app defines the boundary for libraries. Missing or invalid required ARM code
  causes a load error. System shared-cache libraries can still execute natively. The selected
  native launcher restricts dyld environment instrumentation before guest startup.
  Use `HAO_VERBOSE=1` on a selected workload to inspect library routing. Restore the original
  executable to revert selection. Authored direct-exec tests cover this mode. LaunchServices,
  XPC activation, and a complete selected Xcode installation require separate validation.
- An app update replaces the embedded programs: embed it again.
- Laptop test 2026-11-14, image f112087 (26B131): Xcode 27.2 embedded this
  way starts and stays up for about 3.5 minutes, until a plug-in load fails.

## Telling a program the machine's real CPU

hao tells ARM programs that the Mac has an arm64 CPU, as an Apple silicon Mac
would. Programs that pick the architecture of code they build and run
from that answer then build arm64 code. Xcode's SwiftUI previews are one
such case: Xcode builds the preview for the CPU it is told of and runs it in
its own Intel preview agent, which cannot load arm64 code.

To tell a program the real CPU instead, add its signing identifier to
`~/Library/Application Support/hao/native-cpu` (for one user) or
`/Library/Application Support/hao/native-cpu` (for all users, owned by root):

```sh
mkdir -p ~/Library/Application\ Support/hao
echo com.apple.dt.Xcode >> ~/Library/Application\ Support/hao/native-cpu
```

- One identifier per line; a Team ID after it must also match; `#` starts a
  comment. The file must not be writable by group or others.
- The program is told the machine's CPU by `sysctl` `hw.*`, `host_info`,
  `uname` and `NXGetLocalArchInfo`. Its own architecture, as the process
  reports it, stays arm64.
- It takes effect when the program next starts. Other programs, including
  ones the listed program starts, are not affected.
- Xcode listed this way builds its SwiftUI previews for Intel. Its iOS
  simulators would see an Intel host, which they do not support.

## Results on the target system

The target is a MacBookPro9,2 running macOS 27.2.1 (26B131) built with
hao-patcher, whose Status lists the system-level results. The programs below
depend on hao-runtime; each line names where it was last shown. A program not
listed here has not been checked.

Shown working:
- Setup Assistant from Language to account creation, the menu bar, Dock,
  Finder and Control Center: laptop test 2026-11-15, image b124c40 (26B131).
- Safari loads pages and plays video; Maps shows the satellite globe and 3D
  buildings; Weather shows current conditions and the hourly and 10-day
  forecasts; Books, Calendar, Preview, News, Stocks, Terminal and System
  Settings open and stay running: laptop test 2026-11-15, image b124c40
  (26B131).
- WallpaperAgent starts without a crash on three boots (8c0d9ab): laptop test
  2026-11-15, image b124c40 (26B131).
- The Dock's right-click menu opens next to the Dock (1a290d7); Find My stays
  open for 5 minutes without an Apple Account (1a290d7): laptop test
  2026-11-16, development image e49b304 (26B131).

Fixed on main and shown with a development runtime (laptop test 2026-11-16,
development image e49b304, 26B131), not yet on a release image:
- Music opens its window within 10 s (5ae3d5e). An install of 2026-11-16 with
  an earlier runtime did not open it.
- The Dock keeps running through display resolution changes (6603027), and
  Freeform opens existing and new boards (9bff6bb).

Known not to work:
- Freeform: adding a sticky note ends the app.
- Books: the library grid ends the app after an EPUB import.
- Notification Center shows no widgets (seen 2026-11-15).
- Xcode: see the section above.

## Testing

Every instruction and boundary change is compared with native ARM execution of
the same code on Apple silicon:

- The instruction oracle runs randomized instruction sequences natively and
  through hao and compares the complete register, flag and memory state.
- Guest tests build a native ARM64 reference and an ARM64e guest from the same
  source, run the guest under JIT, interpreter and AOT, and compare output.
  Native helpers built universal stand in for system libraries.
- Loader, interface-unit, code-signature and type-encoding parsers have unit
  tests under ASan and UBSan and fuzz targets ([tests/fuzz](../tests/fuzz/README.md)).
- Packaging tools are tested on generated fixtures (`tests/tools/`).

Applications, extensions and system services are tested on the target system
(above). A passing test suite establishes the tested behaviour only; it does
not establish that every application works.

### Watching a user-owned application directory

Run `tools/hao-watch-apps ~/Applications --output ~/PreparedApps --stub /path/to/hao-stub --interval 30` as the user who owns the applications. On each scan a signed ARM-only app with a supported main executable gets a prepared copy at `~/PreparedApps/Name.app`. LaunchServices activation of this prepared copy on Intel remains unverified. Updates switch the link after validation. Removal, quarantine, and integrity failures withdraw the link on the next scan. Previously published generations are retained because running processes may still use their resources.

Add `--set-arm Name.app` to persist Translated ARM, `--set-native Name.app`
for Native Intel, or `--set-automatic Name.app` to clear the choice. ARM mode
prepares the bundle's macOS executables, including nested helpers, for the
existing selected-app loader. That loader selects ARM for bundled libraries;
system libraries retain the runtime's native boundaries. Native mode requires an Intel slice and copies the
original bundle unchanged. Automatic prepares ARM-only main executables and
leaves universal apps at their original paths. Launch the prepared copy when
using an explicit choice; the original installation remains unchanged.

`--status Name.app` reports the saved choice and published generation without
preparing or launching anything; it does not require `--stub`. If publication
fails after a choice was saved, the command fails and a later scan retries it.
A handled publication failure withdraws the launch copy. Abrupt termination can
leave the previous generation published; status reports both modes until the
next scan reconciles them. Legacy generations without a mode record report
`unknown` until the first scan replaces them.
It describes the launch copy, not the architecture of an already-running app.

Finder Get Info integration, enrollment at login and routing a launch from the
original path remain unimplemented. Early injected libraries and generated ARM
code are not supported by this selection mechanism. Large directories incur a
full signature and content scan.

### Explicit untouched-application developer launch

The internal runtime command `hao --arm-app /absolute/App.app/Contents/MacOS/App`
selects ARM code for that executable and bundled libraries without preparing a
copy or editing the application. This is an experimental per-process developer
route, separate from the persistent prepared-copy choices above. It requires an
ordinary unprivileged caller and signed executable. Entitlements, platform
policy, restricted/hardened signatures, launch/library constraints, set-ID
programs and DYLD environment overrides are refused. The same verified ARM
snapshot is handed to the loader; selection grants no identity or privilege.
A DYLD refusal cannot undo native constructors that ran before CLI main.

The process still has the launcher's kernel identity. Ordinary helper spawns
keep their native architecture selection; helpers can be launched explicitly
with the option for separate tests. Persistent original-path routing,
LaunchServices/Finder, XPC, kernel identity and entitlement preservation, early
injection and generated callbacks remain separate implementation work. This
command is not an Xcode or Preview launch solution. Automatic and the existing
mixed-architecture execution path retain their current behavior.
