#!/bin/sh
# HAO_DLSYM misses (hao/dlsym_once.h, runtime.c hao_dlsym_miss): a symbol made
# visible by dlopen RTLD_GLOBAL of an already loaded RTLD_LOCAL library, or by
# a new library, is found on the first lookup after it; a name no image
# exports costs no dlsym per lookup. Prints PASS/FAIL per check.
#   OUT=dir LIB=build tests/host/dlsym_promotion.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-dlsym)}
LIB=${LIB:-$repo/build}
LIB=$(cd "$LIB" && pwd)
mkdir -p "$OUT"
set -e
printf 'int hao_test_promoted_symbol(void) { return 42; }\n' >"$OUT/promoted.c"
printf 'int hao_test_loaded_symbol(void) { return 43; }\n' >"$OUT/loaded.c"
for l in promoted loaded; do
    clang -arch x86_64 -dynamiclib -o "$OUT/lib$l.dylib" "$OUT/$l.c"
    codesign -s - -f "$OUT/lib$l.dylib" 2>/dev/null
done
clang -arch x86_64 -mmacosx-version-min=27.0 -O1 -I"$repo/include" "$here/dlsym_promotion.c" \
    -L"$LIB" -lhao -Wl,-rpath,"$LIB" -o "$OUT/dlsym_promotion"
codesign -s - -f "$OUT/dlsym_promotion" 2>/dev/null
set +e
timeout -s KILL 60 "$OUT/dlsym_promotion" "$OUT/libpromoted.dylib" "$OUT/libloaded.dylib"
