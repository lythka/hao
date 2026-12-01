#!/bin/sh
# golden-gate-store's target step, after its declared files (the policy library, appstored and appstoreagent with
# their x86_64 slice edited and signed alone) are in: App Store's x86_64 slice is the stub hao-runtime-fold embedded
# here, so stub-edit edits that slice on the target and rewrites its stub-identities line with the new CDHash.
set -eu
S=$1; H=$(cd "$(dirname "$0")" && pwd)
E=$H/inputs/edit_engine/stub-edit
[ -f "$S/usr/lib/hao/stub-identities" ]
rm -f "$S/usr/lib/hao/libhao-appstore-policy.dylib"
"${OCLP_PYTHON:?}" -I "$E" "$S" "$H/build/app-store-ui.json"
