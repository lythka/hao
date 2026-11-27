#!/bin/sh
# make.sh OUT: brightkeys for recoveryOS (x86_64), ad hoc signed with the HID-monitor entitlement (amfi=0x80).
# Built by src/build brightkeys (source src/recovery/brightkeys); run on the host by pipeline/recovery.
set -eu
TOP=$(cd "$(dirname "$0")/../.." && pwd)
python3.14 -I "$TOP/src/build" brightkeys --into "${1:?output}" >/dev/null
