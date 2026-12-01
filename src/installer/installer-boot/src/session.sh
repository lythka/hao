#!/bin/sh
# This window remains a controlled installer session, including on failure.
# Recovery has no other Terminal (Utilities > Terminal brings this window back), so the session itself offers the
# report for developers and a command line.
export TERM=xterm-256color
export HAO_INSTALLER_SESSION=1      # hao's failure texts then point at this window's choices, not at a command
printf '\033]0;hao installer\007'
LOCK=/private/var/run/hao-installer-session
DRIVE=/Volumes/HAO

report() {
    if [ -f "$DRIVE/report" ]; then
        /bin/sh "$DRIVE/report"
    else
        printf 'The USB installer could not be found, so no report was saved. Reconnect it and choose again.\n'
    fi
}

# choose: the choices after a stop. Returns 0 to try again, 1 when the window is closed.
choose() {
    while :; do
        printf '\n  Return   try again\n'
        printf '  R        save a report for developers onto the USB installer\n'
        printf '  C        open a command line (for troubleshooting; type exit to come back)\n'
        printf 'Choose, or close this window to stop: '
        IFS= read -r answer || return 1
        case $answer in
            '') return 0 ;;
            r|R) report ;;
            c|C) /bin/sh -i ;;
        esac
    done
}

if ! mkdir "$LOCK" 2>/dev/null; then
    printf 'The installer is already open in another window.\n'
    while :; do
        printf '\nPress R and Return to save a report for developers onto the USB installer, or close this window: '
        IFS= read -r answer || exit 1
        case $answer in r|R) report ;; esac
    done
fi
finish() {
    rmdir "$LOCK" 2>/dev/null
    /System/Library/CoreServices/hao-installer/foreground --restore
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP
if [ "$(id -u)" != 0 ]; then
    printf 'The installer could not get permission to prepare your disk.\nRestart this Mac from the USB installer and try again.\n'
    exit 1
fi
# No installer drive: the Mac this Recovery started from over the network (NetBoot) offers hao. Its release files and
# hao-VERSION.tar come from the server's /files/, the tar checked against SHA256SUMS before anything in it runs, then
# hao runs with the Recovery's own Python (patches/rec-python). The Recovery has no ssh-keygen, so a signature beside
# SHA256SUMS is not checked here; hao checks release.json's signature itself before it reads it.
PY=/usr/local/hao/python/bin/python3.12
SSD=/usr/local/ssdtools/ssdinstall
NET=/private/var/tmp/hao            # hao's own folder (tools/hao/hao), where the installer's screens look for it
REL=/private/var/tmp/hao-release    # release.json, SHA256SUMS (+ .sig) and hao-VERSION.tar as the server gave them
network() {
    [ -x "$PY" ] && [ -x "$SSD" ] || return 1
    printf 'Looking for the Mac this installer started from...\n'
    server=$("$SSD" find-servers --wait 10 2>/dev/null | awk -F'\t' '$1 == "SERVER" {print $2; exit}')
    [ -n "$server" ] || return 1
    rm -rf "$NET" "$REL" "$NET.unpack" && mkdir -p "$REL" || return 1
    for f in release.json SHA256SUMS; do
        curl -fsS -o "$REL/$f" "$server/files/$f" || return 1
    done
    for f in release.json.sig SHA256SUMS.sig; do
        curl -fsS -o "$REL/$f" "$server/files/$f" 2>/dev/null || rm -f "$REL/$f"
    done
    version=$(plutil -extract version raw -o - "$REL/release.json" 2>/dev/null) || return 1
    tar="hao-$version.tar"
    case $tar in */*|*..*) return 1 ;; esac
    curl -fsS -o "$REL/$tar" "$server/files/$tar" || return 1
    "$PY" -I -B -c '
import hashlib, sys
sums, name, path = sys.argv[1:]
want = {l.split()[1].lstrip("*"): l.split()[0] for l in open(sums) if len(l.split()) == 2}.get(name)
h = hashlib.sha256()
with open(path, "rb") as f:
    for b in iter(lambda: f.read(1 << 20), b""):
        h.update(b)
sys.exit(0 if want and h.hexdigest() == want else 1)' "$REL/SHA256SUMS" "$tar" "$REL/$tar" || {
        printf 'The files from the other Mac do not match the release. Nothing was run.\n'
        return 2
    }
    mkdir -p "$NET.unpack" && tar -xf "$REL/$tar" -C "$NET.unpack" || return 1
    found=$(find "$NET.unpack" -maxdepth 4 -path '*/tools/hao/hao' -type f | head -1)
    [ -n "$found" ] || return 1
    mv "${found%/tools/hao/hao}" "$NET" && rm -rf "$NET.unpack" || return 1
    HAO=$NET/tools/hao/hao
    cp "$REL/release.json" "$NET/tools/hao/release.json" || return 1
    export HAO_MIRROR="$server/files/mirror" HAO_SERVER="$server"
    return 0
}

printf 'Waiting for the USB installer...\n'
n=0
while [ ! -f "$DRIVE/install" ] && [ "$n" -lt 60 ]; do
    sleep 1
    n=$((n + 1))
    printf '\rWaiting for the USB installer... %s s' "$n"
done
printf '\n'
if [ ! -f "$DRIVE/install" ]; then
    if network; then
        if "$SSD" list-images --all 2>/dev/null | grep -q 'source=network'; then
            printf 'The other Mac offers macOS 27. Choose Install macOS Golden Gate in the Recovery window to install it.\n'
            exit 0
        fi
        while :; do         # no image offered: this Mac builds its own, with hao from the other Mac
            "$PY" -I -B "$HAO" build-image
            result=$?
            [ "$result" = 0 ] && { printf '\nmacOS 27 is ready. Choose Install macOS Golden Gate to install it.\n'; exit 0; }
            printf '\nBuilding macOS 27 stopped.\n'
            choose || exit "$result"
        done
    fi
    printf 'The USB installer could not be found, and no Mac offers this installer on the network.\n'
    printf 'Reconnect the USB installer, or the network cable, then restart this Mac from it.\n'
    exit 1
fi
while :; do
    /bin/sh "$DRIVE/install"
    result=$?
    if [ "$result" = 0 ]; then
        printf '\nInstallation finished. You can restart this Mac.\n'
        exit 0
    fi
    printf '\nThe installation stopped. Your disk may be incomplete.\n'
    choose || exit "$result"
done
