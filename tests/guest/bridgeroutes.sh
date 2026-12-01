#!/bin/sh
# HAO_BRIDGE_ROUTES (open processes; prints only): a "bridge: BIND CLASS SOURCE NAME" line for every import hao binds
# to native code or to one of its traps, and a "bridge: ROUTE" line at the first call of each native entry point and
# trap, never at the second; none of them without the switch, and the program's output is the same either way and
# equal to native arm64. hao-coverage boundary-diff reads these lines for each API's route.
#   OUT=dir HAO=build/hao [T=60] tests/guest/bridgeroutes.sh     exit 1 on any difference
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-bridgeroutes)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
for a in arm64 arm64e; do
    clang -arch $a -O1 -fno-builtin -o "$OUT/br.$a" "$here/bridgeroutes.m" -framework Foundation -framework CoreGraphics &&
        codesign -s - -f "$OUT/br.$a" 2>/dev/null || exit 2
done
(cd /tmp && timeout -s KILL "$T" "$OUT/br.arm64" >"$OUT/native.out" 2>/dev/null) || { echo "native reference failed"; exit 2; }
fail=0
check() { if eval "$2"; then echo "ok $1"; else echo "FAIL $1"; fail=1; fi; }
for mode in jit interp; do
    set -- "$HAO"; [ $mode = interp ] && set -- "$HAO" --interp
    (cd /tmp && HAO_NO_AOT=1 timeout -s KILL "$T" "$@" "$OUT/br.arm64e" >"$OUT/$mode.off.out" 2>"$OUT/$mode.off.err")
    (cd /tmp && HAO_NO_AOT=1 HAO_BRIDGE_ROUTES=1 timeout -s KILL "$T" "$@" "$OUT/br.arm64e" >"$OUT/$mode.on.out" 2>"$OUT/$mode.on.err")
    e=$OUT/$mode.on.err
    check "$mode output equal to native, with and without the switch" \
        'cmp -s "$OUT/native.out" "$OUT/$mode.off.out" && cmp -s "$OUT/native.out" "$OUT/$mode.on.out"'
    check "$mode no route lines without the switch" '! grep -q "bridge: \(BIND\|ROUTE\) " "$OUT/$mode.off.err"'
    for sym in _strtod _CGRectUnion _sin; do
        check "$mode BIND $sym" 'grep -Eq "bridge: BIND (UNKNOWN|EXACT|TYPED|REFUSED) [a-z]+ $sym( |\$)" "$e"'
    done
    check "$mode BIND of the interposed objc_msgSend names its trap" 'grep -q "bridge: BIND TYPED trap _objc_msgSend\$" "$e"'
    check "$mode sinl bound (a trap or the plan of its address)" 'grep -Eq "bridge: BIND [A-Z]+ [a-z]+ _sinl( |\$)" "$e"'
    check "$mode one ROUTE line for strtod's first call only" '[ "$(grep -c "bridge: ROUTE [A-Z]* [a-z]* _strtod\$" "$e")" = 1 ]'
    check "$mode one ROUTE line for the objc_msgSend trap" '[ "$(grep -c "bridge: ROUTE TRAP hao _objc_msgSend\$" "$e")" = 1 ]'
done
exit $fail
