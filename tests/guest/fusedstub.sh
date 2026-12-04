#!/bin/sh
# Fused import calls (jit.c t_bl_import): a BL to an import stub does the stub's work at the call site and
# calls the fused stub, which reaches the native call the probe stub would make. Builds
# tests/guest/fusedstub.mm (objc_retain/objc_release, labs, guest -dealloc and block dispose callbacks,
# ObjC and C++ exceptions through native frames, a signal handler leaving by siglongjmp) and
# tests/guest/fusedswift.swift (swift_retain/swift_release/bridgeObject, deinit callbacks, uniqueness
# true and false, a Swift error through a native generic), both with tests/guest/fusedstub_rebind.c,
# which rebinds the image's own import slots (native -> guest -> another native -> back; linked with
# -no_data_const so the slots are writable). Runs arm64 natively and arm64e under hao with the JIT,
# --interp and an AOT cache; each must match native stdout and exit status. The JIT run's dispatch
# counters (--stats with AOT off) must show fused calls made, fused calls to guest code (the rebound
# slot) and fused calls handed to the probe stub's path.
#   OUT=dir HAO=/abs/build/hao [T=60] tests/guest/fusedstub.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-fusedstub)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    clang -arch $a -O1 -c -o "$OUT/rebind.$a.o" "$here/fusedstub_rebind.c" || exit 2
    clang++ -arch $a -O1 -fno-builtin -fno-objc-arc -fobjc-exceptions -std=c++17 -Wl,-no_data_const -framework Foundation \
        -o "$OUT/fusedstub.$a" "$here/fusedstub.mm" "$OUT/rebind.$a.o" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    xcrun swiftc -O -target $a-apple-macos27.0 -Xlinker -no_data_const -o "$OUT/fusedswift.$a" "$here/fusedswift.swift" \
        "$OUT/rebind.$a.o" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/fusedstub.$a" "$OUT/fusedswift.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/fusedstub.arm64e" "$OUT/fusedswift.arm64e" >"$OUT/aot.gen" 2>&1 \
    || echo "fusedstub: aot generation failed"
fail=0
for p in fusedstub fusedswift; do
    timeout -s KILL "$T" "$OUT/$p.arm64" >"$OUT/$p.native.out" 2>/dev/null; nrc=$?
    echo "$p native    rc=$nrc lines=$(wc -l <"$OUT/$p.native.out" | tr -d ' ')"
    [ $nrc = 0 ] || fail=1
    for mode in jit interp aot; do
        case $mode in
        jit) set -- env HAO_NO_AOT=1 "$HAO" --stats ;;
        interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
        aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" --stats ;;
        esac
        timeout -s KILL "$T" "$@" "$OUT/$p.arm64e" >"$OUT/$p.$mode.out" 2>"$OUT/$p.$mode.err"; rc=$?
        if [ $rc = $nrc ] && cmp -s "$OUT/$p.native.out" "$OUT/$p.$mode.out"; then r=SAME; else r=DIFF; fail=1; fi
        printf '%-10s %-6s rc=%s %s\n' "$p" "$mode" "$rc" "$r"
        [ $r = SAME ] || diff "$OUT/$p.native.out" "$OUT/$p.$mode.out" | sed 's/^/    /' | head -16
    done
    d=$(grep '^hao-dispatch:' "$OUT/$p.jit.err")
    made=$(echo "$d" | sed -n 's/.* fused_made=\([0-9]*\).*/\1/p')
    hit=$(echo "$d" | sed -n 's/.* fused_jc_hit=\([0-9]*\).*/\1/p')
    back=$(echo "$d" | sed -n 's/.* fused_fallback=\([0-9]*\).*/\1/p')
    echo "$p jit fused calls: made=${made:-none} to guest code=${hit:-none} to the probe path=${back:-none}"
    [ "${made:-0}" -gt 1000 ] && [ "${hit:-0}" -gt 0 ] && [ "${back:-0}" -gt 0 ] || { echo "$p: fused paths not all taken"; fail=1; }
    grep -q 'aot_blocks=[1-9]' "$OUT/$p.aot.err" || { echo "$p: the AOT cache was not used"; fail=1; }
done
[ $fail = 0 ] && echo "fusedstub: PASS" || echo "fusedstub: FAIL"
exit $fail
