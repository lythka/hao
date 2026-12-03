#!/bin/sh
# Swift metadata recorded and replayed (src/mdreplay.c): tests/guest/mdreplay.swift, SwiftUI views over guest types
# copied through generic code (generic structs, parameter packs, resilient non-generic types, witness tables the
# runtime builds), run once with HAO_METADATA_RECORD; its lines become <UUID>.mdreplay in a private directory
# (HAO_MDREPLAY_DIR, TEST_SWITCHES builds); the next run replays it before main. The replay must place every
# record (no "?" line), make every one, and leave the program no metadata to build (HAO_METADATA_COUNT "built
# 0" once the replay is done: the program waits for it), with output equal to native arm64. A replay that did
# not finish (its marker left behind) is not replayed again.
#   OUT=dir HAO=/abs/build-ts/hao [T=120] tests/guest/mdreplay.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-mdreplay)}
HAO=${HAO:-$repo/build-ts/hao}
T=${T:-120}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    xcrun swiftc -O -module-name mdreplay -target $a-apple-macos27.0 -o "$OUT/mdreplay.$a" "$here/mdreplay.swift" \
        2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/mdreplay.$a" 2>/dev/null
done
fail=0
timeout -s KILL "$T" "$OUT/mdreplay.arm64" 50 | sed 's/ns=.*//' >"$OUT/native.out" || { echo "native failed"; exit 2; }
HAO_NO_AOT=1 HAO_METADATA_RECORD=1 timeout -s KILL "$T" "$HAO" "$OUT/mdreplay.arm64e" 50 >/dev/null 2>"$OUT/record.err" || { echo "record run failed"; fail=1; }
records=$(grep -c 'hao-mdr R' "$OUT/record.err"); unplaced=$(grep -c 'hao-mdr R .* ?' "$OUT/record.err")
uuid=$(grep 'hao-mdr I [0-9]* g ' "$OUT/record.err" | grep '/mdreplay.arm64e$' | awk '{print $6}')
[ "$records" -gt 10 ] && [ "$unplaced" = 0 ] && [ -n "$uuid" ] || { echo "record: $records records, $unplaced not placed, uuid '$uuid'"; fail=1; }
rm -rf "$OUT/dir"; mkdir -m 755 "$OUT/dir"
grep 'hao-mdr [ICR] ' "$OUT/record.err" | sed 's/.*hao-mdr //' >"$OUT/dir/$uuid.mdreplay"
tmp=$(getconf DARWIN_USER_TEMP_DIR); rm -f "${tmp}hao-mdreplay-$uuid.mdreplay.running"
HAO_NO_AOT=1 HAO_MDREPLAY_DIR="$OUT/dir" HAO_MDREPLAY_WAIT=1 HAO_METADATA_COUNT=1 HAO_VERBOSE=1 timeout -s KILL "$T" "$HAO" "$OUT/mdreplay.arm64e" 50 \
    >"$OUT/replay.out" 2>"$OUT/replay.err" || { echo "replay run failed"; fail=1; }
sed -i '' 's/ns=.*//' "$OUT/replay.out"
made=$(sed -n "s/.*mdreplay: .*: \\([0-9]*\\) made, \\([0-9]*\\) skipped.*/\\1 \\2/p" "$OUT/replay.err")
built=$(sed -n 's/.*hao-metadata: report .*built \([0-9]*\),.*/\1/p' "$OUT/replay.err" | tail -1)
[ "$made" = "$records 0" ] || { echo "replay: made/skipped '$made', $records records"; fail=1; }
[ "$built" = 0 ] || { echo "replay: the program still built $built metadata"; fail=1; }
cmp -s "$OUT/native.out" "$OUT/replay.out" || { echo "output differs from native"; diff "$OUT/native.out" "$OUT/replay.out" | head -4; fail=1; }
# the crash-loop guard: a marker of this file (as a replay that never finished leaves it) stops the replay
stamp=$(stat -f '%z %m' "$OUT/dir/$uuid.mdreplay"); printf '%s' "$stamp" >"${tmp}hao-mdreplay-$uuid.mdreplay.running"
HAO_NO_AOT=1 HAO_MDREPLAY_DIR="$OUT/dir" HAO_VERBOSE=1 timeout -s KILL "$T" "$HAO" "$OUT/mdreplay.arm64e" 5 >/dev/null 2>"$OUT/guard.err"
grep -q 'not replayed: its last replay did not finish' "$OUT/guard.err" || { echo "the guard did not stop the replay"; fail=1; }
rm -f "${tmp}hao-mdreplay-$uuid.mdreplay.running"
[ $fail = 0 ] && echo "mdreplay: PASS ($records records)" || echo "mdreplay: FAIL"
exit $fail
