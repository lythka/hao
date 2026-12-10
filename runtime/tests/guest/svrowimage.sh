#!/bin/sh
# Generated walk-table rows whose requirement is every listed library (generic or incomplete provenance)
# in a process that does not load them all (tests/guest/svrowimage.swift: no SwiftUI, no SwiftData). A row
# applies when its type proves its own provenance: the type's native identity reaches only listed
# libraries loaded with the table's LC_UUIDs, and no listed library is loaded with another. On the table's
# OS build (this host's libswiftCore, libswiftSynchronization, libswift_Concurrency and Foundation are the
# table's) "stream" (a noncopyable Mutex only a SAME row admits) equals native arm64 under JIT, --interp,
# AOT and HAO_SWIFT_VALUE_STRICT=1, and HAO_SWIFT_KEYS names the generated rows of String, [String:
# String], Data, AnyHashable and the Mutex, while NSObject (class in libobjc, not listed) stays
# "other-image". Before, every such row was "other-image" here and "stream" was refused. On another OS
# build the rows do not apply: "stream" is refused and the keys are "other-image".
#   OUT=dir HAO=/abs/build-ts/hao [T=60] tests/guest/svrowimage.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svrowimage)}
HAO=${HAO:-$repo/build-ts/hao}
export HAO_SWIFT_VALUE_STRICT=1
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    xcrun swiftc -O -parse-as-library -module-name svrowimage -target $a-apple-macos27.0 \
        -o "$OUT/svrowimage.$a" "$here/svrowimage.swift" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/svrowimage.$a" 2>/dev/null
done
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/svrowimage.arm64e" >"$OUT/aot.gen" 2>&1 || echo "svrowimage: aot generation failed"
# Whether this host's x86_64 libraries are the generated table's (SWIFTWALK_LIBRARIES).
cat >"$OUT/image_uuid.c" <<'C'
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <stdio.h>
#include <string.h>
int main(int argc, char **argv) {
    for (int a = 1; a < argc; ++a) {
        int found = 0;
        if (!dlopen(argv[a], RTLD_NOW)) return 1;
        for (unsigned i = 0; i < _dyld_image_count() && !found; ++i) {
            const char *name = _dyld_get_image_name(i);
            if (!name || strcmp(name, argv[a])) continue;
            const struct mach_header_64 *h = (const void *)_dyld_get_image_header(i);
            const struct load_command *lc = (const void *)(h + 1);
            for (unsigned k = 0; k < h->ncmds && !found; ++k) {
                if (lc->cmd == LC_UUID) {
                    const unsigned char *u = ((const struct uuid_command *)lc)->uuid;
                    printf("%s ", argv[a]);
                    for (unsigned j = 0; j < 16; ++j) printf("%02X", u[j]);
                    puts(""); found = 1;
                }
                lc = (const void *)((const char *)lc + lc->cmdsize);
            }
        }
        if (!found) return 1;
    }
    return 0;
}
C
clang -arch x86_64 -o "$OUT/image_uuid" "$OUT/image_uuid.c" && codesign -s - -f "$OUT/image_uuid" 2>/dev/null || exit 2
libs="/usr/lib/swift/libswiftCore.dylib /usr/lib/swift/libswiftSynchronization.dylib /usr/lib/swift/libswift_Concurrency.dylib
/System/Library/Frameworks/Foundation.framework/Versions/C/Foundation"
timeout -s KILL "$T" "$OUT/image_uuid" $libs | sort >"$OUT/host.uuids" || exit 2
awk -F'"' '/^#if defined\(SWIFTWALK_LIBRARIES\)/ { on = 1; next } /^#endif/ { on = 0 } on && NF > 4 { print $2, $4 }' \
    "$repo/src/gen/swiftwalk_gen.inc" | sort >"$OUT/table.uuids"
row=other-image
[ "$(join "$OUT/host.uuids" "$OUT/table.uuids" | awk '$2 == $3' | wc -l | tr -d ' ')" = 4 ] && row=same
echo "generated rows expected: $row"
fail=0
for part in stream keys; do
    timeout -s KILL "$T" "$OUT/svrowimage.arm64" $part >"$OUT/native.$part.out" 2>/dev/null; nrc=$?
    [ $nrc = 0 ] && [ -s "$OUT/native.$part.out" ] || { echo "native $part rc=$nrc"; fail=1; }
    for mode in jit interp aot; do
        case $mode in
        jit) set -- env HAO_NO_AOT=1 HAO_SWIFT_KEYS=1 "$HAO" ;;
        interp) set -- env HAO_NO_AOT=1 HAO_SWIFT_KEYS=1 "$HAO" --interp ;;
        aot) set -- env HAO_CACHE="$OUT/aot" HAO_SWIFT_KEYS=1 "$HAO" ;;
        esac
        timeout -s KILL "$T" "$@" "$OUT/svrowimage.arm64e" $part >"$OUT/$mode.$part.out" 2>"$OUT/$mode.$part.err"; rc=$?
        e=$OUT/$mode.$part.err
        if [ $part = stream ] && [ $row != same ]; then
            if [ $rc != 0 ] && grep -q 'Swift value boundary refused: .*type=Synchronization.Mutex<' "$e"; then r=REFUSED
            else r=NOT-REFUSED; fail=1; fi
        elif [ $rc = $nrc ] && cmp -s "$OUT/native.$part.out" "$OUT/$mode.$part.out" && ! grep -q 'Swift value' "$e"; then
            r=SAME
            case $part in
            stream) keys='15Synchronization5MutexVyScS12ContinuationVyyyYbc_GG=same' ;;
            *) keys="SS=$row SDyS2SG=$row 10Foundation4DataV=$row So8NSObjectC=other-image"
               [ $row = same ] && keys="$keys s11AnyHashableV=dynamic" || keys="$keys s11AnyHashableV=other-image" ;;
            esac
            for k in $keys; do
                grep -qF "\"key\":\"${k%=*}\",\"row\":\"${k#*=}\"" "$e" || { r="ROW-${k%=*}-NOT-${k#*=}"; fail=1; }
            done
        else r=DIFF; fail=1; fi
        printf '%-6s %-7s rc=%s %s\n' $part $mode "$rc" "$r"
        case $r in SAME|REFUSED) ;; *) grep -v '^hao-swift-key' "$e" | tail -3 | cut -c1-300 | sed 's/^/    /' ;; esac
    done
done
[ $fail = 0 ] && echo "svrowimage: PASS" || echo "svrowimage: FAIL"
exit $fail
