# Legacy Quarantine

This folder holds remaining legacy Python maintainer scripts that have not yet
been ported to Go or retired. Nothing new may be added here; each item is listed
with its current caller and the Go package that will supersede it.

| File | Current caller | Superseded by |
|---|---|---|
| `repair_binding.py` | `intel/kernel/fixes/kernel-fixes` (`repair-binding` profile generation) | `installer/efi/opencore` (runtime bind already in Go; profile generation pending) |
| `early_kexts.py` | `intel/kernel/fixes/kernel-fixes` (`early-kexts` helper) | `installer/efi/opencore` (`EarlyKexts` already in Go) |
| `repairs.py` | `intel/kernel/fixes/kernel-fixes` (`install-repairs` helper) | `installer/efi/opencore` (`BindRepairs` already in Go) |
