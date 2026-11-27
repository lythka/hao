#!/bin/sh
# hao-runtime-fold-catalog (B+catalog set only, in hao-runtime-fold's place): hao-runtime's target step with the
# payload built for the B+catalog cache family (row hao_runtime_fold_catalog), whose generated data names its cache
# UUID; embed_step.py is hao-runtime's (make.sh stages it).
set -eu
H=$(cd "$(dirname "$0")" && pwd)
"$OCLP_PYTHON" -I "$H/build/embed_step.py" "$1" "$H/inputs/hao_runtime_fold_catalog"
