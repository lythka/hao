#!/bin/sh
# Host per-call budgets (tests/perf/): the guest benchmarks boundary_bench.m (native C calls, bare IMPs,
# callbacks, blocks, enum and format selectors), cbench.c (native calls in a libSystem-only process),
# dscbench.c (calls from a guest library of the arm64e shared cache into native ones, one and four threads),
# genres_bench.swift (generic functions of a native library, genres_lib.swift) and swift_bench.swift (values through native witnesses, SwiftUI wrappers, key paths, modifiers), built for
# arm64 (reference) and arm64e (run under hao); and svbench.swift, the value walk alone in a host process.
# Each guest's output must equal native arm64's. Each shape's ns per operation is checked against
# tests/perf/budgets.txt: a shape over its budget fails (the regression this gate exists for: a symbol
# search, Mach message or demangle per call costs microseconds, 10-100x a budget). SAMPLE=1 also writes a
# sampled profile of each over-budget shape (tests/perf/sampler.c) to $OUT.
# Each guest runs twice under hao and a shape counts its faster run (timing noise on a shared host).
#   OUT=dir HAO=/abs/build-ts/hao [LIB=/abs/build-ts] [T=300] tests/perf/run.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-perf)}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
HAO=${HAO:-$repo/build-ts/hao}
LIBHAO=${LIB:-$(dirname "$HAO")}/libhao.dylib
T=${T:-300}
fail=0
for a in arm64 arm64e; do
    clang -arch $a -O1 -fno-objc-arc -fblocks -framework AppKit -o "$OUT/boundary.$a" "$here/boundary_bench.m" || exit 2
    clang -arch $a -O1 -o "$OUT/cbench.$a" "$here/cbench.c" || exit 2
    clang -arch $a -dynamiclib -install_name /usr/lib/rdma/libccan.dylib -o "$OUT/libccan-stub.$a.dylib" \
        "$repo/tests/guest/dsc/ccan_stub.c" || exit 2
    clang -arch $a -O1 -o "$OUT/dscbench.$a" "$here/dscbench.c" "$OUT/libccan-stub.$a.dylib" || exit 2
    xcrun swiftc -O -parse-as-library -module-name swiftbench -target $a-apple-macos27.0 -o "$OUT/swiftbench.$a" \
        "$here/swift_bench.swift" 2>"$OUT/swiftc.$a.err" || { cat "$OUT/swiftc.$a.err"; exit 2; }
    for p in boundary cbench dscbench swiftbench; do codesign -s - -f "$OUT/$p.$a" 2>/dev/null; done
done
# genbench: a guest calling generic functions of a native library (its x86_64 slice runs natively)
for t in x86_64 arm64 arm64e; do
    xcrun swiftc -target $t-apple-macos14 -O -parse-as-library -emit-library -module-name GRLib -enable-library-evolution \
        -emit-module -emit-module-path "$OUT/grmod-$t/GRLib.swiftmodule" -Xlinker -install_name -Xlinker "$OUT/libGRLib.dylib" \
        -o "$OUT/grlib-$t.dylib" "$here/genres_lib.swift" 2>"$OUT/swiftc.gr.err" || { cat "$OUT/swiftc.gr.err"; exit 2; }
done
lipo -create "$OUT/grlib-x86_64.dylib" "$OUT/grlib-arm64.dylib" "$OUT/grlib-arm64e.dylib" -output "$OUT/libGRLib.dylib" || exit 2
codesign -s - -f "$OUT/libGRLib.dylib" 2>/dev/null
for a in arm64 arm64e; do
    xcrun swiftc -target $a-apple-macos14 -O -parse-as-library -I "$OUT/grmod-$a" -L"$OUT" -lGRLib -o "$OUT/genbench.$a" \
        "$here/genres_bench.swift" 2>"$OUT/swiftc.gr.err" || { cat "$OUT/swiftc.gr.err"; exit 2; }
    codesign -s - -f "$OUT/genbench.$a" 2>/dev/null
done
xcrun swiftc -O -target x86_64-apple-macos27.0 -o "$OUT/svbench" "$here/svbench.swift" 2>"$OUT/swiftc.host.err" ||
    { cat "$OUT/swiftc.host.err"; exit 2; }
codesign -s - -f "$OUT/svbench" 2>/dev/null
clang -arch x86_64 -O1 -dynamiclib -o "$OUT/sampler.dylib" "$here/sampler.c" && codesign -s - -f "$OUT/sampler.dylib" 2>/dev/null
: >"$OUT/results.txt"
for p in "boundary 100000 all" "cbench 200000" "dscbench 100000" "swiftbench 20000" "genbench 20000"; do
    # shellcheck disable=SC2086
    set -- $p
    name=$1; shift
    libs=X=1; [ "$name" = genbench ] && libs=HAO_NATIVE_APP_LIBS=1   # its library's x86_64 slice runs natively
    timeout -s KILL "$T" "$OUT/$name.arm64" "$@" >"$OUT/$name.native.out" 2>"$OUT/$name.native.err"
    grep -E '^(boundary|cbench|dsc|swift|gen) ' "$OUT/$name.native.err" | awk -v p="$name" '{sub("ns=","",$3); print p, $2, "native", $3}' >>"$OUT/results.txt"
    for run in 1 2; do
        timeout -s KILL "$T" env HAO_NO_AOT=1 $libs "$HAO" "$OUT/$name.arm64e" "$@" >"$OUT/$name.hao$run.out" 2>"$OUT/$name.hao$run.err"; rc=$?
        if [ $rc = 0 ] && cmp -s "$OUT/$name.native.out" "$OUT/$name.hao$run.out"; then echo "$name: output SAME"
        else echo "$name: output DIFF rc=$rc"; fail=1; fi
    done
    cat "$OUT/$name.hao1.err" "$OUT/$name.hao2.err" | grep -E '^(boundary|cbench|dsc|swift|gen) ' |
        awk -v p="$name" '{sub("ns=","",$3); if (!($2 in m) || $3 + 0 < m[$2] + 0) m[$2] = $3} END {for (k in m) print p, k, "hao", m[k]}' >>"$OUT/results.txt"
done
# the same native call in a process where native code installed a handler that blocks SIGSEGV (crash reporters)
clang -arch x86_64 -O1 -dynamiclib -o "$OUT/maskedhandler.dylib" "$here/maskedhandler.c" && codesign -s - -f "$OUT/maskedhandler.dylib" 2>/dev/null
timeout -s KILL "$T" "$OUT/boundary.arm64" 100000 cfunc >"$OUT/masked.native.out" 2>/dev/null
for run in 1 2; do
    timeout -s KILL "$T" env HAO_NO_AOT=1 DYLD_INSERT_LIBRARIES="$OUT/maskedhandler.dylib" "$HAO" "$OUT/boundary.arm64e" 100000 cfunc \
        >"$OUT/masked.hao$run.out" 2>"$OUT/masked.hao$run.err"; rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/masked.native.out" "$OUT/masked.hao$run.out"; then echo "boundary (masked handler): output SAME"
    else echo "boundary (masked handler): output DIFF rc=$rc"; fail=1; fi
done
cat "$OUT/masked.hao1.err" "$OUT/masked.hao2.err" | awk '$1 == "boundary" && $2 == "cfunc" {sub("ns=","",$3); if (m == "" || $3 + 0 < m + 0) m = $3}
    END {if (m != "") print "boundary cfuncmasked hao", m}' >>"$OUT/results.txt"
timeout -s KILL "$T" "$OUT/svbench" "$LIBHAO" 20000 >"$OUT/svbench.out" 2>&1 || { echo "svbench: rc=$?"; fail=1; }
awk '{for (i = 2; i <= NF; i++) if ($i ~ /^ns=/) { sub("ns=", "", $i); print "svbench", $1, "walk", $i }}' "$OUT/svbench.out" >>"$OUT/results.txt"
# budgets: PROGRAM SHAPE MODE MAX_NS
while read -r prog shape mode max _; do
    case $prog in ''|'#'*) continue ;; esac
    got=$(awk -v p="$prog" -v s="$shape" -v m="$mode" '$1 == p && $2 == s && $3 == m {print $4}' "$OUT/results.txt")
    if [ -z "$got" ]; then echo "FAIL $prog $shape $mode: no measurement"; fail=1; continue; fi
    if awk -v g="$got" -v m="$max" 'BEGIN { exit !(g > m) }'; then
        echo "FAIL $prog $shape $mode: $got ns > budget $max"; fail=1
        if [ "${SAMPLE:-0}" = 1 ] && [ "$mode" = hao ]; then
            arg=$shape; case $prog in cbench|dscbench|genbench) arg= ;; esac
            timeout -s KILL "$T" env HAO_NO_AOT=1 HAO_NATIVE_APP_LIBS=1 HAO_SAMPLE_TOP=30 DYLD_INSERT_LIBRARIES="$OUT/sampler.dylib" "$HAO" \
                "$OUT/$prog.arm64e" 200000 $arg >/dev/null 2>"$OUT/profile.$prog.$shape.txt"
        fi
    else echo "ok   $prog $shape $mode: $got ns (budget $max)"; fi
done <"$here/budgets.txt"
[ $fail = 0 ] && echo "perf: PASS" || echo "perf: FAIL"
exit $fail
