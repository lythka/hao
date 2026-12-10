#!/bin/sh
# Correctness and informational timing for a cached-result null/tag pair.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-cached-access)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
mkdir -p "$OUT/aot"; chmod 700 "$OUT/aot"
for arch in arm64 arm64e; do
    clang -arch "$arch" -O1 "$here/cached_access.c" -o "$OUT/access.$arch"
    codesign -s - -f "$OUT/access.$arch" 2>/dev/null
done
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/access.arm64e" >"$OUT/generate.log" 2>&1
for mode in 0 1 2; do
    timeout -s KILL "$T" "$OUT/access.arm64" "$mode" 100000 >"$OUT/native.$mode.out" 2>"$OUT/native.$mode.err"
    for engine in jit interp helpers aot nojit; do
        case $engine in
        jit) set -- env HAO_NO_AOT=1 "$HAO" --stats ;;
        interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
        helpers) set -- env HAO_NO_AOT=1 HAO_JIT_HELPERS_ONLY=1 "$HAO" ;;
        aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" --stats ;;
        nojit) set -- env HAO_NO_AOT=1 HAO_NO_JIT_MEMORY=1 "$HAO" ;;
        esac
        timeout -s KILL "$T" "$@" "$OUT/access.arm64e" "$mode" 100000 >"$OUT/$engine.$mode.out" 2>"$OUT/$engine.$mode.err"
        cmp "$OUT/native.$mode.out" "$OUT/$engine.$mode.out"
        if [ "$engine" = jit ]; then grep -Eq 'cached_tests=[1-9]' "$OUT/$engine.$mode.err"; fi
        echo "PASS cached access $engine mode=$mode"
    done
done
# Sample only execution engines with precise native instruction restart.
# The interpreter's asynchronous-state limitations are covered by signals.sh.
sample_run() {
    name=$1; shift
    # Rosetta can deliver no sample in the selected cached-path intervals; retry only lack of coverage, never lost edits.
    for attempt in 1 2 3 4; do
        if timeout -s KILL "$T" "$@" 3 100000000 >"$OUT/$name.signal.out" 2>"$OUT/$name.signal.$attempt.err"; then return 0; fi
        if ! grep -qx 'sampled cached-path edits=0 tag_edits=0 lost=0' "$OUT/$name.signal.$attempt.err"; then
            cat "$OUT/$name.signal.$attempt.err"; return 1
        fi
    done
    echo "FAIL $name: no signal sample in cached path"; return 1
}
sample_run native "$OUT/access.arm64"
for engine in jit aot; do
    if [ "$engine" = jit ]; then set -- env HAO_NO_AOT=1 "$HAO"; else set -- env HAO_CACHE="$OUT/aot" "$HAO"; fi
    sample_run "$engine" "$@" "$OUT/access.arm64e"
    cmp "$OUT/native.signal.out" "$OUT/$engine.signal.out"
    echo "PASS cached access $engine signal edits"
done
