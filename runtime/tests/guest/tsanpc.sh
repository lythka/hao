#!/bin/sh
# ThreadSanitizer names code by return address. tsanpc_rt.c stands in for its runtime (shadow stack, access
# entries and their _pc variants, an interceptor-like probe; tsanpc_probe.c reads what it recorded), linked
# into a test front end built from src/front/cli.c against $B's libhao; tsanpc.c makes the calls
# instrumented code makes. Pass: the symbols
# of the recorded addresses match native arm64 with the stand-in inserted, in JIT and --interp, once
# hao_native_call (where hao's own native call returns: the one frame an interceptor adds) is left out.
#   OUT=dir B=build [T=60] tests/guest/tsanpc.sh     exit 1 on failure
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-tsanpc)}
B=${B:-$repo/build}
case $B in /*) ;; *) B=$repo/$B ;; esac
T=${T:-60}
mkdir -p "$OUT/x86_64" "$OUT/arm64"
for a in x86_64 arm64; do
    clang -arch $a -dynamiclib -install_name @rpath/libtsanpc_rt.dylib -o "$OUT/$a/libtsanpc_rt.dylib" "$here/tsanpc_rt.c" &&
    clang -arch $a -dynamiclib -install_name @rpath/libtsanpc_probe.dylib -o "$OUT/$a/libtsanpc_probe.dylib" \
        "$here/tsanpc_probe.c" -L"$OUT/$a" -ltsanpc_rt -Wl,-rpath,"$OUT/$a" &&
    codesign -s - -f "$OUT/$a/libtsanpc_rt.dylib" "$OUT/$a/libtsanpc_probe.dylib" 2>/dev/null || exit 2
done
clang -arch x86_64 -O1 -I"$repo/include" -o "$OUT/hao-tsanpc" "$repo/src/front/cli.c" -L"$B" -lhao -lhao_identity \
    -L"$OUT/x86_64" -ltsanpc_rt -ltsanpc_probe -Wl,-rpath,"$B" -Wl,-rpath,"$OUT/x86_64" &&
codesign -s - -f --entitlements "$repo/tools/hao.entitlements" "$OUT/hao-tsanpc" 2>/dev/null &&
clang -arch arm64e -O1 -o "$OUT/tsanpc" "$here/tsanpc.c" && codesign -s - -f "$OUT/tsanpc" 2>/dev/null &&
clang -arch arm64 -O1 -o "$OUT/tsanpc-arm64" "$here/tsanpc.c" && codesign -s - -f "$OUT/tsanpc-arm64" 2>/dev/null || exit 2
(cd /tmp && timeout -s KILL "$T" env DYLD_INSERT_LIBRARIES="$OUT/arm64/libtsanpc_rt.dylib:$OUT/arm64/libtsanpc_probe.dylib" "$OUT/tsanpc-arm64" >"$OUT/native.out" 2>&1) ||
    { echo "FAIL tsanpc native reference"; cat "$OUT/native.out"; exit 1; }
fail=0
for mode in jit interp; do
    case $mode in jit) set -- ;; interp) set -- --interp ;; esac
    (cd /tmp && timeout -s KILL "$T" env HAO_NO_AOT=1 "$OUT/hao-tsanpc" "$@" --allow-unsigned "$OUT/tsanpc" >"$OUT/$mode.raw" 2>"$OUT/$mode.err"); rc=$?
    sed 's/ hao_native_call//' "$OUT/$mode.raw" >"$OUT/$mode.out"
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then echo "PASS tsanpc $mode"
    else echo "FAIL tsanpc $mode (rc $rc)"; diff "$OUT/native.out" "$OUT/$mode.out" | head -20; head -5 "$OUT/$mode.err"; fail=1; fi
done
exit $fail
