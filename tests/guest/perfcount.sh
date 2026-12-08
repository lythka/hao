#!/bin/sh
# The counters of a PERF=1 build (HAO_PERF=1, hao/perf.h) against a guest with known crossings; make check
# runs it as perfcount-test.
# Guest:
# (perfcount.m: per round 2000 strlen, 2000 [NSString length], a qsort with a
# guest comparator, 4000 CRC32, 50 native -> guest calls through a masked
# pointer, so by NX fault; native helper perfcounthelper.c). Built for arm64e (guest) and arm64
# (reference). Checks:
#   off     without HAO_PERF: output equals native, no hao-perf line
#   jit     HAO_PERF=1, no AOT, 2 rounds: output equals native; the exit report
#           counts >= 4000 native calls, >= 4000 msgsend-native, >= 64
#           callback-thunk, >= 1 callback-nxfault with nx-handler time,
#           >= 8000 crc32 helper calls (class and top encoding),
#           translations and dispatcher entries, and prints the time line
#   notify  3 rounds with a pause: after round 0 is printed,
#           `notifyutil -p org.hao.perf.snapshot` gives snapshot 1 (notify), and
#           the exit gives snapshot 2 (exit) with the rest
#   interp  --interp: interpreter time, no helper calls
#   aot     from a fresh AOT cache: dispatch-aot > 0
#   json    the exit report's one hao-perf-json line parses and repeats the table's counts
#   OUT=dir HAO=/abs/build-perf/hao [T=60] tests/guest/perfcount.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-perfcount)}
HAO=${HAO:-$repo/build-perf/hao}
T=${T:-60}
export HAO_NATIVE_APP_LIBS=1   # the helper's x86_64 slice runs natively, so its calls into the guest arrive by NX fault
mkdir -p "$OUT"
set -e
clang -arch x86_64 -arch arm64 -arch arm64e -dynamiclib -O1 -install_name "$OUT/libperfcounthelper.dylib" \
    -o "$OUT/libperfcounthelper.dylib" "$here/perfcounthelper.c"
codesign -s - -f "$OUT/libperfcounthelper.dylib" 2>/dev/null
for a in arm64e arm64; do
    clang -arch $a -O1 -Wall -fobjc-arc -o "$OUT/perfcount.$a" "$here/perfcount.m" -framework Foundation \
        -L"$OUT" -lperfcounthelper
    codesign -s - -f "$OUT/perfcount.$a" 2>/dev/null
done
set +e
fail=0
bad() { echo "perfcount $1: FAIL ($2)"; fail=1; }
# the event's count in a report file: the first row of that name
count() { awk -v e="$2" '$1 == "hao-perf:" && $2 == e { print $3; exit }' "$1"; }
atleast() {  # file label event min
    n=$(count "$1" "$3")
    [ -n "$n" ] && [ "$n" -ge "$4" ] || bad "$2" "$3=${n:-none}, want >= $4"
}

timeout -s KILL "$T" "$OUT/perfcount.arm64" 2 >"$OUT/native.out" 2>"$OUT/native.err" || bad native "rc=$?"

HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$OUT/perfcount.arm64e" 2 >"$OUT/off.out" 2>"$OUT/off.err"
rc=$?
[ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/off.out" || bad off "rc=$rc or output differs"
! grep -q 'hao-perf:' "$OUT/off.err" || bad off "hao-perf lines without the switch"

HAO_NO_AOT=1 HAO_PERF=1 timeout -s KILL "$T" "$HAO" "$OUT/perfcount.arm64e" 2 >"$OUT/jit.out" 2>"$OUT/jit.err"
rc=$?
[ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/jit.out" || bad jit "rc=$rc or output differs"
grep -q 'snapshot 1 (exit)' "$OUT/jit.err" || bad jit "no exit report"
grep -q 'hao-perf: time ms, all threads: hao [0-9.]* translated [0-9.]* helper' "$OUT/jit.err" || bad jit "no time line"
nc=$(awk '$1 == "hao-perf:" && $2 ~ /^native-(unknown|exact|typed|noplan)$/ { s += $3 } END { print s + 0 }' "$OUT/jit.err")
[ "$nc" -ge 4000 ] || bad jit "native calls=$nc, want >= 4000"
atleast "$OUT/jit.err" jit msgsend-native 4000
atleast "$OUT/jit.err" jit callback-thunk 64
atleast "$OUT/jit.err" jit callback-nxfault 1
atleast "$OUT/jit.err" jit nx-handler 1
atleast "$OUT/jit.err" jit dispatch-translate 1
atleast "$OUT/jit.err" jit dispatch-entry 1
crc=$(awk '$1 == "hao-perf:" && $NF == "crc32" && NF == 5 { print $2; exit }' "$OUT/jit.err")
[ -n "$crc" ] && [ "$crc" -ge 8000 ] || bad jit "crc32 helper class=${crc:-none}, want >= 8000"
grep -Eq '^hao-perf: +[0-9]+ +[0-9.]+ +[0-9]+  1ac[0-9a-f]{5}  crc32$' "$OUT/jit.err" || bad jit "no crc32 row among the top encodings"
grep -q 'top native targets by time' "$OUT/jit.err" || bad jit "no native target table"
# information: a whole NX-fault callback (kernel and signal delivery included) from its native caller's time
awk '$1 == "hao-perf:" && $NF ~ /perf_call_masked/ { ms = $3; n = $2 }
     $1 == "hao-perf:" && $2 == "callback-nxfault" { nx = $3 }
     $1 == "hao-perf:" && $2 == "nx-handler" { hh = $6 }
     END { if (nx) printf "perfcount: an NX-fault callback costs %.1f us from its native caller, %.2f us of it in hao\n", ms * 1000 / nx, hh / 1000 }' "$OUT/jit.err"
grep -q 'top callback targets by time' "$OUT/jit.err" || bad jit "no callback target table"

# the line tools read: the same numbers as the tables
python3 -I -c '
import json, re, sys
text = open(sys.argv[1], errors="replace").read()
rows = re.findall(r"^(?:.*?)hao-perf-json: (\{.*\})$", text, re.M)
assert len(rows) == 1, len(rows)
r = json.loads(rows[0])
table = {k: int(n) for k, n in re.findall(r"^hao-perf: ([a-z]+-?[a-z]*) +(\d+) +\d+", text, re.M)}
assert r["why"] == "exit" and r["wall_s"] > 0 and r["cpu_s"] > 0
assert r["ms"]["translated"] > 0
for k, (n, ms) in r["events"].items(): assert table.get(k, n) == n, (k, n, table[k])
assert r["events"]["msgsend-native"][0] >= 4000
' "$OUT/jit.err" || bad json "hao-perf-json line"

# a snapshot on notify between rounds, then the rest at exit
HAO_NO_AOT=1 HAO_PERF=1 "$HAO" "$OUT/perfcount.arm64e" 3 pause >"$OUT/notify.out" 2>"$OUT/notify.err" &
pid=$!
k=0
while ! grep -q 'round 0' "$OUT/notify.out" 2>/dev/null && [ $k -lt $((T * 10)) ]; do sleep 0.1; k=$((k + 1)); done
notifyutil -p org.hao.perf.snapshot
k=0
while kill -0 $pid 2>/dev/null && [ $k -lt $((T * 10)) ]; do sleep 0.1; k=$((k + 1)); done
kill -9 $pid 2>/dev/null
wait $pid
rc=$?
[ $rc = 0 ] || bad notify "rc=$rc"
grep -q 'snapshot 1 (notify)' "$OUT/notify.err" || bad notify "no snapshot on notify"
grep -q 'snapshot 2 (exit)' "$OUT/notify.err" || bad notify "no exit snapshot after it"

HAO_NO_AOT=1 HAO_PERF=1 timeout -s KILL "$T" "$HAO" --interp "$OUT/perfcount.arm64e" 2 >"$OUT/interp.out" 2>"$OUT/interp.err"
rc=$?
[ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/interp.out" || bad interp "rc=$rc or output differs"
grep -Eq 'interp [1-9][0-9]*\.|interp 0\.[0-9]*[1-9]' "$OUT/interp.err" || bad interp "no interpreter time"
[ -z "$(count "$OUT/interp.err" helper)" ] || bad interp "helper calls under --interp"

export HAO_CACHE="$OUT/aot"
rm -rf "$HAO_CACHE"; mkdir -p "$HAO_CACHE"; chmod 700 "$HAO_CACHE"
timeout -s KILL "$T" "$HAO" --aot --cache "$HAO_CACHE" "$OUT/perfcount.arm64e" >"$OUT/aotgen.out" 2>&1
HAO_PERF=1 timeout -s KILL "$T" "$HAO" "$OUT/perfcount.arm64e" 2 >"$OUT/aot.out" 2>"$OUT/aot.err"
rc=$?
[ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/aot.out" || bad aot "rc=$rc or output differs"
atleast "$OUT/aot.err" aot dispatch-aot 1

[ $fail = 0 ] && echo "perfcount: PASS" || echo "perfcount: FAIL"
exit $fail
