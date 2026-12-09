#!/bin/sh
# compare.sh: golden-overlays.py and work/overlay install the same real plans from the same real overlays, compared.
#
#   proof/compare.sh TOP PROOF WORK [CASE...]
#
# TOP is a hao tree; PROOF the folder work/recipe/proof/compare.sh filled (PROOF/proof/CASE/python and python.meta, and
# its clone of the macOS 27 System image in PROOF/img); WORK a folder for everything this makes (about 12 GB a case, most
# of it clones). It attaches the clone read-only at WORK/mnt/system unless it is attached there, builds cmd/hao-volumes
# and runs the guarded test TestRealInstall. It detaches only what it attached. CASE: beta-v0.0.1, golden-gate-26B131,
# generic (default: all).
#
# For each case the test builds a folder for each volume with what the plan expects to find (from Apple's image, Tahoe's
# donor folders, OCLP's hardware payload and, for a file a base layer installs from the kit, the staged files), clones it, installs every recipe
# in the plan's order with golden-overlays.py into one clone and with work/overlay into another, and compares the records
# (byte for byte), the three volumes with hao-volumes list and compare, and the date of every path the plan dates. Then
# it does both again with each installer told that it is root, its chown and chflags calls recorded and not made, and
# compares the calls path by path.
#
# As an ordinary account that proves content, modes, links, user flags, extended attributes and dates, and for owners and
# system flags only that both installers would make the same calls. The real thing needs root, so in the builder VM:
#
#   1. On the build Mac, in TOP/src/installer/hao-tui (the VM has no Go):
#        go test -c -o overlay.test ./work/overlay && go build -o hao-volumes ./cmd/hao-volumes
#   2. Put into the VM: this tree (git archive), PROOF, overlay.test, hao-volumes, and the rows tahoe_native_donors,
#      tahoe_extensions_donors and oclp_hardware (or name their payload/system and payload/extensions in
#      HAO_OVERLAY_LAYERS, ":" between, and the hardware row's payload in HAO_OVERLAY_HARDWARE).
#   3. In the VM, as root: WORK on an APFS volume with owners (diskutil enableOwnership); two FAT volumes of 200 MB
#      (newfs_msdos -F 32), mounted at ESP/py and ESP/go.
#   4. HAO_OVERLAY_TEST=/path/overlay.test HAO_OVERLAY_VOLUMES=/path/hao-volumes HAO_OVERLAY_PYTHON=/kit/python3 \
#        HAO_OVERLAY_ESP=ESP sh proof/compare.sh TOP PROOF WORK
#
# There both installers run as root: owners are set by name and number, restricted is set, and hao-volumes compare (which
# compares uid, gid and all flags) has to print "0 differ" for system, data and esp of every case. The EFI partitions
# are real FAT there: the rename onto an existing file and the missing modes are the two things a plain folder does not
# show. To remove WORK afterwards: chflags -R norestricted WORK first.
set -eu
TOP=$(cd "$1" && pwd); PROOF=$(cd "$2" && pwd); WORK=$3; shift 3
mkdir -p "$WORK/mnt/system" "$WORK/bin"
WORK=$(cd "$WORK" && pwd)
PYTHON=${HAO_OVERLAY_PYTHON:-python3.14}
attached=""
cleanup() {
    for dev in $attached; do hdiutil detach "$dev" >/dev/null 2>&1 || hdiutil detach "$dev" -force >/dev/null 2>&1 || true; done
}
trap cleanup EXIT INT TERM
if ! mount | grep -q " on $WORK/mnt/system "; then
    out=$(hdiutil attach -readonly -nobrowse -noverify -noautoopen -mountpoint "$WORK/mnt/system" "$PROOF/img/filesystem.dmg")
    attached=$(echo "$out" | sed -n 's|^\(/dev/disk[0-9]*\)[[:space:]].*|\1|p' | head -1)
fi
# what the base layers put over Apple's System before the recipes: Tahoe's native roots and extensions
row() { "$PYTHON" -I -B "$TOP/pipeline/lock.py" where "$TOP/pipeline/inputs/25G342" "$1"; }
layers=${HAO_OVERLAY_LAYERS:-$(row tahoe_native_donors)/payload/system:$(row tahoe_extensions_donors)/payload/extensions}
hardware=${HAO_OVERLAY_HARDWARE:-$(row oclp_hardware)/payload}
cases=$(echo "$*" | tr ' ' ':')
cd "$TOP/src/installer/hao-tui"
export GOTOOLCHAIN=${GOTOOLCHAIN:-go1.27.4}
volumes=${HAO_OVERLAY_VOLUMES:-}
if [ -z "$volumes" ]; then
    volumes=$WORK/bin/hao-volumes
    go build -o "$volumes" ./cmd/hao-volumes
fi
export HAO_OVERLAY_PROOF=$PROOF/proof HAO_OVERLAY_SYSTEM=$WORK/mnt/system HAO_OVERLAY_LAYERS=$layers HAO_OVERLAY_WORK=$WORK/install
export HAO_OVERLAY_HARDWARE=$hardware HAO_OVERLAY_VOLUMES=$volumes HAO_OVERLAY_CASES=$cases HAO_OVERLAY_PYTHON=$PYTHON
if [ -n "${HAO_OVERLAY_TEST:-}" ]; then
    cd work/overlay && "$HAO_OVERLAY_TEST" -test.count=1 -test.timeout 120m -test.run 'TestRealInstall' -test.v
else
    go test -count=1 -timeout 120m -run 'TestRealInstall' -v ./work/overlay/
fi
