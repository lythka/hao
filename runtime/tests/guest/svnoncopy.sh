#!/bin/sh
# A noncopyable native type in the Swift value walk (tests/guest/svnoncopy.swift): the box of a
# Synchronization.Mutex<Int> ("mutex") and of a Mutex<AsyncStream<@Sendable () -> ()>.Continuation>
# ("stream"), value witness flag IsNonCopyable. Under the test switch
# HAO_SWIFT_WALK_FACTS=tests/guest/svnoncopy.facts (a TEST_SWITCHES build) their SAME rows (the second with
# the generated table's key) admit them: equal to native arm64 under JIT, --interp and AOT. Without the
# fixture "mutex" is refused; so is "stream", unless the generated table's row for its key applies: its type's
# native identity reaches only listed libraries (libswiftSynchronization, libswift_Concurrency, libswiftCore)
# loaded with the table's LC_UUIDs (this host is the table's OS build), though the process loads no SwiftUI or
# SwiftData; then it equals native arm64 with HAO_SWIFT_KEYS naming the generated row "same". A SAME row
# admits only the native type: with the fixture a Mutex<Guest> ("guestarg") and a guest Mutex<Int> of a
# module named Synchronization (tests/guest/svnoncopy_fake.swift) are refused.
#   OUT=dir HAO=/abs/build-ts/hao [T=60] tests/guest/svnoncopy.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-svnoncopy)}
HAO=${HAO:-$repo/build-ts/hao}
# Uncertified values are refused here, as they are by default only once their rows land (a test build).
export HAO_SWIFT_VALUE_STRICT=1
T=${T:-60}
mkdir -p "$OUT" && OUT=$(cd "$OUT" && pwd)
for a in arm64e arm64; do
    xcrun swiftc -O -parse-as-library -module-name svnoncopy -target $a-apple-macos27.0 -o "$OUT/svnoncopy.$a" \
        "$here/svnoncopy.swift" 2>"$OUT/build.$a.err" || { cat "$OUT/build.$a.err"; exit 2; }
    codesign -s - -f "$OUT/svnoncopy.$a" 2>/dev/null
done
xcrun swiftc -O -parse-as-library -module-name Synchronization -target arm64e-apple-macos27.0 -o "$OUT/fake.arm64e" \
    "$here/svnoncopy_fake.swift" 2>"$OUT/build.fake.err" || { cat "$OUT/build.fake.err"; exit 2; }
codesign -s - -f "$OUT/fake.arm64e" 2>/dev/null
rm -rf "$OUT/aot"; mkdir -m 700 "$OUT/aot"
timeout -s KILL "$T" "$HAO" --aot --cache "$OUT/aot" "$OUT/svnoncopy.arm64e" >"$OUT/aot.gen" 2>&1 || echo "svnoncopy: aot generation failed"
facts=$here/svnoncopy.facts
fail=0
# Whether this host's x86_64 libraries of the stream type are the generated table's (SWIFTWALK_LIBRARIES).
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
stream_row=other-image
libs="/usr/lib/swift/libswiftCore.dylib /usr/lib/swift/libswiftSynchronization.dylib /usr/lib/swift/libswift_Concurrency.dylib"
timeout -s KILL "$T" "$OUT/image_uuid" $libs >"$OUT/host.uuids" || exit 2
awk -F'"' '/^    \{"\/usr\/lib\/swift\/[A-Za-z_]*\.dylib", "[0-9A-F]*"\},$/ { print $2, $4 }' "$repo/src/gen/swiftwalk_gen.inc" |
    sort >"$OUT/table.uuids"
[ "$(sort "$OUT/host.uuids" | join - "$OUT/table.uuids" | awk '$2 == $3' | wc -l | tr -d ' ')" = 3 ] && stream_row=same
echo "stream generated row expected: $stream_row"
for part in mutex stream; do
    timeout -s KILL "$T" "$OUT/svnoncopy.arm64" $part >"$OUT/native.$part.out" 2>/dev/null; nrc=$?
    [ $nrc = 0 ] && [ -s "$OUT/native.$part.out" ] || fail=1
    for mode in jit interp aot; do
        case $mode in
        jit) set -- env HAO_NO_AOT=1 HAO_SWIFT_WALK_FACTS="$facts" "$HAO" ;;
        interp) set -- env HAO_NO_AOT=1 HAO_SWIFT_WALK_FACTS="$facts" "$HAO" --interp ;;
        aot) set -- env HAO_CACHE="$OUT/aot" HAO_SWIFT_WALK_FACTS="$facts" "$HAO" ;;
        esac
        timeout -s KILL "$T" "$@" "$OUT/svnoncopy.arm64e" $part >"$OUT/$mode.$part.out" 2>"$OUT/$mode.$part.err"; rc=$?
        if [ $rc = $nrc ] && cmp -s "$OUT/native.$part.out" "$OUT/$mode.$part.out"; then r=SAME; else r=DIFF; fail=1; fi
        printf '%-6s %-7s rc=%s %s\n' $part $mode "$rc" "$r"
        [ $r = SAME ] || tail -4 "$OUT/$mode.$part.err" | cut -c1-300 | sed 's/^/    /'
    done
    # Without the fixture: refused, or (stream on the table's OS build) the generated row applies.
    case $part in mutex) want='size=16 flags=0x3810007 .*type=Synchronization.Mutex<Swift.Int>' ;;
    *) want='size=16 flags=0x3810007 .*type=Synchronization.Mutex<Swift.AsyncStream<@Sendable () -> ()>.Continuation>' ;;
    esac
    timeout -s KILL "$T" env HAO_NO_AOT=1 HAO_SWIFT_KEYS=1 "$HAO" "$OUT/svnoncopy.arm64e" $part \
        >"$OUT/nofacts.$part.out" 2>"$OUT/nofacts.$part.err"; rc=$?
    if [ $part = stream ] && [ $stream_row = same ]; then
        if [ $rc = $nrc ] && cmp -s "$OUT/native.$part.out" "$OUT/nofacts.$part.out" &&
           grep -q '"key":"15Synchronization5MutexVyScS12ContinuationVyyyYbc_GG","row":"same"' "$OUT/nofacts.$part.err"
        then r=ROW-SAME; else r=NOT-ROW-SAME; fail=1; fi
    elif [ $rc != 0 ] && grep -q "Swift value boundary refused: .*$want" "$OUT/nofacts.$part.err"
    then r=REFUSED; else r=NOT-REFUSED; fail=1; fi
    printf '%-6s nofacts rc=%s %s\n' $part "$rc" "$r"
done
for part in guestarg fake; do
    case $part in
    guestarg) set -- "$OUT/svnoncopy.arm64e" guestarg; want='type=Synchronization.Mutex<svnoncopy.Guest>' ;;
    *) set -- "$OUT/fake.arm64e"; want='type=Synchronization.Mutex<Swift.Int>' ;;
    esac
    timeout -s KILL "$T" env HAO_NO_AOT=1 HAO_SWIFT_WALK_FACTS="$facts" "$HAO" "$@" >"$OUT/$part.out" 2>"$OUT/$part.err"; rc=$?
    if [ $rc != 0 ] && grep -q "Swift value boundary refused: .*$want" "$OUT/$part.err"; then r=REFUSED; else r=NOT-REFUSED; fail=1; fi
    printf '%-8s facts rc=%s %s\n' $part "$rc" "$r"
done
[ $fail = 0 ] && echo "svnoncopy: PASS" || echo "svnoncopy: FAIL"
exit $fail
