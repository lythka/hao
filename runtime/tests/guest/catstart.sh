#!/bin/sh
# A Mac Catalyst UIKit program starts and messages ShareSheet's UIActivity and UIActivityViewController
# (tests/guest/catstart.m): a superclass in a cache image read after its subclass's image keeps its own
# methods (src/bridge/abi/objc.c), and class registration reads no selector name that is not one (src/bridge/abi/vecsig.c).
# Built for arm64 (native reference) and arm64e (guest under the JIT, --interp and AOT); every run must
# print what native prints.
#   OUT=dir HAO=/abs/build/hao [T=60] tests/guest/catstart.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-catstart)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    clang -target $a-apple-ios27.0-macabi -isysroot "$(xcrun --show-sdk-path)" -iframework "$(xcrun --show-sdk-path)/System/iOSSupport/System/Library/Frameworks" -O1 -fobjc-arc -Wno-deprecated-declarations -framework UIKit \
        -o "$OUT/catstart.$a" "$here/catstart.m" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/catstart.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/catstart.arm64e" >"$OUT/aot.gen" 2>&1 || echo "catstart: aot generation failed"
timeout -s KILL "$T" "$OUT/catstart.arm64" >"$OUT/native.out" 2>/dev/null; nrc=$?
echo "native    rc=$nrc lines=$(wc -l <"$OUT/native.out" | tr -d ' ')"
fail=0
[ $nrc = 0 ] || fail=1
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/catstart.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"; rc=$?
    if [ $rc = $nrc ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then r=SAME; else r=DIFF; fail=1; fi
    printf '%-9s rc=%s %s\n' "$mode" "$rc" "$r"
    [ $r = SAME ] || diff "$OUT/native.out" "$OUT/$mode.out" | sed 's/^/    /' | head -16
done
[ $fail = 0 ] && echo "catstart: PASS" || echo "catstart: FAIL"
exit $fail
