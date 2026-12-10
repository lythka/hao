#!/bin/sh
# Strict canaries (test switch HAO_STRICT, a TEST_SWITCHES build only; src/loader/runtime.c hao_strict_failure): each
# report hao makes and then continues past also counts as a strict failure, a "hao-strict v1" line after the
# report's own line and exit status 86 at exit().
#   - "unknown" (tests/guest/strict.c) calls a native helper with no description: by default the run equals
#     native arm64 and says nothing; under HAO_STRICT=1 the "bridge: UNKNOWN _sk_twice" line, then
#     kind=unknown-route for it, the same output, status 86.
#   - "mask" with a unit whose mask leaves sk_apply's callback slot out, under HAO_BRIDGE_CHECK=1: the
#     "bridge: CHECK _sk_apply" line in both runs; under HAO_STRICT=1 also kind=bridge-check, status 86.
#   - "gate" (tests/guest/strict.swift): an InlineArray beside a class reference through native tuple
#     witnesses, reported as not certified and passed as found: after its audit record, kind=swift-value with
#     that reason and the record's type key (its nearest named parent), status 86;
#     "swclean" (the same with Ints) is certified: no swift-value line.
#   - "clean" makes no native call: no line and status 0 under both, in JIT, --interp and AOT.
#   - HAO_STRICT=/abs/file: the same lines appended there, with pid= and exe=.
#   - The shipped build (SHIPPED, default build/hao, which make check builds first) ignores the switch: it
#     names it as ignored, runs "unknown" with status 0 and no hao-strict line, and its libhao has no
#     hao-strict text.
#   OUT=dir HAO=/abs/build-ts/hao [SHIPPED=/abs/build/hao] [T=60] tests/guest/strict.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-strict)}
HAO=${HAO:-$repo/build-ts/hao}
SHIPPED=${SHIPPED:-$repo/build/hao}
T=${T:-60}
# The helper library stays native (it has an ARM slice too), so its functions are reached through the bridge.
export HAO_NATIVE_APP_LIBS=1
unset HAO_STRICT HAO_BRIDGE_CHECK
mkdir -p "$OUT/if" && OUT=$(cd "$OUT" && pwd)
chmod 755 "$OUT" "$OUT/if"
clang -arch x86_64 -arch arm64 -arch arm64e -dynamiclib -O1 -install_name "$OUT/libsk.dylib" -o "$OUT/libsk.dylib" \
    "$here/strict_lib.c" || exit 2
codesign -s - -f "$OUT/libsk.dylib" 2>/dev/null
for a in arm64e arm64; do
    clang -arch $a -O1 -L"$OUT" -lsk -o "$OUT/strict.$a" "$here/strict.c" || exit 2
    xcrun swiftc -O -parse-as-library -target $a-apple-macos27.0 -o "$OUT/strictsw.$a" "$here/strict.swift" \
        2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/strict.$a" "$OUT/strictsw.$a" 2>/dev/null
done
U=$(python3 -I "$repo/tools/hao_ifunit.py" uuid "$OUT/libsk.dylib")
printf '# name class kind argmask resmask enc why\n_sk_apply\tEXACT\t-\t0x0\t-\t-\t-\n' >"$OUT/mask.tsv"
python3 -I "$repo/tools/hao_ifunit.py" write "$OUT/if/$U" --uuid "$U" "$OUT/mask.tsv" || exit 2
chmod 644 "$OUT/if/$U"
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/strict.arm64e" >"$OUT/aot.gen" 2>&1 || echo "strict: aot generation failed"
fail=0
prog() { case $1 in gate|swclean) echo strictsw ;; *) echo strict ;; esac; }
arg() { case $1 in swclean) echo clean ;; *) echo "$1" ;; esac; }
for part in clean unknown mask gate swclean; do
    timeout -s KILL "$T" "$OUT/$(prog $part).arm64" "$(arg $part)" >"$OUT/native.$part.out" 2>/dev/null; nrc=$?
    [ $nrc = 0 ] || { echo "$part native rc=$nrc"; fail=1; }
done
# run NAME PART [ENV...]: the guest under hao with ENV; NAME.out, NAME.err, and rc
run() {
    name=$1 part=$2; shift 2
    timeout -s KILL "$T" env HAO_NO_AOT=1 "$@" "$HAO" "$OUT/$(prog $part).arm64e" "$(arg $part)" \
        >"$OUT/$name.out" 2>"$OUT/$name.err"
    rc=$?
}
# expect NAME PART RC REPORT MARKER: status RC, output equal native, the report line (ERE, "" none) and, after it,
# the strict line (ERE, "" for no hao-strict line at all)
expect() {
    name=$1 part=$2 want=$3 report=$4 marker=$5 why=
    [ "$rc" = "$want" ] || why="$why rc=$rc (want $want)"
    cmp -s "$OUT/native.$part.out" "$OUT/$name.out" || why="$why output differs from native"
    if [ -n "$report" ] && ! grep -Eq "$report" "$OUT/$name.err"; then why="$why no report line"; fi
    if [ -z "$marker" ]; then
        ! grep -q 'hao-strict' "$OUT/$name.err" || why="$why unexpected hao-strict line"
    else
        r=$(grep -En "$report" "$OUT/$name.err" | head -1 | cut -d: -f1)
        m=$(grep -En "\]: hao-strict v1 $marker" "$OUT/$name.err" | head -1 | cut -d: -f1)
        if [ -z "$m" ]; then why="$why no strict line"
        elif [ -n "$r" ] && [ "$m" -le "$r" ]; then why="$why strict line before the report"; fi
        grep -Eq "\]: hao-strict v1 failures=[1-9][0-9]* exit=86$" "$OUT/$name.err" || why="$why no exit line"
    fi
    if [ -z "$why" ]; then r=PASS; else r="FAIL$why"; fail=1; fi
    printf '%-26s %s\n' "$name" "$r"
    [ -z "$why" ] || grep -v hao-schema "$OUT/$name.err" | tail -4 | cut -c1-240 | sed 's/^/    /'
}
unk='bridge: UNKNOWN _sk_twice .*first call'
chk="bridge: CHECK _sk_apply: argument slots 0x1 hold guest code addresses the plan's mask 0 skips"
audit='^hao-swift-audit .*"reason":"unresolved active representation'
sv='Swift value survey: not certified, passed as found \(report-only[^)]*\): unresolved active representation'
# no report: nothing under either setting, in every engine
for mode in jit interp aot; do
    case $mode in jit) e=HAO_NO_AOT=1 ;; interp) e=HAO_INTERP=1 ;; aot) e=HAO_CACHE=$OUT/aot ;; esac
    timeout -s KILL "$T" env $e "$HAO" "$OUT/strict.arm64e" clean >"$OUT/clean.$mode.out" 2>"$OUT/clean.$mode.err"; rc=$?
    expect clean.$mode clean 0 "" ""
    timeout -s KILL "$T" env $e HAO_STRICT=1 "$HAO" "$OUT/strict.arm64e" clean >"$OUT/clean.strict.$mode.out" \
        2>"$OUT/clean.strict.$mode.err"; rc=$?
    expect clean.strict.$mode clean 0 "" ""
done
# an UNKNOWN route: silent by default, a strict failure under the switch (JIT and --interp)
run unknown.default unknown; expect unknown.default unknown 0 "" ""
run unknown.strict unknown HAO_STRICT=1
expect unknown.strict unknown 86 "$unk" 'kind=unknown-route process="strict\.arm64e" key="_sk_twice" reason="route inferred from guest code"'
run unknown.strict.interp unknown HAO_STRICT=1 HAO_INTERP=1
expect unknown.strict.interp unknown 86 "$unk" 'kind=unknown-route process="strict\.arm64e" key="_sk_twice"'
# a HAO_BRIDGE_CHECK mismatch: reported in both, a strict failure only under the switch
run mask.check mask HAO_IF_DIR="$OUT/if" HAO_BRIDGE_CHECK=1; expect mask.check mask 0 "$chk" ""
run mask.strict mask HAO_IF_DIR="$OUT/if" HAO_BRIDGE_CHECK=1 HAO_STRICT=1
expect mask.strict mask 86 "$chk" 'kind=bridge-check process="strict\.arm64e" key="_sk_apply" reason="argument slots hold guest code addresses the plan.s mask skips"'
# an uncertified Swift value: reported in both, a strict failure only under the switch; a certified one is not
run gate.default gate; expect gate.default gate 0 "$sv" ""
run gate.strict gate HAO_STRICT=1
grep -Eq "$sv" "$OUT/gate.strict.err" || { echo "gate.strict: no report-only line"; fail=1; }
expect gate.strict gate 86 "$audit" 'kind=swift-value process="strictsw\.arm64e" key="s11InlineArrayVy\$1_8strictsw1CCG" reason="unresolved active representation'
run swclean.strict swclean HAO_STRICT=1
if [ "$rc" != 124 ] && cmp -s "$OUT/native.swclean.out" "$OUT/swclean.strict.out" && ! grep -q 'kind=swift-value' "$OUT/swclean.strict.err" &&
   ! grep -q 'not certified' "$OUT/swclean.strict.err"; then r=PASS; else r=FAIL; fail=1; fi
printf '%-26s %s (rc=%s: unknown routes only)\n' swclean.strict "$r" "$rc"
# HAO_STRICT=/abs/file: every strict line appended there too, with the guest
rm -f "$OUT/strict.log"
run unknown.file unknown HAO_STRICT="$OUT/strict.log"
real=$(cd "$OUT" && pwd -P)   # the guest's path as hao resolved it
if [ "$rc" = 86 ] && grep -q "^hao-strict v1 kind=unknown-route process=\"strict.arm64e\" key=\"_sk_twice\" .* pid=[0-9]* exe=\"$real/strict.arm64e\"$" "$OUT/strict.log" &&
   [ "$(grep -c 'hao-strict v1 kind=' "$OUT/strict.log")" = "$(grep -c '\]: hao-strict v1 kind=' "$OUT/unknown.file.err")" ]
then r=PASS; else r=FAIL; fail=1; fi
printf '%-26s %s\n' unknown.file "$r"
# the shipped build: not read, not built in
if [ ! -x "$SHIPPED" ]; then
    echo "shipped: FAIL no shipped build at $SHIPPED (run make)"; fail=1
else
    timeout -s KILL "$T" env HAO_NO_AOT=1 HAO_STRICT=1 "$SHIPPED" "$OUT/strict.arm64e" unknown >"$OUT/shipped.out" 2>"$OUT/shipped.err"; rc=$?
    if [ "$rc" = 0 ] && cmp -s "$OUT/native.unknown.out" "$OUT/shipped.out" && grep -q '^hao: HAO_STRICT ignored' "$OUT/shipped.err" &&
       ! grep -q 'hao-strict' "$OUT/shipped.err" && ! strings -a "$(dirname "$SHIPPED")/libhao.dylib" | grep -q 'hao-strict'
    then r=PASS; else r=FAIL; fail=1; fi
    printf '%-26s %s (rc=%s)\n' shipped.ignored "$r" "$rc"
fi
[ $fail = 0 ] && echo "strict: PASS" || echo "strict: FAIL"
exit $fail
