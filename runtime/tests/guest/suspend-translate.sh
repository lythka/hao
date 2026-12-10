#!/bin/sh
# A thread that suspends another and runs code of its own meanwhile (a
# sampling profiler) must not deadlock, and must match native output.
# HAO_BASE=OLD_HAO adds the negative control: the old runtime must hang.
# Usage: [OUT=DIR] [HAO=build/hao] [HAO_BASE=old/hao] tests/guest/suspend-translate.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
HAO=${HAO:-$repo/build/hao}
OUT=${OUT:-$(mktemp -d -t hao-suspend-translate)}
mkdir -p "$OUT/aot"
OUT=$(cd "$OUT" && pwd)
p=suspend-translate
for a in arm64 arm64e; do
    xcrun clang -arch "$a" -O1 "$here/$p.c" -o "$OUT/$p.$a"
    codesign -s - -f "$OUT/$p.$a" 2>/dev/null
done
timeout -s KILL 30 "$OUT/$p.arm64" >"$OUT/$p.native.out"
timeout -s KILL 120 "$HAO" --aot --cache "$OUT/aot" "$OUT/$p.arm64e" >"$OUT/$p.aot-build.log" 2>&1
for m in jit interp aot; do
    case $m in
    jit|interp) set -- env HAO_NO_AOT=1 ;;
    aot) set -- env HAO_CACHE="$OUT/aot" ;;
    esac
    set -- "$@" "$HAO"
    [ "$m" != interp ] || set -- "$@" --interp
    for k in 1 2 3; do
        timeout -s KILL 60 "$@" "$OUT/$p.arm64e" >"$OUT/$p.$m.out" 2>"$OUT/$p.$m.err"
        diff -u "$OUT/$p.native.out" "$OUT/$p.$m.out"
    done
    echo "$p $m: SAME (3 runs)"
done
if [ -n "${HAO_BASE:-}" ]; then
    if HAO_NO_AOT=1 timeout -s KILL 20 "$HAO_BASE" "$OUT/$p.arm64e" >"$OUT/$p.before.out" 2>"$OUT/$p.before.err"; then
        echo "$p baseline: passed, expected a hang" >&2
        exit 1
    fi
    echo "$p baseline: hangs as expected"
fi
echo 'suspend-translate: PASS'
