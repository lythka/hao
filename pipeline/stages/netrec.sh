#!/bin/zsh
# netrec.sh TARGET_JSON BASESYSTEM_DMG OUT: the disk the NetBoot server sanboots for TARGET's model, on this Mac, no sudo.
# OUT/http/<model>/netrec.img = raw GPT disk, one FAT32 partition (Microsoft Basic Data):
#   \EFI\BOOT\  the target's OpenCore (the ESP of targets/<model>.json "esp", as OCLP installs it) with OpenCore.efi as
#               BOOTX64.EFI: iPXE's sanboot starts \EFI\BOOT\BOOTX64.EFI, and OpenCore takes that folder as its root
#   \com.apple.recovery.boot\BaseSystem.dmg   the Recovery (OpenCore reads it into RAM)
# plus OUT/http/<model>/netrec.md5 and boot.ipxe (iPXE script; @SERVER@ is filled in by netboot-server.py).
# The disk itself is made by tools/hao/src/stick.py netrec (write_netrec), the one writer of the NetBoot Recovery:
# hao create-installer --netboot calls the same function, and its OpenCore config is the USB installer's (stick.opencore_config:
# DmgLoading Any, BlessOverride to the Recovery folder, ScanPolicy 0x801, RequestBootVarRouting off, amfi=0x80, ...).
set -eu
TJ=${1:?target json}; DMG=${2:?BaseSystem.dmg}; OUT=${3:?out folder}
P=${0:A:h:h}; L=(python3 -I $P/lock.py)
MODEL=$($L target $TJ model); ESPTAR=$($L path $TJ esp)
M=$OUT/http/$MODEL; mkdir -p $M
dsz=$(stat -f %z $DMG)
python3 -I $P:h/tools/hao/src/stick.py netrec $ESPTAR $DMG $M
enc=${MODEL//,/%2C}
cat > $M/boot.ipxe <<EOF
#!ipxe
# Recovery for $MODEL, BaseSystem.dmg md5 $(md5 -q $DMG | cut -c1-8) (pipeline/stages/netrec.sh, $(date +%Y-%m-%d)).
# Download screen (the NetBoot server iPXE's ssdsplash: Apple logo + bar; never fatal): the download fills the bar to 48 %, the kernel
# and the Language Chooser the rest. \${ssdstyle} globe (ssd-ipxe-globe.efi): the Internet Recovery look instead.
iseq \${ssdstyle} globe && goto globe ||
ssdsplash $dsz 480 || echo netrec: no download screen
sanboot --no-describe http://@SERVER@/$enc/netrec.img || goto failed
:globe
ssdsplash $dsz 1000 globe || echo netrec: no download screen
sanboot --no-describe http://@SERVER@/$enc/netrec.img || goto failed
:failed
echo netrec: sanboot of $MODEL from @SERVER@ failed, returning to the firmware in 30 s
sleep 30
exit 1
EOF
ls -l $M
