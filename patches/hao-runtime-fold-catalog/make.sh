#!/bin/sh
# Stage hao-runtime's target-step driver (src/embed_step.py) for this recipe's kc-hook. Repository source.
set -eu
HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
mkdir -p "${1:?output}"
cp "$HERE/../hao-runtime/src/embed_step.py" "$1/embed_step.py"
