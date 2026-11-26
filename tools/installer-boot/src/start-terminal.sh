#!/bin/sh
# Runs once in Recovery's Aqua session. Preferences live in its writable RAM
# home, not on the installer drive. No AppleEvents or extra GUI application.
HERE=/System/Library/CoreServices/hao-installer
/usr/bin/defaults import com.apple.Terminal "$HERE/Terminal.plist" || exit 1
rm -f /private/var/run/hao-installer-foreground
"$HERE/foreground" &
exec '/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal'
