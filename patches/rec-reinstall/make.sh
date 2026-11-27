#!/bin/sh
# make.sh OUT: Reinstall macOS's binaries for the Recovery (x86_64): InstallAssistant (src/recovery/install-assistant),
# ssdinstall and ssdpush-agent (src/installer/ssdpush, zstd from third_party/zstd), each ad hoc signed but the agent.
# Built by src/build; run on the host by pipeline/recovery.
set -eu
TOP=$(cd "$(dirname "$0")/../.." && pwd); O=${1:?output}
python3.14 -I "$TOP/src/build" install-assistant ssdinstall --into "$O" >/dev/null
python3.14 -I "$TOP/src/build" ssdpush-agent --into "$O/.agent" >/dev/null
mv "$O/.agent/ssdpush-agent-macos-x86_64" "$O/ssdpush-agent"
rm -r "$O/.agent"
