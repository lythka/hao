#!/bin/sh
# hao @VERSION@: generated for this one immutable release. It names its own release and fetches only from it (and
# from the publishers release.json pins); the README's command is the only place that asks GitHub for the newest
# release. Run under `curl -fsSL URL | sh`; arguments go after `sh -s --`.
# The whole script is one function called on the last line, so a download cut off part way runs nothing.
main() {
set -eu
PATH=/usr/bin:/bin:/usr/sbin:/sbin
export PATH
umask 077
# exit codes as hao's own (docs/commands.md): 2 usage, 4 a file that is not the release's, 5 refused
fail() { echo "hao: $*" >&2; exit 4; }
refuse() { echo "hao: $*" >&2; exit 5; }
version='@VERSION@'
# true only for a release cut while tools/hao/data/unsigned-releases.json names its version
unsigned='@UNSIGNED@'
published='https://github.com/lythka/hao-patcher/releases/download/@VERSION@'
base=$published
proto='=https'
# HAO_RELEASE_BASE: only for testing a staged release before it is published (pipeline/release-test serves it on
# this Mac). It must be a loopback http URL; the release's GitHub address, or any other host, is refused.
if [ -n "${HAO_RELEASE_BASE:-}" ]; then
    case "$HAO_RELEASE_BASE" in
        http://127.0.0.1:[0-9]*|http://localhost:[0-9]*) ;;
        *) fail 'HAO_RELEASE_BASE is only for a staged release served on this Mac (http://127.0.0.1:PORT); unset it to use the published release';;
    esac
    case "$HAO_RELEASE_BASE" in *[!A-Za-z0-9:/._-]*) fail 'HAO_RELEASE_BASE has characters a URL here does not';; esac
    base=${HAO_RELEASE_BASE%/}
    proto='=http,https'
    echo "hao: testing the staged release $version from $base, not the published one" >&2
fi
# hao asks its questions on the terminal. Under `curl ... | sh` standard input is this script, so hao reads the
# terminal itself; without one there is nothing to answer with.
{ : </dev/tty; } 2>/dev/null || { echo 'hao: it needs a terminal: run the command in Terminal.' >&2; exit 2; }
[ "$(id -u)" != 0 ] || refuse 'run hao as your normal account, not as root; it asks for your password when needed'
case "$(uname -m)" in arm64) arch=arm64;; x86_64) arch=x86_64;; *) refuse "hao runs on Macs with Apple silicon or an Intel processor, not on $(uname -m) (unsupported architecture)";; esac
work="$PWD/hao-$version"
[ ! -L "$work" ] || fail "the folder hao-$version is a link; move it away and run the command again"
mkdir -p "$work"
[ "$(stat -f %u "$work")" = "$(id -u)" ] || fail "the folder hao-$version belongs to another account; run the command in a folder of yours"
chmod 700 "$work"
# The work folder keeps others out. Inside it files get their usual permissions: an input's checksum covers its
# permission bits, so a kit unpacked with a private mask makes inputs that never match the release.
umask 022
cd "$work"
for managed in kit runtime metal downloads store; do
    [ ! -L "$managed" ] || fail "hao-$version/$managed is a link; move the folder hao-$version away and run the command again"
done
lock="$work/.lock"
# The lock names the run that holds it. One whose process is gone (the Mac lost power, the run was killed) is taken
# over; an empty one (an older bootstrap's) is not, as before.
if ! mkdir "$lock" 2>/dev/null; then
    owner=$(cat "$lock/pid" 2>/dev/null || true)
    case "$owner" in ''|*[!0-9]*) refuse "another hao run owns $lock; after an interrupted run remove that empty folder";; esac
    ! kill -0 "$owner" 2>/dev/null || refuse "another hao run (process $owner) is using hao-$version; wait for it to end"
    rm -rf "$lock"
    mkdir "$lock" 2>/dev/null || refuse "another hao run owns $lock"
fi
echo $$ > "$lock/pid"
mkdir -p downloads
scratch=$(mktemp -d "$work/.verify.XXXXXXXX") || fail "cannot make a working folder in hao-$version"
trap 'rm -rf "$scratch" "$lock"' EXIT
trap 'exit 4' HUP INT TERM
cat > "$scratch/allowed" <<'KEY'
hao-release @KEY@
KEY
# where a file of this release is read: the published release, or the staged one under test
local_url() {
    case "$1" in "$published"/*) echo "$base/${1#"$published"/}";; *) echo "$1";; esac
}
# fetch URL DESTINATION [FILE] [archive]
fetch() {
    url=$(local_url "$1")
    if [ "${4:-}" = archive ]; then
        # DESTINATION is kept when a run stops: the next one continues it (-C -) rather than start 1.4 GB again. A
        # connection that stalls (under 1 KB/s for 2 minutes) or drops part way is retried from where it stopped.
        curl --fail --progress-bar --show-error --location --proto "$proto" --tlsv1.2 --retry 5 --retry-all-errors \
            --speed-limit 1024 --speed-time 120 -C - "$url" -o "$2" || {
            rc=$?
            # 33: the server cannot continue a partial file: the next run starts it again
            [ "$rc" != 33 ] || rm -f "$2"
            fail "download interrupted: $url; run the same command again: it continues where it stopped"
        }
        return
    fi
    curl --fail --silent --show-error --location --proto "$proto" --tlsv1.2 --retry 3 "$url" -o "$2" || fail "download interrupted: $url; run the same command again"
}
echo "hao $version: checking the release" >&2
if [ "$unsigned" = true ]; then
    echo 'This developer preview is not signed. hao checks every file against SHA256SUMS.' >&2
    HAO_UNSIGNED_NOTICE=1
    export HAO_UNSIGNED_NOTICE
fi
for name in release.json SHA256SUMS; do
    fetch "$published/$name" "$scratch/$name"
    [ "$unsigned" != true ] || continue
    fetch "$published/$name.sig" "$scratch/$name.sig"
    ssh-keygen -Y verify -f "$scratch/allowed" -I hao-release -n hao-release -s "$scratch/$name.sig" < "$scratch/$name" >/dev/null 2>&1 || fail "bad signature: $name is not signed by hao's release key; download nothing more and report it"
done
hash() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
# Read only authenticated JSON, with macOS's JSON parser (no Python needed yet).
field() { plutil -extract "$1" raw -o - "$scratch/release.json" 2>/dev/null || fail "release.json is incomplete ($1); run the same command again"; }
[ "$(field version)" = "$version" ] || fail "the release file is for another version than $version; run the command again"
expected=$(awk '$2 == "release.json" {print $1}' "$scratch/SHA256SUMS")
[ "$(hash "$scratch/release.json")" = "$expected" ] || fail 'release.json does not match its SHA256SUMS; run the command again'
plain_name() {
    case "$1" in ''|.*|-*|*/*|*[!A-Za-z0-9._+-]*) fail "invalid file name in release.json: $1";; esac
}
# what LABEL: a release.json name (bundle, kit, metal, python_ARCH) in a user's words
what() {
    case "$1" in
        bundle) echo 'the release archive';;
        kit) echo 'the installer files';;
        metal) echo 'the Metal shader tools';;
        python_*) echo 'Python';;
        *) echo 'the tools';;
    esac
}
# pinned LABEL URL SIZE SHA256 [FILE]: the file in downloads/SHA256, fetched unless already there and intact.
pinned() {
    case "$3" in *[!0-9]*|'') fail "release.json is damaged (the size of $(what "$1"))";; esac
    case "$4" in *[!0-9a-f]*|'') fail "release.json is damaged (the SHA256 of $(what "$1"))";; esac
    [ "${#4}" = 64 ] || fail "release.json is damaged (the SHA256 of $(what "$1"))"
    case "$2" in https://*) ;; *) fail "release.json is damaged (the address of $(what "$1") is not HTTPS)";; esac
    asset="$work/downloads/$4"
    [ ! -L "$asset" ] || fail "hao-$version/downloads/$4 is a link; move the folder hao-$version away and run the command again"
    if [ ! -f "$asset" ] || [ "$(hash "$asset")" != "$4" ]; then
        case "$1" in
            bundle|kit) label='the release';;
            python_*) label='Python';;
            *) label='tools';;
        esac
        # sizes in decimal units, as hao and the Finder give them
        printf 'Downloading %s (%s)\n' "$label" "$(awk -v b="$3" 'BEGIN { if (b >= 1e9) printf "%.2f GB", b / 1e9; else printf "%d MB", (b + 999999) / 1e6 }')" >&2
        # a partial download of this very file (named by its SHA256) in this private folder; checked whole below
        part="$asset.part"
        [ ! -L "$part" ] || fail "hao-$version/downloads/$4.part is a link; move the folder hao-$version away and run the command again"
        if [ ! -f "$part" ] || [ "$(stat -f %z "$part")" -lt "$3" ]; then
            fetch "$2" "$part" "${5:-}" archive
        fi
        if [ "$(stat -f %z "$part")" != "$3" ] || [ "$(hash "$part")" != "$4" ]; then
            rm -f "$part"
            fail "a download did not match the release: $(what "$1"); run the same command again"
        fi
        mv "$part" "$asset"
    fi
}
optional() { plutil -extract "$1" raw -o - "$scratch/release.json" 2>/dev/null || true; }
get_asset() {
    file=$(optional "bootstrap.$1.file")
    [ -z "$file" ] || plain_name "$file"
    pinned "$1" "$(field "bootstrap.$1.url")" "$(field "bootstrap.$1.size")" "$(field "bootstrap.$1.sha256")" "$file"
}
# One archive holds every file of ours. It is checked whole, then each member taken from it is checked again
# against its own SHA256 in the signed release.json.
bundle=
if plutil -extract bundle json -o /dev/null "$scratch/release.json" 2>/dev/null; then
    file=$(field bundle.file)
    plain_name "$file"
    pinned bundle "$(field bundle.url)" "$(field bundle.size)" "$(field bundle.sha256)" "$file"
    bundle=$asset
    mkdir "$scratch/members"
fi
member() {
    file=$(field "bootstrap.$1.file")
    plain_name "$file"
    digest=$(field "bootstrap.$1.sha256")
    tar -xf "$bundle" -C "$scratch/members" "$file" || fail "the release archive lacks $file"
    asset="$scratch/members/$file"
    [ -f "$asset" ] && [ ! -L "$asset" ] || fail "not a file in the release archive: $file"
    [ "$(hash "$asset")" = "$digest" ] || fail "a file did not match the release: $(what "$1"); run the same command again"
}
if [ -n "$bundle" ]; then member kit; else get_asset kit; fi
kit_asset=$asset
metal_asset=
if plutil -extract bootstrap.metal json -o /dev/null "$scratch/release.json" 2>/dev/null; then
    if [ -n "$bundle" ]; then member metal; else get_asset metal; fi
    metal_asset=$asset
fi
app_asset=
if plutil -extract bootstrap.app json -o /dev/null "$scratch/release.json" 2>/dev/null; then
    if [ -n "$bundle" ]; then member app; else get_asset app; fi
    app_asset=$asset
fi
get_asset "python_$arch"
python_asset=$asset
# Re-extract verified archives; an interrupted or locally edited tree is never reused.
mkdir "$scratch/kit" "$scratch/runtime" "$scratch/metal"
echo 'Unpacking hao and its Python (every file checked)' >&2
tar -xzf "$kit_asset" -C "$scratch/kit" || fail 'cannot unpack the release files; run the same command again'
tar -xzf "$python_asset" -C "$scratch/runtime" || fail 'cannot unpack Python; run the same command again'
if [ -n "$metal_asset" ]; then
    tar -xf "$metal_asset" -C "$scratch/metal" || fail 'cannot unpack the Metal shader tools; run the same command again'
fi
py="$scratch/runtime/python/bin/python3.12"
[ -x "$py" ] || fail 'the Python download has no interpreter; run the same command again'
"$py" -I -S -c 'import platform,sys; sys.exit(platform.machine()!=sys.argv[1])' "$arch" || fail 'wrong Python architecture'
# The store lives outside both the replaceable kit and disposable scratch folder.
# Migrate an earlier kit only to this persistent location; never delete it on failure.
if [ -L kit/store ]; then
    [ "$(readlink kit/store)" = ../store ] || fail "hao-$version/kit/store is not as hao left it; move the folder hao-$version away and run the command again"
elif [ -e kit/store ]; then
    [ ! -e store ] || fail "hao-$version holds prepared files twice (kit/store and store); move one away and run the command again"
    mv kit/store store || fail "cannot move hao-$version/kit/store to hao-$version/store; run the command again"
fi
mkdir -p store
ln -s ../store "$scratch/kit/store"
rm -rf kit runtime metal
mv "$scratch/kit" kit
mv "$scratch/runtime" runtime
mv "$scratch/metal" metal
if [ -n "$metal_asset" ]; then
    HAO_METAL_LLVM="$work/metal"
    export HAO_METAL_LLVM
fi
if [ -n "$bundle" ]; then
    # hao takes the release's other files from the archive already checked here
    HAO_BUNDLE="$bundle"
    export HAO_BUNDLE
fi
cp "$scratch/release.json" "$scratch/SHA256SUMS" kit/tools/hao/
[ "$unsigned" = true ] || cp "$scratch/release.json.sig" "$scratch/SHA256SUMS.sig" kit/tools/hao/
rm -f hao-app
if [ -n "$app_asset" ]; then
    cp "$app_asset" hao-app && chmod 755 hao-app || fail "cannot write hao-$version/hao-app"
fi
# hao-VERSION/hao: this release's hao for later commands (hao report, hao doctor), with no download; without a command
# on a terminal it opens the app, as this script does
rm -f hao
cat > hao <<'LAUNCH' || fail "cannot write hao-$version/hao"
#!/bin/sh
here=$(cd "$(dirname "$0")" && pwd)
PATH="$here/runtime/python/bin:$PATH"
export PATH
if [ "$#" = 0 ] && [ -x "$here/hao-app" ] && [ -z "${HAO_CLI:-}" ] && [ -t 0 ] && [ -t 1 ] && [ "${TERM:-dumb}" != dumb ]; then
    f="$here/downloads/$(cat "$here/.bundle" 2>/dev/null)"
    [ ! -f "$f" ] || { HAO_BUNDLE=$f; export HAO_BUNDLE; }
    [ ! -d "$here/metal" ] || [ -z "$(ls -A "$here/metal")" ] || { HAO_METAL_LLVM="$here/metal"; export HAO_METAL_LLVM; }
    exec "$here/hao-app"
fi
exec "$here/runtime/python/bin/python3.12" -I -B "$here/kit/tools/hao/hao" "$@"
LAUNCH
echo "${bundle##*/}" > .bundle    # the checked archive in downloads/, for the launcher
chmod 755 hao
PATH="$work/runtime/python/bin:$PATH"
export PATH
# Without a command the app opens, when the release has one and this is a terminal it can draw on. HAO_CLI=1 keeps
# the plain questions.
if [ "$#" = 0 ] && [ -x hao-app ] && [ -z "${HAO_CLI:-}" ] && [ -t 1 ] && [ "${TERM:-dumb}" != dumb ]; then
    "$work/hao-app" </dev/tty
    exit
fi
[ "$#" -gt 0 ] || set -- create-installer
"$work/runtime/python/bin/python3.12" -I -B "$work/kit/tools/hao/hao" "$@" </dev/tty
}
main "$@"
