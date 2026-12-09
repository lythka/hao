#!/bin/sh
# golden-gate-control-center-guards (kc-hook; after hao-runtime embedded the stubs, before golden-gate-native-identities):
# remakes Control Center's program from Apple's original with the transition-step guards (src/cc_guards.py install).
#   kc-hook.sh SYSTEM_MOUNT     env OCLP_PYTHON
set -eu
S=${1:?System mount}; H=$(cd "$(dirname "$0")" && pwd)
W=$(mktemp -d /private/var/tmp/control-center-guards.XXXXXX)
mkdir "$W/fs"
DEV=$(hdiutil attach -readonly -nobrowse -owners on -mountpoint "$W/fs" "$H/inputs/golden_gate_userspace/filesystem.dmg" \
      | awk 'NR==1 {print $1}')
trap 'hdiutil detach "$DEV" >/dev/null 2>&1 || true; rmdir "$W/fs" "$W" 2>/dev/null || true' EXIT
"${OCLP_PYTHON:?}" -I "$H/cc_guards.py" install "$S" --original "$W/fs"
