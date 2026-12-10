#!/bin/sh
# Guest values lent to native generic functions (src/bridge/swift/swiftcc.c gencall; tests/guest/gencall.swift): String??,
# C?? and Int?? arguments of a native library's generic functions of each call shape (tests/guest/gencall_lib.swift,
# universal and loaded natively) and of the standard library's String(describing:), Hasher.combine and swap.
# The program is built -Onone (every call reaches the unspecialized native entry) and -O, arm64 natively and
# arm64e under hao (JIT, --interp, AOT); every line must equal native arm64. BASE (a build without this
# conversion, optional) must differ.
#   OUT=dir HAO=/abs/build/hao [BASE=/abs/old/hao] [T=120] tests/guest/gencall.sh
set -u
export HAO_NATIVE_APP_LIBS=1   # the library's x86_64 slice runs natively
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-gencall)}
HAO=${HAO:-$repo/build/hao}
BASE=${BASE:-}
SOURCE=${SOURCE:-$here/gencall.swift}
EXPECT_LINES=${EXPECT_LINES:-50}
T=${T:-120}
OUT=$(printf '%s' "$OUT" | tr -s /)
rm -rf "$OUT"
mkdir -p "$OUT"
d=$(cd "$OUT" && pwd)
fail=0
for t in x86_64 arm64 arm64e; do
    swiftc -target $t-apple-macos14 -O -parse-as-library -emit-library -module-name GCLib -enable-library-evolution \
        -emit-module -emit-module-path "$d/mod-$t/GCLib.swiftmodule" \
        -Xlinker -install_name -Xlinker "$d/libGCLib.dylib" -o "$d/lib-$t.dylib" "$here/gencall_lib.swift" \
        2>"$d/build.err" || { cat "$d/build.err"; exit 2; }
done
lipo -create "$d/lib-x86_64.dylib" "$d/lib-arm64.dylib" "$d/lib-arm64e.dylib" -output "$d/libGCLib.dylib"
codesign -s - -f "$d/libGCLib.dylib" 2>/dev/null
for opt in Onone O; do
    for t in arm64 arm64e; do
        swiftc -target $t-apple-macos14 -$opt -parse-as-library -I "$d/mod-$t" -L"$d" -lGCLib -o "$d/gencall-$opt.$t" \
            "$SOURCE" 2>"$d/build.err" || { cat "$d/build.err"; exit 2; }
        codesign -s - -f "$d/gencall-$opt.$t" 2>/dev/null
    done
    p="$d/gencall-$opt"
    mkdir -p "$d/aot-$opt" && chmod 700 "$d/aot-$opt"
    timeout -s KILL "$T" "$HAO" --aot --cache "$d/aot-$opt" "$p.arm64e" >/dev/null 2>&1 || echo "aot generation failed ($opt)"
    timeout -s KILL "$T" "$p.arm64" >"$p.native" 2>/dev/null; nrc=$?
    lines=$(wc -l <"$p.native" | tr -d ' ')
    echo "-$opt native    rc=$nrc lines=$lines"
    [ $nrc = 0 ] && [ "$lines" = "$EXPECT_LINES" ] || fail=1
    for mode in jit interp aot; do
        case $mode in
        jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
        interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
        aot) set -- env HAO_CACHE="$d/aot-$opt" "$HAO" ;;
        esac
        timeout -s KILL "$T" "$@" "$p.arm64e" >"$p.$mode" 2>"$p.$mode.err"; rc=$?
        if [ $rc = $nrc ] && cmp -s "$p.native" "$p.$mode"; then r=SAME; else r=DIFF; fail=1; fi
        printf -- '-%-5s %-9s rc=%s %s\n' "$opt" $mode "$rc" "$r"
        [ $r = SAME ] || { diff "$p.native" "$p.$mode" | head -8; grep -v 'unresolved import' "$p.$mode.err" | tail -3 | cut -c1-300; } | sed 's/^/    /'
    done
    if [ -n "$BASE" ] && [ $opt = Onone ]; then
        timeout -s KILL "$T" env HAO_NO_AOT=1 "$BASE" "$p.arm64e" >"$p.base" 2>"$p.base.err"; rc=$?
        if [ $rc = $nrc ] && cmp -s "$p.native" "$p.base"; then r=SAME; fail=1; else r=DIFF; fi
        printf -- '-%-5s %-9s rc=%s %s (without the conversion)\n' "$opt" base "$rc" "$r"
    fi
done
[ $fail = 0 ] && echo "gencall: PASS" || echo "gencall: FAIL"
exit $fail
