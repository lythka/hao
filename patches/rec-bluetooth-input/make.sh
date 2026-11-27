#!/bin/sh
# make.sh OUT: btpower for recoveryOS (x86_64), ad hoc signed with its Bluetooth entitlements (our recovery boots with
# amfi=0x80).
# Built by src/build btpower (source src/recovery/btpower); run on the host by pipeline/recovery.
set -eu
TOP=$(cd "$(dirname "$0")/../.." && pwd)
python3.14 -I "$TOP/src/build" btpower --into "${1:?output}" >/dev/null
