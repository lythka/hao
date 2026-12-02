#!/bin/sh
# Interface-unit records made outside the runtime's own tables (tests/guest/ifunitspot.tsv: IOKit functions from
# SDK headers no umbrella header includes, checked against both binaries; WebKit SPI typed from both slices' code),
# against native arm64. The records are written as units keyed by the host's x86_64 libraries (their LC_UUIDs in
# the x86_64 shared cache hao binds to), so the calls go through those plans: seven pointer arguments and a double
# (one on the SysV stack), guest callbacks named by the argument masks, scalar SPI results, and CoreFoundation and
# CoreGraphics functions with aggregates the register bridge misplaces (kind A records; wrong without them). Every hao run (JIT,
# --interp, AOT) must load both units, bind the records, and print what native arm64 prints.
#   OUT=dir HAO=build/hao [T=60] tests/guest/ifunitspot.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-ifunitspot)}
HAO=${HAO:-$repo/build/hao}
T=${T:-60}
OUT=$(printf '%s' "$OUT" | tr -s /)
rm -rf "$OUT"
mkdir -p "$OUT/if" "$OUT/aot"
chmod 755 "$OUT" "$OUT/if"
chmod 700 "$OUT/aot"
set -e
for a in arm64 arm64e; do
    clang -arch $a -O1 -o "$OUT/ifunitspot.$a" "$here/ifunitspot.c" -framework IOKit -framework CoreFoundation -framework CoreGraphics -framework WebKit
    codesign -s - -f "$OUT/ifunitspot.$a" 2>/dev/null
done
CACHE=
for c in /System/Volumes/Preboot/Cryptexes/Rosetta/System/Library/dyld/dyld_shared_cache_x86_64 \
         /System/Library/dyld/dyld_shared_cache_x86_64 \
         /System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/dyld_shared_cache_x86_64; do
    [ -f "$c" ] && { CACHE=$c; break; }
done
[ -n "$CACHE" ] || { echo "ifunitspot: no x86_64 shared cache on this host"; exit 1; }
# one unit per library: its UUID from the cache, its records from the TSV
python3 -I - "$repo/tools" "$CACHE" "$here/ifunitspot.tsv" "$OUT/if" <<'EOF'
import os, subprocess, sys
tools, cache, tsv, out = sys.argv[1:5]
sys.path.insert(0, tools)
import hao_macho
c = hao_macho.Cache(cache)
by = {}
for line in open(tsv):
    if line.startswith('#') or not line.strip(): continue
    lib, rec = line.rstrip('\n').split('\t', 1)
    by.setdefault(lib, []).append(rec + '\n')
for lib, recs in sorted(by.items()):
    u = c.image(lib).uuid.lower()
    t = os.path.join(out, u + '.tsv')
    open(t, 'w').writelines(recs)
    subprocess.run([sys.executable, '-I', os.path.join(tools, 'hao_ifunit.py'), 'write', os.path.join(out, u), '--uuid', u, t],
                   check=True)
    os.unlink(t)
    os.chmod(os.path.join(out, u), 0o644)
    print('%s %s %d' % (u, lib, len(recs)))
EOF
HAO_IF_DIR="$OUT/if" timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/ifunitspot.arm64e" >/dev/null 2>&1
set +e
fail=0
timeout -s KILL "$T" "$OUT/ifunitspot.arm64" >"$OUT/native.out" 2>"$OUT/native.err"
rc=$?
echo "native   rc=$rc lines=$(wc -l <"$OUT/native.out" | tr -d ' ')"
[ $rc = 0 ] || fail=1
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    HAO_IF_DIR="$OUT/if" HAO_BRIDGE_STATS=1 HAO_VERBOSE=1 timeout -s KILL "$T" "$@" "$OUT/ifunitspot.arm64e" \
        >"$OUT/$mode.out" 2>"$OUT/$mode.err"
    rc=$?
    if [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/$mode.out"; then r=SAME; else r=DIFF; fail=1; fi
    n=$(grep -c "interface unit .*: [0-9]* records" "$OUT/$mode.err")
    [ "$n" = 4 ] || { r="$r (units loaded: $n of 4)"; fail=1; }
    u=$(grep -o 'unit=[0-9]*' "$OUT/$mode.err" | head -1)
    [ "$u" = "unit=12" ] || { r="$r (bound by units: ${u:-none}, expected unit=12)"; fail=1; }
    echo "$mode $(printf '%-6s' '') rc=$rc $r"
    [ "$r" = SAME ] || diff "$OUT/native.out" "$OUT/$mode.out" | sed 's/^/    /'
done
[ $fail = 0 ] && echo "ifunitspot: PASS" || echo "ifunitspot: FAIL"
exit $fail
