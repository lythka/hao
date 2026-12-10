#!/bin/sh
# Mach VM executable ownership and fail-closed generated ARM calls. Native ARM
# runs the authored instructions; hao must refuse them explicitly, never run
# them as Intel instructions. No generated-code execution support is claimed.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-generated-vm)}
HAO=${HAO:-$repo/build/hao}
T=${T:-30}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
export HAO_NATIVE_APP_LIBS=1 HAO_NO_AOT=1
clang -arch x86_64 -arch arm64 -arch arm64e -O1 -DOBSERVER -dynamiclib "$here/generated-vm.c" -install_name @loader_path/libgenerated-vm.dylib -o "$OUT/libgenerated-vm.dylib"
codesign -s - -f "$OUT/libgenerated-vm.dylib" 2>/dev/null
for arch in arm64 arm64e; do
    clang -arch "$arch" -O1 "$here/generated-vm.c" -L"$OUT" -lgenerated-vm -o "$OUT/generated-vm.$arch"
    codesign -s - -f "$OUT/generated-vm.$arch" 2>/dev/null
done
for api in library raw; do
for mode in native jit interp; do
    case $mode in
        native) set -- "$OUT/generated-vm.arm64" ;;
        jit) set -- "$HAO" "$OUT/generated-vm.arm64e" ;;
        interp) set -- "$HAO" --interp "$OUT/generated-vm.arm64e" ;;
    esac
    lifetime=lifetime-guest; [ "$mode" != native ] || lifetime=lifetime-native
    timeout -s KILL "$T" "$@" "$lifetime" "$api" >"$OUT/$mode-$api-lifetime.out" 2>&1
    grep -q 'Mach VM lifetime PASS' "$OUT/$mode-$api-lifetime.out"
    for call in protect remap; do
        rc=0
        timeout -s KILL "$T" "$@" "$call" "$api" >"$OUT/$mode-$api-$call.out" 2>&1 || rc=$?
        if [ "$mode" = native ]; then
            test "$rc" = 0
            grep -q 'result=42' "$OUT/$mode-$api-$call.out"
        else
            test "$rc" = 134
            grep -q 'arm64 code generated at run time, which hao does not run' "$OUT/$mode-$api-$call.out"
        fi
    done
    echo "$mode/$api: PASS lifetime and generated calls"
done
done
