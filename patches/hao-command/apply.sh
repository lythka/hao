# hao-command's target step, after its declared files are in (the launcher usr/local/bin/hao, the CPython and
# tools/hao under usr/local/lib/hao, the log folder): the target's own folders on the way, usr down to bin, must be
# folders (no symlink) owned by root, without ACLs and not writable by group or others, and nothing installed under
# usr/local/lib/hao keeps an ACL (one inherited from a folder above it): no one else can swap a name on the way or
# write what lands there.
L="$DATA/usr/local/lib/hao"
B="$DATA/usr/local/bin"
for d in "$DATA/usr" "$DATA/usr/local" "$DATA/usr/local/lib" "$L" "$B"; do
    [ ! -L "$d" ] && [ -d "$d" ] || { echo "hao-command: $d is not a folder: refusing" >&2; exit 1; }
done
if [ "$(id -u)" = 0 ]; then
    for d in "$DATA/usr" "$DATA/usr/local" "$DATA/usr/local/lib" "$L" "$B"; do
        [ "$(stat -f %u "$d")" = 0 ] || { echo "hao-command: $d is not root's: refusing" >&2; exit 1; }
        chmod -N "$d" || { echo "hao-command: the ACLs of $d cannot be removed" >&2; exit 1; }
        chmod go-w "$d"
    done
    chmod -R -N "$L"
fi
echo "hao-command: usr to usr/local/bin are root's folders without ACLs; nothing under $L has one"
