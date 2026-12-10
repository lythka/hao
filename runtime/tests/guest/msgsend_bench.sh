#!/bin/sh
# Guest objc_msgSend timing (msgsend_bench.m): results must equal native
# arm64's; ns per message for each shape is informational. Each mode runs
# once with the per-(class, selector, IMP) record (objc.c msg_record) and once
# without it (HAO_NO_OBJC_RECORD=1), and once with HAO_BRIDGE_STATS=1 for the
# message counters.
#   OUT=dir HAO=/abs/build/hao [N=200000] [T=120] [MODES="jit aot"] tests/guest/msgsend_bench.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-msgsend)}
mkdir -p "$OUT"; OUT=$(cd "$OUT" && pwd)
HAO=${HAO:-$repo/build/hao}
N=${N:-200000}
T=${T:-120}
MODES=${MODES:-jit aot}
set -e
for a in arm64 arm64e; do
    clang -arch $a -O1 -fno-objc-arc -framework Foundation -o "$OUT/msgsend.$a" "$here/msgsend_bench.m"
    codesign -s - -f "$OUT/msgsend.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/msgsend.arm64e" >"$OUT/aotgen.out" 2>&1
set +e
fail=0
timeout -s KILL "$T" "$OUT/msgsend.arm64" "$N" >"$OUT/native.out" 2>"$OUT/native.err"
rc=$?; echo "native rc=$rc"; cat "$OUT/native.err"
if [ $rc != 0 ] || [ ! -s "$OUT/native.out" ]; then echo "FAIL native reference rc=$rc"; exit 1; fi
for m in $MODES; do
    case $m in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    *) echo "unknown mode $m" >&2; exit 2 ;;
    esac
    for rec in on off; do
        case $rec in on) r= ;; off) r=HAO_NO_OBJC_RECORD=1 ;; esac
        timeout -s KILL "$T" env $r "$@" "$OUT/msgsend.arm64e" "$N" >"$OUT/$m.$rec.out" 2>"$OUT/$m.$rec.err"
        rc=$?
        if [ $rc = 0 ] && cmp -s "$OUT/$m.$rec.out" "$OUT/native.out"; then v=SAME; else v=DIFF; fail=1; fi
        echo "$m record=$rec rc=$rc $v"
        grep '^msgsend ' "$OUT/$m.$rec.err"
    done
    timeout -s KILL "$T" env HAO_BRIDGE_STATS=1 "$@" "$OUT/msgsend.arm64e" "$N" >"$OUT/$m.stats.out" 2>"$OUT/$m.stats.err"
    rc=$?
    # guest and native sends counted, records made, none refused for capacity
    stats='objc messages guest=[1-9][0-9]* native=[1-9][0-9]* nil=[0-9]+; timed guest=[^;]+; objc records=[1-9][0-9]* full=0;'
    if [ $rc = 0 ] && cmp -s "$OUT/$m.stats.out" "$OUT/native.out" && grep -Eq "$stats" "$OUT/$m.stats.err"; then
        grep -Eo "$stats" "$OUT/$m.stats.err" | tail -1
    else echo "FAIL $m stats run rc=$rc, or no message counters or records, or records full"; fail=1; fi
done
exit $fail
