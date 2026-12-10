#!/bin/sh
# Known failure (xfail): guest `Data?` nils that native code reads out of storage the guest filled
# (tests/guest/svanyopt.swift): print's `[Any]` holding a `Data?` nil boxed as `Any`, an `[Data?]`,
# a dictionary of `Any`. Native x86_64 Foundation reads the arm64 nil (byte 15 0xf0, x86_64 0xff) as
# `Optional(0 bytes)`, silently. The `control` lines (the same values lent to a native generic function)
# already equal native. Equal native arm64 under JIT, --interp, AOT and HAO_SWIFT_VALUE_STRICT=1 is
# required; docs/ISSUES.md "Open (high): guest-written Swift values copied by native code in storage".
#   OUT=dir HAO=/abs/build-ts/hao [T=60] tests/guest/svanyopt.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svanyopt)}
HAO=${HAO:-$repo/build-ts/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    xcrun swiftc -O -parse-as-library -module-name svanyopt -target $a-apple-macos27.0 \
        -o "$OUT/svanyopt.$a" "$here/svanyopt.swift" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/svanyopt.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/svanyopt.arm64e" >"$OUT/aot.gen" 2>&1 || echo "svanyopt: aot generation failed"
timeout -s KILL "$T" "$OUT/svanyopt.arm64" >"$OUT/native.out" 2>/dev/null; nrc=$?
fail=0
[ $nrc = 0 ] || { echo "native rc=$nrc"; fail=1; }
for mode in jit interp aot strict; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    strict) set -- env HAO_NO_AOT=1 HAO_SWIFT_VALUE_STRICT=1 "$HAO" ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/svanyopt.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"; rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then r=SAME; else r=DIFF; fail=1; fi
    printf '%-7s rc=%s %s\n' $mode "$rc" "$r"
    [ $r = SAME ] || { diff "$OUT/native.out" "$OUT/$mode.out" | head -12; grep 'Swift value' "$OUT/$mode.err" | head -4 | cut -c1-300; } | sed 's/^/    /'
done
[ $fail = 0 ] && echo "svanyopt: PASS" || echo "svanyopt: FAIL"
exit $fail
