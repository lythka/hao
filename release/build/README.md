# src

Everything hao-patcher compiles, grouped by what it is. `release/build/build` is the one build driver; `release/build/targets.json`
declares every target (sources, architecture, outputs, signing, the input rows it pins); `release/build/outputs.lock` lists
the sha256 and size of every output (`SHA256 SIZE TARGET/FILE`).

```sh
python3.14 -I release/build/build --list              # the targets
python3.14 -I release/build/build NAME [--check]      # build one into build/NAME (--check: compare with the lock)
python3.14 -I release/build/build all --check         # build everything and compare
python3.14 -I release/build/build --check-table       # what ci/ci checks: the table and the lock agree
```

| Folder | What it is |
|---|---|
| `shims/` | the small x86_64 libraries and tools the image installs beside Apple's code, one folder each |
| `metal/` | the Metal layer for the legacy Intel stack: LLVM 15 AIR tools (llvm), the Metal wrapper and the Metal27 adapter and Live Text, each a table target taking Apple's and OCLP's Metal from rows |
| `kernel/` | the Darwin 27 kernel's Intel repairs: IntelCommpage and the kernel profiles (foundation, fixes) and the binder that fits them to each linked collection (kc-binder); table targets that take Apple's kernel and KDK as `--with` inputs |
| `cache/` | the per-build caches: the shared-cache rebuild (shared-cache, with its LLVM decoder, helpers and the Swift static toolchain in swift-analysis), the metallib rewrites for the legacy Intel Metal stack (metallib) and their replay runtime (shaders), the harvested first-boot seeds (shader, icon and font caches, the user template) and MobileAssets pack; every producer is a table target, Apple's files coming from a row or a `--with` input |
| `recovery/` | the x86_64 programs the installer's Recovery adds (Reinstall macOS, Bluetooth, keys, language list, Wi-Fi, start-up guard); the rec-* recipes' make.sh build them here |
| `installer/` | how an image reaches a Mac: the installer's startup (installer-boot), ssdinstall and the ssdpush agent, the ssdimg image tool, the NetBoot server |
| `host-tools/` | what the build Mac and the builder VM run: the LLVM 21 compiler every producer uses instead of Xcode (llvm-toolchain, with the SDK packer), ripatch, the builder VM's pristine tools (fl, autool, hmeta), OCLP's hardware files and its integration, the OCLP source archive, cache-dylib |
| `vm/` | the builder VM's launcher (ssdvm) and the QEMU boot tool (qemu-vm) |
| `worker/` | the one API between the hao app and its heavy programs: the C library every worker is built with (lib), the test worker and the worker that breaks the contract (test-worker), the layer that gives the Python cache rebuild the same messages (cache-rebuild) |
| `workers/` | the heavy programs themselves, one folder each: the Metal library repairs on LLVM 15's library (shader-repair), the native shared-cache rebuild (cache-rebuild), OCLP's Intel GPU runtime with hao's helpers and its compiler repaired (quad-runtime) |
| `app/` | the hao Go CLI and TUI front ends (`cmd/hao-app`, `cmd/hao-patch`, `internal/ui/tui`, `internal/ui/style`, `internal/ui/theme`) |
| `cryptex/` | OS/App cryptex sealing, shared-cache rebuild worker/tools, and shared Swift metadata ABI (`cryptex/swift/`) |
| `intel/` | Intel kernel fixes/foundation/binder, Wi-Fi/display compatibility, and system shims |
| `gen/` | independent build/install generators (`aot/`, `shaders/`, `swift/`, `seeds/`) |
| `netboot/` | NetBoot HTTP bundle server and iPXE booter |
| `image/` | OS image assembly, donors, and pristine volume tools (`volgroup/`) |
| `third_party/` | pinned upstream patches, devkits, host `llvm-toolchain/`, and licences |
| `cmd/` | Go executables (`hao-app`, `hao-assemble`, `hao-next`, `hao-patch`, `hao-volumes`) |
| `internal/` | Go internal libraries (`core/`, `engine/`, `image/`, `install/`, `ui/`) and installer/recovery/volume helpers |
| `release/` | build driver (`release/build/`), acquisition, asset-build, seeds, and host tools (`release/host-tools/`) |
| `ci/` | architecture boundary checks and VM test tooling (`ci/vm/`) |
