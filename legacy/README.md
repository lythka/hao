# Legacy Quarantine

This folder holds remaining legacy Python maintainer scripts that have not yet
been ported to Go or retired. Nothing new may be added here; each item is listed
with its current caller and the Go package that will supersede it.

| File | Current caller | Superseded by |
|---|---|---|
| `repair_binding.py` | `intel/kernel/fixes/kernel-fixes` (`repair-binding` profile generation) | `internal/install/efi/opencore` (runtime bind already in Go; profile generation pending) |
| `early_kexts.py` | `intel/kernel/fixes/kernel-fixes` (`early-kexts` helper) | `internal/install/efi/opencore` (`EarlyKexts` already in Go) |
| `repairs.py` | `intel/kernel/fixes/kernel-fixes` (`install-repairs` helper) | `internal/install/efi/opencore` (`BindRepairs` already in Go) |
| `signing.py` | `release/definitions-index` (SSHSIG verification) | `internal/core/trust` (SSHSIG verification already in Go) |
| `definitions.py` | `release/definitions-index` (`.haodefs` header parsing) | `internal/ui/targetcli` (definitions loader already in Go) |
| `byo_opencore.py` | `release/stages/build-efi.py` (user OpenCore config merge) | `internal/install/efi/opencore` (Go merge pending) |
| `livepatch.py` | `internal/install/recovery/installer-boot/prepare` (Recovery overlay apply) | `internal/core/priv` (`ApplyRecovery` already in Go) |
| `build` | Developer assembly build wrapper (`release/golden-run`) | `cmd/hao-app build-image --assembly` (Go builder already in Go) |
