#!/bin/sh
# The Swift value walk's rules past their old bounds (tests/host/svbigrule.swift), on native x86_64 values:
# an Optional of a 4104-byte struct (nil and some(nil): one patch each), a runtime-laid two-payload enum of
# 4105 bytes holding a nil to convert (one patch) or its other case (none), Optional nils whose class
# reference lies 1, 16, 40 and 100 tuple levels down (one patch), and Optionals whose Bool lies as deep
# (no patch). Before, values over 4096 bytes and XI searches past 16 levels were refused.
#   OUT=dir LIB=build tests/host/svbigrule.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
LIB=$(cd "${LIB:-${B:-$repo/build}}" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svbigrule)}
mkdir -p "$OUT"
xcrun swiftc -O -target x86_64-apple-macos27.0 -o "$OUT/svbigrule" "$here/svbigrule.swift"
codesign -s - -f "$OUT/svbigrule" 2>/dev/null
timeout -s KILL 120 "$OUT/svbigrule" "$LIB/libhao.dylib" >"$OUT/out" 2>"$OUT/err" || true
cat >"$OUT/want" <<'W'
big?? nil size 4104 walk 1
big?? some(nil) size 4104 walk 1
two.a(nil,pad) size 4105 walk 1
two.b size 4105 walk 0
deep 1 nil size 16 walk 1
deep 1 some(nil) size 16 walk 1
deep 16 nil size 136 walk 1
deep 16 some(nil) size 136 walk 1
deep 40 nil size 328 walk 1
deep 40 some(nil) size 328 walk 1
deep 100 nil size 808 walk 1
deep 100 some(nil) size 808 walk 1
bytes 1 nil size 16 walk 0
bytes 1 some size 16 walk 0
bytes 16 nil size 136 walk 0
bytes 16 some size 136 walk 0
bytes 40 nil size 328 walk 0
bytes 40 some size 328 walk 0
bytes 100 nil size 808 walk 0
bytes 100 some size 808 walk 0
W
if cmp -s "$OUT/want" "$OUT/out"; then echo "svbigrule: PASS"; exit 0; fi
diff "$OUT/want" "$OUT/out" | sed 's/^/    /'
echo "svbigrule: FAIL"
exit 1
