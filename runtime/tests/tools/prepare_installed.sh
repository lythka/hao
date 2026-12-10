#!/bin/bash
# tools/hao-prepare-installed in a test root (unprivileged: --root, --state), with Apple's /usr/bin/true and
# /bin/sleep (their arm64e slices) as installed developer tools:
#  - --only prepares exactly the named programs: each file becomes the embedded program in place (same mode),
#    runs with the original's output, and its row in installed-identities answers `anchor apple` through
#    src/loader/code_identity.c as the stub-identities rows do (tests/tools/codeid.sh's codeid_test);
#  - refused: an ad hoc signed program (not Apple's), a hard-linked file, a path outside the developer roots;
#  - without --only or --all, a program without entitlements a routed program loses is left alone;
#  - a program changed after preparation loses its row and is prepared again; --check, --revert --every puts the
#    original bytes back and empties the list.
#   OUT=dir [B=build] tests/tools/prepare_installed.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-pkgtest-prepinst)}
B=${B:-$repo/build}
fails=0
pass() { echo "PASS $*"; }
bad() { echo "FAIL $*"; fails=$((fails + 1)); }
rm -rf "$OUT"; mkdir -p "$OUT" && chmod 755 "$OUT" || exit 2
OUT=$(cd "$OUT" && pwd -P)
cd "$OUT" || exit 2
clang -arch x86_64 -O1 -Wall -DHAO_TEST_SWITCHES -I"$repo/include" -framework Security -framework CoreFoundation \
    -o codeid_test "$here/codeid_test.c" "$repo/src/loader/code_identity.c" "$repo/src/loader/idlist.c" && codesign -s - -f codeid_test 2>/dev/null || exit 2
R=$OUT/root DEV=$R/Library/Developer/bin XC="$R/Applications/Xcode-t.app/Contents/MacOS"
mkdir -p "$DEV" "$XC" "$R/usr/bin" L && chmod 755 L
lipo /usr/bin/true -thin arm64e -output "$DEV/true" && lipo /bin/sleep -thin arm64e -output "$XC/sleep" &&
cp "$DEV/true" "$R/usr/bin/true" && cp "$DEV/true" "$DEV/linked" && ln "$DEV/linked" "$DEV/linked2" &&
printf 'int main(void){return 0;}\n' > adhoc.c && clang -arch arm64e -o "$DEV/adhoc" adhoc.c && codesign -s - -f "$DEV/adhoc" 2>/dev/null || exit 2
chmod 755 "$DEV/true" "$XC/sleep"
ORIG_TRUE=$(shasum -a 256 "$DEV/true" | cut -c1-64)
P() { python3 "$repo/tools/hao-prepare-installed" --root "$R" --state "$OUT/L/installed" "$@"; }

out=$(P --stub "$B/hao-stub" --host-test 2>&1)
if ! grep -q '^ok' <<<"$out" && [ "$(shasum -a 256 "$DEV/true" | cut -c1-64)" = "$ORIG_TRUE" ]; then
    pass "default selection leaves programs without entitlements alone"
else bad "default selection: $out"; fi

out=$(P --stub "$B/hao-stub" --host-test --only "$DEV/true" --only "$XC/sleep" --only "$DEV/adhoc" --only "$DEV/linked" \
        --only "$R/usr/bin/true" 2>&1); rc=$?
grep -q "^ok	Library/Developer/bin/true" <<<"$out" && grep -q "^ok	Applications/Xcode-t.app/Contents/MacOS/sleep" <<<"$out" &&
    pass "--only prepares Apple's programs in both roots" || bad "prepare: $out"
grep -q "^refused	Library/Developer/bin/adhoc	not Apple's" <<<"$out" && pass "an ad hoc program is refused" || bad "ad hoc: $out"
grep -q "^refused	Library/Developer/bin/linked	hard-linked" <<<"$out" && pass "a hard-linked file is refused" || bad "hard link: $out"
grep -q "^refused	usr/bin/true	not under" <<<"$out" && pass "a path outside the developer roots is refused" || bad "outside: $out"
[ $rc = 1 ] && pass "refusals make the exit status 1" || bad "exit status $rc"
[ "$(stat -f %Lp "$DEV/true")" = 755 ] && [ "$(lipo -archs "$DEV/true" | tr ' ' '\n' | sort | tr '\n' ' ')" = "arm64e x86_64 " ] &&
    pass "the file is the embedded program, mode kept" || bad "file: $(lipo -archs "$DEV/true") $(stat -f %Lp "$DEV/true")"
arch -x86_64 "$DEV/true" && arch -x86_64 "$XC/sleep" 0 && pass "the embedded programs run" || bad "the embedded programs do not run"
rows=$(grep -vc '^#' L/installed/installed-identities)
grep -q "  arm64e  ${R#/}/Library/Developer/bin/true$" L/installed/installed-identities && [ "$rows" = 2 ] &&
    pass "installed-identities lists the two programs by their path from /" || bad "list: $(cat L/installed/installed-identities)"
AA='anchor apple' ok='original=-67050 decided=0 errors=cleared'
got=$(CODEID_INSTALLED_ROOT="$R" ./codeid_test "$OUT/L" static "$DEV/true" x86_64 "identifier \"com.apple.true\" and $AA")
[ "$got" = "$ok" ] && pass "the listed stub satisfies its Apple program's requirement" || bad "codeid: $got"
got=$(CODEID_INSTALLED_ROOT="$R" ./codeid_test "$OUT/L" static "$XC/sleep" x86_64 "$AA")
[ "$got" = "$ok" ] && pass "the Xcode application's stub too" || bad "codeid sleep: $got"
P --check >check.log && pass "--check: both current" || bad "--check: $(cat check.log)"

# an update: the file is replaced; its row goes and the next run prepares it again
cp "$R/usr/bin/true" "$DEV/true.new" && mv "$DEV/true.new" "$DEV/true"
P --check >check2.log; grep -q "^stale	Library/Developer/bin/true" check2.log && pass "--check: a replaced file is stale" || bad "stale: $(cat check2.log)"
out=$(P --stub "$B/hao-stub" --host-test --only "$DEV/true" 2>&1)
grep -q "^changed	Library/Developer/bin/true" <<<"$out" && grep -q "^ok	Library/Developer/bin/true" <<<"$out" &&
    pass "a replaced file loses its row and is prepared again" || bad "update: $out"

out=$(P --revert --every 2>&1)
[ "$(shasum -a 256 "$DEV/true" | cut -c1-64)" = "$ORIG_TRUE" ] && [ "$(lipo -archs "$XC/sleep")" = arm64e ] &&
    [ "$(grep -vc '^#' L/installed/installed-identities)" = 0 ] &&
    pass "--revert --every puts the originals back and empties the list" || bad "revert: $out"

echo "prepare_installed: $fails failed"
exit $((fails > 0))
