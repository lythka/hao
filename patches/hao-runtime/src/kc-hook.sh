#!/bin/sh
# After golden-gate-userspace installed the 27.0 userspace and the overlays this recipe's payload files: give every
# arm64-only 27.0 executable an x86_64 slice that runs it through hao, check the System for unbound stubs and write
# install.json, with the payload's own hao-install.py steps (embed_step.py says which run and how).
set -eu
H=$(cd "$(dirname "$0")" && pwd)
"$OCLP_PYTHON" -I "$H/embed_step.py" "$1" "$H/inputs/hao_runtime"
