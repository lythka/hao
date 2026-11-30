#!/bin/sh
# A translated program sees the machine it runs on: guest sysctl, host_info, uname and NXGetLocalArchInfo
# answer as an x86_64 build of the same program does, and the process-architecture queries the guest's own
# architecture, as natively on an arm64 Mac. A universal program deliberately run as ARM (a selected ARM
# app; HAO_ARM_APP_HOST stands for one in a TEST_SWITCHES build) is told an arm64e host instead, as natively
# on an arm64 Mac; such an app listed in native-cpu (HAO_NATIVE_CPU_DIR) gets the machine's real hardware
# answers again and keeps its own architecture; an entry with another Team ID, or a list others can write,
# changes nothing.
# hostcpu.c built ARM-only: arm64 runs natively as the reference, arm64e under hao in JIT, --interp and AOT
# modes; output must match.
#   OUT=dir HAO=build/hao [T=60] tests/guest/hostcpu.sh     exit 1 on any difference
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-hostcpu)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
src="$here/hostcpu.c"
for a in arm64 arm64e x86_64; do
    d="$OUT/$a"; mkdir -p "$d"
    clang -arch $a -O1 -o "$d/hostcpu" "$src" && codesign -s - -f -i hostcpu "$d/hostcpu" 2>/dev/null || exit 2
done
(cd /tmp && timeout -s KILL "$T" "$OUT/arm64/hostcpu" >"$OUT/native.out" 2>&1); nrc=$?
[ $nrc = 0 ] || { echo "native reference failed (rc $nrc)"; cat "$OUT/native.out"; exit 2; }
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/arm64e/hostcpu" >"$OUT/aot.gen" 2>&1 || { echo "aot generation failed"; exit 1; }
fail=0
(cd /tmp && timeout -s KILL "$T" "$OUT/x86_64/hostcpu" hw >"$OUT/native-hw.out" 2>&1) || { echo "x86_64 reference failed"; exit 2; }
(cd /tmp && timeout -s KILL "$T" "$OUT/arm64/hostcpu" proc >"$OUT/native-proc.out" 2>&1) || { echo "arm64 proc reference failed"; exit 2; }
# hw against the x86_64 build, proc against native arm64; $1: label, the rest: the command before the program
real() {
    label=$1; shift
    for part in hw proc; do
        (cd /tmp && timeout -s KILL "$T" "$@" "$OUT/arm64e/hostcpu" $part >"$OUT/$label-$part.out" 2>"$OUT/$label-$part.err"); rc=$?
        if [ $rc = 0 ] && cmp -s "$OUT/native-$part.out" "$OUT/$label-$part.out"; then
            echo "SAME hostcpu $label $part"
        else
            echo "DIFF hostcpu $label $part (rc $rc)"; fail=1
            diff "$OUT/native-$part.out" "$OUT/$label-$part.out" | head -10
        fi
    done
}
mode_cmd() {   # $1: jit, interp or aot; then extra environment
    m=$1; shift
    case $m in
    jit) set -- env HAO_NO_AOT=1 "$@" "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$@" "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$@" "$HAO" ;;
    esac
    echo "$@"
}
# a translated program (not a selected ARM app): the machine's own hardware, its own architecture
for mode in jit interp aot; do real "$mode" $(mode_cmd $mode); done
# a selected ARM app (HAO_ARM_APP_HOST, a TEST_SWITCHES build): an arm64e host, as natively on an arm64 Mac
if [ "$(cd /tmp && env HAO_NO_AOT=1 HAO_ARM_APP_HOST=1 "$HAO" "$OUT/arm64e/hostcpu" hw 2>/dev/null | head -1)" != "$(head -1 "$OUT/native.out")" ]; then
    echo "SKIP hostcpu selected ARM app (needs a HAO_TEST_SWITCHES build)"
    exit $fail
fi
for mode in jit interp aot; do
    (cd /tmp && timeout -s KILL "$T" $(mode_cmd $mode HAO_ARM_APP_HOST=1) "$OUT/arm64e/hostcpu" >"$OUT/app-$mode.out" 2>"$OUT/app-$mode.err"); rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/app-$mode.out"; then
        echo "SAME hostcpu selected-app $mode"
    else
        echo "DIFF hostcpu selected-app $mode (rc $rc)"; fail=1
        diff "$OUT/native.out" "$OUT/app-$mode.out" | head -10
    fi
done
# native-cpu: the list in a directory of the user's (the test hook); the program is signed ad hoc
# with identifier "hostcpu"
nc="$OUT/native-cpu"; rm -rf "$nc"; mkdir -m 755 "$nc"
printf '# comment\nother.program\nhostcpu  # this one\n' >"$nc/native-cpu"; chmod 644 "$nc/native-cpu"
for mode in jit interp aot; do
    set -- $(mode_cmd $mode HAO_ARM_APP_HOST=1 HAO_NATIVE_CPU_DIR="$nc")
    for part in hw proc; do
        (cd /tmp && timeout -s KILL "$T" "$@" "$OUT/arm64e/hostcpu" $part >"$OUT/nc-$mode-$part.out" 2>"$OUT/nc-$mode-$part.err"); rc=$?
        if [ $rc = 0 ] && cmp -s "$OUT/native-$part.out" "$OUT/nc-$mode-$part.out"; then
            echo "SAME hostcpu native-cpu $part $mode"
        else
            echo "DIFF hostcpu native-cpu $part $mode (rc $rc)"; fail=1
            diff "$OUT/native-$part.out" "$OUT/nc-$mode-$part.out" | head -10
        fi
    done
done
# "arm64e" on its line: a program that is not a selected ARM app gets the arm64e host, as native arm64
printf 'hostcpu arm64e\n' >"$nc/native-cpu"
for mode in jit interp aot; do
    (cd /tmp && timeout -s KILL "$T" $(mode_cmd $mode HAO_NATIVE_CPU_DIR="$nc") "$OUT/arm64e/hostcpu" >"$OUT/arm-$mode.out" 2>"$OUT/arm-$mode.err"); rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/arm-$mode.out"; then
        echo "SAME hostcpu native-cpu arm64e $mode"
    else
        echo "DIFF hostcpu native-cpu arm64e $mode (rc $rc)"; fail=1
        diff "$OUT/native.out" "$OUT/arm-$mode.out" | head -10
    fi
done
# "real" spelled out, for a selected app: the machine's own hardware again
printf 'hostcpu real\n' >"$nc/native-cpu"
real "real-keyword" env HAO_NO_AOT=1 HAO_ARM_APP_HOST=1 HAO_NATIVE_CPU_DIR="$nc" "$HAO"
# no effect: another Team ID (an ad hoc program has none), then a list writable by group
nocase() {
    (cd /tmp && timeout -s KILL "$T" env HAO_NO_AOT=1 HAO_ARM_APP_HOST=1 HAO_NATIVE_CPU_DIR="$nc" "$HAO" "$OUT/arm64e/hostcpu" >"$OUT/nc-$1.out" 2>"$OUT/nc-$1.err"); rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/nc-$1.out" && { [ -z "$2" ] || grep -q "$2" "$OUT/nc-$1.err"; }; then
        echo "SAME hostcpu native-cpu $1: unchanged"
    else
        echo "DIFF hostcpu native-cpu $1 (rc $rc)"; fail=1
        diff "$OUT/native.out" "$OUT/nc-$1.out" | head -5; head -3 "$OUT/nc-$1.err"
    fi
}
printf 'hostcpu ABCDE12345\n' >"$nc/native-cpu"
nocase team ""
printf 'hostcpu\n' >"$nc/native-cpu"; chmod 664 "$nc/native-cpu"
nocase group-writable "native-cpu ignored: it must be a file owned by"
exit $fail
