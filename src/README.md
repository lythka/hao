# src

Everything hao-patcher compiles, grouped by what it is. `src/build` is the one build driver; `src/targets.json`
declares every target (sources, architecture, outputs, signing, the input rows it pins); `src/outputs.lock` lists
the sha256 and size of every output (`SHA256 SIZE TARGET/FILE`).

```sh
python3.14 -I src/build --list              # the targets
python3.14 -I src/build NAME [--check]      # build one into build/NAME (--check: compare with the lock)
python3.14 -I src/build all --check         # build everything and compare
python3.14 -I src/build --check-table       # what pipeline/ci checks: the table and the lock agree
```

| Folder | What it is |
|---|---|
| `shims/` | the small x86_64 libraries and tools the image installs beside Apple's code, one folder each |
| `metal/` | the Metal layer for the legacy Intel stack: LLVM 15 AIR tools (llvm), the Metal wrapper and the Metal27 adapter (they build from Apple's and OCLP's Metal, so they are tools of their own) |
| `kernel/` | the Darwin 27 kernel's Intel repairs: IntelCommpage and the kernel profiles (foundation, fixes) and the binder that fits them to each linked collection (kc-binder); they build from Apple's kernel and KDK, so they are tools of their own, not table targets |
| `cache/` | the per-build caches: the shared-cache rebuild (shared-cache, with its LLVM decoder, helpers and the Swift static toolchain in swift-analysis), the metallib rewrites for the legacy Intel Metal stack (metallib) and their replay runtime (shaders), the harvested first-boot seeds (shader, icon and font caches, the user template) and MobileAssets pack; they read Apple's files, so only the tools the shared-cache rebuild pins are table targets (llvm-disasm, the dyld and Swift toolchains, the helpers and the cache-builder bundle) |
| `recovery/` | the x86_64 programs the installer's Recovery adds (Reinstall macOS, Bluetooth, keys, language list, Wi-Fi, start-up guard); the rec-* recipes' make.sh build them here |
| `installer/` | how an image reaches a Mac: the installer's startup (installer-boot), ssdinstall and the ssdpush agent, the ssdimg image tool, the NetBoot server |
| `host-tools/` | what the build Mac and the builder VM run: ripatch, the builder VM's pristine tools (fl, autool, hmeta), OCLP's hardware files and its integration, the OCLP source archive, cache-dylib |
| `vm/` | the builder VM's launcher (ssdvm) and the QEMU boot tool (qemu-vm) |
