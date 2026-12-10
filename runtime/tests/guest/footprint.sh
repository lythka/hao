#!/bin/sh
# hao's per-process memory overhead (against jetsam per-process limits):
# tests/guest/footprint.m's footprint under
# hao (JIT, --interp, AOT) minus the same program's natively on arm64, as
# the kernel's phys_footprint ledger counts it (what jetsam compares with a
# process's limit). Charged pages in exclusive Rosetta-tagged regions and
# page tables are left out of the judged number; shared/aliased/unknown
# charges stay in. Page tables are printed (pt_delta), not judged: the Intel
# target's ledger charges none to a process (page_table_bytes 0 on the
# MacBookPro9,2, 27.2), while on this host Rosetta's arm64 tables are
# charged and made up about 1 MB of hao's overhead.
# footprint_measure.c uses ledger/proc_pidinfo without acquiring a task port;
# it fails closed if the per-inspector charged-page reporting API is absent.
# This is stricter than footprint(1)'s category sum on translated processes.
#   c        printf only (the minimal guest)
#   objc     Foundation, a dispatch queue, a run-loop turn
#   spread   N guest functions, one per page (as functions of many images
#            are), each handed to native code: a thunk, a translation and a
#            bridge plan each. A hashed table spreads such entries over a
#            page each, so a fixed table sized for the worst case is dirtied
#            whole (libhao's __DATA held 13 MB of them before).
#   bigaot   the minimal guest with BIG_FNS functions of code it never
#            runs, under AOT: the cache is mapped and each block copied in
#            when it first runs (jit.c aot_lazy), so the code it never runs
#            costs its index only; printed, not judged ("info"), and
#   limited  the same under HAO_AOT_LIMIT_KB=LIMIT_KB, standing in for a
#            jetsam limit (modelmanagerd: 15 MB, a 19 MB cache): hao must
#            load the cache (lazily: it fits) and stay in BUDGET_SPREAD
#            (its 6000 function pointers get thunks at load).
# Each judged case fails when its overhead exceeds its budget (KB):
#   BUDGET_C (1536), BUDGET_OBJC (1536), BUDGET_SPREAD (2048)
# Without page tables this host measured (11-28) c 700-770, objc 810-950,
# spread 920-1130, limited 1550; the MacBookPro9,2 objc under the JIT 2040
# (it also reads identity lists and the union-mounted /usr/lib/hao there).
# Every measured process, native and hao alike, runs with MallocMaxMagazines=
# MAGAZINES (4). libmalloc keeps one tiny/small magazine per CPU a thread has
# allocated on, so on this 16-CPU host under load hao's threads touched more
# of them and one run grew by 300-400 KB of Malloc Tiny/Small and page tables
# (the code and data categories do not move). The cap removes that host
# dependence. Malloc Nano stays per CPU and still varies by up to about 150 KB,
# so a case over budget is measured again, up to TRIES (3) runs, and the
# smallest is judged: load adds memory, never removes it, and growth in hao
# itself raises every run.
# The judged runs use tests/guest/footprint_front.c, hao's launcher with every
# guest file mapped: that is how hao takes a file only root can change (a
# system daemon's), and the budgets are about those. The test's guests are
# the user's own files, which hao otherwise reads into anonymous memory
# (include/hao/macho.h hao_slice): each case ends with a "copied" line, the
# same guest under the real launcher with the JIT, printed and not judged.
# Its overhead is larger by about the size of the guest's file.
# Why: a 15 MB InactiveHard jetsam limit (modelmanagerd, findmylocateagent
# on 27.0) minus such a daemon's native footprint (findmylocateagent: 13.7 MB
# natively on this 27.2 host, KernelEventAgent 2.8 MB) leaves 1 to 12 MB;
# hao's code-independent share must stay a small part of that. Measured on
# the old footprint(1) category metric on the 27.2 development Mac under
# Rosetta (historical, not the ledger metric below): objc about 1.8 MB under the JIT,
# about 1.1 MB of it page tables; spread 1.4 MB (6.5 MB before the growable tables).
# Prints one line per case and PASS/FAIL; exit 0 if all pass, 1 otherwise.
#   OUT=dir HAO=/abs/build/hao [FP_TIMEOUT=60] [N=1024] [BIG_FNS=6000] [LIMIT_KB=16384] [TRIES=3] [MAGAZINES=4] [MODES="jit interp aot"] tests/guest/footprint.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-footprint)}
HAO=${HAO:-$here/../../build/hao}
N=${N:-1024}
BIG_FNS=${BIG_FNS:-6000}
LIMIT_KB=${LIMIT_KB:-16384}
MODES=${MODES:-jit interp aot}
BUDGET_C=${BUDGET_C:-1536}
BUDGET_OBJC=${BUDGET_OBJC:-1536}
BUDGET_SPREAD=${BUDGET_SPREAD:-2048}
TRIES=${TRIES:-3}
MAGAZINES=${MAGAZINES:-4}
T=${T:-90}
mkdir -p "$OUT"
case $HAO in /*) ;; *) echo "HAO must be an absolute path"; exit 2 ;; esac
B=${B:-$(dirname "$HAO")}
MEASURE=$OUT/footprint-measure
# The inspector runs natively; the same allocation controls also run under
# Rosetta to verify explicit 4 KB reporting units against a touched allocation.
clang -O2 -o "$MEASURE" "$here/footprint_measure.c" &&
    codesign -s - -f "$MEASURE" 2>/dev/null &&
    clang -arch x86_64 -O2 -o "$MEASURE.x86_64" "$here/footprint_measure.c" &&
    codesign -s - -f "$MEASURE.x86_64" 2>/dev/null || exit 2
for inspector in "$MEASURE" "$MEASURE.x86_64"; do
    timeout -s KILL "$T" "$inspector" --self-test || exit 1
done
MAPPED=$OUT/hao-mapped
clang -arch x86_64 -O2 -o "$MAPPED" "$here/footprint_front.c" -L"$B" -lhao -lhao_identity -Wl,-rpath,"$B" &&
    codesign -s - -f --entitlements "$here/../../tools/hao.entitlements" "$MAPPED" 2>/dev/null ||
    { echo "build of the mapped front end failed"; exit 2; }

# spread: N functions, one per 4 KB page; big: BIG_FNS functions of 48 statements
python3 - "$OUT" "$N" "$BIG_FNS" <<'EOF' || exit 2
import sys
out, n, big = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
def table(f, n):
    f.write("static int (*const fp_fns[FP_NFNS])(const void *, const void *) = {\n")
    f.write(",\n".join("fp_cmp%d" % k for k in range(n)))
    f.write("};\n")
with open(out + "/spread_fns.h", "w") as f:
    f.write("#define FP_NFNS %d\n" % n)
    for k in range(n):
        f.write("__attribute__((aligned(4096), noinline)) static int fp_cmp%d(const void *a, const void *b)"
                " { return *(const int *)a - *(const int *)b + %d * 0; }\n" % (k, k))
    table(f, n)
with open(out + "/big_fns.h", "w") as f:
    f.write("#define FP_NFNS %d\n" % big)
    for k in range(big):
        body = " ".join("x = (x * %d) ^ (x >> %d) ^ v[%d];" % (2 * j + 3 + k % 7, j % 13 + 1, j % 4) for j in range(48))
        f.write("__attribute__((noinline)) static int fp_cmp%d(const void *a, const void *b)"
                " { const int *v = a; int x = *(const int *)b; %s return x; }\n" % (k, body))
    table(f, big)
EOF
for a in arm64e arm64; do
    for g in fp:-UFP_FNS fpspread:-DFP_FNS=\"$OUT/spread_fns.h\" fpbig:-DFP_FNS=\"$OUT/big_fns.h\"; do
        clang -arch $a -O1 -fobjc-arc -framework Foundation "${g#*:}" -o "$OUT/${g%%:*}.$a" "$here/footprint.m" ||
            { echo "build of ${g%%:*}.$a failed"; exit 2; }
        codesign -s - -f "$OUT/${g%%:*}.$a" 2>/dev/null
    done
done
case " $MODES " in *" aot "*)
    rm -rf "$OUT/aotc"; mkdir -p "$OUT/aotc"; chmod 700 "$OUT/aotc"
    for g in fp fpspread fpbig; do
        timeout -s KILL 300 "$HAO" --aot --cache $OUT/aotc "$OUT/$g.arm64e" >"$OUT/aot-$g.log" 2>&1 ||
            { echo "hao --aot $g failed: $(tail -3 "$OUT/aot-$g.log")"; exit 2; }
    done ;;
esac

# measure NAME CMD...: the process's footprint in KB without Rosetta's categories
# and page tables, read once it has done its work ("footprint_kb=" printed):
# "KB PAGETABLE_KB TOTAL_KB"
measure() {
    name=$1; shift
    rm -f "$OUT/$name.json"
    FP_HOLD=1 MallocMaxMagazines=$MAGAZINES timeout -s KILL "$T" "$@" >"$OUT/$name.out" 2>"$OUT/$name.err" &
    tpid=$!
    i=0
    while ! grep -q '^footprint_kb=' "$OUT/$name.out" 2>/dev/null; do
        i=$((i + 1)); [ $i -gt $((T * 10)) ] && break
        kill -0 $tpid 2>/dev/null || break
        sleep 0.1
    done
    pid=$(pgrep -P $tpid | head -1); [ -n "$pid" ] || pid=$tpid
    # A missing or failed kernel report remains a failing measurement.
    if ! { grep -q '^footprint_kb=' "$OUT/$name.out" &&
        timeout -s KILL "${FP_TIMEOUT:-60}" "$MEASURE" -j "$OUT/$name.json" "$pid" \
            >"$OUT/$name.measure.out" 2>"$OUT/$name.measure.err"; }; then
        rm -f "$OUT/$name.json"
    fi
    kill -9 "$pid" $tpid 2>/dev/null
    wait $tpid 2>/dev/null
    python3 - "$OUT/$name.json" <<'EOF'
import json, sys
try:
    p = json.load(open(sys.argv[1]))
    assert p["reporter"] == "kernel-ledger-exclusive-rosetta-v1"
    own, pt, total = (p[k] for k in ("charged_bytes", "page_table_bytes", "total_bytes"))
    assert 0 <= pt <= own <= total
except Exception:
    print("- - -"); sys.exit(0)
print((own - pt) // 1024, pt // 1024, total // 1024)
EOF
}

# measure_mode: one measurement of case $cs in mode $m, into h and hpt
measure_mode() {
    case $cs:$m in
    limited:aot) set -- $(measure "$cs-$m" env HAO_CACHE="$OUT/aotc" HAO_AOT_LIMIT_KB="$LIMIT_KB" HAO_VERBOSE=1 "$MAPPED" "$OUT/$g.arm64e" $args) ;;
    *:jit) set -- $(measure "$cs-$m" env HAO_NO_AOT=1 "$MAPPED" "$OUT/$g.arm64e" $args) ;;
    *:interp) set -- $(measure "$cs-$m" env HAO_NO_AOT=1 "$MAPPED" --interp "$OUT/$g.arm64e" $args) ;;
    bigaot:aot) set -- $(measure "$cs-$m" env HAO_CACHE="$OUT/aotc" HAO_VERBOSE=1 "$MAPPED" "$OUT/$g.arm64e" $args) ;;
    *:aot) set -- $(measure "$cs-$m" env HAO_CACHE="$OUT/aotc" "$MAPPED" "$OUT/$g.arm64e" $args) ;;
    esac
    h=$1; hpt=$2
}

fails=0
failed=
printf '%-8s %-7s %9s %9s %9s %9s %7s  %s\n' case route native_kb hao_kb overhead pt_delta budget result
for cs in c objc spread bigaot limited; do
    modes=$MODES
    case $cs in
    c) g=fp; args=c; budget=$BUDGET_C ;;
    objc) g=fp; args=objc; budget=$BUDGET_OBJC ;;
    spread) g=fpspread; args="thunks $N"; budget=$BUDGET_SPREAD ;;
    bigaot) g=fpbig; args=c; budget=info; modes=aot ;;
    limited) g=fpbig; args=c; budget=$BUDGET_SPREAD; modes=aot ;;
    esac
    case " $MODES " in *" aot "*) ;; *) [ "$modes" = aot ] && continue ;; esac
    set -- $(measure "$cs-native" "$OUT/$g.arm64" $args)
    nat=$1; natpt=$2
    for m in $modes; do
        measure_mode
        # Over budget: measure again (at most TRIES in all) and judge the smallest.
        # Load adds memory and never removes it, so the smallest sample is closest
        # to hao's own share; growth in hao raises every sample and still fails.
        tries=1
        while [ "$h" != - ] && [ "$nat" != - ] && [ "$budget" != info ] &&
              [ $((h - nat)) -gt "$budget" ] && [ $tries -lt "$TRIES" ]; do
            h0=$h; hpt0=$hpt
            measure_mode; tries=$((tries + 1))
            if [ "$h" = - ] || [ "$h" -gt "$h0" ]; then h=$h0; hpt=$hpt0; fi
        done
        want=$(sed -n 1p "$OUT/$cs-native.out")
        got=$(sed -n 1p "$OUT/$cs-$m.out")
        skipped=$(grep -c "not loaded under the process's memory limit" "$OUT/$cs-$m.err")
        loaded=$(grep -c "AOT cache .* loaded" "$OUT/$cs-$m.err")
        if [ "$nat" = - ] || [ "$h" = - ]; then r="FAIL (no measurement)"; ov=-; ptd=-
        else
            ov=$((h - nat)); ptd=$((hpt - natpt))
            if [ "$want" != "$got" ]; then r="FAIL (output '$got', native '$want')"
            elif [ $cs = limited ] && { [ "$skipped" != 0 ] || [ "$loaded" = 0 ]; }; then r="FAIL (the cache was not loaded under the limit)"
            elif [ $cs = bigaot ] && [ "$loaded" = 0 ]; then r="FAIL (the cache was not loaded)"
            elif [ "$budget" = info ]; then r="info (cache $(ls -lS "$OUT/aotc" | awk 'NR == 2 { print int($5 / 1024) }') KB)"
            elif [ $ov -gt "$budget" ]; then r="FAIL (smallest of $tries)"
            elif [ $tries -gt 1 ]; then r="PASS (smallest of $tries)"
            else r=PASS; fi
        fi
        case $r in PASS*|info*) ;; *) fails=$((fails + 1)); failed="$failed $cs/$m" ;; esac
        printf '%-8s %-7s %9s %9s %9s %9s %7s  %s\n' "$cs" "$m" "$nat" "$h" "$ov" "$ptd" "$budget" "$r"
    done
    # the same guest as hao takes a file its owner may write: read into memory (not judged)
    case $cs in bigaot|limited) continue ;; esac
    set -- $(measure "$cs-copied" env HAO_NO_AOT=1 "$HAO" "$OUT/$g.arm64e" $args)
    if [ "$nat" = - ] || [ "$1" = - ]; then ov=-; ptd=-; else ov=$(($1 - nat)); ptd=$(($2 - natpt)); fi
    printf '%-8s %-7s %9s %9s %9s %9s %7s  %s\n' "$cs" copied "$nat" "$1" "$ov" "$ptd" info \
        "info (guest file $(($(stat -f %z "$OUT/$g.arm64e") / 1024)) KB, read into memory)"
done
[ $fails = 0 ] && echo "footprint: all PASS" || echo "footprint: $fails FAIL:$failed"
[ $fails = 0 ]
