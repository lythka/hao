#!/bin/sh
# make.sh OUT: Reinstall macOS's binaries for the Recovery (x86_64): InstallAssistant (src/Reinstall.m, ad hoc
# signed), and ssdinstall and ssdpush-agent (src/build: src/installer/ssdpush, zstd from third_party/zstd). Each output is built at a path with a folder: a bare output name changes
# the binary's LC_UUID.
set -eu
H=$(cd "$(dirname "$0")" && pwd); TOP=${H%/*/*}; O=$1; mkdir -p "$O"
X86="-arch x86_64 -mmacosx-version-min=26.0 -O2 -Wall"
clang $X86 -fobjc-arc -framework AppKit -framework IOKit -o "$O/InstallAssistant" "$H/src/Reinstall.m"
codesign -s - -f "$O/InstallAssistant"
python3.14 -I "$TOP/src/build" ssdinstall ssdpush-agent --into "$O/.src" >/dev/null
mv "$O/.src/ssdinstall" "$O/ssdinstall"
mv "$O/.src/ssdpush-agent-macos-x86_64" "$O/ssdpush-agent"
rm -rf "$O/.src"
