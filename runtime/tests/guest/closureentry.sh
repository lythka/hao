#!/bin/sh
# Swift function values guest code makes and native code calls (src/translate/jit.c closure_value): build
# tests/guest/closureentry.swift for arm64e (guest) and arm64 (reference), with -O and -Onone, run arm64 natively and
# arm64e under hao with the JIT, an AOT cache, --interp and HAO_NO_SWIFT_THUNKS=1. Each run must print exactly what
# native arm64 prints. The JIT and AOT runs must make no native->guest call through the NX-fault path ("hao: nx
# faults: 0" in the --stats report); the interpreter (which loads the guest address) and the HAO_NO_SWIFT_THUNKS run
# must reach the closures through that path (no faults there means the test lost its coverage, which fails too).
#   OUT=dir HAO=build/hao [T=120] tests/guest/closureentry.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-closureentry)}
HAO=${HAO:-$repo/build/hao}
T=${T:-120}
N=${N:-200}
mkdir -p "$OUT"
fail=0
for v in O Onone; do
    d=$OUT/$v; mkdir -p "$d"
    for a in arm64e arm64; do
        swiftc -$v -parse-as-library -target $a-apple-macos27.0 -o "$d/closureentry.$a" "$here/closureentry.swift" \
            2>"$d/swiftc.$a.err" || { cat "$d/swiftc.$a.err"; echo "$v: build failed"; exit 1; }
        codesign -s - -f "$d/closureentry.$a" 2>/dev/null
    done
    rm -rf "$d/aot"; mkdir -m 700 "$d/aot"
    timeout -s KILL "$T" "$HAO" --aot --cache "$d/aot" "$d/closureentry.arm64e" >"$d/aot.gen" 2>&1 || echo "$v: aot generation failed"
    timeout -s KILL "$T" "$d/closureentry.arm64" "$N" >"$d/native.out" 2>"$d/native.err"
    rc=$?
    echo "$v native        rc=$rc lines=$(wc -l <"$d/native.out" | tr -d ' ')"
    [ $rc = 0 ] || fail=1
    for mode in jit aot interp nothunks; do
        case $mode in
        jit) set -- env HAO_NO_AOT=1 "$HAO" --stats ;;
        aot) set -- env HAO_CACHE="$d/aot" "$HAO" --stats ;;
        interp) set -- env HAO_NO_AOT=1 "$HAO" --stats --interp ;;
        nothunks) set -- env HAO_NO_AOT=1 HAO_NO_SWIFT_THUNKS=1 "$HAO" --stats ;;
        esac
        timeout -s KILL "$T" "$@" "$d/closureentry.arm64e" "$N" >"$d/$mode.out" 2>"$d/$mode.err"
        rc=$?
        nx=$(sed -n 's/^hao: nx faults: \([0-9]*\) native->guest.*/\1/p' "$d/$mode.err" | tail -1)
        cl=$(sed -n 's/.* \(closure_values=[0-9]* closure_entries=[0-9]*\).*/\1/p' "$d/$mode.err" | tail -1)
        aotb=$(sed -n 's/^hao-jit: aot_blocks=\([0-9]*\) .*/\1/p' "$d/$mode.err" | tail -1)
        r=SAME
        [ $rc = 0 ] && cmp -s "$d/native.out" "$d/$mode.out" || r=DIFF
        case $mode in
        jit|aot) [ "${nx:-x}" = 0 ] || r="$r(nx faults ${nx:-?})" ;;
        *) [ "${nx:-0}" -gt 0 ] || r="$r(no fault path: coverage lost)" ;;
        esac
        [ $mode = aot ] && { [ "${aotb:-0}" -gt 0 ] || r="$r(no AOT blocks)"; }
        [ "$r" = SAME ] || fail=1
        printf '%-6s %-9s rc=%s %s nx=%s aot_blocks=%s %s\n' "$v" "$mode" "$rc" "$r" "${nx:-?}" "${aotb:-?}" "$cl"
        [ "$r" = SAME ] || { diff "$d/native.out" "$d/$mode.out" | head -8
            grep '^hao\|^objc\[' "$d/$mode.err" | grep -v '^hao: \(blocks\|threads\|bridge\)\|^hao-' | head -8; } | sed 's/^/    /'
    done
done
# PACIA with a nonzero discriminator is not proof of a Swift function.
# Signing then stripping a C function address must preserve pointer identity.
d=$OUT/c-pac; mkdir -p "$d"
for a in arm64 arm64e; do
    clang -arch "$a" -O1 "$here/closureentry_pac.c" "$here/closureentry_pac.S" -o "$d/pac.$a" || exit 1
    codesign -s - -f "$d/pac.$a" 2>/dev/null
done
timeout -s KILL "$T" "$d/pac.arm64" >"$d/native.out" 2>"$d/native.err" || fail=1
mkdir -m 700 "$d/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$d/aot" "$d/pac.arm64e" >"$d/aot.gen" 2>&1 || fail=1
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$d/aot" "$HAO" ;;
    esac
    if timeout -s KILL "$T" "$@" "$d/pac.arm64e" >"$d/$mode.out" 2>"$d/$mode.err" && cmp -s "$d/native.out" "$d/$mode.out"; then
        echo "C PAC identity $mode: SAME"
    else echo "C PAC identity $mode: FAIL"; fail=1; fi
done
[ $fail = 0 ] && echo "closureentry: PASS" || echo "closureentry: FAIL"
exit $fail
