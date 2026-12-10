#!/bin/sh
# C records whose fields Swift reflection does not report (an imported C union: in6_addr, sockaddr_in6, a
# guest struct holding one), each in a tuple beside a `C??` copied through native tuple witnesses
# (tests/guest/svcunion.swift): the walk takes the C bytes as the same on both architectures and converts
# the `C??` nil, so each value is certified under the default policy and HAO_SWIFT_VALUE_STRICT=1, with no
# Swift value line, equal native arm64 under JIT, --interp and AOT. Before, the tuple was passed as found
# and the native witness retained arm64's nil (a crash).
#   OUT=dir HAO=/abs/build-ts/hao [T=60] tests/guest/svcunion.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svcunion)}
HAO=${HAO:-$repo/build-ts/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    xcrun swiftc -O -parse-as-library -module-name svcunion -target $a-apple-macos27.0 \
        -o "$OUT/svcunion.$a" "$here/svcunion.swift" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/svcunion.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/svcunion.arm64e" >"$OUT/aot.gen" 2>&1 || echo "svcunion: aot generation failed"
timeout -s KILL "$T" "$OUT/svcunion.arm64" >"$OUT/native.out" 2>/dev/null; nrc=$?
fail=0
[ $nrc = 0 ] || { echo "native rc=$nrc"; fail=1; }
for mode in jit interp aot strict; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    strict) set -- env HAO_NO_AOT=1 HAO_SWIFT_VALUE_STRICT=1 "$HAO" ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/svcunion.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"; rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out" && ! grep -q 'Swift value' "$OUT/$mode.err"
    then r=SAME; else r=DIFF; fail=1; fi
    printf '%-7s rc=%s %s\n' $mode "$rc" "$r"
    [ $r = SAME ] || { diff "$OUT/native.out" "$OUT/$mode.out" | head -8; grep 'Swift value' "$OUT/$mode.err" | head -4 | cut -c1-300; } | sed 's/^/    /'
done
[ $fail = 0 ] && echo "svcunion: PASS" || echo "svcunion: FAIL"
exit $fail
