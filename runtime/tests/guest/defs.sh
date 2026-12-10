#!/bin/sh
# Definitions files (src/aot/defs.c, hao/defs.h): boundary definitions installed as a file, without a new libhao.
# Under the test switch HAO_DEFS_DIR=DIR (a TEST_SWITCHES build) definitions files come from DIR/base and DIR/update, the
# user's own directories, under the system directories' mode, ACL and symlink rules.
#   objc-enum: with HAO_OBJC_ENUM_HIDE=_MKUILabel,NSTextField (the compiled rows of _MKUILabel and of the NSTextField
#              it inherits from left out) a guest's text alignment reaches _MKUILabel swapped (tests/guest/labelalign.m); a definitions file holding the two rows makes
#              it equal to native arm64 again, under JIT, --interp and AOT.
#   walk:      a definitions file's SAME row for InlineArray<2, Int> (tests/guest/svfacts.swift) with a require of the loaded
#              libswiftCore's LC_UUID and the live layout passes the value as native does, under JIT, --interp and
#              AOT; with another UUID, or another layout, the row is not used and the value is refused.
#   call:      tests/guest/swiftcallcb.sh's call map rows and the walk row of their value type (require, layout,
#              override) as a definitions file: native arm64 output under JIT, --interp and AOT; without the definitions file it differs.
#   ifunit:    an interface unit carried in the definitions file types a native library that has no unit file
#              (tests/guest/bridgeunit_gen.py); a unit file of the same UUID wins over the definitions file's.
#   tables:    the update's tables replace the baseline's a table at a time, and only with a higher version.
#   refusals:  wrong build, bad sha256, group-writable file, group-writable directory, symlink, unsupported
#              format: each is one "definitions file ... refused" line, and the behaviour is that of no definitions file.
#   check:     hao --defs-check exit codes (0 accepted, 1 refused, 2 usage), its row counts, the owner rule, a
#              temporary name (.NAME.part) accepted by content; in a directory only <build>-<version>.haodefs
#              naming its header is loaded (a .part file is not); hao --defs-formats prints 1.
#   OUT=dir HAO=/abs/build-ts/hao [T=60] tests/guest/defs.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-defs)}
HAO=${HAO:-$repo/build-ts/hao}
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd -P)
chmod 755 "$OUT"
B=$(sysctl -n kern.osversion)
fail=0
# mkdefs FILE BUILD VERSION BODY [FORMAT]: a definitions file of BODY's lines
mkdefs() {
    sum=$(shasum -a 256 <"$4" | cut -d' ' -f1)
    { printf 'hao-defs %s build=%s version=%s\n' "${5:-1}" "$2" "$3"; printf 'sha256 %s\n' "$sum"; cat "$4"; } >"$1"
    chmod 644 "$1"
}
# defsdir NAME: an empty DIR with base/ and update/
defsdir() { rm -rf "$OUT/defs/$1"; mkdir -p "$OUT/defs/$1/base" "$OUT/defs/$1/update"; chmod 755 "$OUT/defs" "$OUT/defs/$1" "$OUT/defs/$1/base" "$OUT/defs/$1/update"; echo "$OUT/defs/$1"; }
result() { # NAME OK(0/1) [detail]
    if [ "$2" = 0 ]; then echo "$1 PASS${3:+ $3}"; else echo "$1 FAIL${3:+ $3}"; fail=1; fi
}

# ---------------------------------------------------------------- objc-enum
for a in arm64e arm64; do
    clang -arch $a -O1 -fobjc-arc -Wno-deprecated-declarations -framework AppKit -framework PDFKit \
        -o "$OUT/labelalign.$a" "$here/labelalign.m" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/labelalign.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/labelalign.arm64e" >"$OUT/aot.gen" 2>&1 || echo "defs: aot generation failed"
timeout -s KILL "$T" "$OUT/labelalign.arm64" >"$OUT/native.out" 2>/dev/null || fail=1
grep -q missing "$OUT/native.out" && { echo "a class is missing: the test no longer measures this"; fail=1; }
cat >"$OUT/enum.txt" <<'E'
# the compiled table's _MKUILabel rows (src/gen/enumabi_gen.inc)
objc-enum _MKUILabel textAlignment 0 1
objc-enum _MKUILabel setTextAlignment: 2 1	# a tab, a comment
E
D=$(defsdir enum)
mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$OUT/enum.txt"
export HAO_OBJC_ENUM_HIDE=_MKUILabel,NSTextField
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$OUT/aot" "$HAO" ;;
    esac
    timeout -s KILL "$T" "$@" "$OUT/labelalign.arm64e" >"$OUT/hidden.$mode.out" 2>"$OUT/hidden.$mode.err"; rc=$?
    # without the rows, _MKUILabel's lines differ (center and right swapped), the others do not
    d=$(diff "$OUT/native.out" "$OUT/hidden.$mode.out" | grep '^>' | grep -vc '^> _MKUILabel')
    n=$(diff "$OUT/native.out" "$OUT/hidden.$mode.out" | grep -c '^> _MKUILabel')
    [ $rc = 0 ] && [ "$n" -gt 0 ] && [ "$d" = 0 ]; result "objc-enum nodefs $mode (swapped)" $? "($n lines)"
    HAO_DEFS_DIR=$D timeout -s KILL "$T" "$@" "$OUT/labelalign.arm64e" >"$OUT/defs.$mode.out" 2>"$OUT/defs.$mode.err"; rc=$?
    [ $rc = 0 ] && cmp -s "$OUT/native.out" "$OUT/defs.$mode.out" && ! grep -q 'definitions file' "$OUT/defs.$mode.err"
    result "objc-enum defs $mode (native)" $?
done
[ "$(grep -c '' "$OUT/hidden.jit.out")" -gt 0 ] || fail=1
# the definitions file's version and rows under -v
HAO_DEFS_DIR=$D HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" -v "$OUT/labelalign.arm64e" >/dev/null 2>"$OUT/verbose.err"
grep -q "definitions file $D/update/$B-1.haodefs: 2 objc-enum rows" "$OUT/verbose.err"; result "objc-enum verbose" $?

# ---------------------------------------------------------------- refusals (each: one line, behaviour of no definitions file)
refusal() { # NAME DIR WANT
    HAO_DEFS_DIR=$2 HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$OUT/labelalign.arm64e" >"$OUT/refuse.$1.out" 2>"$OUT/refuse.$1.err"; rc=$?
    n=$(grep -c 'definitions file' "$OUT/refuse.$1.err")
    [ $rc = 0 ] && [ "$n" = 1 ] && grep -q "definitions file .* refused: .*$3" "$OUT/refuse.$1.err" &&
        cmp -s "$OUT/hidden.jit.out" "$OUT/refuse.$1.out"
    result "refuse $1" $? "($n line: $(grep 'definitions file' "$OUT/refuse.$1.err" | sed 's/.*refused: //' | head -1))"
}
D=$(defsdir build); mkdefs "$D/update/$B-1.haodefs" "Z${B}X" 1 "$OUT/enum.txt"; refusal build "$D" "for build Z${B}X"
D=$(defsdir sha); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$OUT/enum.txt"
printf 'objc-enum _MKUILabel alignment 0 1\n' >>"$D/update/$B-1.haodefs"; refusal sha "$D" "sha256"
D=$(defsdir filemode); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$OUT/enum.txt"; chmod 664 "$D/update/$B-1.haodefs"
refusal filemode "$D" "writable by group or others"
D=$(defsdir dirmode); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$OUT/enum.txt"; chmod 775 "$D/update"
refusal dirmode "$D" "writable by group or others"
D=$(defsdir symlink); mkdefs "$OUT/defs/real.haodefs" "$B" 1 "$OUT/enum.txt"; ln -s "$OUT/defs/real.haodefs" "$D/update/$B-1.haodefs"
refusal symlink "$D" "is a symlink"
D=$(defsdir format); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$OUT/enum.txt" 2; refusal format "$D" "format 2"
# a definitions file named for another build is not this system's: no line, no rows
D=$(defsdir otherbuild); mkdefs "$D/update/Z${B}X-1.haodefs" "Z${B}X" 1 "$OUT/enum.txt"
HAO_DEFS_DIR=$D HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$OUT/labelalign.arm64e" >"$OUT/otherbuild.out" 2>"$OUT/otherbuild.err"
cmp -s "$OUT/hidden.jit.out" "$OUT/otherbuild.out" && ! grep -q 'definitions file' "$OUT/otherbuild.err"; result "other build ignored" $?
# a refused higher version leaves the next valid one in use
D=$(defsdir fallback); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$OUT/enum.txt"; mkdefs "$D/update/$B-2.haodefs" "$B" 2 "$OUT/enum.txt" 2
HAO_DEFS_DIR=$D HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$OUT/labelalign.arm64e" >"$OUT/fallback.out" 2>"$OUT/fallback.err"
cmp -s "$OUT/native.out" "$OUT/fallback.out" && [ "$(grep -c 'definitions file .*-2.haodefs refused' "$OUT/fallback.err")" = 1 ]
result "refused v2, v1 used" $?

# ---------------------------------------------------------------- tables: update over baseline
printf 'type K SAME\nrequire K /usr/lib/libhao_none.dylib 00000000000000000000000000000000\nlayout K 8 8 7 0\n' >"$OUT/walkonly.txt"
D=$(defsdir tables); mkdefs "$D/base/$B-1.haodefs" "$B" 1 "$OUT/enum.txt"; mkdefs "$D/update/$B-2.haodefs" "$B" 2 "$OUT/walkonly.txt"
HAO_DEFS_DIR=$D HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" -v "$OUT/labelalign.arm64e" >"$OUT/tables.out" 2>"$OUT/tables.err"
cmp -s "$OUT/native.out" "$OUT/tables.out" && grep -q "definitions file $D/base/$B-1.haodefs: 2 objc-enum rows" "$OUT/tables.err" &&
    grep -q "definitions file $D/update/$B-2.haodefs: 1 walk rows" "$OUT/tables.err"
result "baseline objc-enum, update walk" $?
D=$(defsdir stale); mkdefs "$D/base/$B-2.haodefs" "$B" 2 "$OUT/walkonly.txt"; mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$OUT/enum.txt"
HAO_DEFS_DIR=$D HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" -v "$OUT/labelalign.arm64e" >"$OUT/stale.out" 2>"$OUT/stale.err"
cmp -s "$OUT/hidden.jit.out" "$OUT/stale.out" && grep -q "version 1 is not above the baseline's 2: not used" "$OUT/stale.err"
result "update not above baseline unused" $?
unset HAO_OBJC_ENUM_HIDE

# ---------------------------------------------------------------- walk
export HAO_SWIFT_VALUE_STRICT=1
for a in arm64e arm64; do
    xcrun swiftc -O -parse-as-library -module-name svfacts -target $a-apple-macos27.0 -o "$OUT/svfacts.$a" \
        "$here/svfacts.swift" 2>"$OUT/swbuild.$a.err" || { cat "$OUT/swbuild.$a.err"; exit 2; }
    codesign -s - -f "$OUT/svfacts.$a" 2>/dev/null
done
rm -rf "$OUT/swaot"; mkdir -m 700 "$OUT/swaot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/swaot" "$OUT/svfacts.arm64e" >"$OUT/swaot.gen" 2>&1 || echo "defs: aot generation failed"
timeout -s KILL "$T" "$OUT/svfacts.arm64" same >"$OUT/native.same.out" 2>/dev/null || fail=1
cat >"$OUT/image_uuid.c" <<'C'
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <stdio.h>
#include <string.h>
int main(void) {
    const char *path = "/usr/lib/swift/libswiftCore.dylib";
    if (!dlopen(path, RTLD_NOW)) return 1;
    for (unsigned i = 0; i < _dyld_image_count(); ++i) {
        const char *name = _dyld_get_image_name(i);
        if (!name || strcmp(name, path)) continue;
        const struct mach_header_64 *h = (const void *)_dyld_get_image_header(i);
        const struct load_command *lc = (const void *)(h + 1);
        for (unsigned k = 0; k < h->ncmds; ++k) {
            if (lc->cmd == LC_UUID) {
                const unsigned char *u = ((const struct uuid_command *)lc)->uuid;
                for (unsigned j = 0; j < 16; ++j) printf("%02x", u[j]);
                puts(""); return 0;
            }
            lc = (const void *)((const char *)lc + lc->cmdsize);
        }
    }
    return 1;
}
C
clang -arch x86_64 -o "$OUT/image_uuid" "$OUT/image_uuid.c" || exit 2
codesign -s - -f "$OUT/image_uuid" 2>/dev/null || exit 2
uuid=$(timeout -s KILL "$T" "$OUT/image_uuid") || exit 2
# The live layout as the walk reads it: the keys record of a lookup with no row.
(HAO_SWIFT_KEYS=1 HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$OUT/svfacts.arm64e" same >/dev/null 2>"$OUT/keys.err"; exit $?) 2>/dev/null
rec=$(grep '^hao-swift-key .*"key":"s11InlineArrayVy\$1_SiG"' "$OUT/keys.err" | head -1)
field() { printf '%s' "$rec" | sed -n "s/.*\"$1\":\\([0-9]*\\).*/\\1/p"; }
size=$(field size); stride=$(field stride); flags=$(field flags); xi=$(field xi)
[ -n "$size" ] && [ -n "$flags" ] || { echo "walk: no keys record for the InlineArray"; fail=1; }
key='s11InlineArrayVy$1_SiG'
for identity in match mismatch layout; do
    u=$uuid; s=$size
    case $identity in mismatch) u=00000000000000000000000000000000 ;; layout) s=$((size + 8)) ;; esac
    { printf 'type %s SAME\n' "$key"; printf 'require %s /usr/lib/swift/libswiftCore.dylib %s\n' "$key" "$u"
      printf 'layout %s %s %s %s %s\n' "$key" "$s" "$stride" "$flags" "$xi"; } >"$OUT/walk.$identity.txt"
    D=$(defsdir walk-$identity); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$OUT/walk.$identity.txt"
    for mode in jit interp aot; do
        case $mode in
        jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
        interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
        aot) set -- env HAO_CACHE="$OUT/swaot" "$HAO" ;;
        esac
        (HAO_DEFS_DIR=$D HAO_SWIFT_KEYS=1 timeout -s KILL "$T" "$@" "$OUT/svfacts.arm64e" same \
            >"$OUT/walk.$identity.$mode.out" 2>"$OUT/walk.$identity.$mode.err"; exit $?) 2>/dev/null; rc=$?
        if [ $identity = match ]; then
            [ $rc = 0 ] && cmp -s "$OUT/native.same.out" "$OUT/walk.$identity.$mode.out" &&
                grep -q '"key":"s11InlineArrayVy\$1_SiG","row":"same"' "$OUT/walk.$identity.$mode.err"
        else
            want=other-image; [ $identity = layout ] && want=layout
            [ $rc != 0 ] && grep -q 'Swift value boundary refused:' "$OUT/walk.$identity.$mode.err" &&
                grep -q '"key":"s11InlineArrayVy\$1_SiG","row":"'$want'"' "$OUT/walk.$identity.$mode.err"
        fi
        result "walk $identity $mode" $? "rc=$rc"
    done
done
unset HAO_SWIFT_VALUE_STRICT

# ---------------------------------------------------------------- call
# tests/guest/swiftcallcb.sh's rows as a definitions file: call and value rows keyed by the library's LC_UUID, and the walk row
# of their value type, (title: String, subtitle: String)?, with a require of libswiftCore, its live layout and
# override (the generated table may hold a row of that key for another image).
export HAO_NATIVE_APP_LIBS=1
S=$OUT/call
rm -rf "$S"; mkdir -p "$S/aot"; chmod 755 "$S"; chmod 700 "$S/aot"
for t in x86_64 arm64 arm64e; do
    xcrun swiftc -target $t-apple-macos14 -O -parse-as-library -emit-library -module-name SCBLib -enable-library-evolution \
        -emit-module -emit-module-path "$S/mod-$t/SCBLib.swiftmodule" \
        -Xlinker -install_name -Xlinker "$S/libSCBLib.dylib" -o "$S/lib-$t.dylib" "$here/swiftcallcb_lib.swift" \
        2>"$S/build.err" || { cat "$S/build.err"; exit 2; }
done
lipo -create "$S/lib-x86_64.dylib" "$S/lib-arm64.dylib" "$S/lib-arm64e.dylib" -output "$S/libSCBLib.dylib"
codesign -s - -f "$S/libSCBLib.dylib" 2>/dev/null
for t in arm64 arm64e; do
    xcrun swiftc -target $t-apple-macos14 -O -parse-as-library -I "$S/mod-$t" -L"$S" -lSCBLib -o "$S/swiftcallcb.$t" \
        "$here/swiftcallcb.swift" 2>"$S/build.err" || { cat "$S/build.err"; exit 2; }
    codesign -s - -f "$S/swiftcallcb.$t" 2>/dev/null
done
SU=$(python3 -I "$repo/tools/hao_ifunit.py" uuid "$S/libSCBLib.dylib")
sym() { nm -arch x86_64 "$S/libSCBLib.dylib" | grep -oE "_\\\$s6SCBLib$1\$" | sed 's/^_//' | head -1; }
labels=$(sym '6SourceP6labels[A-Za-z0-9_]*FTq'); show=$(sym '6SourceP4show[A-Za-z0-9_]*FTq')
blabels=$(sym '4BaseC6labels[A-Za-z0-9_]*FTq'); bshow=$(sym '4BaseC4show[A-Za-z0-9_]*FTq')
[ -n "$labels" ] && [ -n "$show" ] && [ -n "$blabels" ] && [ -n "$bshow" ] || { echo "method descriptors not found"; exit 2; }
ck=SSSg5title_AA8subtitletSg; z=0000000000000000
callrows() {
  for m in "$labels" "$blabels"; do
      printf 'call %s %s METHOD_DESCRIPTOR CONVERT\nvalue r %s o CONVERT x0:rax x1:rdx x2:rcx x3:r8\n' "$m" "$SU" "$ck"
      printf 'value p0 Si g SAME x0:rdi\nvalue s 0 g SAME x20:r13\n'
  done
  for m in "$show" "$bshow"; do
      printf 'call %s %s METHOD_DESCRIPTOR CONVERT\nvalue r SS o SAME x0:rax x1:rdx\n' "$m" "$SU"
      printf 'value p0 %s g CONVERT x0:rdi x1:rsi x2:rdx x3:rcx\nvalue s 0 g SAME x20:r13\n' "$ck"
  done
}
# the value type's live layout: the keys record of a run with the call rows alone (it need not finish)
callrows >"$S/calls.txt"
D=$(defsdir callprobe); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$S/calls.txt"
(HAO_DEFS_DIR=$D HAO_SWIFT_KEYS=1 HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$S/swiftcallcb.arm64e" >/dev/null 2>"$S/keys.err"; exit $?) 2>/dev/null
rec=$(grep "^hao-swift-key .*\"key\":\"$ck\"" "$S/keys.err" | head -1)
set -- $(for f in size stride flags xi; do printf '%s\n' "$rec" | sed -n "s/.*\"$f\":\\([0-9]*\\).*/\\1/p"; done)
[ $# = 4 ] || { echo "call: no keys record for $ck"; fail=1; set -- 32 32 0 0; }
{ printf 'type %s CONVERT\nrequire %s /usr/lib/swift/libswiftCore.dylib %s\n' "$ck" "$ck" "$uuid"
  printf 'layout %s %s %s %s %s\noverride %s\n' "$ck" "$1" "$2" "$3" "$4" "$ck"
  printf 'image %s 0 %s %s %s %s\n' "$ck" $z$z$z$z $z$z$z$z $z$z$z$z $z$z$z$z
  printf 'image %s 1 %s %s %s %s\n' "$ck" ${z}0100000000000000$z$z ${z}ffffffffffffffff$z$z ${z}0200000000000000$z$z ${z}ffffffffffffffff$z$z
  callrows; } >"$S/rows.txt"
D=$(defsdir call); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$S/rows.txt"
timeout -s KILL "$T" "$HAO" --aot --cache "$S/aot" "$S/swiftcallcb.arm64e" >/dev/null 2>&1 || echo "defs: aot generation failed"
timeout -s KILL "$T" "$S/swiftcallcb.arm64" >"$S/native.out" 2>/dev/null || fail=1
(HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$S/swiftcallcb.arm64e" >"$S/nodefs.out" 2>"$S/nodefs.err"; exit $?) 2>/dev/null
! cmp -s "$S/native.out" "$S/nodefs.out"; result "call without the definitions file differs" $?
for mode in jit interp aot; do
    case $mode in
    jit) set -- env HAO_NO_AOT=1 "$HAO" ;;
    interp) set -- env HAO_NO_AOT=1 "$HAO" --interp ;;
    aot) set -- env HAO_CACHE="$S/aot" "$HAO" ;;
    esac
    HAO_DEFS_DIR=$D HAO_SWIFT_KEYS=1 timeout -s KILL "$T" "$@" "$S/swiftcallcb.arm64e" >"$S/$mode.out" 2>"$S/$mode.err"; rc=$?
    [ $rc = 0 ] && cmp -s "$S/native.out" "$S/$mode.out" && grep -q "\"key\":\"$ck\",\"row\":\"convert\"" "$S/$mode.err"
    result "call defs $mode (native)" $? "rc=$rc"
done
unset HAO_NATIVE_APP_LIBS

# ---------------------------------------------------------------- ifunit
export HAO_NATIVE_APP_LIBS=1
U=$OUT/unit
rm -rf "$U"; mkdir -p "$U/none" "$U/wrong"; chmod 755 "$U" "$U/none" "$U/wrong"
python3 -I "$here/bridgeunit_gen.py" "$U/src" 50 >/dev/null || exit 2
clang -arch x86_64 -arch arm64 -arch arm64e -dynamiclib -O1 -install_name "$U/libbh.dylib" -o "$U/libbh.dylib" "$U/src/helper.c" || exit 2
codesign -s - -f "$U/libbh.dylib" 2>/dev/null
for a in arm64e arm64; do
    clang -arch $a -O1 -L"$U" -lbh -o "$U/bridgeunit.$a" "$U/src/guest.c" || exit 2
    codesign -s - -f "$U/bridgeunit.$a" 2>/dev/null
done
UU=$(python3 -I "$repo/tools/hao_ifunit.py" uuid "$U/libbh.dylib")
python3 -I "$repo/tools/hao_ifunit.py" write "$U/unit.bin" --uuid "$UU" "$U/src/unit.tsv"
python3 -I "$repo/tools/hao_ifunit.py" write "$U/wrong/$UU" --uuid "$UU" "$U/src/wrong.tsv"
chmod 644 "$U/wrong/$UU"
printf 'ifunit %s %s\n' "$UU" "$(base64 <"$U/unit.bin" | tr -d '\n')" >"$U/unit.txt"
timeout -s KILL "$T" "$U/bridgeunit.arm64" >"$U/native.out" 2>/dev/null || fail=1
D=$(defsdir ifunit); mkdefs "$D/update/$B-1.haodefs" "$B" 1 "$U/unit.txt"
HAO_DEFS_DIR=$D HAO_IF_DIR="$U/none" HAO_NO_AOT=1 HAO_VERBOSE=1 timeout -s KILL "$T" "$HAO" "$U/bridgeunit.arm64e" >"$U/defs.out" 2>"$U/defs.err"; rc=$?
[ $rc = 0 ] && cmp -s "$U/native.out" "$U/defs.out" && grep -q "interface unit $UU from the definitions file" "$U/defs.err"
result "ifunit from the definitions file" $? "rc=$rc"
HAO_IF_DIR="$U/none" HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$U/bridgeunit.arm64e" >"$U/nodefs.out" 2>&1
! cmp -s "$U/native.out" "$U/nodefs.out"; result "ifunit without the definitions file differs" $?
HAO_DEFS_DIR=$D HAO_IF_DIR="$U/wrong" HAO_NO_AOT=1 HAO_VERBOSE=1 timeout -s KILL "$T" "$HAO" "$U/bridgeunit.arm64e" >"$U/file.out" 2>"$U/file.err"
grep -q "interface unit $U/wrong/$UU " "$U/file.err" && ! grep -q "from the definitions file" "$U/file.err"
result "ifunit file wins over the definitions file" $?
unset HAO_NATIVE_APP_LIBS

# ---------------------------------------------------------------- --defs-check
C=$OUT/check; rm -rf "$C"; mkdir -p "$C"; chmod 755 "$C"
cat "$OUT/enum.txt" "$OUT/walk.match.txt" "$U/unit.txt" "$S/rows.txt" >"$C/all.txt"
mkdefs "$C/$B-7.haodefs" "$B" 7 "$C/all.txt"
"$HAO" --defs-check --no-owner-check "$C/$B-7.haodefs" >"$C/ok.out" 2>&1; rc=$?
[ $rc = 0 ] && grep -q 'accepted: format 1, build .*, version 7' "$C/ok.out" && grep -qE '^  objc-enum +2$' "$C/ok.out" &&
    grep -qE '^  walk +2 ' "$C/ok.out" && grep -qE '^  ifunit +1$' "$C/ok.out" && grep -qE '^  call +4$' "$C/ok.out"
result "defs-check accepted" $? "rc=$rc"
# the owner rule: the user's own file is refused without --no-owner-check (unless run as root)
"$HAO" --defs-check "$C/$B-7.haodefs" >"$C/owner.out" 2>&1; rc=$?
[ "$(id -u)" = 0 ] || { [ $rc = 1 ] && grep -q 'refused: .*owned by uid\|refused: .*writable' "$C/owner.out"; }
result "defs-check owner rule" $? "rc=$rc"
# the content, not the name: an installer's temporary file; in a directory the name must be the header's
cp "$C/$B-7.haodefs" "$C/.$B-7.haodefs.part"
"$HAO" --defs-check --no-owner-check "$C/.$B-7.haodefs.part" >"$C/part.out" 2>&1; rc=$?
[ $rc = 0 ] && grep -q 'accepted' "$C/part.out"; result "defs-check temporary name" $? "rc=$rc"
D=$(defsdir names); mkdefs "$D/update/$B-3.haodefs" "$B" 2 "$OUT/enum.txt"; cp "$D/update/$B-3.haodefs" "$D/update/.$B-4.haodefs.part"
HAO_OBJC_ENUM_HIDE=_MKUILabel,NSTextField HAO_DEFS_DIR=$D HAO_NO_AOT=1 timeout -s KILL "$T" "$HAO" "$OUT/labelalign.arm64e" >"$C/names.out" 2>"$C/names.err"
cmp -s "$OUT/hidden.jit.out" "$C/names.out" && [ "$(grep -c 'definitions file' "$C/names.err")" = 1 ] &&
    grep -q "definitions file $D/update/$B-3.haodefs refused: its header names $B-2.haodefs" "$C/names.err"
result "directory name disagrees with header" $?
"$HAO" --defs-formats >"$C/formats.out" 2>&1; rc=$?
[ $rc = 0 ] && [ "$(cat "$C/formats.out")" = 1 ]; result "defs-formats" $? "rc=$rc"
printf 'value r 0 o SAME x0:rax\nobjc-enum X y 1 1\n' >"$C/badline.txt"; mkdefs "$C/bad.defs" "$B" 1 "$C/badline.txt"
"$HAO" --defs-check --no-owner-check "$C/bad.defs" >"$C/bad.out" 2>&1; rc=$?
[ $rc = 1 ] && grep -q 'refused: line 1: value before any call line' "$C/bad.out"; result "defs-check bad line" $? "rc=$rc"
"$HAO" --defs-check --no-owner-check "$C/missing.haodefs" >"$C/missing.out" 2>&1; rc=$?
[ $rc = 1 ]; result "defs-check missing file" $? "rc=$rc"
"$HAO" --defs-check >"$C/usage.out" 2>&1; rc=$?
[ $rc = 2 ]; result "defs-check usage" $? "rc=$rc"

[ $fail = 0 ] && echo "defs: PASS" || echo "defs: FAIL"
exit $fail
