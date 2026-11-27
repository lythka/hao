#!/bin/sh
# make.sh OUT: wifijoin.dylib for recoveryOS (x86_64), ad hoc signed (our recovery boots with amfi=0x80).
# Built by src/build wifijoin (source src/recovery/wifijoin); run on the host by pipeline/recovery.
set -eu
TOP=$(cd "$(dirname "$0")/../.." && pwd)
python3.14 -I "$TOP/src/build" wifijoin --into "${1:?output}" >/dev/null
