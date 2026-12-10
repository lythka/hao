#!/bin/sh
# swift_dynamicCast from guest code (tests/guest/dyncast.swift): nested-Optional sources lent native-encoded and
# a successful cast's destination converted to the guest's encoding. Built -O and -Onone, arm64 natively and
# arm64e under hao (JIT, --interp, AOT); every line must equal native arm64.
#   OUT=dir HAO=/abs/build/hao [T=60] [LATE_LOAD=1|2] tests/guest/dyncast.sh
# LATE_LOAD=1: the casts are in a library a C program without Swift opens (a symbol lookup that failed before Swift
# was loaded is retried); 2: the same after a native call.
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-dyncast)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT" && d=$(cd "$OUT" && pwd)
fail=0
late=${LATE_LOAD:-0}
# Diagnostics eagerly load Swift and would mask the absent-symbol paths.
if [ "$late" != 0 ]; then unset HAO_BRIDGE_CHECK; fi
expected=12
warmup=
if [ "$late" = 2 ]; then expected=13; warmup=warmup; fi
for opt in O Onone; do
    for a in arm64 arm64e; do
        if [ "$late" != 0 ]; then
            xcrun clang -arch "$a" "$here/dyncast-late.c" -o "$d/dyncast-$opt.$a" || exit 2
            codesign -s - -f "$d/dyncast-$opt.$a" 2>/dev/null
            set -- -D LATE_LOAD -emit-library -o "$d/casts-$opt.$a.dylib"
        else
            set -- -o "$d/dyncast-$opt.$a"
        fi
        xcrun swiftc -$opt -parse-as-library -target $a-apple-macos14 "$@" "$here/dyncast.swift" \
            2>"$d/build.err" || { cat "$d/build.err"; exit 2; }
        if [ "$late" != 0 ]; then codesign -s - -f "$d/casts-$opt.$a.dylib" 2>/dev/null; fi
        codesign -s - -f "$d/dyncast-$opt.$a" 2>/dev/null
    done
    p="$d/dyncast-$opt"
    rm -rf "$d/aot-$opt"; mkdir -m 700 "$d/aot-$opt"
    set -- "$p.arm64e"
    if [ "$late" != 0 ]; then set -- "$@" "$d/casts-$opt.arm64e.dylib"; fi
    timeout -s KILL "$T" "$HAO" --aot --cache "$d/aot-$opt" "$@" >"$p.aot-build" 2>&1 || { cat "$p.aot-build"; exit 2; }
    timeout -s KILL "$T" "$p.arm64" "$d/casts-$opt.arm64.dylib" $warmup >"$p.native" 2>/dev/null; nrc=$?
    lines=$(wc -l <"$p.native" | tr -d ' ')
    echo "-$opt native    rc=$nrc lines=$lines"
    [ $nrc = 0 ] && [ "$lines" = "$expected" ] || fail=1
    for mode in jit interp aot; do
        case $mode in
        jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
        interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
        aot) set -- env HAO_CACHE="$d/aot-$opt" "$HAO" ;;
        esac
        timeout -s KILL "$T" "$@" "$p.arm64e" "$d/casts-$opt.arm64e.dylib" $warmup >"$p.$mode" 2>"$p.$mode.err"; rc=$?
        if [ $rc = $nrc ] && cmp -s "$p.native" "$p.$mode"; then r=SAME; else r=DIFF; fail=1; fi
        printf -- '-%-5s %-9s rc=%s %s\n' "$opt" $mode "$rc" "$r"
        [ $r = SAME ] || { diff "$p.native" "$p.$mode" | head -6; grep -v 'unresolved import' "$p.$mode.err" | tail -3 | cut -c1-300; } | sed 's/^/    /'
    done
done
[ $fail = 0 ] && echo "dyncast: PASS" || echo "dyncast: FAIL"
exit $fail
