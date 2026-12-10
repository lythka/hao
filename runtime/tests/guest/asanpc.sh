#!/bin/sh
# AddressSanitizer's report entries take their caller's return address and frame pointer; under hao those
# are hao_native_call's, and a report named only hao's frames. asanpc_rt.c stands in for the runtime
# (universal, loaded natively with HAO_NATIVE_APP_LIBS=1), asanpc.c makes the calls instrumented code makes.
# Two ways in: dlopened by hao, after hao's identity library, and inserted (DYLD_INSERT_LIBRARIES), before
# it, as Xcode inserts a sanitizer runtime. Pass: the symbols of the recorded trace, and the images the
# runtime finds them and itself in through dyld's image list (the guest program's own among them), match
# native arm64, in JIT and --interp, both ways.
#   OUT=dir B=build [T=60] tests/guest/asanpc.sh     exit 1 on failure
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-asanpc)}
B=${B:-$repo/build}
case $B in /*) ;; *) B=$repo/$B ;; esac
HAO=${HAO:-$B/hao}
T=${T:-60}
mkdir -p "$OUT"
clang -arch x86_64 -arch arm64 -arch arm64e -O1 -dynamiclib -install_name @rpath/libasanpc_rt.dylib \
    -o "$OUT/libasanpc_rt.dylib" "$here/asanpc_rt.c" && codesign -s - -f "$OUT/libasanpc_rt.dylib" 2>/dev/null || exit 2
for a in arm64 arm64e; do
    clang -arch $a -O1 -o "$OUT/asanpc-$a" "$here/asanpc.c" -L"$OUT" -lasanpc_rt -Wl,-rpath,@executable_path &&
    codesign -s - -f "$OUT/asanpc-$a" 2>/dev/null || exit 2
done
(cd /tmp && timeout -s KILL "$T" "$OUT/asanpc-arm64" >"$OUT/native.out" 2>&1) ||
    { echo "FAIL asanpc native reference"; cat "$OUT/native.out"; exit 1; }
fail=0
for way in dlopen inserted; do
    case $way in dlopen) ins= ;; inserted) ins=$OUT/libasanpc_rt.dylib ;; esac
    for mode in jit interp; do
        case $mode in jit) set -- ;; interp) set -- --interp ;; esac
        # env, not timeout, sets DYLD_INSERT_LIBRARIES: a protected program's exec drops it
        (cd /tmp && timeout -s KILL "$T" env ${ins:+DYLD_INSERT_LIBRARIES="$ins"} HAO_NO_AOT=1 HAO_NATIVE_APP_LIBS=1 "$HAO" "$@" --allow-unsigned "$OUT/asanpc-arm64e" \
            >"$OUT/$way-$mode.out" 2>"$OUT/$way-$mode.err"); rc=$?
        if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$way-$mode.out"; then echo "PASS asanpc $way $mode"
        else echo "FAIL asanpc $way $mode (rc $rc)"; diff "$OUT/native.out" "$OUT/$way-$mode.out" | head -20; head -5 "$OUT/$way-$mode.err"; fail=1; fi
    done
done
exit $fail
