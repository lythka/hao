#!/bin/sh
# Compile field plans once, then change live discriminators and source modes.
# Every walk, including zero capacity, is compared with the unplanned differential oracle.
set -eu
# A TEST_SWITCHES build answers every enum layout question again without its kept facts (Enum.c) and aborts on a difference.
export HAO_SV_ENUM_CHECK=1
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
LIB=$(cd "${LIB:-${B:-$repo/build-ts}}" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svfieldops)}
mkdir -p "$OUT"
xcrun swiftc -O -target x86_64-apple-macos27.0 -o "$OUT/svfieldops" "$here/svfieldops.swift"
codesign -s - -f "$OUT/svfieldops" 2>/dev/null
HAO_SV_PRUNE_CHECK=1 timeout -s KILL 180 "$OUT/svfieldops" "$LIB/libhao.dylib" >"$OUT/out" 2>"$OUT/err" || {
    cat "$OUT/out" "$OUT/err"; exit 1;
}
cat "$OUT/out"
grep -q '^svfieldops: PASS ' "$OUT/out"
