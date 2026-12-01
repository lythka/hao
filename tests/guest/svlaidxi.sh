#!/bin/sh
# Guest single-payload enums whose payload is a struct the runtime lays out from its fields' metadata, its
# most-inhabited field a resilient native struct (tests/guest/svlaidxi.swift), copied through the runtime's
# witnesses of a generic struct and of Optional and Array: the enum's tag witnesses are the runtime's, which
# ask the payload's, which hand the request to the native field's, so the empty cases are in the native
# encoding. The walk reads them as those witnesses make them; a payload with a layout the compiler fixed
# keeps arm64's inline encoding. Certified under the default policy and HAO_SWIFT_VALUE_STRICT=1, with no
# Swift value line, equal native arm64 under JIT, --interp and AOT.
#   OUT=dir HAO=/abs/build-ts/hao [T=60] tests/guest/svlaidxi.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svlaidxi)}
HAO=${HAO:-$repo/build-ts/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    xcrun swiftc -O -parse-as-library -module-name svlaidxi -target $a-apple-macos27.0 \
        -enable-experimental-feature LayoutStringValueWitnesses \
        -enable-experimental-feature LayoutStringValueWitnessesInstantiation \
        -Xfrontend -enable-layout-string-value-witnesses -Xfrontend -enable-layout-string-value-witnesses-instantiation \
        -o "$OUT/svlaidxi.$a" "$here/svlaidxi.swift" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/svlaidxi.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/svlaidxi.arm64e" >"$OUT/aot.gen" 2>&1 || echo "svlaidxi: aot generation failed"
timeout -s KILL "$T" "$OUT/svlaidxi.arm64" >"$OUT/native.out" 2>/dev/null; nrc=$?
fail=0
[ $nrc = 0 ] || { echo "native rc=$nrc"; fail=1; }
for mode in jit interp aot strict; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    strict) set -- env HAO_NO_AOT=1 HAO_SWIFT_VALUE_STRICT=1 "$HAO" ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/svlaidxi.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"; rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out" && ! grep -q 'Swift value' "$OUT/$mode.err"
    then r=SAME; else r=DIFF; fail=1; fi
    printf '%-7s rc=%s %s\n' $mode "$rc" "$r"
    [ $r = SAME ] || { diff "$OUT/native.out" "$OUT/$mode.out" | head -8; grep 'Swift value' "$OUT/$mode.err" | head -4 | cut -c1-300; } | sed 's/^/    /'
done
[ $fail = 0 ] && echo "svlaidxi: PASS" || echo "svlaidxi: FAIL"
exit $fail
