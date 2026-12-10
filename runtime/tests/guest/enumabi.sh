#!/bin/sh
# Integer enums whose values differ between arm64 and x86_64 (NSTextAlignment, NSImageResizingMode) through what
# src/gen/enumabi_gen.inc lists (tests/guest/enumabi.m): the AppKit methods (attributed strings, paragraph styles, text
# tabs, controls and cells, forms, segmented controls, text views, images), each set through one method and read
# back through another native path; the C functions NSTextAlignmentToCTTextAlignment and
# NSTextAlignmentFromCTTextAlignment, imported and through dlsym; and guest overrides native code calls (a cell's
# setAlignment: and alignment under NSControl, a paragraph style's alignment copied natively, an image's
# resizingMode). Built for arm64 (native reference) and arm64e (guest under the JIT, --interp and AOT); every run
# must print what native prints.
#   OUT=dir HAO=/abs/build/hao [T=60] tests/guest/enumabi.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-enumabi)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    clang -arch $a -O1 -fobjc-arc -Wno-deprecated-declarations -framework AppKit \
        -o "$OUT/enumabi.$a" "$here/enumabi.m" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/enumabi.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/enumabi.arm64e" >"$OUT/aot.gen" 2>&1 || echo "enumabi: aot generation failed"
timeout -s KILL "$T" "$OUT/enumabi.arm64" >"$OUT/native.out" 2>/dev/null; nrc=$?
echo "native    rc=$nrc lines=$(wc -l <"$OUT/native.out" | tr -d ' ')"
fail=0
[ $nrc = 0 ] || fail=1
# the cases still measure: center and right differ, native code calls the guest's overrides
grep -q '^center 1 right 2 tile 0 stretch 1$' "$OUT/native.out" &&
    grep -q '^override 1: cell set 1, field 1 (cell read 1), value 1$' "$OUT/native.out" &&
    grep -q '^fixed cell: field 2, value 2$' "$OUT/native.out" ||
    { echo "native output no longer shows the cases"; fail=1; }
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/enumabi.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"; rc=$?
    if [ $rc = $nrc ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then r=SAME; else r=DIFF; fail=1; fi
    printf '%-9s rc=%s %s\n' "$mode" "$rc" "$r"
    [ $r = SAME ] || diff "$OUT/native.out" "$OUT/$mode.out" | sed 's/^/    /' | head -16
done
[ $fail = 0 ] && echo "enumabi: PASS" || echo "enumabi: FAIL"
exit $fail
