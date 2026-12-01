#!/bin/sh
# opencore-user (post, right after hao-opencore; pack user-opencore): a machine's own OpenCore stays theirs. hao-opencore
# sets boot-args and NVRAM Delete whole (its edit spec); this puts the user's own values back first, keeps hao's where
# the user has none, and checks the sections hao never changes.
set -eu
PY=${OCLP_PYTHON:-/private/var/ssdshare/py/bin/python3.12}
"$PY" -I "$P/src/merge_back.py" "$ESP/EFI/OC/config.plist" "$ESP/EFI/OC/config-yours.plist"
plutil -lint "$ESP/EFI/OC/config.plist"
