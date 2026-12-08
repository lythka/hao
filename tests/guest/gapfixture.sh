#!/bin/sh
# Differences between arm64 and x86_64 macOS, one minimal program each
# (tests/guest/gap/NAME.c or .m). The program is built for arm64 (the reference, run
# natively) and arm64e (run under hao with the JIT, with --interp and from an AOT
# cache); every hao run must print exactly what native arm64 prints. The program's
# "// build:" line gives extra compiler flags ($SDK is the SDK path). The entries are
# marked xfail in tests/check.list until the runtime handles the difference; then they
# report XPASS: change the mark to par and keep the name.
#   OUT=dir HAO=build/hao [T=60] tests/guest/gapfixture.sh NAME    exit 1 on any difference
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
name=${1:?usage: gapfixture.sh NAME}
OUT=${OUT:-$(mktemp -d -t hao-gap-$name)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
src=$(ls "$here/gap/$name".c "$here/gap/$name".m 2>/dev/null | head -1)
[ -n "$src" ] || { echo "no source for $name"; exit 2; }
sdk=$(xcrun --show-sdk-path)
flags=$(sed -n 's,^// build: ,,p' "$src" | head -1 | sed "s,\\\$SDK,$sdk,g")
for a in arm64 arm64e; do
    clang -arch $a -O1 -o "$OUT/$name.$a" "$src" $flags 2>"$OUT/build.$a.log" || { cat "$OUT/build.$a.log"; exit 2; }
    codesign -s - -f "$OUT/$name.$a" 2>/dev/null
done
(cd /tmp && timeout -s KILL "$T" "$OUT/$name.arm64" >"$OUT/native.out" 2>"$OUT/native.err"); rc=$?
[ $rc = 0 ] || { echo "native reference failed (rc $rc)"; cat "$OUT/native.out"; exit 2; }
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/$name.arm64e" >"$OUT/aot.gen" 2>&1
fail=0
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    (cd /tmp && timeout -s KILL "$T" "$@" "$OUT/$name.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"); rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then
        echo "SAME $name $mode"
    else
        echo "DIFF $name $mode (rc $rc)"; fail=1
        diff "$OUT/native.out" "$OUT/$mode.out" | head -8
    fi
done
exit $fail
