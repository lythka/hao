#!/bin/sh
# Host self-test of the target interleaving harness (tests/target/README.md):
# swmd_interleave in host mode, with tests/target/swmd_hold.c inserted, holds
# each key's allocating owner (translated or native, before the provider
# lookup or after a miss), asks from translated and native threads, and
# releases the owner by a request from a queue with the admission pass's
# label. There is no cache provider on the host, so every key ends as the
# owner's object; the run checks the holds, the release order and one object
# per key. Native arm64 against arm64e under JIT, interpreter and AOT.
#   OUT=dir HAO=build/hao [T=120] tests/guest/swmd_interleave.sh     exit 1 on any difference
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-swmd-interleave)}
HAO=${HAO:-$repo/build/hao}
T=${T:-120}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
src="$repo/tests/target"
# A DYLD_ variable set before timeout (a protected binary) would be dropped.
clang -arch x86_64 -arch arm64 -mmacosx-version-min=27.0 -O1 -dynamiclib -o "$OUT/swmd_hold.dylib" \
    "$src/swmd_hold.c" -L/usr/lib/swift -lswiftCore &&
for a in arm64 arm64e; do
    swiftc -target $a-apple-macos27.0 -O -o "$OUT/swmd_interleave.$a" "$src/swmd_interleave.swift" || exit 2
done &&
codesign -s - -f "$OUT/swmd_hold.dylib" "$OUT/swmd_interleave.arm64" "$OUT/swmd_interleave.arm64e" 2>/dev/null || exit 2
(cd /tmp && timeout -s KILL "$T" env DYLD_INSERT_LIBRARIES="$OUT/swmd_hold.dylib" "$OUT/swmd_interleave.arm64" host \
    "$OUT/swmd_hold.dylib" >"$OUT/native.out" 2>&1); nrc=$?
[ $nrc = 0 ] || { echo "native reference failed (rc $nrc)"; cat "$OUT/native.out"; exit 2; }
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/swmd_interleave.arm64e" >"$OUT/aot.gen" 2>&1 ||
    { echo "aot generation failed"; exit 1; }
fail=0
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 DYLD_INSERT_LIBRARIES="$OUT/swmd_hold.dylib" "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 DYLD_INSERT_LIBRARIES="$OUT/swmd_hold.dylib" "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" DYLD_INSERT_LIBRARIES="$OUT/swmd_hold.dylib" "$HAO" ;;
    esac
    (cd /tmp && timeout -s KILL "$T" "$@" "$OUT/swmd_interleave.arm64e" host "$OUT/swmd_hold.dylib" \
        >"$OUT/$mode.out" 2>"$OUT/$mode.err"); rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then
        echo "SAME swmd_interleave $mode"
    else
        echo "DIFF swmd_interleave $mode (rc $rc)"; fail=1
        diff "$OUT/native.out" "$OUT/$mode.out" | head -10
    fi
done
exit $fail
