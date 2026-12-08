#!/bin/sh
# compare.sh: the Python recipe engine and work/recipe on the same real inputs, compared entry by entry.
#
#   proof/compare.sh TOP WORK [CASE...]
#
# TOP is a hao tree whose input rows are in its store; WORK a folder for everything this makes (about 5 GB; the images are
# clones and take no room). It clones the macOS 27 System image (row golden_gate_userspace), the Tahoe BaseSystem (row
# tahoe_basesystem) and the Kernel Debug Kit (row kdk) into WORK, attaches the clones read only (the rows' own files are
# never attached: an image is attached once at a time), expands the kit's kexts as tools/hao/src/recovery.py does, and runs
# the guarded tests TestRealPlan and TestRealOverlays. It detaches only what it attached. CASE: beta-v0.0.1,
# golden-gate-26B131, generic, recovery-mbp92, recovery-generic (default: all).
set -eu
TOP=$(cd "$1" && pwd); WORK=$2; shift 2
mkdir -p "$WORK/img" "$WORK/mnt/system" "$WORK/mnt/base"
WORK=$(cd "$WORK" && pwd)
row() { python3.14 -I "$TOP/pipeline/lock.py" where "$TOP/pipeline/inputs/$1" "$2" 2>/dev/null || sed -n 's/^[0-9a-f-]\{1,64\} //p' "$TOP/pipeline/inputs/$1/$2"; }
path() { case $1 in /*) echo "$1" ;; *) echo "$TOP/$1" ;; esac; }
system=$(path "$(row golden/26B131 golden_gate_userspace)")/filesystem.dmg
base=$(path "$(row 25G342 tahoe_basesystem)")
kdk=$(path "$(row 25G342 kdk)")
attached=""
cleanup() {
    for dev in $attached; do hdiutil detach "$dev" >/dev/null 2>&1 || hdiutil detach "$dev" -force >/dev/null 2>&1 || true; done
}
trap cleanup EXIT INT TERM
clone() { [ -f "$WORK/img/$(basename "$1")" ] || cp -c "$1" "$WORK/img/"; echo "$WORK/img/$(basename "$1")"; }
whole() { sed -n 's|^\(/dev/disk[0-9]*\)[[:space:]].*|\1|p' | head -1; }

if ! mount | grep -q " on $WORK/mnt/system "; then
    out=$(hdiutil attach -readonly -nobrowse -noverify -noautoopen -mountpoint "$WORK/mnt/system" "$(clone "$system")")
    attached="$attached $(echo "$out" | whole)"
fi
if ! mount | grep -q " on $WORK/mnt/base "; then
    # the BaseSystem image holds two volumes: the one named "macOS Base System" is the Recovery's
    out=$(hdiutil attach -readonly -nobrowse -noverify -noautoopen -nomount "$(clone "$base")")
    attached="$attached $(echo "$out" | whole)"
    for dev in $(echo "$out" | sed -n 's|^\(/dev/disk[0-9]*s[0-9]*\)[[:space:]].*|\1|p'); do
        if diskutil info "$dev" | grep -q 'Volume Name: *macOS Base System'; then
            diskutil mount readOnly -mountPoint "$WORK/mnt/base" "$dev" >/dev/null
        fi
    done
fi
if [ ! -d "$WORK/kdk/System/Library/Extensions" ]; then
    mkdir -p "$WORK/kdk-mount"
    out=$(hdiutil attach -readonly -nobrowse -noverify -noautoopen -mountpoint "$WORK/kdk-mount" "$(clone "$kdk")")
    pkgutil --expand-full "$WORK/kdk-mount/KernelDebugKit.pkg" "$WORK/kdk-expanded"
    hdiutil detach "$(echo "$out" | whole)" >/dev/null
    mkdir -p "$WORK/kdk/System/Library"
    mv "$WORK/kdk-expanded/KDK.pkg/Payload/System/Library/Extensions" "$WORK/kdk/System/Library/Extensions"
    rm -rf "$WORK/kdk-expanded"
fi
cases=$(echo "$*" | tr ' ' ':')
cd "$TOP/src/installer/hao-tui"
GOTOOLCHAIN=${GOTOOLCHAIN:-go1.27.4} HAO_RECIPE_TOP=$TOP HAO_RECIPE_WORK=$WORK HAO_RECIPE_SYSTEM=$WORK/mnt/system HAO_RECIPE_BASE=$WORK/mnt/base \
    HAO_RECIPE_KDK=$WORK/kdk HAO_RECIPE_CASES=$cases go test -count=1 -timeout 60m -run 'TestReal' -v ./work/recipe/
