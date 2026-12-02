#!/bin/sh
# hao_wx_stub_follow on every entry-stub kind (tests/host/stubfollow.c).
#   OUT=dir LIB=build tests/host/stubfollow.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
LIB=$(cd "${LIB:-$repo/build}" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-stubfollow)}
mkdir -p "$OUT"
clang -arch x86_64 -mmacosx-version-min=27.0 -std=gnu11 -O1 -Wall -Wextra -I"$repo/include" "$here/stubfollow.c" \
    -L"$LIB" -lhao -Wl,-rpath,"$LIB" -o "$OUT/stubfollow"
codesign -s - -f "$OUT/stubfollow" 2>/dev/null
timeout -s KILL 60 "$OUT/stubfollow"
