#!/bin/sh
# Guest heap blocks among native call arguments and the values that are not
# blocks (src/bridge/abi/blocks.c read_words, the fault-tolerant hao_probe_read8, and
# the mask tracking that keeps it from faulting where SIGSEGV/SIGBUS are
# blocked: src/loader/signals.c, src/loader/process_identity.c). tests/guest/heapprobe.c's
# sections run natively (arm64) and under hao with the JIT, --interp, AOT and
# HAO_SIGRETURN_USER=1 (the user-space resume, P27), HAO_NO_PROBE=1 and "wrapped" (the user-space resume
# requested while heapprobe_wrap.dylib, inserted as a sanitizer runtime would be, wraps hao's fault handler
# in one whose sa_mask holds every signal: resumes must then return through the kernel), with
# MallocNanoZone=0 MallocDebugReport=stderr so libmalloc
# prints its "NO ZONE for ptr" errors to stderr. Each run must print what
# native arm64 prints, write no NO ZONE line, take no NX fault (the moved
# blocks reach libdispatch as thunks) and finish (no fault re-executed
# forever with SIGSEGV blocked). The JIT and user runs must have taken probe faults
# (the unreadable values were read through hao_probe_read8). HAO_BASE: a
# hao from before the fix, which must reproduce the NO ZONE lines.
#   OUT=dir HAO=/abs/build/hao [MODES="jit interp aot user noprobe wrapped"] [HAO_BASE=/abs/old/hao] tests/guest/heapprobe.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
HAO=${HAO:-$repo/build/hao}
OUT=${OUT:-$(mktemp -d -t hao-heapprobe)}
MODES=${MODES:-jit interp aot user noprobe wrapped}
mkdir -p "$OUT/aot"
OUT=$(cd "$OUT" && pwd)
for a in arm64 arm64e; do
    clang -arch "$a" -O1 -fblocks "$here/heapprobe.c" -o "$OUT/heapprobe.$a"
    codesign -s - -f "$OUT/heapprobe.$a" 2>/dev/null
done
clang -arch x86_64 -O1 -dynamiclib "$here/heapprobe_wrap.c" -o "$OUT/heapprobe_wrap.dylib"
codesign -s - -f "$OUT/heapprobe_wrap.dylib" 2>/dev/null
export MallocNanoZone=0 MallocDebugReport=stderr
timeout -s KILL 30 "$OUT/heapprobe.arm64" >"$OUT/native.out" 2>"$OUT/native.err"
if grep -q 'NO ZONE' "$OUT/native.err"; then echo "heapprobe: native run printed NO ZONE"; exit 1; fi
timeout -s KILL 120 "$HAO" --aot --cache "$OUT/aot" "$OUT/heapprobe.arm64e" >"$OUT/aot-build.log" 2>&1
fail=0
run() {   # mode hao
    m=$1 h=$2
    case $m in
    jit | base) set -- env HAO_NO_AOT=1 ;;
    interp) set -- env HAO_NO_AOT=1 ;;
    aot) set -- env HAO_CACHE="$OUT/aot" ;;
    user) set -- env HAO_NO_AOT=1 HAO_SIGRETURN_USER=1 ;;   # probe faults resumed in user space (P27)
    noprobe) set -- env HAO_NO_AOT=1 HAO_NO_PROBE=1 ;;
    wrapped) set -- env HAO_NO_AOT=1 HAO_SIGRETURN_USER=1 DYLD_INSERT_LIBRARIES="$OUT/heapprobe_wrap.dylib" ;;
    esac
    set -- "$@" HAO_NO_IFUNITS=1 HAO_NX_STATS=1 "$h"
    [ "$m" != interp ] || set -- "$@" --interp
    rc=0
    timeout -s KILL 60 "$@" "$OUT/heapprobe.arm64e" >"$OUT/$m.out" 2>"$OUT/$m.err" || rc=$?
    nz=$(grep -c 'NO ZONE' "$OUT/$m.err" || true)
}
for m in $MODES; do
    run "$m" "$HAO"
    why=
    [ "$rc" = 0 ] || why="$why exit $rc"
    cmp -s "$OUT/native.out" "$OUT/$m.out" || why="$why output differs"
    [ "$nz" = 0 ] || why="$why $nz NO ZONE lines"
    grep -q '^hao: nx faults: 0 native->guest, 0 native->trap' "$OUT/$m.err" || why="$why NX faults"
    if [ "$m" = jit ] || [ "$m" = user ] || [ "$m" = wrapped ]; then
        pf=$(sed -n 's/^hao: signal returns: .*probe \([0-9]*\)\/\([0-9]*\).*/\1 \2/p' "$OUT/$m.err" | tail -1)
        set -- $pf
        [ $# = 2 ] && [ $(($1 + $2)) -gt 0 ] || why="$why no probe fault taken"
    fi
    if [ -n "$why" ]; then
        echo "heapprobe $m: FAIL:$why"
        diff -u "$OUT/native.out" "$OUT/$m.out" || true
        fail=1
    else
        echo "heapprobe $m: SAME, 0 NO ZONE, 0 NX faults"
    fi
done
if [ -n "${HAO_BASE:-}" ]; then
    run base "$HAO_BASE"
    if [ "$nz" -gt 0 ]; then echo "heapprobe base: $nz NO ZONE lines reproduced"
    else echo "heapprobe base: FAIL: no NO ZONE line"; fail=1; fi
fi
[ $fail = 0 ] && echo 'heapprobe: PASS'
exit $fail
