#!/bin/sh
# make.sh OUT: bootguard for recoveryOS (x86_64), ad hoc signed.
# Built by src/build bootguard (source src/recovery/bootguard); run on the host by pipeline/recovery.
set -eu
TOP=$(cd "$(dirname "$0")/../.." && pwd)
python3.14 -I "$TOP/src/build" bootguard --into "${1:?output}" >/dev/null
