#!/bin/sh
# ARM code loads an ARM-only plug-in bundle with CFBundle and asks it for functions
# (CFBundleGetFunctionPointerForName, CFBundleGetFunctionPointersForNames) and data
# (CFBundleGetDataPointerForName). CF looks them up with dlsym; for translated code the functions are the
# guest's own, as natively (runtime.c cfbundle_fn). Native callers of guest C functions stay refused
# (guest/native-bundle). cfbundlefn.c built ARM-only: arm64 natively as the reference, arm64e under hao in
# JIT, --interp and AOT modes; output must match.
#   OUT=dir HAO=build/hao [T=60] tests/guest/cfbundlefn.sh     exit 1 on any difference
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-cfbundlefn)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
src="$here/cfbundlefn.c"
for a in arm64 arm64e; do
    d="$OUT/$a"; b="$d/Plug.bundle/Contents"; mkdir -p "$b/MacOS"
    printf '%s\n' '<?xml version="1.0" encoding="UTF-8"?>' \
        '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">' \
        '<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>dev.hao.test.cfbundlefn</string>' \
        '<key>CFBundleExecutable</key><string>Plug</string><key>CFBundlePackageType</key><string>BNDL</string></dict></plist>' > "$b/Info.plist"
    clang -arch $a -O1 -bundle -DPLUGIN -o "$b/MacOS/Plug" "$src" &&
    clang -arch $a -O1 -framework CoreFoundation -o "$d/cfbundlefn" "$src" &&
    codesign -s - -f "$d/Plug.bundle" "$d/cfbundlefn" 2>/dev/null || exit 2
done
(cd /tmp && timeout -s KILL "$T" "$OUT/arm64/cfbundlefn" "$OUT/arm64/Plug.bundle" >"$OUT/native.out" 2>&1); nrc=$?
[ $nrc = 0 ] || { echo "native reference failed (rc $nrc)"; cat "$OUT/native.out"; exit 2; }
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/arm64e/cfbundlefn" "$OUT/arm64e/Plug.bundle/Contents/MacOS/Plug" \
    >"$OUT/aot.gen" 2>&1 || { echo "aot generation failed"; exit 1; }
fail=0
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    (cd /tmp && timeout -s KILL "$T" "$@" "$OUT/arm64e/cfbundlefn" "$OUT/arm64e/Plug.bundle" >"$OUT/$mode.out" 2>"$OUT/$mode.err"); rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then
        echo "SAME cfbundlefn $mode"
    else
        echo "DIFF cfbundlefn $mode (rc $rc)"; fail=1
        diff "$OUT/native.out" "$OUT/$mode.out" | head -10
    fi
done
exit $fail
