#!/bin/sh
# NSTextAlignment through native classes the SDK headers do not list (tests/guest/labelalign.m): MapKit's
# _MKUILabel and MKMultiPartLabel (textAlignment, read back through NSControl and the label's text view)
# and PDFKit's PDFAnnotation (alignment, read back as the annotation's /Q). Center and Right are 1 and 2
# on arm64, 2 and 1 on x86_64; hao converts these by class and selector (src/bridge/abi/objc.c, enum_methods).
# Built for arm64 (native reference) and arm64e (guest under the JIT, --interp and AOT); every run must
# print what native prints.
#   OUT=dir HAO=/abs/build/hao [T=60] tests/guest/labelalign.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-labelalign)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    clang -arch $a -O1 -fobjc-arc -Wno-deprecated-declarations -framework AppKit -framework PDFKit \
        -o "$OUT/labelalign.$a" "$here/labelalign.m" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/labelalign.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/labelalign.arm64e" >"$OUT/aot.gen" 2>&1 || echo "labelalign: aot generation failed"
timeout -s KILL "$T" "$OUT/labelalign.arm64" >"$OUT/native.out" 2>/dev/null; nrc=$?
echo "native    rc=$nrc lines=$(wc -l <"$OUT/native.out" | tr -d ' ')"
fail=0
[ $nrc = 0 ] || fail=1
grep -q missing "$OUT/native.out" && { echo "a class is missing: the test no longer measures this"; fail=1; }
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/labelalign.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"; rc=$?
    if [ $rc = $nrc ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then r=SAME; else r=DIFF; fail=1; fi
    printf '%-9s rc=%s %s\n' "$mode" "$rc" "$r"
    [ $r = SAME ] || diff "$OUT/native.out" "$OUT/$mode.out" | sed 's/^/    /' | head -16
done
[ $fail = 0 ] && echo "labelalign: PASS" || echo "labelalign: FAIL"
exit $fail
