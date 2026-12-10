#!/bin/sh
# The vector differential test must reject independently broken SIMD integer
# translations. Mutate private source copies, never the checkout or runtime.
# OUT=dir [T=120] tests/aot/integer_mutations.sh
set -eu
repo=$(cd "$(dirname "$0")/../.." && pwd)
cd "$repo"
OUT=${OUT:-$(mktemp -d -t hao-integer-mutations)}
B=${B:-$repo/build}
T=${T:-240}
mkdir -p "$OUT"
make B="$B" "$B/libhaocore.a" "$B/translate/stubs_oracle.o" >/dev/null
python3 - "$OUT" <<'PY'
from pathlib import Path
import sys
s = Path('src/translate/jit.c').read_text()
mutations = {
    'tail-qc': ('vconst(t, 4, 1u << 27, false);', 'vconst(t, 4, 0, false);'),
    'tail-wide-half': ('if (!(op == 1 || op == 3)) vwiden(t, 0, size, U, Q);', 'vwiden(t, 0, size, U, Q);'),
    'addv-width': ('P(padd[size], 0, 1);                                  /* ADDV lane width */', 'P(padd[0], 0, 1);'),
    'zip-order': ('unpack[size] + (op == 7 && Q ?', 'unpack[size] + (op == 3 && Q ?'),
}
Path(sys.argv[1], 'jit-control.c').write_text(s)
for name, (old, new) in mutations.items():
    assert s.count(old) == 1, (name, s.count(old))
    Path(sys.argv[1], 'jit-' + name + '.c').write_text(s.replace(old, new))
PY
for mutation in control zip-order addv-width tail-qc tail-wide-half; do
    clang -arch x86_64 -march=x86-64-v2 -std=gnu11 -O2 -Iinclude -Isrc -Isrc/translate -Isrc/gen \
        -Da64_exec_helper=jit_vector_helper -c "$OUT/jit-$mutation.c" -o "$OUT/jit-$mutation.o"
    clang -arch x86_64 -march=x86-64-v2 -std=gnu11 -O2 -Iinclude -Isrc -Isrc/translate -Isrc/gen \
        tests/aot/jit_vector.c "$OUT/jit-$mutation.o" "$B/translate/stubs_oracle.o" "$B/libhaocore.a" -o "$OUT/$mutation"
    codesign -s - -f "$OUT/$mutation" 2>/dev/null
    set +e
    HAO_VECTOR_FAIL_FAST=1 timeout -s KILL "$T" "$OUT/$mutation" >"$OUT/$mutation.log" 2>&1
    rc=$?
    set -e
    if [ "$mutation" = control ]; then
        if [ "$rc" != 0 ] || ! grep -q ', 0 mismatches$' "$OUT/$mutation.log"; then
            echo "FAIL: unmutated control (rc=$rc)"; exit 1
        fi
        echo "PASS: unmutated control"; continue
    fi
    if [ "$rc" != 1 ] || ! grep -q '^MISMATCH ' "$OUT/$mutation.log"; then
        echo "FAIL: $mutation was not caught by a result/state or admission mismatch (rc=$rc)"
        exit 1
    fi
    echo "PASS: $mutation detected"
    tail -1 "$OUT/$mutation.log"
done
