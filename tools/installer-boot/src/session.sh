#!/bin/sh
# This window remains a controlled installer session, including on failure.
export TERM=xterm-256color
printf '\033]0;hao installer\007'
LOCK=/private/var/run/hao-installer-session
if ! mkdir "$LOCK" 2>/dev/null; then
    printf 'The installer is already open in another window.\n'
    exit 1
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
printf 'Waiting for the USB installer...\n'
n=0
while [ ! -f /Volumes/HAO/install ] && [ "$n" -lt 60 ]; do
    sleep 1
    n=$((n + 1))
    printf '\rWaiting for the USB installer... %s s' "$n"
done
printf '\n'
if [ ! -f /Volumes/HAO/install ]; then
    printf 'The USB installer could not be found.\nReconnect it, then restart this Mac from it.\n'
    exit 1
fi
while :; do
    /bin/sh /Volumes/HAO/install
    result=$?
    if [ "$result" = 0 ]; then
        printf '\nInstallation finished. You can restart this Mac.\n'
        exit 0
    fi
    printf '\nThe installation stopped. Your disk may be incomplete.\n'
    printf 'Press Return to try again, or close this window to stop. '
    IFS= read -r answer || exit "$result"
done
