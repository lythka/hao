# Legacy Quarantine

This folder holds remaining legacy Python maintainer scripts that have not yet
been ported to Go or retired. Nothing new may be added here; each item is listed
with its current caller and the Go package that will supersede it.

| File | Current caller | Superseded by |
|---|---|---|
| `repair_binding.py` | `intel/kernel/fixes/kernel-fixes` (`repair-binding` profile generation) | `installer/efi/opencore` (runtime bind already in Go; profile generation pending) |
| `early_kexts.py` | `intel/kernel/fixes/kernel-fixes` (`early-kexts` helper) | `installer/efi/opencore` (`EarlyKexts` already in Go) |
| `repairs.py` | `intel/kernel/fixes/kernel-fixes` (`install-repairs` helper) | `installer/efi/opencore` (`BindRepairs` already in Go) |
| `signing.py` | `pipeline/definitions-index` (SSHSIG verification) | `core/trust` (SSHSIG verification already in Go) |
| `definitions.py` | `pipeline/definitions-index` (`.haodefs` header parsing) | `app/targetcli` (definitions loader already in Go) |
| `byo_opencore.py` | `pipeline/stages/build-efi.py` (user OpenCore config merge) | `installer/efi/opencore` (Go merge pending) |
