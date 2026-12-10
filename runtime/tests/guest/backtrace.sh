#!/bin/sh
# Guest backtrace, backtrace_from_fp and backtrace_async report the guest's frames and the native frames that entered
# them (not hao's), and guest dladdr names guest symbols. backtrace.c built ARM-only: arm64 runs natively as the
# reference, arm64e under hao in JIT, --interp and AOT modes; output must match.
#   OUT=dir HAO=build/hao [T=60] tests/guest/backtrace.sh     exit 1 on any difference
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-backtrace)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
src="$here/backtrace.c"
for a in arm64 arm64e; do
    d="$OUT/$a"; mkdir -p "$d"
    clang -arch $a -O1 -o "$d/backtrace" "$src" && codesign -s - -f "$d/backtrace" 2>/dev/null || exit 2
done
(cd /tmp && timeout -s KILL "$T" "$OUT/arm64/backtrace" >"$OUT/native.out" 2>&1); nrc=$?
[ $nrc = 0 ] || { echo "native reference failed (rc $nrc)"; cat "$OUT/native.out"; exit 2; }
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/arm64e/backtrace" >"$OUT/aot.gen" 2>&1 || { echo "aot generation failed"; exit 1; }
fail=0
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    (cd /tmp && timeout -s KILL "$T" "$@" "$OUT/arm64e/backtrace" >"$OUT/$mode.out" 2>"$OUT/$mode.err"); rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then
        echo "SAME backtrace $mode"
    else
        echo "DIFF backtrace $mode (rc $rc)"; fail=1
        diff "$OUT/native.out" "$OUT/$mode.out" | head -10
    fi
done
exit $fail
