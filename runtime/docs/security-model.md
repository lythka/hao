# Security model

hao runs ARM code that the Intel kernel cannot validate itself. This page
describes how a guest reaches hao, which checks hao applies in place of the
kernel's, and what a guest keeps or loses of its identity.

## Exec routing

HaoExec registers an image activator that looks only at the first page of a
file: an `MH_EXECUTE` arm64 header, or a fat header with an arm64 slice and no
x86_64 slice. For such a file it hands the kernel the interpreter line
`#! /usr/libexec/hao --`, so a file whose name looks like an option is still
the program. The kernel validates only `/usr/libexec/hao`; the guest's
signature is checked by hao.

HaoExec is stamped for one kernel by `kext/stamp_identity.py`. The stamp holds
the unslid addresses of a few kernel functions; at load, HaoExec requires all
of them to give the same slide before it reads the kernel header, so a kext
stamped for another kernel never dereferences a guessed address. The activator
table must be exactly `[mach, fat, shell, NULL]`. Stamp every boot kernel
collection with the stamper from the same commit as the kext.

The interpreter path is a constant compiled into HaoExec. Nothing at run time
can change it: there is no `kern.hao.interpreter`, because a writable path
would let one sysctl write send every ARM exec on the machine to another
program. Root can turn routing off and on with `kern.hao.enabled`, and
`kern.hao.routed` counts routed execs.

Once its activator is installed, HaoExec refuses to unload. The kernel calls
the activator through a table slot without holding a reference on the kext,
so there is no moment at which its code is known to be unused. Set
`kern.hao.enabled=0` to stop routing; restart to remove the kext. HaoExec
writes the table slot once, at load, with one aligned pointer store, and
stays inactive on a kernel that has CR4.CET set.

Anyone can run `/usr/libexec/hao FILE` directly, so routing adds no privilege
and every check lives in hao.

### The program's descriptor

A routed process is `/usr/libexec/hao`, which must read the program to load
it. A sandbox may allow a process to run a file but not read it. Swift's
macro plug-in server runs under a profile that allows `process-exec*` and
reads only of `*.dylib`. Natively such an exec works, because the kernel
loads the program without a file-read check. Under hao, the open was refused.
HaoExec therefore gives the routed process a read-only descriptor of the file
the kernel ran, as XNU gives Rosetta the main binary's
(`kern_exec.c`, `CONFIG_ROSETTA`).

- **When it is made.** The routing pass records the program's vnode against
  that exec's `image_params`. The descriptor is made only in the
  interpreter pass, after the Mach-O activator accepted hao's image. That is
  past the exec's point of no return, so a failed exec never keeps the
  descriptor.
- **Which file.** HaoExec acts only if `ip_scriptvp`, where XNU holds an
  iocount on the script, is the vnode it recorded. A different
  `image_params` layout therefore gives no descriptor.
- **How it is made.** The steps are those of the kernel's own setuid-script
  descriptor in `exec_shell_imgact`, plus Rosetta's `VNOP_OPEN` so that the
  close balances. The private callees (`procfdtbl_releasefd`, `fp_drop`)
  and the structure offsets are stamped from that block of this kernel's
  code. Every exported call in the block must land on the symbol it names.
  If the stamper does not find the block, it stamps zeros, and HaoExec routes
  without descriptors (`kern.hao.exec_fd` is 0).
- **How hao takes it.** The descriptor is read-only and non-blocking, and has
  no close-on-exec flag, so it reaches hao's second stage. Stage 2 takes a
  descriptor with exactly those flags and the program's device and inode
  (`include/hao/execfd.h`). It duplicates it close-on-exec at 3 or above
  and closes the original, so the guest does not inherit it, and a closed
  standard descriptor stays closed. Stage 2 loads the program from that
  descriptor, the file the kernel ran, and checks its signature there as
  before.

The descriptor gives a process no file it could not already run. A sandboxed
process can read the program through it, as a native process can read its own
mapped code and as a Rosetta process holds its binary's descriptor.
`kern.hao.exec_fds` and `kern.hao.exec_fd_errors` count descriptors given and
failed.

## Installation

`tools/hao-install.py` runs as root on a System volume and takes file names
from the payload's manifests. Each name must be a relative path, already
normalised, without `..`: one that is not fails the install before anything
is written. The installer follows no symbolic link for such a name or for a
runtime file: a link in the payload's tree, among the directories of a
target, or where a file is to be written fails the install.
`tools/hao_release.py` applies the same rule when it checks and materialises
a bundle.

The payload must hold exactly the files its `payload-manifest.json` lists,
each with its sha256: a file it does not list (a LaunchDaemon added under
`root/`, for example), a symbolic link or special file, a missing file other
than an AOT cache (made after the first boot), a listed file whose sha256
differs, a set-ID or sticky file under `root/`, or two `root/` names that are
one file on a case-insensitive volume fails the install before the first
write. The installer then copies every payload file it will read into a
private directory used through a descriptor, checks the copy's sha256
against the manifest and reads only the copy (checked by inode), so a
payload that changes during the install changes nothing that is installed.
It installs only the listed `root/` files, root:wheel, 0755 or 0644, each a
new file renamed into place through directory descriptors, and opens
programs to embed and files to replace the same way, following no link. The manifest's
hashes give consistency, not authenticity: whoever can rewrite the payload
can rewrite its manifest too, so the image builder must take both from an
authenticated source.

A hao stub (an executable x86 slice, of any subtype, that names libhao in a
library command of any kind or as a string; the payload's own
`/usr/libexec/hao` with its `__TEXT,__hao_cli` marker is the launcher, the
marker anywhere else proves nothing) must name its file's ARM slice in
`__TEXT,__hao_slice`. The installer embeds no stub that does not, gives a
manifest program that still carries an older hao stub this payload's stub
when that yields the recorded result, and fails if any other file in the
System volume carries a stub without that record.

The build-time tools (`hao-image-payload`, `hao-embed`, `hao-trust-list`,
`stub_identity_gate.py`, `hao-runtime-on-mac`, `hao_release.py`) assume a
build host whose inputs (the System root, the x86_64 cache, the hao build)
and working directories no other user can write. They refuse what they can
see breaks that (a shared temporary directory or output directory, an ACL
granting write, a link where a file is written) but do not defend against
another local user changing their inputs while they run. `hao-install.py`
additionally defends against hostile payload contents: what it installs is
only what the payload's manifest lists and hashes, read from private copies.
Neither makes the manifest authentic: that is the image builder's input.

The packaging tools read Mach-O files, code signatures and interface units
from the image being built. Their readers share one bounded load-command walk
(`hao_fat.load_commands`) and refuse malformed or truncated input with an
error instead of hanging or failing with a traceback; `tests/fuzz` holds the
inputs that once did.

## Guest signature checks

Before running a guest through the command-line route (`hao PROGRAM`, which is
also every routed exec), hao checks the slice it will run (arm64e, else arm64):

| Guest | Result |
|---|---|
| Signature present but invalid (malformed, a page or sealed blob that does not match its hash, bytes outside the signed range, a CMS that does not sign this CodeDirectory) | refused |
| Unsigned | refused; `--allow-unsigned` (`HAO_FLAGS=u`) runs it, in an open-tier process only |
| Ad hoc or non-Apple signature, entitlements within hao's own (`allow-jit`, `disable-library-validation`, `get-task-allow`) | runs |
| Ad hoc or non-Apple signature claiming any other entitlement | refused: it would run without them, under hao's identity |
| Apple (listed, a platform binary to the kernel, or `anchor apple`) | runs; its entitlements are not carried |
| Set-user-ID or set-group-ID whose owner or group this process is not | refused |

Refusals exit with status 126 and a `hao[prog:pid]:` diagnostic; `-v` prints
the verdict, who gave it and the cdhash. A switch that the process's tier
ignores (`--allow-unsigned`, `HAO_FLAGS` or `HAO_TRUST_LIST` outside an
open-tier process) is named on standard error whatever the verbosity:
`hao: --allow-unsigned ignored (guarded process)`.

### Integrity

hao validates the embedded signature as xnu does: the superblob structure, the
CodeDirectory of highest hash rank and its cdhash, every page hash up to the
code limit, and the special slots of every blob the superblob carries
(requirements, entitlements, DER entitlements, launch constraints). The code
limit must reach the signature and nothing may follow it. The signature's
own bytes past the code limit are not all sealed by its hashes, so nothing
the loader or the program uses may reach into them: no segment but a
read-only, non-executable `__LINKEDIT` (exactly that 16-byte name; so no
fixup slot), no section of any segment or type, zero-fill included
(initializer offsets and pointers among them), and no linkedit
data a load command names (fixups, exports, function starts, symbol
tables). A slice where one does is invalid. So every byte the loader maps as code or reads is
hashed. This is necessary because hao maps guest
`__TEXT` as data, and the kernel enforces page hashes only for executable
mappings. The Info.plist, resource-directory and application slots name files
outside the Mach-O; exec does not check them, and neither does hao.

A slice has one signature and hao has one reader for it
(`hao_codesig_parse` in `src/loader/libval.c`). A slice with a second
`LC_CODE_SIGNATURE` is not loaded, and a signature with two CodeDirectories
of one hash type is invalid. Integrity, the checks of this section, the
signer and the library-validation policy are all decided on the one
CodeDirectory that reader chose, in the bytes the image is built from.
`tools/hao_codesig.py` reads signatures for the packaging tools by the same
rules; `tests/tools/test_codesig.py` requires the same verdict, cdhash and
policy from both for 8168 inputs: the fuzz corpus and fixed changes to it.

### Who signed it

The first route that answers decides:

1. **Ad hoc**: nobody. Integrity is the whole check.
2. **Trusted cdhash list**: Apple. `tools/hao-image-payload` writes
   `/usr/lib/hao/trusted-cdhashes` with `tools/hao-trust-list`: the cdhash of
   every arm64-only program, library and bundle under the image's root that
   passes `codesign --verify --strict -R='anchor apple'` on the build host
   (codesign checks a private copy of the bytes the cdhash was computed
   from, so a file changed meanwhile is not listed under another's check). hao
   reads the list only if root owns it and every directory above it, and
   nobody else can write them. `HAO_TRUST_LIST=/abs/file` adds a list in an
   open-tier process, for tests. A process reads the lists once, when it
   first needs them, and keeps what it read.
3. **Kernel**: `fcntl(F_ADDFILESIGS_INFO)` registers the slice's signature
   (AMFI validates the CMS with CoreTrust) and returns the cdhash the kernel
   chose, which must be hao's; `F_GETSIGSINFO` says whether it is a platform
   binary. A different cdhash means the file was rewritten in place and is
   refused.
4. **Security.framework**: the CMS over the CodeDirectory, then
   `anchor apple`. This is the only route that needs `trustd`, and only
   CMS-signed guests that are in no list and that the kernel does not register
   reach it. For the main executable hao asks in a short-lived fork of the
   process that is about to run the guest and takes only that child's exit
   status, for the cdhash the parent computed itself. The fork is this code by
   construction; no program is started by path to give the answer.
   Security.framework is loaded in the child only.

The list exists because an x86_64 kernel accepts only CodeDirectories with
4 KiB pages, and Apple's arm64 code is signed with 16 KiB pages: route 3
cannot answer for Apple arm64 code on Intel. It also means the check needs no
daemon, which matters for programs that launchd starts before `trustd`.

### Check and load the same bytes

The launcher runs in two stages. The first only re-executes hao with the
guest's arguments and the ObjC tagged-pointer switch. The second, which is
the guest's process, opens the file, takes the slice it will run once,
applies the checks above to those bytes and builds the image from them.
Security.framework, where it is asked, opens the path itself; its answer
counts only for the cdhash hao computed on the bytes it took.

Natively the kernel validates each page of a signed image as it pages it
in. Nothing does that for pages hao maps as data, so hao must not read a
guest file twice: whoever may write the file could change it between the
check and the load. How the slice is taken depends on whether the file can
change at all:

| File | How its slice is taken |
|---|---|
| On the volume the system booted from, mounted read-only (the System volume, sealed or booted from an APFS snapshot: `MNT_ROOTFS` and `MNT_RDONLY`), owned by root, not writable by its group or others, without an ACL | Mapped. Its pages are shared with every process that maps the file, as natively |
| Any other file, root-owned or not: the data volume (`/Applications`, `/Library`, `/usr/local`), a disk image, a removable or network volume | Read once into memory. The mach header, load commands, signature, hashed pages, linkedit data and segments all come from that copy; rewriting the file, or the storage under it, during or after the load changes nothing in the process |

Owner, mode and ACL say who may write a file through its volume, not who
controls the storage under it: a disk image's owner can change a root-owned
file in it without any write bit. So only the read-only System volume is
mapped.

A copied image shares no memory with its file or with other processes. It
costs its slice's size in anonymous memory, per process, for as long as it
is loaded: 7.2 MB more peak footprint for an 8.4 MB library and 66 MB for a
67 MB one, measured. The programs that loaded them ran in 0.04 s and 0.21 s,
against 0.04 s and 0.20 s with the files mapped. For root-owned programs on
the data volume, which were mapped before, measured under Rosetta: the
Command Line Tools' `clang --version` (124 MB slice) went from 51 MB to
142 MB peak footprint, in 1.00 s both ways (median of 5); `git --version`
(3.8 MB) from 7.4 MB to 10.2 MB, 0.06 s both ways. Guest libraries are
taken the same way as the main executable.

The loader also bounds what a guest file may claim: 4 MiB of load commands,
256 MiB for an exports trie, chained fixups, a legacy dyld stream or
function starts, 4 MiB for a lazy-load record. The first segment must be
readable and hold the mach header and every load command, and a fat header
must name the cpusubtype its slice's own header has.

What the first stage passes in the environment is a hint and carries no
trust: `HAO_EXEC` is the path, `HAO_EXEC_FLAGS` the command line's switches.
Anyone can start hao as its own second stage; the file is checked all the
same. Each command-line switch is honoured where the environment switch of
the same effect is: `-v` as `HAO_VERBOSE` and `--interp` as `HAO_INTERP`,
`--stats` and `--allow-unsigned` in an open-tier process only. An inherited
`HAO_FLAGS` is honoured in an open-tier process only.

## Library validation

hao's processes carry `disable-library-validation` because `libhao` is ad
hoc signed. The policy is read from the main executable's ARM slice, from
the CodeDirectory whose signature and page hashes hao has just verified on
the bytes it loads; a main executable whose signature does not verify is not
run, in the embedded form too. When that slice is a platform,
hardened-runtime or library-flag binary without its own
`disable-library-validation`, hao:

- sets `CS_REQUIRE_LV` on the process once `libhao` is mapped, so the kernel
  refuses non-platform native libraries of another Team ID. If the kernel
  does not take the flag, the program is not run (status 126): it would
  otherwise load native libraries that it cannot load natively. A sandbox
  the kernel applies at exec (a sandbox profile entitlement) may deny the
  process setting it, so `tools/hao-embed` signs such a stub with the
  library flag and the kernel sets `CS_REQUIRE_LV` at exec; hao sets it only
  when the status lacks it;
- checks every guest library with `F_CHECK_LV`, and where the kernel cannot
  hold the 16 KiB-page signature, applies the same rule itself: a platform
  file (trusted list, else `anchor apple`), or a file of the main executable's
  Team ID signed by that team;
- checks each guest library's signature and page hashes as for the main
  executable. A bad page of an executable segment ends the process with
  SIGKILL and a CODESIGNING "Invalid Page" reason, as the kernel does natively.

A signed image's pages are hashed once in its process, whichever of these
routes then decides about it.

Natively neither the hardened runtime nor the kernel lets a program's
environment load code into it or vouch for code. So for a main executable
whose verified signature requires library validation, hao ignores every
open-tier switch that adds code or trust, before anything they name is
read or loaded, and names each on standard error (`HAO_IF_DIR ignored: the
program requires library validation`):

| Switch | What it does in an open-tier process | For a program that requires library validation |
|---|---|---|
| `HAO_NO_LIBVAL=1` | turns library validation off | ignored; library validation is on |
| `HAO_CACHE=DIR` | reads AOT caches (native code) from DIR | ignored; the system cache directories only: the user's own is not read either (`-v` says so) |
| `HAO_GUEST_ROOT=DIR` | takes guest OS libraries and the arm64e shared cache from under DIR | ignored |
| `HAO_IF_DIR=DIR` | reads interface units and loads the `.thunks` libraries (native code, whose initializers run) from DIR | ignored; `/usr/lib/hao/if` |
| `HAO_ASYNC_CONTRACT_LIBRARY=FILE` | loads FILE as the native async provider | ignored; the packaged provider |
| `HAO_TRUST_LIST=FILE` | takes the cdhashes in FILE as Apple's | ignored; `/usr/lib/hao/trusted-cdhashes` only |
| `HAO_NATIVE_APP_LIBS=1` | loads the app's own libraries natively first, outside library validation | ignored; they load as guest code |

The CLI route decides this on the slice its signature check takes, the
embedded route on the slice the loader then builds the image from, so the
decision and the image come from the same bytes. The other open-tier
switches select hao's own engines, diagnostics or bring-up behaviour, not
code or trust. Guarded and set-ID processes ignore all of these anyway.

dyld loads the stub's own dependencies, and runs their initializers, before
hao can set `CS_REQUIRE_LV`, and the stub's `disable-library-validation`
admits any of them. `tools/hao-embed` therefore links a program's native
dependency into its stub only from protected storage: the x86_64 shared
cache, or a file on the sealed system volume (not behind one of its
firmlinks to the data volume) or in the OS or App cryptex, when every path
dyld would try first, every directory and link on the way, and every
library that file loads at launch are such files too: every path in dyld's
search order (each rpath expansion and the fallback paths), not only the
one expected to load. The stub names libhao and libhao_identity by their
/usr/lib/hao paths, so dyld searches no rpath for them.
Any other native dependency (a bundle's framework, a file under /Library) is
loaded by hao's binder with the program's image, after library validation is
on.

A non-weak dependency that does not load ends the process as dyld does
(`dyld[PID]: Library not loaded: ...`, then `abort_with_payload` with
`DYLD_EXIT_REASON_DYLIB_MISSING`). In a test build (`HAO_TEST_SWITCHES`),
`HAO_LIBVAL_USER=1` takes the user-space route on any kernel, for the main
executable's signer too.

Where a guest library's signer has to come from Security.framework (for
example a CMS-signed library that is in no list, on a kernel that cannot hold
its signature), hao asks in the guest's process, which keeps the framework
loaded from then on.

In a set-ID process hao searches for a guest's dependencies as dyld does for
one: `@executable_path` is not expanded, `@loader_path` is not expanded in an
`LC_RPATH` of the main executable, and relative install names and relative
`LC_RPATH` entries are not tried. The caller of a set-ID program chooses its
working directory and, with a hard link, the directory its path names.

`tools/hao-embed` signs a platform or hardened program's stub with the
hardened runtime, so dyld ignores `DYLD_*` variables for the stub as it does
for the program.

## Environment and boot arguments

An embedded program runs with its own credentials and entitlements, and its
environment comes from whoever started it. hao reads its `HAO_*` switches
once, at startup, and honours them by how far the process's environment can
be trusted. An on/off switch is on when set to anything but an empty value
or `0`.

| Process | Switches honoured |
|---|---|
| Open: an ordinary user's process | all |
| Guarded: PID 1, any process with effective uid 0, a process dyld treats as restricted, one holding entitlements beyond hao's own | `HAO_NO_AOT`, `HAO_INTERP`, `HAO_NO_CHAIN`, `HAO_JIT_HELPERS_ONLY`, `HAO_VERBOSE`, `HAO_CRASH_TRACE`, `HAO_NX_STATS`, `HAO_BRIDGE_STATS`, `HAO_DIAG_TIME`, `HAO_AOT_USE`, `HAO_SWIFT_KEYS` |
| Set-ID: credentials changed at exec | none |

The guarded list holds only switches that run the same code through another
of hao's engines or print. Everything that chooses code or a path
(`HAO_CACHE`, `HAO_GUEST_ROOT`, `HAO_IF_DIR`, `HAO_TRUST_LIST`,
`HAO_ASYNC_CONTRACT_LIBRARY`, `HAO_DIAG_DIR`, the command-line options carried
in `HAO_FLAGS`), turns a check off (`HAO_NO_LIBVAL`, for a program that does
not require library validation; `--allow-unsigned`) or changes how native
calls, signals or memory behave is for open processes only. Root is guarded whatever started it: `sudo` and login sessions pass
variables from users who are not root. With `-v`, hao names each switch it
ignored.

Boot arguments reach every process of a boot, set-ID programs and PID 1
included, so hao reads a fixed list: `hao_crash=1`, `hao_nx_stats=1`,
`hao_crash_trace=1`, `hao_bridge_stats=1`, `hao_diag_time=1`, `hao_swift_keys=1`, `hao_aot_use=1`, `hao_no_aot=1`, `hao_no_chain=1`,
`hao_jit_helpers_only=1`, and in PID 1 `hao=FLAGS` (`v`, `V`, `i`, `s`) and
`hao_verbose=N`. No boot argument turns library validation or the signature
check off. One relaxes a check, and only a survey build (`make SURVEY=1`,
never shipped) or a test build reads it: `hao_swift_value_audit=1` lets a
Swift value hao cannot certify go on to native code in every process
(accepting the memory corruption that refusal prevents) and records each such
type (`swiftvalue.c` `audit_record`); from the environment
(`HAO_SWIFT_VALUE_AUDIT`) only an open process takes it. A release build
ignores both, says so once, and refuses. Every build reads
`hao_swift_value_report=1`: a Swift value no row or rule certifies either way
(not one hao knows native code would misread) is reported and goes on in every
process, as for the types on the report-only list (`swiftvalue.c`
`report_listed`); from the environment (`HAO_SWIFT_VALUE_REPORT`) only an open
process takes it.

`HAO_NATIVE_APP_LIBS=1` is an OPEN-tier diagnostic switch, read once at
startup. It restores native-first loading of app libraries, including guest
`dlopen`, even when they contain an ARM slice. The default keeps such
libraries in the guest ARM representation domain; OS libraries retain their
existing native binding policy. Guarded and set-ID processes ignore this
switch, and no boot argument enables it.

A build with `HAO_TEST_SWITCHES` defined is for hao's own tests and bring-up,
never for a release image. It also reads the test switches
(`HAO_LIBVAL_USER`, which also keeps `HAO_TRUST_LIST` for a program that
requires library validation, `HAO_SIGRETURN_USER`, `HAO_AOT_LIMIT_KB`,
`HAO_BRIDGE_ABORT`, `HAO_NO_JIT_MEMORY`, `HAO_CODE_ALIAS`, `HAO_FORK_NOEXEC`, `HAO_AOT_LIST_DIR`,
`HAO_AOT_FREE_MB`, `HAO_CRASH`, `HAO_CPU_FEATURES`, `HAO_ARM_APP_HOST`, `HAO_SWIFT_WALK_FACTS`,
`HAO_SWIFT_GUEST_FACTS`, `HAO_STRICT`) from an open
process's environment, and the bridging and signal bring-up knobs as boot
arguments. `HAO_STRICT=1` (or an absolute file path) makes each report hao
otherwise continues past a strict failure: an uncertified Swift value or
call-map row passed as found, the first call of a route inferred from guest
code (UNKNOWN), or a mismatch `HAO_BRIDGE_CHECK=1` finds. Each is printed as
before, then once per kind, key and reason as
`hao-strict v1 kind=KIND process="NAME" key="KEY" reason="REASON"` (with a
path, also appended to that file with the pid and the guest's path), and a
process that ends through `exit()` ends with status 86. A build without
`HAO_TEST_SWITCHES` names the switch as ignored and has no strict code. `HAO_DISTRUST_ENV=1|2` is read by every build: it can only lower a
process to the guarded or set-ID rules.

With `hao_crash=1`, root processes log to `/private/var/log/hao/console.log`
and other users to a directory of their own under it. The logs hold register
dumps and image addresses, so each is readable by its owner only (0600). A
log directory that a user other than its owner may write, or a log file of
another user, is not used. A process that cannot write a log (an App Sandbox
one) sends the lines to the unified log as private records, which `log show`
prints as `<private>` unless the Mac logs private data.

Refusals are the exception: each one also writes one public unified-log
error (subsystem `com.hao`, category `refusal`), with or without
`hao_crash=1`, and the same line to the diagnostics:
`hao-refusal v1 kind=KIND process="NAME" key="KEY" reason="REASON"`. It holds
only the process name, what was refused (a symbol, a type encoding, a Swift
type name, a system call name, or for a start-up refusal the program's path,
which the start-up line already names) and hao's policy text. No addresses,
register values, argument values or other guest data are written, so it is
safe to show to anyone who can read the log. It is written once per kind and
key in a process (a fixed table), so a refusal on a hot path cannot flood the
log. It is built in fixed buffers without allocation, so it can be written
from a signal handler.
## File-backed AOT

The runtime tries approved v9 executable mappings from the fixed boot-volume
store in ordinary and guarded processes. Set-ID processes cannot use them.
HAO_NO_MAPPED_AOT=1 selects copied AOT for diagnosis or comparison; HAO_NO_AOT
disables both forms. Guest images must be
signed, bound and initializing. Admitting a cache pins that image until
process exit because older translation tables and guest callbacks retain
entry addresses. A process that needs to run without direct chaining uses
the previous backend.

Prebuilt guest Swift metadata comes only from the shared-cache family's
guest-record region; no per-application metadata file is read. The family's
sidecar (`hao-cache-provider`) is read only beside the
system's own cache file, must be a root-owned regular file not writable by others, and must name
the UUID of the cache the process mapped. The provider header it points to is
checked in place (version 2, inside the cache, writable), the region must lie
in memory with no write permission, pass its own header, bounds and hash
checks, and list only native images present in that cache with those UUIDs.
Each entry is bound to one app build (UUID, cdhash) and goes through graph
validation and admission (`src/bridge/swift/swmd_graph.c`, `src/bridge/swift/swmd_admit.c`).
The guest records themselves come from `<cache UUID>.region`, mapped
read-only, whose header must name the loaded cache. The file is looked for in
`/Library/Apple/usr/lib/hao/aot` (a live update), `/private/var/db/hao`, then
the image's `/usr/lib/hao/aot`; the first valid one wins, so a copy installed
after the image was built is not hidden by the image's own. Each folder gets
the ownership checks of the system AOT directories (root-owned, no group or
other write, no write ACL on any component). The first folder is on the Data
volume but under `/Library/Apple`, which SIP covers and which App Sandbox and
the `system.sb` profiles allow reading; sandboxed programs cannot read
`/private/var/db/hao`, and fall through to the next folder. A region inside
the cache family is used only when no such file exists. Admission after launch, while the app's
threads run, publishes only generic records registered through Swift's
generic metadata cache; witness tables and auxiliary objects are published
only before the app's code runs (docs/swift-metadata.md).

The runtime opens a UUID.aot9 container and its independently installed
32-byte SHA-256 pin from /usr/lib/hao/aot through the system cache directory
rules. Both descriptors must pass the fixed boot-volume rule used by the
guest loader. An authorized image builder must authenticate the payload
manifest that covers both files. A colocated digest on a writable volume
cannot establish trust. Only a separate TEST_SWITCHES build recognizes a dedicated test launcher with a table of
guest UUIDs and fixture digests in its signed __TEXT,__hao_aot_trial
section for a controlled temporary test directory in an ordinary process
without guest library validation. Only the test harness uses this storage
exception. This fixture assumes exclusive control of its inputs during the
test and cannot establish target security policy.

The runtime checks the full artifact digest, ARM guest slice identity,
libhao UUID, CPU profile, Mach-O command whitelist, code and index bounds
and every native CodeDirectory page hash. It requires the matching hash and
type from F_ADDFILESIGS_INFO and success from F_CHECK_LV on that same open
descriptor. Any failure abandons the candidate. Only checked instruction
pages receive RX access. Current and maximum protections on the private
guest-base page and file metadata are R. Authenticated relative branches
are final. Other exits return to dispatch. Old caches remain independent
candidates. The artifact is generated offline with hao --aot --mapped-input
--cache DIR FILE, then signed with tools/hao-aot-mapped. The optional
hao-image-payload --aot-mapped uses the normal runtime and emits both v10
and v9 with that same generator UUID for each eligible
guest and records both companions in the payload manifest. Separate release
approval remains necessary before distributing mapped-cache images.

## AOT caches

An AOT cache (`<LC_UUID>.aot`, written by `hao --aot [--cache DIR] FILE...`) is x86_64 code that
hao copies into its code cache and runs in place of translating the guest. hao
uses one only if both of the following hold.

### Who could write it

| Directory | Read by | Must be owned by |
|---|---|---|
| `/usr/lib/hao/aot`, `/private/var/db/hao` | every process | root |
| `~/Library/Caches/hao` (home from the user database, never `$HOME`) | that user's open-tier processes, for a program that does not require library validation | root or the user |
| `HAO_CACHE=/abs/dir` | an open-tier process that sets it, for a program that does not require library validation | root or the user |
| `hao --aot --cache DIR` | nothing: `hao --aot` writes there; a process reads it only as one of the rows above | root or the user |

The file, its directory and every directory above must have that owner, no
group or other write bit (a sticky ancestor is allowed outside the system
directories), no ACL entry that grants a write-type right (an ACL that
cannot be read counts as granting one), and no symlink the user owns on the
way. The file is read once into memory, checked there, and
those bytes are installed.

`hao --aot` writes into the last directory of that list its process reads:
`/private/var/db/hao` as root, the user's own directory otherwise, or
`HAO_CACHE` in an open-tier process. `--cache DIR` names the directory on the
command line instead. The command line is the choice of whoever runs the
command, which the environment of a guarded process is not, so `--cache` is
honoured at every tier except set-ID; a root process, which ignores
`HAO_CACHE`, needs it to write anywhere but `/private/var/db/hao` of the
machine it runs on (`tools/hao-image-payload` and `tools/hao_release.py` pass
it). DIR is checked exactly as `HAO_CACHE`'s directory is: every element must
be owned by root or the invoking user (by root, for root) with no group or
other write access, and a relative DIR is taken from the working directory.

### What it was translated from

Ownership says who wrote a cache, not which code it stands for. The LC_UUID,
vmsize and load-command hash in its header only name a guest: a file that
copies a program's mach header and load commands and carries other
instructions has all three. So the header (format v10) also carries the
identity of the code it was translated from, and the loader accepts a cache
only for an image whose own code gives the same identity.

| Guest | Identity | When `hao --aot` writes it | At load |
|---|---|---|---|
| Signed, signature validates | the cdhash of the slice hao runs, with its hash type | after every page of the slice matched that CodeDirectory | cdhash of the signature in the mapped image |
| Signed, signature does not validate | none | never: no cache is written | |
| Unsigned | SHA-256 over the mach header, load commands and executable segments | into a user, `HAO_CACHE` or `--cache` directory outside the system directories only | the same hash over the mapped image |

A cdhash covers the header, the load commands and the code, because the
CodeDirectory holds a hash of every page of the slice and hao requires the
hashed range to reach the signature. An executable segment that reaches into
the signature itself, whose bytes are not all sealed, gets no cache.

`hao --aot FILE` works on a private copy: it copies FILE into the cache
directory (created exclusively, mode 0600, unlinked once mapped), maps the
copy, checks the copy's signature and translates the mapping. The owner of
FILE can rewrite it during generation without effect on what is checked or
translated. Who signed the guest and what it is entitled to are not asked:
those decide whether hao runs a program, not what its code is, and only an
image with that cdhash ever loads the cache.

`hao --aot` with no FILE runs itself once per program of `/usr/lib/hao/aot-list`
(written by `tools/hao-image-payload`), else per path of
`/usr/lib/hao/stub-identities`, each as `hao --aot FILE` above. Installed apps
join that set through `/Library/Application Support/hao/aot-apps`, one app (or
folder) path per line, under the same ownership rules as the lists. `hao --aot
FOLDER` (an app bundle) does the same for one folder. Within a folder it takes the
regular files it reaches without following a symbolic link or leaving the
volume, and of those only Mach-O programs, libraries and bundles that hao runs:
an arm64 slice built for macOS or Mac Catalyst, with no x86_64 slice or an
x86_64 slice that loads libhao (a hao stub). A universal file's x86_64 slice runs
natively, and an archive, an object file or code for iOS or a device never runs
here, so none of them gets a cache. Choosing files this way grants nothing: each
cache stays bound to its file's code identity, and the loader checks it as for
any other. A list that is
not a root-owned regular file writable only by root (mode and ACL), or whose
directories from / are not, is not used. `hao --aot --auto` marks a run done
only when every listed program is there and succeeded, and believes a marker
only under the same ownership rules. A listed program with no arm64 or arm64e slice is native: it has no cache and
fails neither `--check` nor `--auto`. A program whose cache in a directory this process reads already passes the
loader's checks is skipped; `hao --aot --check` runs those checks and writes
nothing. Both first verify the program's signature and, for a program that
requires library validation, look in the system directories only, as a run
of it does; without `--cache`, `hao --aot` writes no cache for such a
program into a directory a run of it does not read.

Which programs the list names can come from recorded use: `hao_aot_use=1`
makes every process log the guest images it ran and whether a cache served
them (`src/aot/aot_use.c`), and `tools/hao-aot-use` makes a list of them. The
records choose what is cached, never what a cache stands for: each cache is
still made by `hao --aot` from the image's own file and loaded under the
rules above.

System directories hold caches for signed code only. `hao --aot` writes none
for an unsigned guest there (as root without `--cache`, or with `--cache` or
`HAO_CACHE` naming a system directory), the loader takes none from there, and
`tools/hao-install.py` removes any from `/usr/lib/hao/aot`. Guarded processes,
which search only the system directories, therefore never hash guest code at
load.

A user's own directory needs no such rule. The user can write any file there,
with any header, and only that user's open-tier processes read it: the
ownership rule is the boundary. The identity still applies there, so that
`hao --aot` on a file the user does not trust cannot produce a cache that
another of the user's programs loads.

Cost at load, measured for x86_64 code under Rosetta 2 on an M4 Max: the
identity of a signed image takes 2 to 18 microseconds (`awk`, `zsh`, `vim`),
which does not show in a cache load of 0.7 to 24 ms (medians before and after
differ by less than 2% either way); an unsigned copy of `zsh` (544 KB of
code) loads 1.6 ms slower than before the identity existed.
`tests/aot/loadtime.c` measures a load.

## Definitions files

A definitions file (`<build>-<version>.haodefs`, `include/hao/defs.h`) adds
boundary definitions to libhao's compiled tables without a new libhao: Swift
walk rows, Swift call map rows, ObjC integer-enum rows and interface units.
These decide how values are converted at the native boundary, so a wrong or
hostile row can corrupt memory, like a wrong interface unit.

| Directory | Read by | Must be owned by |
|---|---|---|
| `/usr/lib/hao/definitions` (the baseline, System volume; the payload ships it, possibly empty) | every process | root |
| `/Library/Application Support/hao/definitions` (updates, Data volume) | every process | root |

Every process tier reads both, root, guarded, entitled and set-ID processes
included, because the trust is in who could write the files and not in the
process's environment. The rules are those of the system AOT directories
(`hao_aot_open_trusted`): the directory and every directory above it owned
by root, no group or other write bit, no ACL entry granting a write-type
right, no symlink the user owns on the way and none at the file; the file a
regular root:wheel file without group or other write. libhao checks no
signature: `hao upgrade` verifies the release signature and sha256 (and
runs `--defs-check`) before it installs a definitions file, and an administrator who can
write there with sudo could already change anything root can. The header's
build (equal to `kern.osversion`), format (1), version and the sha256 of the
text after the header catch corruption and a definitions file for another
system; they cannot make an untrusted file safe. A refused definitions file
is ignored with one diagnostic line, and the compiled rows (or the other
directory's definitions file) stay in use.

An update's tables replace the baseline's only when its version is above the
baseline's. Every line must parse, by the same code that makes the rows, or
the whole definitions file is refused; a directory's file must be named
`<build>-<version>.haodefs` after its header. `hao --defs-check FILE` runs
that code and the ownership checks on one file, whatever its name. Rows can
only add to what the compiled tables describe, or for a Swift walk row
marked `override`, replace one; each Swift walk row is bound to one native
image's install name and LC_UUID and to the type's live layout, each call
map row and interface unit to its library's LC_UUID, so a definitions file
for another library build is not applied to it. A test build's
`HAO_DEFS_DIR` (a test switch: open tier, never in a release build) reads
definitions files from a directory the user owns instead.

## Identity

A routed process is hao's to the kernel: TCC, the sandbox and launchd see
`/usr/libexec/hao`, and every routed program shares that identity. What stays
hao's: `p_comm`, `proc_pidpath`, the `KERN_PROCARGS2` exec path, the code
signature and entitlements, the audit token, dyld's main image and the unified
log's process image. What is the guest's: the path native code asks for,
`proc_name`, and the main executable's sections, served from the guest file by
`libhao_identity` (`src/loader/process_identity.c`).

Programs that need their own identity, entitlements or set-ID bits are
embedded with `tools/hao-embed`. Script interpreters must be embedded too: the
kernel does not interpret twice, so a script whose interpreter is a routed
program fails with `EBADARCH`.

### Embedded programs

An embedded program's x86_64 slice is the stub, which runs the ARM slice of
the same file. The stub loads that slice only from the file the kernel is
running: it asks the kernel for the device and inode of the vnode behind its
own Mach-O header (`proc_pidinfo`, or the `executable_file=` pair the kernel
passes at exec where a sandbox denies that), opens the executable's path,
and refuses with status 126 unless the descriptor is that file. The slice is
taken from that descriptor. A link in the path that was repointed after the
exec therefore cannot put another file's ARM code into the process.

The stub's signature does not cover the ARM slice, so the stub names the
slice it was made for. `tools/hao-embed` writes the hash type and cdhash of
the ARM slice's CodeDirectory into the stub's `__TEXT,__hao_slice`, which the
stub's own signature does cover, and refuses to embed a program whose ARM
slice is unsigned or does not verify. Before anything else of the guest's
or anything the environment selects is loaded, hao verifies the slice
(structure, CodeDirectory, every page hash) and requires its cdhash to be
the one the stub names; otherwise it exits with status 126. A copy of an
embedded program with another ARM slice in it, even one with a valid
signature of its own, does not run under the program's identity and
entitlements. A stub without the record (made before `tools/hao-embed`
wrote it) names no slice and runs none: hao exits with status 126, and
the program must be embedded again. Whether the process's main executable
is a stub is said by the front end the kernel started (`hao-stub` or
`hao`), never by the record's absence. `tools/stub_identity_gate.py` checks the record of every stub
of a payload. The check hashes the program's ARM slice once per launch.

A stub whose program uses ObjC re-executes itself once to turn off libobjc's
tagged-pointer obfuscation, unless its parent's exec already did. It
re-executes the path it was started through while that still names its own
file, else the kernel's path for its vnode, and never another file. A process
whose credentials changed at exec (set-user-ID or set-group-ID: `issetugid()`,
or a real ID that differs from the effective one) does not re-execute.

### Apple identity for listed programs

The kernel runs an embedded program's stub, which is signed ad hoc. With
AMFI's checks off, as on the MacBookPro9,2 image (`amfi_get_out_of_my_way=1`),
the kernel already reports a stub much as it reports the native program:
platform binary, the program's signing identifier, no Team ID. Measured on
26B131 with `csops`, SecCode and SecTask for `loginwindow` and `Dock`. Two
things differ: the cdhash is the stub's, and the signature has no Apple
anchor. So every check of a code requirement (`anchor apple`,
`certificate leaf[...]`, `cdhash`) fails against a stub. An example is authd's
gate on `FUSAutologinDataKey`, which requires `anchor apple` and the identifier
`com.apple.loginwindow`. Native programs that the image builder re-signs ad hoc
fail the same way.

Two lists, both in `/usr/lib/hao`, say which code stands for which Apple
program (`include/hao/idlist.h`):

- `stub-identities` is written by `tools/hao-image-payload` through
  `tools/hao-trust-list --stubs`. It holds each embedded program's stub cdhash
  next to the cdhash of its arm64 slice. A stub is listed only if its signed
  `__hao_slice` record names that slice and the slice's cdhash is in
  `trusted-cdhashes`, that is, it is Apple's.
- `native-identities` is written by the image builder. It maps a native
  program it re-signed ad hoc to the Apple-signed original it was made from.

A list is read only if root owns it and every directory above it, none of
them can be written by group or others, none is a symbolic link and none has
an extended ACL (or one that cannot be read). A row whose reference is
itself listed is dropped, so a reference is never followed further.

The image's x86_64 Security.framework calls `hao_codeid_decide`
(`src/loader/code_identity.c`, `build/libhao_codeid.a`, no libhao) after its own
validity checks. The decision changes nothing but a requirement failure
(`errSecCSReqFailed`) of a listed code. For running code, the code must first
pass the check with no requirement, so the running code is its file and its
cdhash is the kernel's. The listed reference is then opened at its path and
architecture and must have exactly the listed cdhash. The caller's own
requirement is evaluated against that reference's Apple signature, and that
verdict is returned. A listed stub therefore satisfies exactly the requirements
its Apple program satisfies. Kernel flags, entitlements and TCC grants do not
change, and `/usr/libexec/hao` (the routed path) is never listed.
`tests/tools/codeid.sh` checks this against Apple's `true` and `sleep`.

What this trusts, and what stops an attacker:

- **A stub someone else made.** Anyone can sign an x86_64 slice ad hoc and
  name an Apple arm64 slice in its `__hao_slice`. Its cdhash is not in the
  list, so it gets nothing. The list holds only stubs the image builder made,
  on the sealed System volume. Their x86_64 code is `hao-stub` and libhao, and
  hao runs only the arm64 slice the stub names, which it verifies first.
- **Rewriting a listed file.** The System volume is sealed, and the kernel
  checks the running stub's pages against its CodeDirectory.
- **`HAO_*` switches.** A process whose own cdhash is listed runs in the
  guarded tier (`src/loader/trust.c`). A user's `HAO_TRUST_LIST`, `HAO_FLAGS` or
  `HAO_IF_DIR` therefore cannot load foreign code into a process that then
  passes as Apple's.
- **`DYLD_*` variables.** Where AMFI's dyld policy is in force, dyld ignores
  `DYLD_*` for a listed stub: hao-embed signs the stubs of platform, hardened
  and library-validated programs with the hardened runtime, and never with
  allow-dyld-environment-variables when the program requires library
  validation. The guarded tier covers hao's own switches. Some hardening of
  this area is in progress for the next release.
- **A translator bug reachable from input** inside such a process is the same
  class of risk as a memory bug in the native Apple program.

Because any user can run any ARM code through it, **`/usr/libexec/hao` must
never be given privileges**: no TCC grants, configuration profiles, extra
entitlements, platform or trust-cache status, or set-ID bits. Its own
entitlements (`tools/hao.entitlements`: `allow-jit`,
`disable-library-validation`) take no effect without the hardened runtime.

### Apple identity for installed developer tools

**Needs further security review before release.** This extends the listed-program
mechanism above from the sealed System volume to Apple's developer tools that are
installed after the image (Xcode.app, the CoreSimulator and CoreDevice packages in
`/Library/Developer`). Routed, such a program is `/usr/libexec/hao` to launchd and
its peers: its Apple-only entitlements and `anchor apple` checks fail
(CoreSimulatorService's launchd job-manager entitlement, xpcroleaccountd's check
of Instruments' dtarbiter, CoreSimulator clients' check of simdiskimaged).

`tools/hao-prepare-installed`, run as root, embeds such a program in place, as
`hao-embed` embeds the image's, and lists it in
`/Library/Application Support/hao/installed-identities` (the `idlist.h`
format). By default it takes arm64-only macOS (or Mac Catalyst) executables
under `/Applications/Xcode*.app` and `/Library/Developer` whose signature
carries entitlements other than hao's own (`--all`: every one; `--only PATH`:
exactly those). For each it reads the file once, through descriptors opened
without following links, and refuses set-ID and hard-linked files. It requires
`anchor apple` (`codesign --verify --strict --ignore-resources`) of a private
copy of those bytes, then builds the embedded file with `hao-embed`. The result's
arm64 slices must equal the bytes verified and its stub's `__hao_slice` must
name that slice, so a file replaced in the meantime is refused. It keeps the
original in `originals/`, writes the result beside the file with the file's
owner, group and mode, and renames it over the file after checking the name
still holds the file it read. `--revert` puts originals back; a file that
changed since (an update) loses its row and is prepared again.

hao (`src/loader/idlist.c`, also built into the image's Security.framework as
`libhao_codeid.a`) reads the list under the same ownership rules as
`/usr/lib/hao`. Its rows count only for paths in an `/Applications/Xcode*.app`
or under `/Library/Developer/`, without `.`, `..` or empty components, and they
never change or remove an image row: an observed cdhash an image list answers
for keeps that answer. Security.framework reads the list only from the image
build that carries this `idlist.c`.

What it trusts beyond the image's lists, and what stops an attacker:
- **The Data volume.** The list and its directories must be root's and not
  writable by others; the listed files need not be. A file in a user-owned
  Xcode.app that is changed after preparation has another stub cdhash, so its row
  no longer applies. hao runs only the arm64 slice the stub's signed
  `__hao_slice` names, and checks it first.
- **What a row can claim.** `hao_codeid_decide` evaluates the caller's
  requirement against the listed reference's own Apple signature, with exactly
  the listed cdhash. A row can therefore only map a stub to a real Apple slice,
  which is why only the root preparer may write rows.
- **Entitlements.** The stub carries the program's own entitlements, signed ad
  hoc. On the MacBookPro9,2 image (AMFI checks off) the kernel honours ad-hoc
  entitlements from any program already, so the list adds code-requirement
  identity and the guarded tier, not entitlements.
- **Root parses untrusted input.** The preparer reads Mach-O files, plists and
  signatures that an admin user can place under the developer roots, and runs
  `codesign`, `hao-embed` and the linker on them as root. Splitting that work
  off to an unprivileged user is open, along with: launch constraints (the stub
  carries what codesign can carry, as for the image's stubs), older Apple-signed
  components (no downgrade check), and whether a user-owned Xcode.app should be
  refused.

## Executable memory

hao's executable memory (translated code, thunks, Swift island entries)
is held to what a native JIT on an Intel Mac offers: it is never
writable where it runs, no lasting mapping writes it, and a guest cannot
change its mapping or protection, nor make an image's sealed constant
data writable, through libc, libsystem or raw system calls. This defends
against an attacker who can corrupt memory but not run code. Code
already running in the process, guest or native, is out of scope, as it
is for a native JIT. Some hardening of this area is in progress for the
next release.

On the Rosetta development host the executable mapping is briefly made
writable after each write so Rosetta drops stale translations; an Intel
Mac does not do that, and lowers the mapping's maximum protection to
read/execute.

The code cache and its relative-addressed data use one MAP_JIT allocation.
The page-aligned data tail (thunk tables and Swift async records) stays
read/write with a read/write maximum; it is excluded from the executable
region and its write aliases. Code and data may share a backing object but
never overlapping object offsets. Guest mapping guards cover both spans.

## Known limitations

Some hardening is in progress.
