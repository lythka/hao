#!/bin/sh
# Mac Catalyst UIKit C functions through interface-unit records (tests/guest/catunits.tsv: generated records,
# Mac Catalyst SDK headers checked against both binaries), against native arm64. The program is a Catalyst process
# (an embedded stub, tools/hao-embed --host-test, run with arch -x86_64), so hao binds the native x86_64 iOSSupport
# UIKitCore; the records are written as a unit keyed by that library's LC_UUID in the host's x86_64 shared cache.
# With the unit every hao run (JIT, --interp, AOT) must print what native arm64 prints, with all records bound at
# their addresses; without it UIRectFill's CGRect (v0-v3 on arm64, memory on x86_64) must arrive wrong (the case
# the unit exists for).
#   OUT=dir B=build [T=120] tests/guest/catunits.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-catunits)}
B=${B:-$repo/build}
HAO=${HAO:-$B/hao}
T=${T:-120}
OUT=$(printf '%s' "$OUT" | tr -s /)
rm -rf "$OUT"
mkdir -p "$OUT/if" "$OUT/aot"
chmod 755 "$OUT" "$OUT/if"
chmod 700 "$OUT/aot"
cd "$OUT" || exit 2
set -e
SDK=$(xcrun --show-sdk-path)
for a in arm64 arm64e; do
    clang -target $a-apple-ios27.0-macabi -iframework "$SDK/System/iOSSupport/System/Library/Frameworks" \
        -isystem "$SDK/System/iOSSupport/usr/include" -F "$SDK/System/iOSSupport/System/Library/Frameworks" \
        -fobjc-arc -O1 -o catunits.$a "$here/catunits.m" -framework UIKit -framework CoreGraphics -framework Foundation
    codesign -s - -f catunits.$a 2>/dev/null
done
mkdir emb
python3 -I "$repo/tools/hao-embed" --host-test --stub "$B/hao-stub" -o emb catunits.arm64e >embed.log 2>&1
CACHE=
for c in /System/Volumes/Preboot/Cryptexes/Rosetta/System/Library/dyld/dyld_shared_cache_x86_64 \
         /System/Library/dyld/dyld_shared_cache_x86_64 \
         /System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/dyld_shared_cache_x86_64; do
    [ -f "$c" ] && { CACHE=$c; break; }
done
[ -n "$CACHE" ] || { echo "catunits: no x86_64 shared cache on this host"; exit 1; }
N=$(python3 -I - "$repo/tools" "$CACHE" "$here/catunits.tsv" "$OUT/if" <<'EOF'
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
    print(len(recs))
EOF
)
HAO_IF_DIR="$OUT/if" timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/emb/catunits.arm64e" >aotgen.out 2>&1
set +e
fail=0
timeout -s KILL "$T" ./catunits.arm64 >native.out 2>native.err
rc=$?
echo "native   rc=$rc lines=$(wc -l <native.out | tr -d ' ')"
[ $rc = 0 ] || fail=1
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 ;;
    interp) set -- env HAO_NO_AOT=1 HAO_INTERP=1 ;;
    aot) set -- env HAO_CACHE="$OUT/aot" ;;
    esac
    HAO_IF_DIR="$OUT/if" HAO_VERBOSE=1 timeout -s KILL "$T" "$@" arch -x86_64 ./emb/catunits.arm64e >$mode.out 2>$mode.err
    rc=$?
    if [ $rc = 0 ] && cmp -s native.out $mode.out; then r=SAME; else r=DIFF; fail=1; fi
    grep -q "interface unit .*UIKitCore): $N records, $N at their addresses" $mode.err || { r="$r (unit not loaded)"; fail=1; }
    if [ $mode = aot ] && ! grep -q "AOT cache .* loaded" $mode.err; then r="$r (AOT cache not loaded)"; fail=1; fi
    echo "$mode $(printf '%-6s' '') rc=$rc $r"
    [ "$r" = SAME ] || diff native.out $mode.out | sed 's/^/    /'
done
# Without the unit the rectangle reaches UIKit as garbage: nothing is filled (the test's control).
HAO_NO_IFUNITS=1 HAO_NO_AOT=1 timeout -s KILL "$T" arch -x86_64 ./emb/catunits.arm64e >nounit.out 2>nounit.err
if grep -q "^after UIRectFill(2,3,5,4): 20 of 192" nounit.out; then echo "control: UIRectFill right without the unit"; fail=1
else echo "control: without the unit $(grep '^after UIRectFill(2' nounit.out)"; fi
[ $fail = 0 ] && echo "catunits: PASS" || echo "catunits: FAIL"
exit $fail
