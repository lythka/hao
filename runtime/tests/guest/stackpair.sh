#!/bin/sh
# Aligned SP-based LDP: lane order, zero destinations, NZCV and pre/post/offset writeback (131072 cases); native
# arm64 vs JIT, --interp and AOT.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-stackpair)}
HAO=${HAO:-$repo/build/hao}
mkdir -p "$OUT"
for arch in arm64 arm64e; do
    clang -arch "$arch" -O1 "$here/stackpair.c" -o "$OUT/guest.$arch"
    codesign -s - -f "$OUT/guest.$arch" 2>/dev/null
done
timeout -s KILL 120 "$OUT/guest.arm64" >"$OUT/native.out"
HAO_NO_AOT=1 timeout -s KILL 120 "$HAO" "$OUT/guest.arm64e" >"$OUT/jit.out" 2>"$OUT/jit.err"
HAO_NO_AOT=1 timeout -s KILL 120 "$HAO" --interp "$OUT/guest.arm64e" >"$OUT/interp.out" 2>"$OUT/interp.err"
mkdir -m 700 "$OUT/aot"
timeout -s KILL 120 "$HAO" --aot --cache "$OUT/aot" "$OUT/guest.arm64e" >"$OUT/aotgen.out" 2>"$OUT/aotgen.err"
HAO_CACHE="$OUT/aot" HAO_VERBOSE=1 timeout -s KILL 120 "$HAO" "$OUT/guest.arm64e" >"$OUT/aot.out" 2>"$OUT/aot.err"
for mode in jit interp aot; do cmp "$OUT/native.out" "$OUT/$mode.out"; done
grep -q 'loaded:' "$OUT/aot.err"
echo 'stackpair: PASS native/JIT/interpreter/AOT, 131072 lane/NZCV/writeback cases'
