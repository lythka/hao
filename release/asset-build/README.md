# asset-build

Builds a release asset of hao-patcher from this checkout with Xcode and compares it with its input row, so a user
can make every "ours" asset from the tagged source instead of downloading it.

```sh
python3.14 -I tools/asset-build/asset-build list
python3.14 -I tools/asset-build/asset-build ROW OUT [--hao-runtime CHECKOUT] [--oclp-upstream URL_OR_CLONE] [--live-text-inputs DIR]
    [--rosetta-cache DIR] [--with KEY=PATH]
```

`OUT` is a new folder (a file asset is written as `OUT/NAME`). The command prints `SHA256 ROW`, the sha256 as the
row defines it (`pipeline/lock.py`, so a `# hash:` line applies), and exits 1 when that is not the row's.
A row with made-on-Mac files (metal_argbuf, the live-text rows, metal27_installed) prints each published file's sha256 and compares it
with the row's copy in the store; without a store it exits 3 (built, not compared), never 0.
`codeid_carrier` also needs a clean hao-runtime checkout at the commit `asset-build` names.

| Row | Producer | Compared |
|---|---|---|
| display_state_shim | release/build/build display-state | the dylib |
| io80211_compat, wifip2p_compat, corewifi_compat | release/build/build io80211, wifip2p, corewifi | the dylib |
| windowserver_filter_shim | release/build/build windowserver-filter | the dylib |
| corespotlight_compat_shim | release/build/build corespotlight | the dylib |
| codeid_carrier | release/build/build codeid --with hao-runtime=CHECKOUT | carrier.o, libhao_codeid.a (row: `# hash: without build.json`) |
| appstore_slice_guard | release/build/build slice-guard | hao-slice-guard (row: `# hash: release-files`) |
| fl | release/build/build fl | the binary (ad hoc signed with ent.plist) |
| ripatch | release/build/build ripatch | the binary |
| oclp_source | release/build/build oclp-source | oclp-source.tar |
| hd4000_planes | release/build/build hd4000-planes | libhd4000-planes.dylib (row: `# hash: release-files`) |
| libhelloblur | release/build/build helloblur | the dylib |
| metalold_selectors | release/build/build metalold-selectors | libmetalold-selectors.dylib (row: `# hash: release-files`) |
| metal_framebuffer | release/build/build metal-framebuffer | libmetal-framebuffer.dylib (row: `# hash: release-files`) |
| metal_argbuf | release/build/build argbuf (argbuf --icbe-stub: linked against an empty stub with Apple's iCBE install name) | iCBE.dylib, libargbuf.dylib (with the store, each against the row's copy; iCBE-real.dylib is made on the Mac) |
| llvm_disasm | release/build/build llvm-disasm (third_party/llvm-project-21) | the dylib |
| shared_cache_builder, swift_metadata_catalog | release/build/build cache-builder (third_party/dyld; the catalog from the store rows swift_catalog_expanded, swift_catalog_allocation, swift_catalog_replay) | cache-builder.tar.gz, swift-catalog.json.gz |
| metal_compiler_compat, live_text_framework | src/metal/live-text/live-text build (needs `--live-text-inputs`, the folder `live-text inputs` makes from Apple's System and OCLP's compiler service) | the row's release files |
| installer_boot | release/build/build installer-boot (clang and lld-link: the llvm_toolchain row's bin/llvm, or `--with clang=PATH --with lld-link=PATH`; third_party/edk2) | installer-boot.tar |
| netboot_booter, netboot_booter_source | release/build/build netboot-booter, netboot-booter-source (iPXE v2.0.0, cloned at its pinned commit) | snponly.efi, ipxe-v2.0.0-source.tar |
| ssdinstall, ssdpush_agent_x86_64 | release/build/build ssdinstall, ssdpush-agent (third_party/zstd) | ssdinstall, ssdpush-agent-macos-x86_64 |
| rec_btpower, rec_wifijoin, rec_brightkeys, rec_bootguard, rec_install_assistant | release/build/build btpower, wifijoin, brightkeys, bootguard, install-assistant | the binary or dylib |
| rec_lcwrap, rec_lcfast | release/build/build language-list | lcwrap, lcfast.dylib |
| kernel_repair_binding | release/build/build kernel-repair-binding | metadata-review.json, profile.json (row: `# hash: release-files`) |
| intel_commpage_abi | release/build/build intel-commpage (needs `--rosetta-cache` and `--with kdk=DIR`, the row kdk's Kernel Debug Kit unpacked; third_party/Lilu, MacKernelSDK, xnu) | build/commpage_abi.hpp |
| metal_llvm | release/build/build metal-llvm (third_party/llvm-project-15; CMake; about an hour; a clean committed tree) | the payload folder (llvm-as, llvm-dis, opt, assemble, LICENSE.TXT, SHA256SUMS) |
| metal27_installed | release/build/build metal27-installed (needs `--rosetta-cache`, System/Library/dyld of the 26B131 Rosetta cryptex, and the store row oclp_hardware for MetalOld) | the shim, both stand-ins, the cut's check.json (with the store, each against the row's copy; Metal27 and the report are made on the Mac) |

The compiled rows were made with Xcode 27.2 (27B52: Apple clang 21.0.0 clang-2100.4.1.1, ld-27106.1, SDK 27.2);
another Xcode can change their bytes. `oclp_source` clones upstream OCLP from the `third_party/OpenCore-Legacy-Patcher`
submodule (`third_party/fetch OpenCore-Legacy-Patcher`, about 250 MB; `--oclp-upstream` takes another clone or a
URL), applies `third_party/patches/OpenCore-Legacy-Patcher/target.patch` to 3.0.0-rc.5 (e2107e05), checks the tree is
the pinned fd83bda09's, and archives it at fd83bda09's committer time with fd83bda09 named in the pax header; made with
git 2.54.0 (Apple Git-157), with no user or system git configuration.

The Wi-Fi libraries' coverage checks need the build's Apple files and are a maintainer gate, not part of the asset.
`kernel_repair_efi` is not here yet: release/build/build kernel-repairs makes its EFI files, but the row's hash and the
published tar also cover the build record, which names the build's date and commit.
`metal27_replies` is a harvested row: `release/build/build metal27-replies --check` remakes its keys.json from the row
metal27_capture_set; the replies themselves carry the compile time and heap addresses.

Tests: `python3.14 -I -B -m unittest discover -s tools/asset-build/tests` (`ASSET_BUILD_COMPILE=1` compiles,
`ASSET_BUILD_OCLP=URL_OR_CLONE` rebuilds oclp_source). test_from_archive.py builds from `git archive HEAD`
(a folder with no .git) and checks the rows and build records there; its docstring names the env vars it needs.
