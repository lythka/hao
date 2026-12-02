#!/bin/sh
# A program that replaces the default malloc zone's size function with its
# own (an allocator shim) must match native output in every engine.
# HAO_BASE=OLD_HAO adds the negative control: the old runtime must fail.
# Usage: [OUT=DIR] [HAO=build/hao] [HAO_BASE=old/hao] tests/guest/zone-shim.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
HAO=${HAO:-$repo/build/hao}
OUT=${OUT:-$(mktemp -d -t hao-zone-shim)}
mkdir -p "$OUT/aot"
OUT=$(cd "$OUT" && pwd)
p=zone-size-shim
for a in arm64 arm64e; do
    xcrun swiftc -O -target "$a-apple-macos27.0" -module-name ZoneShim "$here/$p.swift" -o "$OUT/$p.$a"
    codesign -s - -f "$OUT/$p.$a" 2>/dev/null
done
timeout -s KILL 30 "$OUT/$p.arm64" >"$OUT/$p.native.out"
grep -q '^wrapped true$' "$OUT/$p.native.out"
timeout -s KILL 120 "$HAO" --aot --cache "$OUT/aot" "$OUT/$p.arm64e" >"$OUT/$p.aot-build.log" 2>&1
for m in jit interp aot; do
    case $m in
    jit|interp) set -- env HAO_NO_AOT=1 ;;
    aot) set -- env HAO_CACHE="$OUT/aot" ;;
    esac
    set -- "$@" "$HAO" --stats
    [ "$m" != interp ] || set -- "$@" --interp
    timeout -s KILL 60 "$@" "$OUT/$p.arm64e" >"$OUT/$p.$m.out" 2>"$OUT/$p.$m.err"
    diff -u "$OUT/$p.native.out" "$OUT/$p.$m.out"
    if [ "$m" = aot ]; then grep -Eq 'aot_blocks=[1-9]' "$OUT/$p.$m.err"; fi
    echo "$p $m: SAME"
done
if [ -n "${HAO_BASE:-}" ]; then
    if HAO_NO_AOT=1 timeout -s KILL 60 "$HAO_BASE" "$OUT/$p.arm64e" >"$OUT/$p.before.out" 2>"$OUT/$p.before.err"; then
        echo "$p baseline: passed, expected a failure" >&2
        exit 1
    fi
    echo "$p baseline: fails as expected"
fi
echo 'zone-shim: PASS'
