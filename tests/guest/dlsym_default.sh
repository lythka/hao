#!/bin/sh
# Guest RTLD_DEFAULT finds main/dependency definitions before colliding native
# exports and excludes RTLD_LOCAL images. ARM-only dependencies run as guests;
# a universal helper stays native and checks native-caller lookup separately.
# Compare native arm64 with arm64e under JIT, interpreter and AOT.
#   OUT=dir HAO=build/hao [T=60] tests/guest/dlsym_default.sh     exit 1 on any difference
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-dlsym-default)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
src="$here/dlsym_default.c"
for a in arm64 arm64e; do
    d="$OUT/$a"; mkdir -p "$d"
    clang -arch x86_64 -arch arm64 -arch arm64e -O1 -dynamiclib -DPART_N -install_name @rpath/libdsdn.dylib \
        -o "$d/libdsdn.dylib" "$src" &&
    clang -arch $a -O1 -dynamiclib -DPART_B -install_name @rpath/libdsdb.dylib -o "$d/libdsdb.dylib" "$src" &&
    clang -arch $a -O1 -dynamiclib -DPART_L -install_name @rpath/libdsdl.dylib -o "$d/libdsdl.dylib" "$src" &&
    clang -arch $a -O1 -dynamiclib -DPART_A -install_name @rpath/libdsda.dylib -Wl,-rpath,@loader_path \
        -L"$d" -ldsdb -ldsdn -o "$d/libdsda.dylib" "$src" &&
    clang -arch $a -O1 -Wl,-rpath,@executable_path -L"$d" -ldsda -o "$d/dlsym_default" "$src" &&
    codesign -s - -f "$d/libdsdb.dylib" "$d/libdsdl.dylib" "$d/libdsda.dylib" "$d/libdsdn.dylib" "$d/dlsym_default" 2>/dev/null || exit 2
done
(cd /tmp && timeout -s KILL "$T" "$OUT/arm64/dlsym_default" "$OUT/arm64/libdsdl.dylib" >"$OUT/native.out" 2>&1); nrc=$?
[ $nrc = 0 ] || { echo "native reference failed (rc $nrc)"; cat "$OUT/native.out"; exit 2; }
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/arm64e/dlsym_default" "$OUT/arm64e/libdsda.dylib" \
    "$OUT/arm64e/libdsdb.dylib" "$OUT/arm64e/libdsdl.dylib" >"$OUT/aot.gen" 2>&1 || { echo "aot generation failed"; exit 1; }
fail=0
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NATIVE_APP_LIBS=1 HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NATIVE_APP_LIBS=1 HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_NATIVE_APP_LIBS=1 HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    (cd /tmp && timeout -s KILL "$T" "$@" "$OUT/arm64e/dlsym_default" "$OUT/arm64e/libdsdl.dylib" >"$OUT/$mode.out" 2>"$OUT/$mode.err"); rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then
        echo "SAME dlsym_default $mode"
    else
        echo "DIFF dlsym_default $mode (rc $rc)"; fail=1
        diff "$OUT/native.out" "$OUT/$mode.out" | head -10
    fi
done
exit $fail
