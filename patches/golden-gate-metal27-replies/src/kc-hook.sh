#!/bin/sh
# golden-gate-metal27-replies (kc-hook, after every recipe that installs a compiler-stack file): refuses the image
# unless the reply seed it just installed was made for it (src/stackcheck.py).
#   kc-hook.sh SYSTEM_MOUNT     env OCLP_PYTHON (golden-image.py)
set -eu
S=${1:?System mount}; H=$(cd "$(dirname "$0")" && pwd)
"${OCLP_PYTHON:?set by golden-image.py}" -I "$H/stackcheck.py" "$S"
