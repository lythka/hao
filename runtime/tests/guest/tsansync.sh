#!/bin/sh
# With a ThreadSanitizer runtime in the process, hao runs its own code with synchronization ignored
# (AnnotateIgnoreSyncBegin) and every native call the guest makes with it observed. tsansync_rt.c stands in
# for the runtime, linked into a test front end built from src/front/cli.c against $B's libhao; tsansync.c
# (arm64e) calls a native probe from the main thread, guest threads, a qsort callback and dispatch blocks.
# Pass: the mode is on, no probe ran ignoring, the annotations balanced, no thread ended ignoring.
#   OUT=dir B=build [T=60] tests/guest/tsansync.sh     exit 1 on failure
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-tsansync)}
B=${B:-$repo/build}
case $B in /*) ;; *) B=$repo/$B ;; esac
T=${T:-60}
mkdir -p "$OUT"
clang -arch x86_64 -dynamiclib -install_name @rpath/libtsansync_rt.dylib -o "$OUT/libtsansync_rt.dylib" "$here/tsansync_rt.c" &&
clang -arch x86_64 -O1 -I"$repo/include" -o "$OUT/hao-tsansync" "$repo/src/front/cli.c" -L"$B" -lhao -lhao_identity \
    -L"$OUT" -ltsansync_rt -Wl,-rpath,"$B" -Wl,-rpath,"$OUT" &&
codesign -s - -f "$OUT/libtsansync_rt.dylib" 2>/dev/null &&
codesign -s - -f --entitlements "$repo/tools/hao.entitlements" "$OUT/hao-tsansync" 2>/dev/null &&
clang -arch arm64e -O1 -o "$OUT/tsansync" "$here/tsansync.c" && codesign -s - -f "$OUT/tsansync" 2>/dev/null || exit 2
fail=0
for mode in jit interp; do
    case $mode in jit) set -- ;; interp) set -- --interp ;; esac
    (cd /tmp && timeout -s KILL "$T" env HAO_NO_AOT=1 "$OUT/hao-tsansync" "$@" --allow-unsigned "$OUT/tsansync" >"$OUT/$mode.out" 2>"$OUT/$mode.err"); rc=$?
    got=$(grep '^tsansync:' "$OUT/$mode.out")
    # probes: 1 + qsort's comparator calls (the native qsort's count) + 200 + 4
    if [ $rc = 0 ] && echo "$got" | grep -Eq '^tsansync: mode on, probes 2[0-9][0-9] ignored 0, bad end 0, nested begin 0, threads ended ignoring 0$'; then echo "PASS tsansync $mode"
    else echo "FAIL tsansync $mode (rc $rc): $got"; head -5 "$OUT/$mode.err"; fail=1; fi
done
exit $fail
