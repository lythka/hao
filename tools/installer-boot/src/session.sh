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
printf 'Waiting for the USB installer...\n'
n=0
while [ ! -f "$DRIVE/install" ] && [ "$n" -lt 60 ]; do
    sleep 1
    n=$((n + 1))
    printf '\rWaiting for the USB installer... %s s' "$n"
done
printf '\n'
if [ ! -f "$DRIVE/install" ]; then
    printf 'The USB installer could not be found.\nReconnect it, then restart this Mac from it.\n'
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
