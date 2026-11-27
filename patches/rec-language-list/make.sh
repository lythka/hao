#!/bin/sh
# make.sh OUT: lcwrap + lcfast.dylib for recoveryOS (x86_64), ad hoc signed (amfi=0x80 in our recovery).
# Built by src/build language-list (source src/recovery/language-list); run on the host by pipeline/recovery.
set -eu
TOP=$(cd "$(dirname "$0")/../.." && pwd)
python3.14 -I "$TOP/src/build" language-list --into "${1:?output}" >/dev/null
