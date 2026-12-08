#!/bin/sh
# Guest calls of libswiftCore's Optional, tuple and array witnesses on nested Optionals whose outer nil is
# a pointer extra inhabitant (tests/guest/optwitness.swift): guest code writes that nil inline as arm64's
# 1, the x86_64 witnesses read 2; a lazy `(any P)?` property destroyed unread is one such call. Payloads: an existential, a class-bound existential, a Swift class, AnyObject and
# [Int]; a guest struct whose nil is carried by a resilient native struct's Optional (OSSignposter?); and
# a guest struct the runtime lays out (a Date? field) holding String?? and C??, which the Optional witnesses hand
# whole to its guest witnesses; tuples of a C?? with guest multi-payload enums, which the tuple witnesses take whole: trailing tag bytes
# (one, two and five empty cases) and tags in the payloads' spare bits (decoded from the image's record).
# The program is arm64 natively and arm64e under hao (JIT, --interp, AOT); every line must equal
# native arm64 with no refusal. It keeps its values in arrays of them, whose storage native code destroys:
# admitted as carriers (swiftvalue.c storage_element), their nils converted at that final destruction.
#   OUT=dir HAO=/abs/build/hao [T=60] tests/guest/optwitness.sh
set -u
# A TEST_SWITCHES build answers every enum layout question again without its kept facts (Enum.c) and aborts on a difference.
export HAO_SV_ENUM_CHECK=1
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-optwitness)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    xcrun swiftc -O -parse-as-library -target $a-apple-macos27.0 -o "$OUT/optwitness.$a" "$here/optwitness.swift" \
        2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/optwitness.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/optwitness.arm64e" >"$OUT/aot.gen" 2>&1 || echo "optwitness: aot generation failed"
timeout -s KILL "$T" "$OUT/optwitness.arm64" >"$OUT/native.out" 2>/dev/null; nrc=$?
echo "native    rc=$nrc lines=$(wc -l <"$OUT/native.out" | tr -d ' ')"
fail=0
[ $nrc = 0 ] || fail=1
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/optwitness.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"; rc=$?
    if [ $rc = $nrc ] && cmp -s "$OUT/native.out" "$OUT/$mode.out" && ! grep -q 'Swift value boundary refused' "$OUT/$mode.err"
    then r=SAME; else r=DIFF; fail=1; fi
    printf '%-9s rc=%s %s\n' "$mode" "$rc" "$r"
    [ $r = SAME ] || { diff "$OUT/native.out" "$OUT/$mode.out" | sed 's/^/    /' | head -16; grep -a 'Swift value' "$OUT/$mode.err" | head -4 | cut -c1-300; }
done
[ $fail = 0 ] && echo "optwitness: PASS" || echo "optwitness: FAIL"
exit $fail
