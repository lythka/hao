#!/bin/sh
# hao's Swift value walk over native x86_64 tuples nested 1 to 300 deep holding an outer nil
# (tests/host/svdeep.swift): each is walked with one patch, never refused (before, 32 levels was the walk's
# bound). Prints the cost of the first walk and of repeated ones, for reference; only the verdicts are checked.
#   OUT=dir LIB=build tests/host/svdeep.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
LIB=$(cd "${LIB:-$repo/build}" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svdeep)}
mkdir -p "$OUT"
xcrun swiftc -O -target x86_64-apple-macos27.0 -o "$OUT/svdeep" "$here/svdeep.swift"
codesign -s - -f "$OUT/svdeep" 2>/dev/null
timeout -s KILL 120 "$OUT/svdeep" "$LIB/libhao.dylib" ${N:-1000} >"$OUT/out" 2>"$OUT/err"
cat "$OUT/out"
fail=0
for d in 1 16 40 100 300; do
    grep -q "^depth $d walk 1 " "$OUT/out" || { echo "FAIL depth $d: not walked with one patch"; fail=1; }
done
[ $fail = 0 ] && echo "svdeep: PASS" || echo "svdeep: FAIL"
exit $fail
