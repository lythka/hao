#!/bin/sh
set -eu
HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
TOP=$(CDPATH= cd -- "$HERE/../.." && pwd)
OUT=${1:?output}
sh "$HERE/../golden-gate-shared-cache-catalog/make.sh" "$OUT"
mkdir -p "$OUT/cache"
for module in cachebuild console safety; do cp "$TOP/tools/hao/src/$module.py" "$OUT/cache/"; done
cp "$TOP/src/host-tools/edit-engine/src/signing.py" "$OUT/cache/"
cp "$TOP/pipeline/cache-rebuild/26B131.json" "$OUT/cache/config.json"
cp "$TOP/pipeline/cache-rebuild/26B131-inputs.json" "$OUT/cache/inputs.json"
# the providers the spec's features select (the native worker reads them; the builder archive carries its own copy)
cp "$TOP/src/cache/shared-cache/features/fold-in-26B131.json" "$OUT/cache/selection.json"
# every row the spec names: builder, catalog, the native worker and its helpers, and any guest metadata catalogs
for row in $("${PYTHON:-python3}" -I -c 'import json,sys; print(" ".join(json.load(open(sys.argv[1]))["rows"].values()))' "$TOP/pipeline/cache-rebuild/26B131.json"); do
    cp "$TOP/pipeline/inputs/common/$row" "$OUT/cache/$row.pin"
done
