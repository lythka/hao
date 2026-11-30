#!/bin/sh
# Associated result publication must follow the consumer's value witnesses:
# preserve guest-owned keys (including Optional and tuple nesting), convert
# native-owned String?? results, and hash equal keys in native dictionaries.
set -u
here=$(cd "$(dirname "$0")" && pwd)
OUT=${OUT:-$(mktemp -d -t hao-associatedvalue)}
fail=0
for opt in O Onone; do
    echo "associatedvalue -$opt"
    SOURCE="$here/associatedvalue.swift" EXPECTED=20 OPT="$opt" OUT="$OUT/$opt" \
        "$here/settledresult.sh" || fail=1
done
exit "$fail"
