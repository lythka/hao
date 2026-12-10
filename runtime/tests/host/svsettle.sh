#!/bin/sh
# Cold nested enums defer payload settlement to the bounded graph builder.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
LIB=$(cd "${LIB:-${B:-$repo/build}}" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svsettle)}
mkdir -p "$OUT"
clang -arch x86_64 -mmacosx-version-min=27.0 -O2 -dynamiclib -I"$repo/include" -I"$repo/src" -I"$repo/src/bridge/swift" -I"$repo/src/gen" \
    "$here/svsettle.c" -L"$LIB" -lhao -Wl,-rpath,"$LIB" -o "$OUT/svsettle-helper.dylib"
xcrun swiftc -O -target x86_64-apple-macos27.0 -o "$OUT/svsettle" "$here/svsettle.swift"
codesign -s - -f "$OUT/svsettle-helper.dylib" 2>/dev/null
codesign -s - -f "$OUT/svsettle" 2>/dev/null
timeout -s KILL 60 "$OUT/svsettle" "$LIB/libhao.dylib" "$OUT/svsettle-helper.dylib" >"$OUT/out" 2>"$OUT/err" || {
    cat "$OUT/out" "$OUT/err"; exit 1;
}
cat "$OUT/out"
grep -q '^svsettle: PASS$' "$OUT/out"
