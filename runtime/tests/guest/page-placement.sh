#!/bin/sh
# Guest mappings the kernel places start on the arm64 16 KiB page, as natively.
# On a 16 KiB host (Rosetta) this matches trivially; the 4 KiB case runs on an
# Intel Mac. Usage: [OUT=DIR] [HAO=build/hao] tests/guest/page-placement.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
HAO=${HAO:-$repo/build/hao}
OUT=${OUT:-$(mktemp -d -t hao-page-placement)}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
p=page-placement
for a in arm64 arm64e; do
    xcrun clang -arch "$a" -O1 "$here/$p.c" -o "$OUT/$p.$a"
    codesign -s - -f "$OUT/$p.$a" 2>/dev/null
done
timeout -s KILL 30 "$OUT/$p.arm64" >"$OUT/$p.native.out"
for m in jit interp; do
    set -- env HAO_NO_AOT=1 "$HAO"
    [ "$m" != interp ] || set -- "$@" --interp
    timeout -s KILL 60 "$@" "$OUT/$p.arm64e" >"$OUT/$p.$m.out" 2>"$OUT/$p.$m.err"
    diff -u "$OUT/$p.native.out" "$OUT/$p.$m.out"
    echo "$p $m: SAME"
done
echo 'page-placement: PASS'
