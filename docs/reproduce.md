# Reproduce this release

For anyone checking a release's source: rebuild its files from the public tag and compare them byte for byte.

## You need

- A development Mac with Xcode, Python 3.14 and an internet connection. These development tools are for compiling
  every release binary from source; the [USB installer command](install.md) supplies its own Python and LLVM.
- Nothing from this project beyond its public repositories at the tag.
- For the hao-runtime archive only: macOS 27 with Xcode 27.2 (a macOS 27 virtual machine is enough). It reproduces
  only there; the rest of the release reproduces on the build Mac.

Use the hao-patcher tag of the release and the hao-runtime commit its `release.json` names: hao-runtime has no
release of its own, it is pinned by commit (`"hao_runtime"`) and by the sha256 of its payload archives
(`"hao_runtime_archives"`, members of the release's `hao-vX.Y.Z.tar`). To list them:

```sh
plutil -extract hao_runtime raw -o - release.json
plutil -extract hao_runtime_archives json -o - release.json
```

Some files name the commit that built them by its ID from before the 2026-11-22 history rewrite, which changed commit
messages only; `pipeline/rewritten-commits.tsv` maps each such ID to the public commit with the same source tree.
The release's files of ours are the members of `hao-vX.Y.Z.tar`; unpack it with `tar -xf` to compare them.
The small `hao-kit-vX.Y.Z.tar.gz` in it contains installer recipes and helpers; it deliberately omits native build
sources, so compiling our binaries needs the full source archives. Keep the signed release manifest and checksums
with them. Rebuilding also needs the Apple inputs named in that manifest and the third-party source the clone pins in
`third_party/` (LLVM 15.0.7 among it), which `third_party/fetch` checks out.

libhao compiles from the committed `.inc` tables. The shared-cache builder uses the release's binary Swift metadata
catalog (`swift-catalog.bin`; its format is src/cache/shared-cache/CATALOG-FORMAT.md) with the pinned Apple cache
inputs. `src/build cache-builder` converts it deterministically from the JSON catalog, which is a private build input
and not published; the binary is checked by its pinned sha256. Those are separate inputs: the catalog alone is not a
substitute for libhao's `.inc` tables. Patch recipes and their build sources are in the full hao-patcher source archive.

## Commands

Each of this project's files is rebuilt on its own from a fresh clone of the tag, with nothing else from us:

```sh
git clone --branch vX.Y.Z https://github.com/lythka/hao-patcher && cd hao-patcher
python3.14 -I third_party/fetch                           # the pinned third-party source, shallow and sparse
python3.14 -I tools/asset-build/asset-build list          # the files you can rebuild
python3.14 -I tools/asset-build/asset-build ROW OUT       # rebuild one into the new folder OUT
python3.14 -I src/build all --check                       # or: build everything we compile and compare with src/outputs.lock
```

`asset-build` builds each row's files with `src/build` (the one build driver: `src/targets.json` declares every target,
`src/outputs.lock` lists the sha256 and size of everything it makes) and compares them with the row.

`third_party/fetch NAME ...` fetches only the submodules a file needs (each `third_party/NAME.sparse` says which
producer uses it); a producer whose submodule is missing stops and names the fetch command. `asset-build` prints the
rebuilt file's sha256 and exits 1 if it differs from the release's. One file, `codeid_carrier`,
also needs a clean hao-runtime checkout: add `--hao-runtime CHECKOUT`.

The USB installer's own files rebuild the same way: its startup driver `installer_boot` (`src/build installer-boot`,
with the clang and lld-link of LLVM 21.1.8 that `src/build llvm-toolchain` makes; `asset-build` uses that build's row
when the store has it, or add `--with clang=PATH --with lld-link=PATH`), the NetBoot booter `netboot_booter` and its
source `netboot_booter_source` (`src/build netboot-booter`, `netboot-booter-source`: iPXE v2.0.0, cloned at its pinned
commit), the disk writer `ssdinstall` and its agent `ssdpush_agent_x86_64` (`src/build ssdinstall`, `ssdpush-agent`),
and the Recovery's tools `rec_btpower`, `rec_wifijoin`, `rec_brightkeys`, `rec_lcwrap`, `rec_lcfast`, `rec_bootguard`
and `rec_install_assistant` (`src/build btpower`, `wifijoin`, `brightkeys`, `language-list`, `bootguard`,
`install-assistant`). `metal_llvm`, LLVM 15.0.7's AIR tools (`src/build metal-llvm`, from `third_party/llvm-project-15`),
also needs CMake and takes about an hour. The kernel repairs' binding profile `kernel_repair_binding` rebuilds with
no other input; `intel_commpage_abi` (`src/build intel-commpage`) also needs `--rosetta-cache` as below and
`--with kdk=DIR`, the Kernel Debug Kit that `release.json` names, unpacked (its `System/Library/Extensions`).

`metal27_installed` (the experimental Metal27 path, which no v0.0.1 image installs: our shim, the two MTLCompiler
stand-ins and the record of the Metal cut's check) is built from the 26B131 Rosetta cache: add
`--rosetta-cache ROS/System/Library/dyld` (the IPSW's `Cryptex1,RosettaOS` image mounted read-only, steps 1 to 3 below). Its fourth file, Metal27, is Apple's Metal cut from
that cache with a load command of ours added, so it is not published: hao makes it on the user's Mac from their own
IPSW download with `src/metal/adapter/on-mac` (Python and `codesign`, no developer tools) and checks it against the
sha256 in `src/metal/adapter/inputs.json`. To make it next to an unpacked asset folder `ROW`:
`python3.14 -I src/metal/adapter/on-mac metal ROW --cache ROS/System/Library/dyld`.

hao-runtime's archive is rebuilt in hao-runtime, on macOS 27 with Xcode 27.2, with `tools/hao-runtime-from-source`.
Its inputs come only from Apple's macOS 27.2.1 IPSW (URL, size and sha256 in [Build inputs](inputs.md)):

1. Unzip four images from the IPSW. `BuildManifest.plist` names them: `OS` (the system image), `Cryptex1,SystemOS`,
   `Cryptex1,AppOS` and `Cryptex1,RosettaOS`.
2. Decrypt the two `.aea` images with [ipsw](https://github.com/blacktop/ipsw) (`brew install ipsw`;
   `ipsw fw aea FILE.aea --output DIR`). It gets the key from Apple's public key service.
3. Mount each image read-only: `hdiutil attach -readonly -nobrowse -mountpoint M IMAGE.dmg`, at `ROOT`, `OSX`, `APPX`
   and `ROS`.
4. From a clone of hao-runtime at the commit `release.json` names:

   ```sh
   tools/hao-runtime-from-source --cryptex OS=OSX --cryptex App=APPX ROOT ROS/System/Library/dyld \
       hao-runtime-VERSION-public.tar.gz OUT
   ```

   It prints `identical` and exits 0. The rebuild takes about 5 minutes after the download.

The second archive, `hao-runtime-26B131-COMMIT-fold-8ff27903-public.tar.gz` (row `hao_runtime_fold_catalog`), is the
same runtime built for the shared cache that the installer rebuilds for the MacBook Pro (cache 8FF27903). It rebuilds the
same way, with that rebuilt cache's folder in place of `ROS/System/Library/dyld`.

Before each release is published, we run the same rebuild in a clean macOS virtual machine and refuse to publish unless
every file is identical.

### The USB installer's Recovery

The installer is part of the release, not a release of its own. No Apple file of it is published: it is Tahoe's
Recovery (the BaseSystem of the Tahoe installer that `release.json` names) with the release's installer patch set
applied. `release.json` `"installer"` names that set (`pipeline/sets/PATCH_SET.txt`), the Tahoe build, every recipe
with the digest of what it installs, and the rows it is built from. To check the recipes of a clone of the tag
against the release:

```sh
plutil -extract installer json -o - release.json
python3.14 -I pipeline/patches.py digest RECIPE            # each recipe the installer lists: the same digest
```

`hao create-installer` builds the Recovery from those recipes on the user's Mac: `pipeline/materialize.py` makes their
overlays from the tag (each recipe's own build compiles its binaries) and `src/installer/installer-boot/prepare` installs
them into a private copy of the Tahoe BaseSystem ([Building](building.md#recovery)).

## What must match

Every file in each release's `SHA256SUMS`, every file `release.json` lists under `assets` (the members of
`hao-vX.Y.Z.tar`, which is itself a deterministic tar of them in the listed order) or `sources` (`src/build
netboot-booter-source`) and the `release.json`, byte for byte, except these, in a release that ships them:

| File in the release | What it is |
|---|---|
| `user_template_golden_gate.tar` | Harvested cache: the new-account template |
| `font_registry_golden_gate.tar` | Harvested cache: the font registry |
| `shader_caches_golden_gate.tar` | Harvested cache: the HD 4000 shader caches |
| `icon_caches_golden_gate.tar` | Harvested cache: the icon caches |
| `CACHEUUID.region` (the rebuilt shared cache's UUID) | Prebuilt Swift type layouts of apps' own types: see below |
| `kernel_repair_efi.tar` | Our OpenCore kernel repairs and IntelCommpage.kext, built from the source in this repository. To rebuild them you have to download Apple's Kernel Debug Kit 26.7.3 (25G342; it needs an Apple developer sign-in). With it unpacked and the 27.2.1 IPSW's Rosetta cryptex mounted, `src/build intel-commpage --out C --check --with kdk=KDK --with rosetta-cache=ROSETTA/System/Library/dyld` and then `src/build kernel-repairs --out R --check --with commpage=C/intel-commpage` rebuild them byte for byte |
| `hao-runtime-26B131-COMMIT-fold-8ff27903-public.tar.gz` | v0.0.1 only: hao-runtime for the rebuilt shared cache. It was rebuilt identical against that cache, but our clean virtual machine check does not make the rebuilt cache yet (planned for v0.0.2) |

Nothing else may differ. You can check all of them against `SHA256SUMS` ([Verify this release](verify.md)), but not
rebuild the harvested caches or the region file.

### The harvested caches

They make the MacBook Pro (Mid 2012)'s first start-up faster. macOS made them itself on a MacBookPro9,2 running hao
(the shader caches when apps first drew on the HD 4000, the others at first start-up and login); we copied them from
that Mac. Before release each was scanned for personal data (home folder, account, host name, serial number, IP and MAC
addresses, e-mail addresses, in every archive member and record): no hits, apart from the public contact addresses in
the copyright notices of fonts that ship with macOS.

### The region file

`CACHEUUID.region` holds prebuilt Swift type layouts of apps' own generic types, so those apps do not have to build
them at run time. It contains type layouts and references by image UUID, offset or record identity: no executable
code and no Apple binary bytes. The layouts were recorded from those apps running on a MacBookPro9,2 under hao; the
recordings are not published, so you can check the file against `SHA256SUMS` but not rebuild it. Before release we
make it again from the recordings and compare it with the pinned file.

### The typed boundary tables

hao-runtime's tables of how Swift values cross between ARM and Intel code are public source at the tag
(`src/swiftwalk_gen.inc`, `src/swiftguest_gen.inc`, one set per supported macOS build). libhao builds from them, so it
reproduces like everything else. The tool that generates the tables is not public, so you can't regenerate the tables
themselves from the public tree.

## What comes from Apple

No Apple file is published. `release.json` names each one (the macOS 27.2.1 IPSW, the macOS 26.7.3 installer and the
other inputs in [Build inputs](inputs.md)) by its URL, size and sha256. hao downloads them from Apple and stops if a size
or sha256 differs. The values are in the input rows under `pipeline/inputs/` at the tag; they change only with a new
release.

To check a release without rebuilding it, see [Verify this release](verify.md).
