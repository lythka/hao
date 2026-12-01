#!/bin/sh
# The installer's session, started once when the Recovery's desktop starts (org.hao.installer), with no window: the
# user sees only the Recovery and Install macOS Golden Gate. Its one job is to make hao available to that installer:
# an installer drive carries it (DRIVE/hao and its kit), else it comes from the Mac this Recovery started from over the
# network (NetBoot). Every message goes to LOG; the installer's failure page saves a report (hao report) that has it.
LOG=/private/var/log/hao-installer-session.log
exec >>"$LOG" 2>&1
LOCK=/private/var/run/hao-installer-session
DRIVE=/Volumes/HAO
say() { printf '%s %s\n' "$(date '+%H:%M:%S')" "$*"; }

if ! mkdir "$LOCK" 2>/dev/null; then
    say 'the session is already running'
    exit 0
fi
trap 'rmdir "$LOCK" 2>/dev/null' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP
if [ "$(id -u)" != 0 ]; then
    say 'not root: the installer session runs as the Recovery'"'"'s root user'
    exit 1
fi
# No installer drive: the Mac this Recovery started from over the network (NetBoot) offers hao. Its release files and
# hao-VERSION.tar come from the server's /files/, the tar checked against SHA256SUMS before anything in it runs, then
# hao runs with the Recovery's own Python (patches/rec-python). The Recovery has no ssh-keygen, so a signature beside
# SHA256SUMS is not checked here; hao checks release.json's signature itself before it reads it. SERVER names the
# server for Install macOS Golden Gate (HAO_SERVER, HAO_MIRROR when it runs hao build-image).
PY=/usr/local/hao/python/bin/python3.12
SSD=/usr/local/ssdtools/ssdinstall
NET=/private/var/tmp/hao/hao        # hao's own folder (tools/hao/hao), where Install macOS Golden Gate looks for it
REL=/private/var/tmp/hao/release    # release.json, SHA256SUMS (+ .sig) and hao-VERSION.tar as the server gave them
SERVER=/private/var/tmp/hao/server
network() {
    [ -x "$PY" ] && [ -x "$SSD" ] || return 1
    say 'looking for the Mac this installer started from'
    server=$("$SSD" find-servers --wait 10 2>/dev/null | awk -F'\t' '$1 == "SERVER" {print $2; exit}')
    [ -n "$server" ] || return 1
    say "server $server"
    rm -rf /private/var/tmp/hao && mkdir -p "$REL" || return 1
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
        say "$tar does not match the release's SHA256SUMS: nothing in it was run"
        return 2
    }
    mkdir -p "$NET.unpack" && tar -xf "$REL/$tar" -C "$NET.unpack" || return 1
    found=$(find "$NET.unpack" -maxdepth 4 -path '*/tools/hao/hao' -type f | head -1)
    [ -n "$found" ] || return 1
    mv "${found%/tools/hao/hao}" "$NET" && rm -rf "$NET.unpack" || return 1
    cp "$REL/release.json" "$NET/tools/hao/release.json" || return 1
    printf '%s\n' "$server" > "$SERVER" || return 1
    say "hao $version from $server is in $NET"
    return 0
}

say 'waiting for the installer drive'
n=0
while [ ! -f "$DRIVE/install" ] && [ "$n" -lt 60 ]; do
    sleep 1
    n=$((n + 1))
done
if [ -f "$DRIVE/install" ]; then
    say "installer drive $DRIVE after $n s: Install macOS Golden Gate takes hao and its kit from it"
    exit 0
fi
if network; then
    exit 0
fi
say 'no installer drive, and no Mac offers this installer on the network'
exit 1
