#!/bin/sh
# A fork child runs none of the code hao wrote before the fork where its executable memory cannot be had
# again (an Intel Mac: the child's copy of the code cache faults on instruction fetch). tests/guest/forkchild.c
# forks from inside a native callback on a second guest thread; the child runs guest code, native calls
# of a function pointer and a block handed out before the fork and of a new one, and exits with a value.
# Its output must equal native arm64's under the JIT, --interp and an AOT cache, each as is (Rosetta: the
# child takes its executable memory again) and with the test switch HAO_FORK_NOEXEC=1 (a TEST_SWITCHES
# build), which leaves the child's executable memory read-only and frozen as an Intel Mac does. Without
# the switch's build the noexec rows are SKIP. Prints PASS/FAIL per run; exit 1 on any failure.
#   OUT=dir HAO=build-ts/hao [T=60] tests/guest/forkchild.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-forkchild)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT"
for a in arm64 arm64e; do
    clang -arch $a -O1 -Wall -o "$OUT/forkchild.$a" "$here/forkchild.c" && codesign -s - -f "$OUT/forkchild.$a" 2>/dev/null || exit 2
done
timeout -s KILL "$T" "$OUT/forkchild.arm64" >"$OUT/native.out" 2>"$OUT/native.err"
rc=$?
fail=0
if [ $rc != 0 ] || ! grep -q '^child exit [0-9]' "$OUT/native.out"; then echo "FAIL native: rc $rc $(cat "$OUT/native.out")"; exit 1; fi
echo "native: $(tr '\n' ' ' <"$OUT/native.out")"
mkdir -p "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/forkchild.arm64e" >"$OUT/aotgen.out" 2>&1 || { echo "FAIL aot generation"; cat "$OUT/aotgen.out"; exit 1; }
# a HAO_TEST_SWITCHES build reads HAO_FORK_NOEXEC; another prints that it ignored it
HAO_FORK_NOEXEC=1 timeout -s KILL "$T" "$HAO" -v "$OUT/forkchild.arm64e" >/dev/null 2>"$OUT/probe.err"
ts=1; grep -q 'HAO_FORK_NOEXEC ignored' "$OUT/probe.err" && ts=0
for mode in jit interp aot; do
    for nx in 0 1; do
        l=$mode.nx$nx
        if [ $nx = 1 ] && [ $ts = 0 ]; then echo "SKIP $l: not a TEST_SWITCHES build"; continue; fi
        case $mode in
        jit) set -- env HAO_NO_AOT=1 "$HAO" --stats ;;
        interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
        aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" --stats ;;
        esac
        HAO_FORK_NOEXEC=$nx timeout -s KILL "$T" "$@" "$OUT/forkchild.arm64e" >"$OUT/$l.out" 2>"$OUT/$l.err"
        rc=$?
        why=
        [ $rc = 0 ] || why="rc $rc"
        cmp -s "$OUT/native.out" "$OUT/$l.out" || why="$why output $(tr '\n' ' ' <"$OUT/$l.out")"
        if [ $mode = aot ] && ! grep -q 'aot_blocks=[1-9]' "$OUT/$l.err"; then why="$why no AOT blocks"; fi
        if [ -n "$why" ]; then echo "FAIL $l:$why"; grep -m3 'hao' "$OUT/$l.err" | sed 's/^/    /'; fail=1
        else echo "PASS $l"; fi
    done
done
exit $fail
