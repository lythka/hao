#!/bin/sh
# Large and deeply nested Swift values at guest calls of native value witnesses (tests/guest/svdeep.swift):
# tuples built at run time by generic recursion, nested 40 deep with no guest struct ("bare"), 40 and 300 deep
# beside a guest struct at each level ("deep"), one of 40 guest structs ("wide"), one of 4112 bytes ("big"),
# and every prefix of a 64-deep one ("chain"), each holding C?? nils guest code wrote in arm64's encoding,
# copied by libswiftCore's tuple witnesses. Each must be certified and its nils converted: equal native arm64
# under JIT, --interp and AOT, under HAO_SWIFT_VALUE_STRICT=1 and by default, with no Swift value line. Before
# the walk kept its type graph and guest ranges per type and walked them on a heap stack, each was refused (or,
# report-only, passed as found and misread by the native witnesses): "type graph past the walk's bounds"
# (depth 32, 4096 bytes) or "guest-defined fields past the walk's bound" (depth 16, 32 ranges).
# PART='optional-xi 1' (guest/svoptionalxi, xfail): Optional<(C??, Int)> uses three pointer inhabitants, the rule for
# them supports two; strict mode refuses, report-only misreads the nil and faults.
#   OUT=dir HAO=/abs/build-ts/hao [T=120] tests/guest/svdeep.sh
set -u
# A TEST_SWITCHES build answers every enum layout question again without its kept facts (Enum.c) and aborts on a difference.
export HAO_SV_ENUM_CHECK=1
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svdeep)}
HAO=${HAO:-$repo/build-ts/hao}
T=${T:-120}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    xcrun swiftc -O -parse-as-library -module-name svdeep -target $a-apple-macos27.0 -o "$OUT/svdeep.$a" \
        "$here/svdeep.swift" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/svdeep.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/svdeep.arm64e" >"$OUT/aot.gen" 2>&1 || echo "svdeep: aot generation failed"
fail=0
set -- "bare 40" "deep 40" "deep 300" "optional 1" "optional 8" "optional 16" wide big "chain 64"
[ -z "${PART:-}" ] || set -- "$PART"
for part do
    name=$(echo "$part" | tr ' ' '-')
    # shellcheck disable=SC2086
    timeout -s KILL "$T" "$OUT/svdeep.arm64" $part >"$OUT/native.$name.out" 2>/dev/null; nrc=$?
    [ $nrc = 0 ] || { echo "$name native rc=$nrc"; fail=1; }
    for mode in jit interp aot default; do
        case $mode in
        jit) set -- env HAO_NO_AOT=1 HAO_SWIFT_VALUE_STRICT=1 "$HAO" ;;
        interp) set -- env HAO_NO_AOT=1 HAO_SWIFT_VALUE_STRICT=1 "$HAO" --interp ;;
        aot) set -- env HAO_CACHE="$OUT/aot" HAO_SWIFT_VALUE_STRICT=1 "$HAO" ;;
        default) set -- env HAO_NO_AOT=1 "$HAO" ;;
        esac
        # shellcheck disable=SC2086
        timeout -s KILL "$T" "$@" "$OUT/svdeep.arm64e" $part >"$OUT/$mode.$name.out" 2>"$OUT/$mode.$name.err"; rc=$?
        if [ $rc = 0 ] && cmp -s "$OUT/native.$name.out" "$OUT/$mode.$name.out" && ! grep -q 'Swift value' "$OUT/$mode.$name.err"
        then r=SAME; else r=DIFF; fail=1; fi
        printf '%-9s %-8s rc=%s %s\n' "$name" $mode "$rc" "$r"
        [ $r = SAME ] || { diff "$OUT/native.$name.out" "$OUT/$mode.$name.out" | head -4 | cut -c1-200
                           grep 'Swift value' "$OUT/$mode.$name.err" | head -2 | cut -c1-300; } | sed 's/^/    /'
    done
done
[ $fail = 0 ] && echo "svdeep: PASS" || echo "svdeep: FAIL"
exit $fail
