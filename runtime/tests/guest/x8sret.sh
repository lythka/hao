#!/bin/sh
# Known failure (xfail): a guest C function returning a struct through x8, called by C-convention native
# code in an image with Swift metadata that leaves a data pointer in rax (tests/guest/x8sret.c,
# x8sretcall.S). hao passes rax as x8 to an untyped callback whose own code reads x8 when the caller's
# image has Swift metadata, so the guest writes its result over the words rax points to and the caller's
# sret buffer (rdi) stays unwritten. JIT and --interp must print what native arm64 prints. docs/ISSUES.md
# "Signatureless callback arguments".
#   OUT=dir HAO=build/hao [T=60] tests/guest/x8sret.sh
set -u
# The native caller is a universal helper standing in for a native library.
export HAO_NATIVE_APP_LIBS=1
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-x8sret)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
set -e
clang -arch x86_64 -arch arm64 -arch arm64e -dynamiclib \
    -install_name "$OUT/libx8sret.dylib" -o "$OUT/libx8sret.dylib" "$here/x8sretcall.S"
codesign -s - -f "$OUT/libx8sret.dylib" 2>/dev/null
for a in arm64e arm64; do
    clang -arch $a -O1 -L"$OUT" -lx8sret -o "$OUT/x8sret.$a" "$here/x8sret.c"
    codesign -s - -f "$OUT/x8sret.$a" 2>/dev/null
done
set +e
timeout -s KILL "$T" "$OUT/x8sret.arm64" >"$OUT/native.out" 2>"$OUT/native.err"
rc=$?
echo "native   rc=$rc lines=$(wc -l <"$OUT/native.out" | tr -d ' ')"
fail=0
[ $rc = 0 ] || fail=1
for mode in jit interp; do
    flag=; [ $mode = interp ] && flag=--interp
    timeout -s KILL "$T" "$HAO" $flag "$OUT/x8sret.arm64e" >"$OUT/$mode.out" 2>"$OUT/$mode.err"
    rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then r=SAME; else r=DIFF; fail=1; fi
    echo "$mode $(printf '%-6s' '') rc=$rc $r"
    [ $r = SAME ] || { diff "$OUT/native.out" "$OUT/$mode.out" | sed 's/^/    /'; head -3 "$OUT/$mode.err" | sed 's/^/    stderr: /'; }
done
[ $fail = 0 ] && echo "x8sret: PASS" || echo "x8sret: FAIL"
exit $fail
