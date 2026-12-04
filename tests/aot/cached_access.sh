#!/bin/bash
# Cached null/tag pairs with immutable mapped text and recorded guest PC ranges.
set -eu
: "${OUT:?}" "${B:?}"
repo=$(cd "$(dirname "$0")/../.." && pwd)
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd -P)
cache=$(mktemp -d "$OUT/cache.XXXXXX")
for arch in arm64 arm64e; do
    clang -arch "$arch" -O1 "$repo/tests/guest/cached_access.c" -o "$cache/access.$arch"
    codesign -s - -f "$cache/access.$arch"
done
timeout -s KILL 120 "$B/hao" --aot --mapped-input --cache "$cache" "$cache/access.arm64e"
python3.14 -I "$repo/tools/hao-aot-mapped" "$cache"/*.unsigned
python3.14 -I - "$cache" <<'PY'
from pathlib import Path
import sys
p=Path(sys.argv[1]); f,=p.glob('*.aot9.sha256')
(p/'pins').write_bytes(bytes.fromhex(f.name[:32])+f.read_bytes())
PY
clang -arch x86_64 "$repo/src/front/cli.c" -L"$B" -lhao -lhao_identity \
    -Wl,-sectcreate,__TEXT,__hao_aot_trial,"$cache/pins" -Wl,-rpath,"$B" -o "$cache/runner"
codesign -s - -f --entitlements "$repo/tools/hao.entitlements" "$cache/runner"
for mode in 0 1 2; do
    timeout -s KILL 60 "$cache/access.arm64" "$mode" 100000 >"$cache/native.$mode.out"
    timeout -s KILL 60 env HAO_CACHE="$cache" HAO_AOT_MAPPED=1 HAO_VERBOSE=1 \
        "$cache/runner" --stats "$cache/access.arm64e" "$mode" 100000 >"$cache/mapped.$mode.out" 2>"$cache/mapped.$mode.err"
    cmp "$cache/native.$mode.out" "$cache/mapped.$mode.out"
    grep -q 'mapped AOT text loaded' "$cache/mapped.$mode.err"
    grep -Eq 'mapped_lookups=[1-9]' "$cache/mapped.$mode.err"
    echo "PASS mapped cached access mode=$mode"
done
for attempt in 1 2 3 4; do
    rc=0
    timeout -s KILL 60 env HAO_CACHE="$cache" HAO_AOT_MAPPED=1 HAO_VERBOSE=1 \
        "$cache/runner" --stats "$cache/access.arm64e" 3 100000000 >"$cache/signal.out" 2>"$cache/signal.$attempt.err" || rc=$?
    if [ "$rc" = 0 ]; then
        grep -q 'cached access: signal register edits preserved' "$cache/signal.out"
        grep -q 'mapped AOT text loaded' "$cache/signal.$attempt.err"
        grep -Eq 'mapped_locates=[1-9]' "$cache/signal.$attempt.err"
        echo 'PASS mapped cached access signal edits and PC recovery'; exit 0
    fi
    grep -qx 'sampled cached-path edits=0 tag_edits=0 lost=0' "$cache/signal.$attempt.err" || { cat "$cache/signal.$attempt.err"; exit 1; }
done
echo 'FAIL mapped cached access: no signal sample'; exit 1
