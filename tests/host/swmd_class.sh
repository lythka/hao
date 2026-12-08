#!/bin/sh
# tests/host/swmd_class.sh DIR: the class-record fixture built in DIR (Makefile test_swmd_class).
# 1. the checker accepts _ContiguousArrayStorage, _SetStorage, _DictionaryStorage, Holder and Fields (stored properties) instantiations
#    as libswiftCore makes them and as relocated copies, and refuses every mutant and every unsupported kind;
# 2. concurrent first requests get one object per key, which Objective-C sees as a class it can subclass;
# 3. the same uses run in an ordinary process and in one where the copies were rebuilt, checked,
#    registered with Objective-C and published through Swift's prespecialization hook (the generic
#    cache's allocation path), and in the second they run on the published records.
set -eu
D=$1
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
"$D/test_swmd_class"
"$D/test_swmd_class" --snapshot "$T/snapshot"
PUB="SWMD_CLASS_SNAPSHOT=$T/snapshot DYLD_INSERT_LIBRARIES=$D/libswmd_class_publish.dylib SWIFT_DEBUG_LIB_PRESPECIALIZED_PATH=$D/libswmd_class_publish.dylib"
"$D/test_swmd_class" --race
env $PUB "$D/test_swmd_class" --race 2>"$T/race.log" || { cat "$T/race.log"; echo "FAIL: race on published records"; exit 1; }
ordinary=$("$D/test_swmd_class" --exercise)
published=$(env $PUB "$D/test_swmd_class" --exercise 2>"$T/publish.log") || {
    cat "$T/publish.log"; echo "FAIL: exercise on published records"; exit 1; }
[ "$(grep -c 'checked, registered and published' "$T/publish.log")" = 5 ] || { cat "$T/publish.log"; echo "FAIL: not every record published"; exit 1; }
[ "$ordinary" = "$published" ] || { echo "FAIL: ordinary '$ordinary' vs published '$published'"; exit 1; }
echo "PASS swmd_class: published records used ($published)"
