#!/bin/sh
# The comparison of work/detect with the Python it replaces, made fresh each time:
#
#   compare.sh RELEASE.json WORK [go test arguments]
#
# runs reference.py on this tree and RELEASE.json into WORK/reference (removed first), then the package's tests against
# it. WORK is a folder of your own; nothing else is written. PYTHON names the interpreter (python3.14).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
top=$(cd "$here/../../../../../.." && pwd)
release=$1 work=$2
shift 2
ref="$work/reference"
if [ -d "$ref" ]; then
    chmod -RN "$ref/private" 2>/dev/null || true      # an access list that denies delete is among the cases
    rm -rf "$ref"
fi
mkdir -p "$work"
"${PYTHON:-python3.14}" -I -B "$here/reference.py" "$top" "$release" "$ref"
cd "$here/.."
HAO_DETECT_REFERENCE="$ref" go test -count=1 "$@" .
