#!/bin/sh
# Unknown native entries must not become permanently no-scan through fake
# metadata in one call's registers; symbol-certified Swift routes stay exact.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
LIB=$(cd "${LIB:-${B:-$repo/build}}" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-bare-witness)}
mkdir -p "$OUT"
xcrun clang -arch x86_64 -O1 -I"$repo/include" -o "$OUT/bare-witness" "$here/bare-witness.c" \
    -L"$LIB" -lhao -Wl,-rpath,"$LIB"
strip -x "$OUT/bare-witness" 2>"$OUT/strip.err"
codesign -s - -f "$OUT/bare-witness" 2>/dev/null
timeout -s KILL 20 "$OUT/bare-witness" >"$OUT/out" 2>"$OUT/err" || {
    cat "$OUT/out" "$OUT/err"; exit 1;
}
cat "$OUT/out"
