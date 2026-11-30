#!/bin/sh
# Native layout-string witnesses copying a 77-case guest error enum. This
# reproduces an unresolved-result audit, not a crash. Compare all 154 casts
# and the pointer-free largest payload's bytes with native arm64.
# OUT=dir HAO=/abs/build/hao [T=60] tests/guest/errorcastcvw.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-errorcastcvw)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
for a in arm64 arm64e; do
    xcrun swiftc -Osize -module-name ErrorCast -target "$a-apple-macos27.0" \
        -enable-experimental-feature LayoutStringValueWitnesses \
        -enable-experimental-feature LayoutStringValueWitnessesInstantiation \
        -Xfrontend -enable-layout-string-value-witnesses \
        -Xfrontend -enable-layout-string-value-witnesses-instantiation \
        -o "$OUT/errorcastcvw.$a" "$here/errorcastcvw.swift"
    codesign -s - -f "$OUT/errorcastcvw.$a" 2>/dev/null
done
xcrun dyld_info -fixups "$OUT/errorcastcvw.arm64e" >"$OUT/fixups"
grep -q '_swift_cvw_initWithCopy' "$OUT/fixups"
grep -q '_swift_cvw_enumFn_getEnumTag' "$OUT/fixups"
timeout -s KILL "$T" "$OUT/errorcastcvw.arm64" >"$OUT/native.out" 2>"$OUT/native.err"
[ "$(wc -l <"$OUT/native.out" | tr -d ' ')" = 158 ]
grep -qx 'layout 73 80' "$OUT/native.out"
# Require the source and both cast destinations to agree, independently of
# the cross-engine comparison. No padding or addresses in these three rows.
sed -n -E 's/^(before|catch-bytes|cast-bytes) //p' "$OUT/native.out" >"$OUT/bytes"
[ "$(sort -u "$OUT/bytes" | wc -l | tr -d ' ')" = 1 ]
mkdir -p "$OUT/aot"
chmod 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/errorcastcvw.arm64e" >"$OUT/aot.gen" 2>&1
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" --stats ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/errorcastcvw.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"
    diff -u "$OUT/native.out" "$OUT/$mode.out"
    if [ "$mode" = aot ]; then grep -q 'aot_blocks=[1-9]' "$OUT/$mode.err"; fi
    echo "$mode: 154 casts and payload bytes equal native arm64"
done
echo 'errorcastcvw: PASS'
