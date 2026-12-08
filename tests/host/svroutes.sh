#!/bin/sh
# Normal builds prove the diagnostic entry is absent; VALUE_PROFILE builds
# additionally verify route counts, concurrent updates, resets and saturation.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
LIB=$(cd "${LIB:-${B:-$repo/build}}" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svroutes)}
mkdir -p "$OUT"
xcrun swiftc -O -target x86_64-apple-macos27.0 -o "$OUT/svroutes" "$here/svroutes.swift"
codesign -s - -f "$OUT/svroutes" 2>/dev/null
HAO_METADATA_COUNT=1 timeout -s KILL 120 "$OUT/svroutes" "$LIB/libhao.dylib" "$OUT" >"$OUT/out" 2>"$OUT/err" || {
    cat "$OUT/out" "$OUT/err"; exit 1;
}
cat "$OUT/out"
if grep -q 'profiling excluded' "$OUT/out"; then exit 0; fi
python3 - "$OUT" <<'CHECK'
import json, pathlib, re, sys
root = pathlib.Path(sys.argv[1])
def read(name):
    lines = (root / name).read_text().splitlines()
    drops = int(re.fullmatch(r'hao-value-routes: dropped=(\d+) timing=inclusive-certification', lines[0])[1])
    rows = [json.loads(s.removeprefix('hao-value-route ')) for s in lines[1:]]
    assert all(r['v'] == 1 and r['ms'] >= 0 and r['retries'] == 0 and r['failed'] == 0
               and r['patched'] == r['patches'] and r['type'] == r['root'] for r in rows), rows
    return drops, rows
lost, rows = read('first')
assert lost == 0 and sum(r['calls'] for r in rows) == 414
assert sum(r['patched'] for r in rows) == 2 and sum(r['patches'] for r in rows) == 2
assert sum(r['calls'] for r in rows if r['mode'] & (1 << 17)) >= 12
assert sum(r['calls'] for r in rows if r['mode'] & 8) == 6
assert sum(r['calls'] for r in rows if r['mode'] & 4) == 408
assert all(r['callee']['resolved'] and not r['caller']['resolved'] for r in rows)
assert read('empty') == (0, []) and read('child-empty') == (0, [])
assert sum(r['calls'] for r in read('child')[1]) == 1
lost, rows = read('full')
assert lost > 0 and lost + sum(r['calls'] for r in rows) == 17000
assert len(rows) <= 16384 and read('after-full') == (0, [])
facts = (root / 'enum-facts').read_text().splitlines()
def made(name):
    for line in facts:
        m = re.fullmatch(r'hao-enum-facts: %s made (\d+) \((\d+) hold, (\d+) do not\) in [0-9.]+ ms, '
                         r'answered from facts (\d+), without facts \(unresolved\) (\d+)' % name, line)
        if m: return tuple(map(int, m.groups()))
    raise AssertionError((name, facts))
assert made('case-table') == (1, 1, 0, 2, 0), facts
assert made('single-payload') == (1, 1, 0, 2, 0), facts
assert (root / 'enum-after').read_text() == ''
print('svroutes: PASS accounting, concurrency, fork reset, bounded drops, enum layout facts')
CHECK
