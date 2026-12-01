#!/bin/sh
# Objective-C message records (objc.c msg_record) and a class that changes after a message: a native
# class's variadic method is sent once (its record is made), then the class gains the method's va_list
# sibling (class_addMethod) and the method is sent a %f format and a double. Whether the message goes
# through the sibling depends on the class now, not on the record, so every mode with records on and off
# must print what native arm64 prints. The helper is a universal native library (its x86_64 slice under
# hao, HAO_NATIVE_APP_LIBS=1). From an independent review's probe.
#   OUT=dir HAO=/abs/build/hao [T=60] tests/guest/objcrecord.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-objcrecord)}
mkdir -p "$OUT"; OUT=$(cd "$OUT" && pwd)
HAO=${HAO:?HAO=/abs/build/hao}
T=${T:-60}
set -e
clang -arch x86_64 -arch arm64 -arch arm64e -dynamiclib -fobjc-arc -framework Foundation -install_name @executable_path/libobjcrecord.dylib \
    -o "$OUT/libobjcrecord.dylib" "$here/objcrecord_helper.m"
for a in arm64 arm64e; do
    clang -arch $a -O1 -fobjc-arc -framework Foundation -o "$OUT/objcrecord.$a" "$here/objcrecord.m" "$OUT/libobjcrecord.dylib"
done
codesign -s - -f "$OUT/libobjcrecord.dylib" "$OUT/objcrecord.arm64" "$OUT/objcrecord.arm64e" 2>/dev/null
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/objcrecord.arm64e" >"$OUT/aotgen.out" 2>&1
set +e
fail=0
timeout -s KILL "$T" "$OUT/objcrecord.arm64" >"$OUT/native.out" 2>"$OUT/native.err"; rc=$?
if [ $rc != 0 ] || ! grep -q '^after 93$' "$OUT/native.out"; then echo "FAIL native reference rc=$rc: $(cat "$OUT/native.out")"; exit 1; fi
for m in jit interp aot; do
    case $m in
    jit) set -- env HAO_NO_AOT=1 HAO_NATIVE_APP_LIBS=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 HAO_NATIVE_APP_LIBS=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" HAO_NATIVE_APP_LIBS=1 "$HAO" ;;
    esac
    for rec in on off; do
        case $rec in on) r= ;; off) r=HAO_NO_OBJC_RECORD=1 ;; esac
        timeout -s KILL "$T" env $r "$@" "$OUT/objcrecord.arm64e" >"$OUT/$m.$rec.out" 2>"$OUT/$m.$rec.err"; rc=$?
        if [ $rc = 0 ] && cmp -s "$OUT/$m.$rec.out" "$OUT/native.out"; then echo "SAME $m record=$rec"
        else echo "FAIL $m record=$rec rc=$rc: $(tr '\n' ' ' < "$OUT/$m.$rec.out")"; fail=1; fi
    done
done
[ $fail = 0 ] && echo "objcrecord: PASS" || { echo "objcrecord: FAIL"; exit 1; }
