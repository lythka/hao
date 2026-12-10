#!/bin/sh
# Native-only policy reproduction, independent of hao. Optional PROFILE must
# be a default-deny profile lacking SYS_sigreturn (e.g. WindowManager's).
# Imports in PROFILE resolve using the host unless they are absolute paths.
# OUT=dir [PROFILE=/path/profile.sb] [T=10] [HAO=/abs/build/hao] tests/host/sigpolicy.sh
# With HAO and PROFILE, also hao under that profile (sigpolicyguest.c, x86_64
# hardware only): an arm64e guest applies the profile to itself, then makes
# 200 calls that are each an NX fault on_fault redirects. The user-space
# resume (HAO_SIGRETURN_USER=1) must finish as native arm64 does (0), also
# when a sigreturn or __pthread_sigmask kills the process (kill); the kernel
# return (HAO_SIGRETURN_KERNEL=1) must die as on the target: the failed
# __sigreturn report and SIGTRAP (133), SIGKILL (137) with kill. fault: then
# a native write to address 16 that hao gives up on (signals.c
# hao_signal_giveup): with the user-space resume (the hardware default too)
# the process must die of that SIGSEGV (139) as natively, also with kill (the
# give-up needs no denied syscall); the kernel return must die as before the
# fix (the failed __sigreturn: SIGTRAP 133, SIGKILL 137 with kill). throw:
# then an NSException nothing catches out of a dispatch callout, where
# libunwind's call of the callout's personality faults and on_fault edits
# the context (unwind.c hao_eh_fault): with the user-space resume (and by
# default) it must end as native arm64 does, "Terminating app due to
# uncaught exception" and SIGABRT (134); the kernel return dies of the
# failed __sigreturn (133). Under Rosetta
# the hao part is skipped: there a plain x86_64 program under such a profile
# hangs in Rosetta's exception server at its first SIGSEGV (no hao involved).
# For an x86_64 Mac without clang: BUILD_KIT=DIR [KIT_DIR=/abs/dir]
# [MACOS_MIN=27.0] tests/host/sigpolicy.sh builds the x86_64 sigpolicy, the
# helper and the arm64e guest into DIR (the helper's install name in KIT_DIR,
# where DIR will be on that Mac; default DIR), copies this script there and
# exits. There, PREBUILT=KIT_DIR runs every case with those programs instead
# of building them (x86_64 hardware only: Rosetta changes the native cases).
set -eu
# Preserve the native-helper behavior this fixture measures.
export HAO_NATIVE_APP_LIBS=1
here=$(cd "$(dirname "$0")" && pwd)
build_host() {   # ARCH DIR [clang flags]
    clang -arch "$1" -O1 -Wall -Wextra -Wno-unused-parameter ${3:-} -o "$2/sigpolicy" "$here/sigpolicy.c"
    codesign -s - -f "$2/sigpolicy" 2>/dev/null
}
build_guest() {  # DIR INSTALL_DIR [clang flags]
    clang -arch x86_64 -arch arm64e -dynamiclib -O1 ${3:-} -install_name "$2/libsigpolicyhelper.dylib" \
        -o "$1/libsigpolicyhelper.dylib" "$here/sigpolicyhelper.c"
    clang -arch arm64e -O1 -Wall ${3:-} -o "$1/sigpolicyguest" "$here/sigpolicyguest.c" -L"$1" -lsigpolicyhelper \
        -framework Foundation
    codesign -s - -f "$1/libsigpolicyhelper.dylib" "$1/sigpolicyguest" 2>/dev/null
}
if [ -n "${BUILD_KIT:-}" ]; then
    case ${KIT_DIR:-/} in /*) ;; *) echo "sigpolicy.sh: KIT_DIR must be absolute" >&2; exit 2 ;; esac
    mkdir -p "$BUILD_KIT"
    kit=$(cd "$BUILD_KIT" && pwd)
    min=-mmacosx-version-min=${MACOS_MIN:-27.0}
    build_host x86_64 "$kit" "$min"
    build_guest "$kit" "${KIT_DIR:-$kit}" "$min"
    cp "$here/sigpolicy.sh" "$kit/sigpolicy.sh"
    chmod 755 "$kit/sigpolicy.sh"
    echo "sigpolicy.sh: kit in $kit for ${KIT_DIR:-$kit}"
    exit 0
fi
OUT=${OUT:-$(mktemp -d -t hao-sigpolicy)}
T=${T:-10}
mkdir -p "$OUT"
# Select actual hardware even when this shell itself is under Rosetta.
if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then a=arm64; else a=x86_64; fi
if [ -n "${PREBUILT:-}" ]; then
    if [ "$a" != x86_64 ]; then echo "sigpolicy.sh: PREBUILT is an x86_64 kit; this is $a hardware" >&2; exit 2; fi
    BIN=$PREBUILT
    for f in sigpolicy sigpolicyguest libsigpolicyhelper.dylib; do
        [ -f "$BIN/$f" ] || { echo "sigpolicy.sh: no $f in PREBUILT=$BIN" >&2; exit 2; }
    done
else
    BIN=$OUT
    build_host "$a" "$OUT"
fi
fail=0
check() {
    want=$1; shift
    rc=0
    timeout -s KILL "$T" "$BIN/sigpolicy" "$@" || rc=$?
    if [ "$rc" = "$want" ]; then result=PASS; else result=FAIL; fail=1; fi
    printf '%s %s: rc=%s expected=%s\n' "$result" "$*" "$rc" "$want"
}
check 14 raw none
check 0 handler none
check 1 raw deny
check 81 handler deny
if [ -n "${PROFILE:-}" ]; then
    check 1 raw "$PROFILE"
    check 81 handler "$PROFILE"
    check 14 raw "$PROFILE" allow
    check 0 handler "$PROFILE" allow
fi
[ -n "${PROFILE:-}" ] || echo "SKIP profile cases (PROFILE not set)"
if [ -n "${HAO:-}" ] && [ -n "${PROFILE:-}" ]; then
    if [ "$a" = arm64 ]; then
        echo "SKIP hao under $PROFILE: x86_64 under Rosetta takes no fault inside such a sandbox"
    else
        [ -n "${PREBUILT:-}" ] || build_guest "$OUT" "$OUT"
        rm -rf "$OUT/diag"; mkdir -p "$OUT/diag"
        hcheck() {   # want switch|default [kill] [fault]
            want=$1; sw=$2; shift 2
            rc=0
            swenv=; [ "$sw" = default ] || swenv=$sw=1
            env $swenv HAO_NO_AOT=1 HAO_DIAG_DIR="$OUT/diag" timeout -s KILL "$T" "$HAO" "$BIN/sigpolicyguest" "$PROFILE" 200 "$@" \
                >"$OUT/hao.$sw$*.out" 2>&1 || rc=$?
            if [ "$rc" = "$want" ]; then result=PASS; else result=FAIL; fail=1; fi
            printf '%s hao %s %s: rc=%s expected=%s\n' "$result" "$sw" "$*" "$rc" "$want"
        }
        hcheck 0 HAO_SIGRETURN_USER
        hcheck 0 HAO_SIGRETURN_USER kill
        hcheck 133 HAO_SIGRETURN_KERNEL
        hcheck 137 HAO_SIGRETURN_KERNEL kill
        hcheck 139 HAO_SIGRETURN_USER fault
        hcheck 139 HAO_SIGRETURN_USER kill fault
        hcheck 139 default fault
        hcheck 133 HAO_SIGRETURN_KERNEL fault
        hcheck 137 HAO_SIGRETURN_KERNEL kill fault
        hcheck 134 HAO_SIGRETURN_USER throw
        hcheck 134 default throw
        hcheck 133 HAO_SIGRETURN_KERNEL throw
        for sw in HAO_SIGRETURN_USER default; do
            if grep -q "Terminating app due to uncaught exception 'SigpolicyThrow'" "$OUT/hao.${sw}throw.out" 2>/dev/null; then
                echo "PASS hao $sw throw: the Terminating app line"
            else echo "FAIL hao $sw throw: no Terminating app line in $OUT/hao.${sw}throw.out"; fail=1; fi
        done
        if grep -q 'given up: SIG_DFL, the faulting instruction resumed in user space' "$OUT/diag/console.log" 2>/dev/null; then
            echo "PASS hao: the give-up resumed in user space"
        else echo "FAIL hao: no user-space give-up line in $OUT/diag/console.log"; fail=1; fi
        if grep -q 'failed __sigreturn sig=' "$OUT/diag/console.log" 2>/dev/null; then echo "PASS hao: the failed __sigreturn report"
        else echo "FAIL hao: no failed __sigreturn report in $OUT/diag/console.log"; fail=1; fi
    fi
fi
exit "$fail"
