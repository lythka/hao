#!/bin/sh
# fuzz.sh SECONDS FILE...: builds fuzz.c with the address and undefined-behaviour sanitizers and runs it.
set -e
here=$(cd "$(dirname "$0")" && pwd)
dir=$(mktemp -d)
python3.14 -I -B "$here/../helpers.py" "$dir/helpers.h"
xcrun clang -std=c11 -g -O1 -fsanitize=address,undefined -fno-sanitize-recover=all -I "$here/../../../worker/lib" -I "$dir" \
    "$here/../../../worker/lib/hao_worker.c" "$here/fuzz.c" -o "$dir/fuzz"
"$dir/fuzz" "$@"
rm -r "$dir"
