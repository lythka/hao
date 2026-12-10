#!/bin/sh
# Guest code that a native signal handler calls while SIGSEGV and SIGBUS are
# blocked by the handler's sa_mask (src/loader/signals.c hao_probe_safe: the
# fault-tolerant argument reads are off in a segment entered with them
# blocked, on in the others; a fault there would be re-executed forever).
# tests/guest/maskhandler.c runs natively (arm64) and under hao (JIT,
# --interp) with maskhandler_lib.c inserted; each run must print what native
# arm64 prints and finish.
#   OUT=dir HAO=/abs/build/hao tests/guest/maskhandler.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
HAO=${HAO:-$repo/build/hao}
OUT=${OUT:-$(mktemp -d -t hao-maskhandler)}
mkdir -p "$OUT"
for a in arm64 arm64e; do
    clang -arch "$a" -O1 "$here/maskhandler.c" -o "$OUT/maskhandler.$a"
    codesign -s - -f "$OUT/maskhandler.$a" 2>/dev/null
done
for a in arm64 x86_64; do
    clang -arch "$a" -O1 -dynamiclib "$here/maskhandler_lib.c" -o "$OUT/maskhandler_lib.$a.dylib"
    codesign -s - -f "$OUT/maskhandler_lib.$a.dylib" 2>/dev/null
done
timeout -s KILL 30 env DYLD_INSERT_LIBRARIES="$OUT/maskhandler_lib.arm64.dylib" "$OUT/maskhandler.arm64" >"$OUT/native.out" 2>"$OUT/native.err"
fail=0
for m in jit interp; do
    flag=; [ $m = interp ] && flag=--interp
    rc=0
    timeout -s KILL 60 env HAO_NO_AOT=1 DYLD_INSERT_LIBRARIES="$OUT/maskhandler_lib.x86_64.dylib" "$HAO" $flag \
        "$OUT/maskhandler.arm64e" >"$OUT/$m.out" 2>"$OUT/$m.err" || rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$m.out"; then echo "maskhandler $m: SAME"
    else echo "maskhandler $m: FAIL rc=$rc"; diff -u "$OUT/native.out" "$OUT/$m.out" || true; tail -5 "$OUT/$m.err"; fail=1; fi
done
[ $fail = 0 ] && echo 'maskhandler: PASS'
exit $fail
