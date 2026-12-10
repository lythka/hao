#!/usr/bin/env python3.14
"""materialize: make each declared file once, into pack overlays that hao patch and the installer apply.

  materialize.py SET TARGET BUILD --out DIR [--store DIR] [--system ROOT] [--packs auto|A,B] [--only PATH]... [--json]

The ledger (pipeline/ledger.py) gives every declared path its base and its writers in set order. Each path is
composed once: the base bytes when the first writer edits (OCLP's payload through its install map, Golden
Gate's system at --system, or a Tahoe donor payload), then each writer in turn: a whole file from its input row,
or an edit spec applied by src/host-tools/edit-engine (through --store, so an unchanged spec and input are reused by hash),
and an edited file is signed ad hoc once, after its last edit (macOS codesign), with the entitlements of the file
the spec's "entitlements_from" names when it has one. A file inside a declared tree that has its own declaration
(the same recipe edits it, e.g. hao-opencore's stamped HaoExec) is made by that declaration, not by the tree.

The result goes to DIR/<pack>/files/<path>, and DIR/<pack>/manifest.json records sha256, mode, owner and flags
(the format tools/hao reads). Install attributes come from the declaration's "install" first; a file taken from a
tar member (source "ARCHIVE!MEMBER") otherwise keeps the member's mode and numeric owner, as the hooks' `tar -xp
--numeric-owner` does, and the manifest's "dirs" carries every folder entry of that tar (mode, owner and mtime),
empty ones included, since `tar -x` creates them all (the report entry of the recipe's first file from that tar lists
them as "dirs", so an install plan knows which recipe creates them); anything else is root:wheel, 0755 for a Mach-O
and 0644 otherwise, with no flags. A folder declared with origin {"kind": "hao", "folder": true} and "install" {"mode", "owner"} is made by the
overlay install (empty or not) with that mode and owner: the manifest's "dirs" holds it. A file whose last writer declares "content": "seed" (bytes macOS changes after
install) carries "content": "seed" and that declaration's "reason" in its manifest entry, so `hao verify` checks
its presence and attributes, not its bytes.

A declaration with "unpack": true and "source" "ARCHIVE!MEMBER" installs what unpacking that archive of the row
puts there (Sources.archive_tree): a tar (.tar.gz too) as `tar -xp --numeric-owner`, a ditto cpio as `ditto -x` (its
AppleDouble entries become extended attributes), each member with its mode, numeric owner, mtime, flags, extended
attributes and links (manifest "links"), each folder entry made or given its attributes when it is there ("set");
"exclude" and install "owner", "flags" (added), "mode_clear" and "drop_xattrs" are what a script changed after
unpacking. Origin "build" is a file or folder of the recipe's make.sh output (make_outputs), with the staged modes.
An origin "moved_from" (a recovery recipe moving the Recovery's own file aside) is that file's bytes on --base-root
(the BaseSystem the overlay goes onto, read only), installed under its new path.
An edits entry with "after" is applied by its recipe's target step (deferred), as is any path under a "<...>" folder
the target names. A spec's sign "slice": "x86_64" signs that slice alone (signing.sign_slice).

An edit spec with "when_target" (src/host-tools/edit-engine) is applied only when the target's "platform_data" (pipeline/targets/
TARGET.json) has that key; on another target that writer is left out, and a path no writer is left for is "skipped"
(reported with the reason; the overlay plan then keeps its recipe on the hook, which sees the same target).

A path is "deferred" when it can only be made on the target (kc.link, kc.bind, cryptex.build, hao.embed-stub,
hao.stamp, files the hook generates) and "unresolved" when its source isn't found; both are reported with the reason, never
guessed. A deferred path also lists what it comes after on the target: the installed files its external op reads
(hao.stamp, kc.bind: the linked BootKC) and the declaration's "after" ("overlays": every overlay file installed first, e.g.
usr/lib/hao/native-identities, which is keyed on the CDHashes of the files as installed). DIR/report.json lists every
path's outcome; DIR/deferred.json lists the deferred paths in an order that satisfies those dependencies. A made
path's report entry also names its writers in set order, the files it made ("paths") and, as "base", the target
file it starts from or replaces ({path, sha256, edited}), so an image build installing the overlays
(pipeline/overlays.py, golden-run --from-overlays) can check it finds that file. A file from a tar member keeps the
member's "mtime" in the manifest unless its declaration gives install attributes.

Signatures: the materialiser signs with the host's codesign, which reserves no extra space after the blobs; the
builder VM's codesign reserves about 18 KB more per slice (zeros, or what an earlier signature left there; codesign
--signature-size 18000 reproduces its layout for a file signed once). Such a file differs from the image's in its
CDHash, size and LC_CODE_SIGNATURE/__LINKEDIT sizes only (src/host-tools/edit-engine/src/signing.py compare() reports it as a
note, not a problem; code_identity() is the same); anything keyed on CDHashes must therefore be generated from the
installed files, and a check pinned by sha256 names the code identity too (pipeline/cache-rebuild).
"""
import argparse
from collections.abc import Mapping
import hashlib
import json
import os
from pathlib import Path
import runpy
import shutil
import sys
import tarfile

TOP = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(TOP / 'src' / 'host-tools' / 'edit-engine' / 'src'))
import engine as ENGINE     # noqa: E402
import spec as SPEC         # noqa: E402
import store as STORE       # noqa: E402


def _edit_engine_signing():
    """The edit engine's signing.py by its path: tools/hao has a signing module of its own (release signatures), and
    in hao's process `import signing` gives that one (create-installer runs this module in process)."""
    import importlib.util
    path = TOP / 'src' / 'host-tools' / 'edit-engine' / 'src' / 'signing.py'
    spec = importlib.util.spec_from_file_location('edit_engine_signing', path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


SIGNING = _edit_engine_signing()

MACHO = (b'\xcf\xfa\xed\xfe', b'\xca\xfe\xba\xbe', b'\xca\xfe\xba\xbf')
OVERLAYS = 'overlays'      # an "after" entry: every overlay file of the build installed first


class Unresolved(Exception):
    pass


class Skipped(Exception):
    """Every writer of the path is an edit spec for other targets (when_target)."""


class Deferred(Exception):
    def __init__(self, message, after=()):
        super().__init__(message)
        self.after = list(after)


class Sources:
    """Where base files and input rows come from. Built from the repository's rows, or given directly in tests."""

    def __init__(self, rows=None, oclp_payload=None, oclp_map=None, system=None, tahoe_roots=(), builds=None,
                 base_root=None):
        self.base_root = base_root                 # the volume the overlay goes onto (a Recovery's BaseSystem): moves
        self.builds = builds                       # recipe -> its make.sh output folder (origin "build"), or None
        self.rows = rows or {}                     # row -> path (file or folder)
        self.oclp_payload = oclp_payload           # OCLP hardware artifact's payload folder
        self.oclp_map = oclp_map or []             # [(destination, operation, support_package_relative_path)]
        self.system = system                       # Golden Gate's own system root
        self.tahoe_roots = list(tahoe_roots)       # donor payload roots, each rooted at /
        self._tars = {}                            # archive path -> {member name: TarInfo}
        self._open = {}                            # archive path -> open TarFile, read through once

    def moved(self, rel):
        """The bytes of REL on the volume the overlay is installed onto (an origin "moved_from": the file keeps its
        bytes under its new path, and its old path gets what the recipe declares there)."""
        if not self.base_root:
            raise Unresolved('no --base-root for a file moved from %s' % rel)
        p = Path(self.base_root, rel)
        if p.is_file() and not p.is_symlink():
            return p.read_bytes()
        raise Unresolved('%s is not in %s' % (rel, self.base_root))

    @classmethod
    def from_repo(cls, assembly_rows, system=None, builds=None, base_root=None):
        art = assembly_rows.get('oclp_hardware')
        oclp_map = []
        if art and (Path(art) / 'install-map.json').is_file():
            m = json.loads((Path(art) / 'install-map.json').read_text())
            oclp_map = [(e['destination'].lstrip('/'), e['operation'], e['support_package_relative_path'])
                        for e in m.get('entries', [])]
        tahoe = []
        for row in sorted(assembly_rows):          # only the donor rows are read (CheckedRows copies what is read)
            path = assembly_rows.get(row) if row.startswith('tahoe_') and row.endswith('_donors') else None
            if path and Path(path, 'payload').is_dir():
                tahoe += [str(p) for p in sorted(Path(path, 'payload').iterdir()) if p.is_dir()]
        return cls(assembly_rows, str(Path(art) / 'payload') if art else None, oclp_map, system, tahoe, builds,
                   base_root)

    def base(self, path, kind):
        if self.base_root:                         # a Recovery overlay: an edited file's bytes are the BaseSystem's own
            p = Path(self.base_root, path)
            if p.is_file() and not p.is_symlink():
                return p.read_bytes()
            raise Unresolved('%s is not in %s' % (path, self.base_root))
        if kind == 'oclp':
            if path.startswith('EFI/'):
                raise Deferred('the EFI partition is built on the target (OpenCore config from build-efi)')
            hit = None
            for dest, op, rel in self.oclp_map:
                if path == dest or path.startswith(dest.rstrip('/') + '/'):
                    hit = Path(self.oclp_payload or '', rel, os.path.relpath(path, dest) if path != dest else '')
            if hit and hit.is_file():
                return hit.read_bytes()
            raise Unresolved('OCLP payload has no file for %s' % path)
        if kind == 'apple':
            if not self.system:
                raise Unresolved('no --system root for Golden Gate files')
            p = Path(self.system, path)
            if p.is_file():
                return p.read_bytes()
            raise Unresolved('%s is not in the Golden Gate system at %s' % (path, self.system))
        if kind == 'tahoe':
            for root in self.tahoe_roots:
                if Path(root, path).is_file():
                    return Path(root, path).read_bytes()
            raise Unresolved('no Tahoe donor payload has %s' % path)
        raise Unresolved('base kind %s' % kind)

    def entitlements_source(self, src):
        """The bytes of the signed file a sign spec's entitlements_from names (the layer's file, or a row's)."""
        if src.get('kind') == 'hao':
            return self.row_file(src['row'], src.get('source') or '', src.get('source'))
        return self.base(src['path'], src['kind'])

    def _tar(self, archive):
        """The open TarFile of ARCHIVE, indexed once (a harvest tar holds thousands of members)."""
        key = str(archive)
        if key not in self._open:
            t = self._open[key] = tarfile.open(archive)
            self._tars[key] = {m.name[2:] if m.name.startswith('./') else m.name: m for m in t.getmembers()}
        return self._open[key]

    def close(self):
        for t in self._open.values():
            t.close()
        self._open, self._tars = {}, {}

    def _members(self, archive):
        self._tar(archive)
        return self._tars[str(archive)]

    def row_file(self, row, path, source=None):
        """The bytes a whole-file origin installs: SOURCE inside the row when declared, the row itself when it is a
        file, else PATH inside it."""
        src = self.rows.get(row)
        if not src:
            raise Unresolved('row %s is not resolved' % row)
        src = Path(src)
        if source:
            archive, _, member = source.partition('!')
            if member:
                try:
                    t = self._tar(src / archive)
                    info = self._members(src / archive).get(member)
                    f = t.extractfile(info) if info is not None else None
                    if f is None:
                        raise KeyError(member)
                    return f.read()
                except (OSError, KeyError, tarfile.TarError) as x:
                    raise Unresolved('row %s: no %s in %s (%s)' % (row, member, archive, x))
            if (src / source).is_file():
                return (src / source).read_bytes()
            raise Unresolved('row %s has no %s' % (row, source))
        if src.is_file():
            return src.read_bytes()
        for cand in (src / path, src / 'root' / path, src / 'payload' / path, src / 'replace' / path):
            if cand.is_file():
                return cand.read_bytes()
        raise Unresolved('row %s (a folder) has no %s; declare "source" for it' % (row, path))

    def member_attrs(self, row, source):
        """(attributes, folders) of a tar member SOURCE ("ARCHIVE!MEMBER") of ROW, as `tar -xp --numeric-owner`
        installs it: {'mode', 'owner': 'UID:GID', 'mtime'} (the member's modification time, which `tar -x` keeps)
        and archive_dirs(): every folder the tar holds, above the member or not. None, {} for anything that is not a
        tar member."""
        archive, _, member = (source or '').partition('!')
        if not member or not self.rows.get(row):
            return None, {}
        info = self._members(Path(self.rows[row]) / archive).get(member)
        if info is None:
            return None, {}
        return member_meta(info), self.archive_dirs(row, archive)

    def archive_dirs(self, row, archive):
        """{folder: {'mode', 'owner', 'mtime'}} for every folder entry of the tar ARCHIVE in ROW (relative to the
        tar's root, which is the install root), empty ones included: `tar -xp --numeric-owner` creates each."""
        members = self._members(Path(self.rows[row]) / archive)
        return {name.rstrip('/'): member_meta(m) for name, m in sorted(members.items())
                if m.isdir() and name.rstrip('/') not in ('', '.')}

    def _tree_root(self, row, path, source=None):
        src = self.rows.get(row)
        if not src or not Path(src).is_dir():
            raise Unresolved('row %s is not a folder' % row)
        # never the whole row: a tree is the folder named by source, by its install path, or by its own name
        names = [source] if source else [path, 'root/' + path, os.path.basename(path)]
        for name in names:
            cand = Path(src) / name
            if cand.is_dir() and any(cand.rglob('*')):
                return cand
        # a tree the row's sha256 leaves out (`# hash: without`) is made later on the user's Mac (hao_runtime's AOT
        # caches after the first boot): a row made on this Mac has none yet, and the overlay installs it empty
        without = getattr(self.rows, 'without', lambda row: ())(row)
        if any(n == w.rstrip('/') or n.startswith(w.rstrip('/') + '/') for n in names[:2] for w in without):
            return None
        raise Unresolved('row %s has no folder for %s' % (row, path))

    def row_tree(self, row, path, source=None):
        cand = self._tree_root(row, path, source)
        return {} if cand is None else {str(Path(path, f.relative_to(cand))): f.read_bytes()
                                        for f in sorted(cand.rglob('*')) if f.is_file() and not f.is_symlink()}

    def row_tree_links(self, row, path, source=None):
        """{path: link attributes} of the symbolic links in the tree row_tree reads (a framework's Versions/Current
        and its top-level links), as the overlay installs them (manifest "links")."""
        cand = self._tree_root(row, path, source)
        if cand is None:
            return {}
        return {str(Path(path, f.relative_to(cand))): {'target': os.readlink(f), 'mode': '0755', 'owner': 'root:wheel'}
                for f in sorted(cand.rglob('*')) if f.is_symlink()}


    def archive(self, row, archive):
        """{member: Member} of ARCHIVE in ROW (ARCHIVE empty: the row file itself), read once (archive_members)."""
        src = self.rows.get(row)
        if not src:
            raise Unresolved('row %s is not resolved' % row)
        path = Path(src) / archive if archive else Path(src)
        key = 'archive:%s' % path
        if key not in self._tars:
            try:
                self._tars[key] = archive_members(path)
            except (OSError, ValueError, tarfile.TarError) as x:
                raise Unresolved('row %s: %s is not a readable archive (%s)' % (row, archive or 'the row', x))
        return self._tars[key]

    def build_tree(self, recipe, build, path, install=None):
        """({path/rel: bytes}, {path/rel: attributes}) of BUILD in RECIPE's make.sh output (origin "build"): the file,
        or every file under it, each with the staged file's mode, as `tar -cf - | tar -xf -` copies it (not its mtime:
        make.sh runs once per build, so a staged file's time is the build's)
        (INSTALL "owner", default root:wheel, and "mode_clear" as for an unpacked archive). A link is refused."""
        install = install or {}
        folder = self.builds(recipe) if self.builds else None
        if folder is None:
            raise Unresolved('%s: no make.sh output to read %s from' % (recipe, build))
        cand = Path(folder) / build
        if not cand.exists() or cand.is_symlink():
            raise Unresolved('%s: its make.sh output has no %s' % (recipe, build))
        found = [(path, cand)] if cand.is_file() else \
            [(str(Path(path, f.relative_to(cand))), f) for f in sorted(cand.rglob('*')) if not f.is_dir()]
        clear = int(install.get('mode_clear', '0'), 8)
        files, meta = {}, {}
        for dest, f in found:
            if f.is_symlink() or not f.is_file():
                raise Unresolved('%s: %s in its make.sh output is not a file' % (recipe, f.relative_to(folder)))
            st = f.stat()
            files[dest] = f.read_bytes()
            meta[dest] = {'mode': '%04o' % (st.st_mode & 0o7777 & ~clear), 'owner': install.get('owner', 'root:wheel'),
                          'flags': list(install.get('flags', []))}   # no mtime: make.sh runs per build
        return files, meta

    def archive_tree(self, row, path, source, install=None, exclude=()):
        """What `tar -xp --numeric-owner` (a tar, .tar.gz included) or `ditto -x` (a ditto cpio) unpacks of SOURCE
        ("ARCHIVE!MEMBER": every member at or under MEMBER; ARCHIVE empty for the row file itself) at PATH:
        ({path: bytes}, {path: file attributes}, {folder: attributes}, {path: link attributes}), each with its
        member's mode, numeric owner, mtime, flags and extended attributes. EXCLUDE: paths under PATH left out with
        everything below them (what the script removed after unpacking). INSTALL is what the script changed after
        unpacking: "owner" (chown -R: every entry), "flags" (chflags -R: added to every file and folder; a link keeps
        its own), "mode_clear" (chmod -R, e.g. "0022" for go-w: every entry; a link's mode is lchmod's) and
        "drop_xattrs" (xattr -r -d: those names removed from every entry)."""
        install = install or {}
        archive, _, top = source.partition('!')
        top = top.strip('/')
        members = self.archive(row, archive)
        if top and top not in members and not any(n.startswith(top + '/') for n in members):
            raise Unresolved('row %s: %s has nothing at %s' % (row, archive or 'the archive', top))
        clear = int(install.get('mode_clear', '0'), 8)
        drop = set(install.get('drop_xattrs', []))
        files, meta, dirs, links = {}, {}, {}, {}
        for name, m in sorted(members.items()):
            if top and name != top and not name.startswith(top + '/'):
                continue
            rel = name[len(top):].lstrip('/') if top else name
            if any(rel == x or rel.startswith(x.rstrip('/') + '/') for x in exclude):
                continue
            dest = str(Path(path, rel)) if rel else path
            attrs = {'mode': '%04o' % (m.mode & ~clear),
                     'owner': install.get('owner') or '%d:%d' % (m.uid, m.gid), 'mtime': m.mtime}
            flags = sorted(set(m.flags) | (set() if m.kind == 'l' else set(install.get('flags', []))))
            xattrs = {k: v.hex() for k, v in sorted(m.xattrs.items()) if k not in drop}
            if flags:
                attrs['flags'] = flags
            if xattrs:
                attrs['xattrs'] = xattrs
            if m.kind == 'd':
                dirs[dest] = dict(attrs, set=True)
            elif m.kind == 'l':
                links[dest] = dict(attrs, target=m.link)
            else:
                files[dest] = m.read()
                meta[dest] = dict(attrs, flags=flags)
        return files, meta, dirs, links


class Member:
    """One archive entry: kind 'f' (file), 'd' (folder) or 'l' (symbolic link); mode (permission bits), uid, gid,
    mtime (whole seconds), link (a link's target), flags (chflags names), xattrs ({name: bytes}); read() its bytes."""
    __slots__ = ('kind', 'mode', 'uid', 'gid', 'mtime', 'link', 'flags', 'xattrs', 'read')

    def __init__(self, kind, mode, uid, gid, mtime, link=None, flags=(), xattrs=None, read=lambda: b''):
        self.kind, self.mode, self.uid, self.gid, self.mtime = kind, mode & 0o7777, uid, gid, int(mtime)
        self.link, self.flags, self.xattrs, self.read = link, list(flags), dict(xattrs or {}), read


# chflags names a tar's SCHILY.fflags may carry: those an install sets (pipeline/patches.py INSTALL_FLAGS) and
# "compressed", how a file is stored (`tar -x` compresses such a file again; the install does the same, never the bit)
ARCHIVE_FLAGS = ('restricted', 'schg', 'uchg', 'sunlnk', 'hidden', 'nodump', 'compressed')


def archive_members(path):
    """{member name (no ./, no trailing /): Member} of the archive at PATH: a ditto cpio (odc, "070707") or a tar
    (plain or compressed, as tarfile reads it). Only files, folders and links; a tar's hard link reads as a file."""
    import base64
    from urllib.parse import unquote
    with open(path, 'rb') as f:
        magic = f.read(6)
    if magic == b'070707':
        return cpio_members(path)
    out = {}
    with tarfile.open(path) as t:
        for m in t:
            name = (m.name[2:] if m.name.startswith('./') else m.name).rstrip('/')
            if name in ('', '.'):
                continue
            xattrs, flags = {}, []
            for k, v in m.pax_headers.items():
                if k.startswith('LIBARCHIVE.xattr.'):          # bsdtar's form: URL-quoted name, base64 value
                    xattrs[unquote(k[len('LIBARCHIVE.xattr.'):])] = base64.b64decode(v + '=' * (-len(v) % 4))
                elif k == 'SCHILY.fflags':
                    flags = [x for x in v.split(',') if x]
            for k, v in m.pax_headers.items():                   # the GNU form, where bsdtar's is absent
                if k.startswith('SCHILY.xattr.') and k[len('SCHILY.xattr.'):] not in xattrs:
                    xattrs[k[len('SCHILY.xattr.'):]] = v.encode('utf-8', 'surrogateescape')
            unknown = set(flags) - set(ARCHIVE_FLAGS)
            if unknown:
                raise ValueError('%s: flags %s' % (name, ', '.join(sorted(unknown))))
            if m.isdir():
                kind = 'd'
            elif m.issym():
                kind = 'l'
            elif m.isfile() or m.islnk():
                kind = 'f'
            else:
                raise ValueError('%s: a %r entry (only files, folders and links are installed)' % (name, m.type))
            data = t.extractfile(m).read() if kind == 'f' else b''
            out[name] = Member(kind, m.mode, m.uid, m.gid, m.mtime, m.linkname if kind == 'l' else None, flags,
                               xattrs, lambda d=data: d)
    return out


def appledouble(blob):
    """{name: bytes} of the extended attributes an AppleDouble file ("._NAME") carries, as `ditto -x` restores them
    onto NAME: the Finder info (when not all zeros) as com.apple.FinderInfo, a resource fork (when not empty) as
    com.apple.ResourceFork, and every attribute of the Finder info entry's "ATTR" block."""
    import struct
    magic, _version = struct.unpack_from('>II', blob)
    if magic != 0x00051607:
        raise ValueError('not an AppleDouble file')
    count, = struct.unpack_from('>H', blob, 24)
    out = {}
    for i in range(count):
        eid, off, length = struct.unpack_from('>III', blob, 26 + 12 * i)
        if eid == 2 and length:
            out['com.apple.ResourceFork'] = blob[off:off + length]
        if eid == 9:
            if blob[off:off + 32] != bytes(32):
                out['com.apple.FinderInfo'] = blob[off:off + 32]
            at = blob.find(b'ATTR', off + 32, off + length)
            if at >= 0:
                n, = struct.unpack_from('>H', blob, at + 34)
                q = at + 36
                for _ in range(n):
                    q = (q + 3) & ~3
                    voff, vlen, _flags, nlen = struct.unpack_from('>IIHB', blob, q)
                    out[blob[q + 11:q + 10 + nlen].decode()] = blob[voff:voff + vlen]
                    q += 11 + nlen
    return out


def cpio_members(path):
    """{name: Member} of a ditto cpio (odc headers): each "._NAME" AppleDouble entry beside a member NAME becomes
    NAME's extended attributes and is not itself a member, as `ditto -x` restores it."""
    data = Path(path).read_bytes()
    raw, at = {}, 0
    while True:
        h = data[at:at + 76]
        if h[:6] != b'070707':
            raise ValueError('cpio header expected at %d' % at)
        mode, uid, gid = (int(h[18 + 6 * k:24 + 6 * k], 8) for k in range(3))
        mtime, namesize, size = int(h[48:59], 8), int(h[59:65], 8), int(h[65:76], 8)
        name = data[at + 76:at + 75 + namesize].decode('utf-8', 'surrogateescape')
        body = (at + 76 + namesize, size)
        at += 76 + namesize + size
        if name == 'TRAILER!!!':
            break
        name = name[2:] if name.startswith('./') else name
        if name not in ('', '.'):
            raw[name] = (mode, uid, gid, mtime, body)
    out = {}
    for name, (mode, uid, gid, mtime, (start, size)) in raw.items():
        folder, _, base = name.rpartition('/')
        prefix = folder + '/' if folder else ''
        if base.startswith('._') and prefix + base[2:] in raw and data[start:start + 4] == b'\x00\x05\x16\x07':
            continue                                    # NAME's AppleDouble: its attributes, below
        kind = {0o040000: 'd', 0o120000: 'l', 0o100000: 'f'}.get(mode & 0o170000)
        if kind is None:
            raise ValueError('%s: a cpio entry of mode %o (only files, folders and links are installed)' % (name, mode))
        xattrs = {}
        if prefix + '._' + base in raw:
            d_start, d_size = raw[prefix + '._' + base][4]
            if data[d_start:d_start + 4] == b'\x00\x05\x16\x07':
                xattrs = appledouble(data[d_start:d_start + d_size])
        body = data[start:start + size]
        link = body.decode('utf-8', 'surrogateescape') if kind == 'l' else None
        out[name] = Member(kind, mode, uid, gid, mtime, link, (), xattrs, lambda b=body, k=kind: b if k == 'f' else b'')
    return out


def member_meta(info):
    """{'mode', 'owner': 'UID:GID', 'mtime'} of a tar member, as `tar -xp --numeric-owner` leaves it."""
    return {'mode': '%04o' % (info.mode & 0o7777), 'owner': '%d:%d' % (info.uid, info.gid), 'mtime': int(info.mtime)}


def fat_parts(data):
    """([(cpu, subtype, align, bytes)] in table order, wide) of a universal file."""
    import struct
    magic, count = struct.unpack_from('>II', data)
    if magic not in (0xcafebabe, 0xcafebabf) or not 0 < count <= 64:
        raise Unresolved('not a universal Mach-O')
    wide, out = magic == 0xcafebabf, []
    for i in range(count):
        at = 8 + i * (32 if wide else 20)
        cpu, sub = struct.unpack_from('>II', data, at)
        start, length, align = struct.unpack_from('>QQI' if wide else '>III', data, at + 8)
        if start + length > len(data):
            raise Unresolved('universal slice past the end of the file')
        out.append((cpu, sub, align, data[start:start + length]))
    return out, wide


def fat_join(parts, wide):
    """A universal file of PARTS, each slice at the next offset its alignment allows, in table order."""
    import struct
    entry = 32 if wide else 20
    at = 8 + entry * len(parts)
    table, body = bytearray(struct.pack('>II', 0xcafebabf if wide else 0xcafebabe, len(parts))), []
    for cpu, sub, align, blob in parts:
        start = -(-at // (1 << align)) * (1 << align)
        body.append((start, blob))
        table += struct.pack('>IIQQII', cpu, sub, start, len(blob), align, 0) if wide else \
            struct.pack('>IIIII', cpu, sub, start, len(blob), align)
        at = start + len(blob)
    out = bytearray(at)
    out[:len(table)] = table
    for start, blob in body:
        out[start:start + len(blob)] = blob
    return bytes(out)


def sign_slice(data, sign_spec, original, ents):
    """DATA (universal, or a thin file of that architecture) with only its SIGN_SPEC["slice"] slice signed as
    SIGN_SPEC says and every other slice kept byte for byte (checked), e.g. a native program's edited
    x86_64 slice: the slice is cut out, signed on its own (ORIGINAL's same slice gives a preserved identifier) and put
    back, the file laid out again by fat_join."""
    one = {k: v for k, v in sign_spec.items() if k != 'slice'}
    if data[:4] == b'\xcf\xfa\xed\xfe':
        if SIGNING.slices(data)[0][3] != sign_spec['slice']:
            raise Unresolved('a thin %s file, not %s' % (SIGNING.slices(data)[0][3], sign_spec['slice']))
        return SIGNING.sign(data, one, original, ents, SPEC.codesign_args)
    parts, wide = fat_parts(data)
    hit = [i for i, (cpu, sub, _, _) in enumerate(parts) if SIGNING.slice_name(cpu, sub) == sign_spec['slice']]
    if len(hit) != 1:
        raise Unresolved('%d %s slices (sign "slice" needs exactly one)' % (len(hit), sign_spec['slice']))
    i = hit[0]
    try:
        before = next(b for cpu, sub, _, b in fat_parts(original)[0]
                      if SIGNING.slice_name(cpu, sub) == sign_spec['slice'])
    except (Unresolved, StopIteration, ValueError):
        before = original
    cpu, sub, align, thin = parts[i]
    new = list(parts)
    new[i] = (cpu, sub, align, SIGNING.sign(thin, one, before, ents, SPEC.codesign_args))
    out = fat_join(new, wide)
    if any(j != i and a[3] != b[3] for j, (a, b) in enumerate(zip(parts, fat_parts(out)[0]))):
        raise Unresolved('another slice changed (only the %s slice may)' % sign_spec['slice'])
    return out


def sign(data, sign_spec, original, sources=None):
    """DATA signed ad hoc as SIGN_SPEC says, once; ORIGINAL gives a preserved identifier, SOURCES the file whose
    entitlements SIGN_SPEC's entitlements_from names. A "slice" signs that slice of a universal file alone
    (sign_slice)."""
    ents = None
    if sign_spec.get('entitlements_from'):
        if sources is None:
            raise Unresolved('sign takes the entitlements of another file and no sources were given')
        ents = sources.entitlements_source(sign_spec['entitlements_from'])
    try:
        if sign_spec.get('slice'):
            return sign_slice(data, sign_spec, original, ents)
        return SIGNING.sign(data, sign_spec, original, ents, SPEC.codesign_args)
    except SIGNING.SignatureError as x:
        raise Unresolved(str(x))


def external_after(spec):
    """Installed paths SPEC's external ops read on the target (spec.EXTERNAL_INPUTS)."""
    out = []
    for e in spec['edits']:
        if e['kind'] == 'op':
            for arg in SPEC.EXTERNAL_INPUTS.get(e['op'], ()):
                if e.get('args', {}).get(arg):
                    out.append(e['args'][arg])
    return out


def compose(entry, root, sources, store, repo, facts=None, platform_data=None):
    """{path: bytes} for one ledger entry (a tree origin yields many paths). Edited files are signed once, after
    the last edit, as the last signing spec says. FACTS (a dict) gets 'base': {'path', 'sha256'} of the file on the
    target the first edit starts from (Golden Gate's, a donor's or OCLP's), when the composition read one, and
    'skipped': the writers left out for this target. PLATFORM_DATA is the target's platform_data (None: unknown,
    and then a spec with when_target is unresolved)."""
    facts = {} if facts is None else facts
    data, original, signing = None, None, None
    specs = {}
    for w in entry['writers']:
        if w['action'] == 'edits':
            wspecs = [SPEC.load(Path(root) / w['recipe'] / rel) for rel in (w.get('specs') or [w['spec']])]
            specs[id(w)] = wspecs
            for spec in wspecs:
                try:
                    why = SPEC.target_skip(spec, platform_data)
                except ValueError as x:
                    raise Unresolved(str(x))
                if why:
                    facts.setdefault('skipped', []).append({'recipe': w['recipe'], 'spec': w['spec'], 'reason': why})
                    break
    left = [w for w in entry['writers']
            if not any(s['recipe'] == w['recipe'] and s['spec'] == w.get('spec') for s in facts.get('skipped', []))]
    if not left:
        raise Skipped('; '.join('%s %s: %s' % (s['recipe'], s['spec'], s['reason']) for s in facts['skipped']))
    after = [a for w in left for a in (w.get('after') or [])]
    if entry['path'].startswith('<'):              # "<volume group UUID>/...": a folder only the target names
        raise Deferred('%s: its folder is named on the target' % entry['path'], after)
    for w in left:
        if w['action'] == 'origin':
            o = w['origin']
            if o.get('file'):                      # a file of the recipe folder, installed as it is
                data = (Path(root) / w['recipe'] / o['file']).read_bytes()
                original, signing = None, None
                facts.pop('base', None)
                continue
            if o.get('build'):                     # the recipe's make.sh output (a file, or a tree)
                files, meta = sources.build_tree(w['recipe'], o['build'], entry['path'], w.get('install'))
                facts['archive'] = {'files': meta, 'dirs': {}, 'links': {}}
                return files
            if o.get('moved_from'):                # the target volume's own file, under its new path
                data = sources.moved(o['moved_from'])
                original, signing = None, None
                facts['base'] = {'path': o['moved_from'], 'sha256': hashlib.sha256(data).hexdigest()}
                continue
            if not o.get('row'):
                raise Deferred('%s generates %s on the target' % (w['recipe'], entry['path']), after)
            if w.get('unpack'):                    # as `tar -xp` / `ditto -x` unpacks SOURCE (ARCHIVE!MEMBER)
                files, meta, dirs, links = sources.archive_tree(o['row'], entry['path'], w['source'],
                                                                 w.get('install'), w.get('exclude') or ())
                facts['archive'] = {'files': meta, 'dirs': dirs, 'links': links}
                return files
            if w.get('tree'):
                links = sources.row_tree_links(o['row'], entry['path'], w.get('source'))
                if links:
                    facts['links'] = links
                return sources.row_tree(o['row'], entry['path'], w.get('source'))
            data = sources.row_file(o['row'], entry['path'], w.get('source'))
            original, signing = None, None     # a whole file replaces what earlier writers made, signature included
            facts.pop('base', None)
            continue
        wspecs = specs[id(w)]
        spec = wspecs[0]
        ext_after = [a for sp in wspecs for a in external_after(sp)]
        if w.get('after'):                         # an edit its recipe's step applies on the target, after those paths
            raise Deferred('%s: %s %s is applied on the target' % (entry['path'], w['recipe'], w['spec']),
                           ext_after + after)
        for sp in wspecs:
            if sp.get('kind') == 'late':
                late_name = (sp.get('late') or {}).get('name') or 'late'
                raise Deferred('%s is made on the target (%s)' % (entry['path'], late_name),
                               ext_after + after)
            external = [e['op'] for e in sp['edits'] if e['kind'] == 'op' and e['op'] in SPEC.EXTERNAL_OPS]
            if external:
                raise Deferred('%s is made on the target (%s)' % (entry['path'], ', '.join(sorted(set(external)))),
                               ext_after + after)
        if data is None:
            inp, own = w.get('input'), entry.get('own_tree')
            if own and not inp:                       # the file the recipe's own tree installs
                if own.get('unpack'):                 # a member of the archive the recipe unpacks (rec-python)
                    tree = sources.archive_tree(own['row'], own['tree'], own['source'], own.get('install'),
                                                own.get('exclude') or ())[0]
                else:
                    tree = sources.row_tree(own['row'], own['tree'], own.get('source')) if own.get('row') else {}
                if entry['path'] not in tree:
                    raise Unresolved('%s: not in %s tree %s' % (entry['path'], own['recipe'], own['tree']))
                data = tree[entry['path']]
            elif inp and inp.get('row'):
                data = sources.row_file(inp['row'], entry['path'])
            elif inp:
                data = sources.base(inp['path'], inp['kind'])
                facts['base'] = {'path': inp['path'], 'sha256': hashlib.sha256(data).hexdigest()}
            else:
                data = sources.base(entry['path'], entry['base']['kind'])
                facts['base'] = {'path': entry['path'], 'sha256': hashlib.sha256(data).hexdigest()}
        original = data if original is None else original
        data, _ = ENGINE.apply_stored(spec, data, store, repo=str(repo))
        signing = spec.get('sign') or signing
    if signing:
        data = sign(data, signing, original, sources)
    return {entry['path']: data}


def origin_attrs(entry, sources):
    """(attributes, folders, archive) the file's last whole-file origin installs it with, when nothing edits it
    after that origin and the origin is a tar member (member_attrs; ARCHIVE is (row, tar)); else (None, {}, None)."""
    last = entry['writers'][-1]
    if last['action'] != 'origin' or last.get('tree') or not last['origin'].get('row'):
        return None, {}, None
    try:
        attrs, dirs = sources.member_attrs(last['origin']['row'], last.get('source'))
    except (OSError, tarfile.TarError):
        return None, {}, None
    return attrs, dirs, ((last['origin']['row'], last['source'].partition('!')[0]) if attrs else None)


def replaces(entry, sources):
    """{'base': {'path', 'sha256', 'edited': False}} for a whole file that replaces one a layer installed (what the
    recipe's hook expects to find there), or {} when no layer has it or it can't be read here."""
    try:
        data = sources.base(entry['path'], entry['base']['kind'])
    except (Unresolved, Deferred, OSError):
        return {}
    return {'base': {'path': entry['path'], 'sha256': hashlib.sha256(data).hexdigest(), 'edited': False}}


def deferred_order(deferred):
    """DEFERRED ([{path, after}]) in an order where every path comes after what it names: a path, or OVERLAYS,
    which means after every overlay file and every other deferred path that does not itself wait for OVERLAYS (the
    target's whole System as built)."""
    pending = {d['path']: d for d in deferred}
    done, out = set(), []
    while pending:
        last = {p for p, d in pending.items() if OVERLAYS in d.get('after', [])}
        ready = sorted(p for p, d in pending.items()
                       if all(a in done or a not in pending for a in d.get('after', []) if a != OVERLAYS)
                       and (OVERLAYS not in d.get('after', []) or not set(pending) - last))
        if not ready:                     # a cycle: report it in path order rather than loop
            ready = sorted(pending)
        for p in ready:
            out.append(pending.pop(p))
            done.add(p)
    return out


def materialize(ledger, root, sources, out, store_dir, pack_of, phase_of, *, repo=TOP, on_event=None, only=None,
                platform_data=None):
    """PLATFORM_DATA: the target's platform_data (pipeline/targets/*.json), for edit specs with when_target."""
    try:
        return _materialize(ledger, root, sources, out, store_dir, pack_of, phase_of, repo, on_event, only,
                            platform_data)
    finally:
        sources.close()


def _materialize(ledger, root, sources, out, store_dir, pack_of, phase_of, repo, on_event, only, platform_data):
    emit = on_event or (lambda e: None)
    out = Path(out)
    store = STORE.Store(store_dir)
    manifests, report = {}, []
    carried = set()                                   # (recipe, row, tar): a report entry lists that tar's folders
    for path, entry in sorted(ledger.items()):
        if only and path not in only:
            continue
        last = entry['writers'][-1]['recipe']
        pack = pack_of(last)
        facts = {}
        folder = entry['writers'][-1]
        if folder['action'] == 'origin' and folder['origin'].get('folder'):
            # a declared folder (origin "folder": true): made with its install mode and owner, empty or not
            if pack is None:
                report.append({'path': path, 'outcome': 'unpacked', 'reason': '%s is in no pack' % last, 'pack': None})
                continue
            m = manifests.setdefault(pack, {'format': 1, 'pack': pack, 'phase': phase_of(pack), 'files': {}})
            install = folder.get('install') or {}
            m.setdefault('dirs', {})[path] = {'mode': install.get('mode', '0755'),
                                              'owner': install.get('owner', 'root:wheel')}
            report.append({'path': path, 'outcome': 'made', 'files': 0, 'pack': pack, 'recipe': last,
                           'writers': [w['recipe'] for w in entry['writers']], 'paths': [], 'dirs': [path],
                           'folder': True})
            emit({'ev': 'made', 'path': path, 'pack': pack, 'files': 0})
            continue
        try:
            files = compose(entry, root, sources, store, repo, facts, platform_data)
        except Skipped as x:
            report.append({'path': path, 'outcome': 'skipped', 'reason': str(x), 'pack': pack, 'recipe': last})
            emit({'ev': 'skipped', 'path': path, 'reason': str(x)})
            continue
        except Deferred as x:
            report.append({'path': path, 'outcome': 'deferred', 'reason': str(x), 'pack': pack, 'recipe': last,
                           'after': x.after})
            emit({'ev': 'deferred', 'path': path, 'reason': str(x)})
            continue
        except (Unresolved, ENGINE.EditError, OSError) as x:
            report.append({'path': path, 'outcome': 'unresolved', 'reason': str(x), 'pack': pack})
            emit({'ev': 'unresolved', 'path': path, 'reason': str(x)})
            continue
        own = sorted(p for p in files if p != path and p in ledger)    # declared on their own: made there
        for p in own:
            del files[p]
        if pack is None:
            report.append({'path': path, 'outcome': 'unpacked', 'reason': '%s is in no pack' % last, 'pack': None})
            continue
        m = manifests.setdefault(pack, {'format': 1, 'pack': pack, 'phase': phase_of(pack), 'files': {}})
        install = next((w.get('install') for w in reversed(entry['writers']) if w.get('install')), None) or {}
        seed = entry['writers'][-1] if entry['writers'][-1].get('content') == 'seed' else None
        member, dirs, archive = origin_attrs(entry, sources)
        member = member or {}
        unpacked = facts.get('archive')                 # an archive tree: each member's own attributes
        if unpacked:
            dirs = unpacked['dirs']
        for p, data in files.items():
            dest = out / pack / 'files' / p
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(data)
            if unpacked:
                m['files'][p] = dict(unpacked['files'][p], sha256=hashlib.sha256(data).hexdigest())
                continue
            m['files'][p] = {'sha256': hashlib.sha256(data).hexdigest(),
                             'mode': install.get('mode') or member.get('mode') or
                                     ('0755' if data[:4] in MACHO else '0644'),
                             'owner': install.get('owner') or member.get('owner') or 'root:wheel',
                             'flags': install.get('flags', [])}
            if seed:
                m['files'][p].update(content='seed', reason=seed['reason'])
            if not install.get('mode') and member.get('mtime') is not None:
                m['files'][p]['mtime'] = member['mtime']       # as `tar -x` leaves it
        for d, attrs in dirs.items():
            m.setdefault('dirs', {})[d] = attrs
        for p, attrs in list((unpacked or {}).get('links', {}).items()) + list(facts.get('links', {}).items()):
            m.setdefault('links', {})[p] = attrs
        r = {'path': path, 'outcome': 'made', 'files': len(files), 'pack': pack, 'recipe': last,
             'writers': [w['recipe'] for w in entry['writers']], 'paths': sorted(files)}
        if facts.get('base'):
            r['base'] = dict(facts['base'], edited=True)      # the bytes the first edit reads must be these
        elif len(files) == 1 and path in files:
            r.update(replaces(entry, sources))
        if own:
            r['declared_separately'] = own
        if facts.get('skipped'):
            r['skipped_writers'] = facts['skipped']        # edit specs for other targets (when_target)
        if archive and dirs and (last,) + archive not in carried:
            carried.add((last,) + archive)
            r['dirs'] = sorted(dirs)                  # the recipe's `tar -x` creates these, files under them or not
        if unpacked:
            r['archive'] = True
            if unpacked['dirs']:
                r['dirs'] = sorted(unpacked['dirs'])  # made, or given their attributes when there, as tar -xp does
            if unpacked['links']:
                r['links'] = sorted(unpacked['links'])
        report.append(r)
        emit({'ev': 'made', 'path': path, 'pack': pack, 'files': len(files)})
    for pack, m in manifests.items():
        (out / pack).mkdir(parents=True, exist_ok=True)
        (out / pack / 'manifest.json').write_text(json.dumps(m, indent=1, sort_keys=True) + '\n')
    (out / 'report.json').write_text(json.dumps(report, indent=1) + '\n')
    order = deferred_order([{k: r[k] for k in ('path', 'recipe', 'pack', 'reason', 'after')}
                            for r in report if r['outcome'] == 'deferred'])
    (out / 'deferred.json').write_text(json.dumps(order, indent=1) + '\n')
    return report


LOCK = runpy.run_path(str(TOP / 'pipeline' / 'lock.py'))


def repo_locks(build, golden=None):
    """{row: its lock folder} from pipeline/inputs/golden/* (only golden/GOLDEN when given, as golden-run reads it),
    pipeline/inputs/BUILD and pipeline/inputs/common, first wins."""
    locks = {}
    for folder in (TOP / 'pipeline/inputs/golden', TOP / 'pipeline/inputs' / build, TOP / 'pipeline/inputs/common'):
        for sub in (([folder / golden] if golden else [folder / d for d in sorted(os.listdir(folder))])
                    if folder.name == 'golden' and folder.is_dir() else [folder]):
            if sub.is_dir():
                for r in LOCK['rows'](str(sub)):
                    locks.setdefault(r, sub)
    return locks


def repo_rows(build, golden=None):
    """{row: path} of repo_locks(): where each row's file is in the store (listings and tests; run() reads the rows
    through CheckedRows)."""
    tables = {}
    for r, lock in repo_locks(build, golden).items():
        tables.setdefault(lock, LOCK['rows'](str(lock)))
    return {r: tables[lock][r][1] for r, lock in repo_locks(build, golden).items()}


class CheckedRows(Mapping):
    """{row: path} for the materialiser, as the build reads its rows: the first time a row is read it is copied into
    FOLDER (a private folder of this run) and checked as copied (lock.py stage), and only that copy is read after.
    A row whose file is not there is not resolved (KeyError: Sources reports it); one that does not check stops."""

    def __init__(self, locks, folder):
        self.locks, self.folder, self.copies = dict(locks), Path(folder), {}

    def __getitem__(self, row):
        if row not in self.copies:
            lock = str(self.locks[row])
            where = Path(LOCK['where'](lock, row))
            if not os.path.lexists(where):
                raise KeyError(row)
            out = self.folder / row
            out.mkdir(mode=0o700)
            self.copies[row] = LOCK['stage'](lock, row, str(out / where.name))
        return self.copies[row]

    def without(self, row):
        """The paths ROW's sha256 leaves out (its `# hash: without` line): made later, so they may be absent."""
        return LOCK['without'](str(self.locks[row]), row) if row in self.locks else ()

    def __iter__(self):
        return iter(self.locks)

    def __len__(self):
        return len(self.locks)


def make_outputs(folder, given=None):
    """recipe -> its make.sh output folder, for origin "build": GIVEN[recipe] when the build staged it (golden-run:
    the share's hooks/NN-NAME/build, made by stages/inputs.sh), else `sh patches/NAME/make.sh FOLDER/NAME/build` run
    once on this Mac, as inputs.sh runs it."""
    made = dict(given or {})

    def lookup(recipe):
        if recipe not in made:
            script = TOP / 'patches' / recipe / 'make.sh'
            if not script.is_file():
                return None
            dest = Path(folder) / recipe / 'build'
            dest.parent.mkdir(parents=True)
            import subprocess
            subprocess.run(['sh', str(script), str(dest)], check=True, stdout=subprocess.DEVNULL)
            made[recipe] = dest
        return made[recipe]
    return lookup


class Expanded(Mapping):
    """ROWS with some rows read from a folder made from them at build time (EXPANDED: {row: folder}), e.g. the KDK
    dmg's System/Library/Extensions, expanded read only from the hash-checked row (as stages/inputs.sh expands it for
    the builder VM)."""

    def __init__(self, rows, expanded):
        self.rows, self.expanded = rows, dict(expanded)

    def __getitem__(self, key):
        return self.expanded[key] if key in self.expanded else self.rows[key]

    def without(self, key):
        return () if key in self.expanded else getattr(self.rows, 'without', lambda row: ())(key)

    def __iter__(self):
        return iter(set(self.rows) | set(self.expanded))

    def __len__(self):
        return len(set(self.rows) | set(self.expanded))


def run(setfile, target, build, out, store=None, system=None, packs='auto', only=None, golden=None, builds=None,
        base_root=None, expanded=None):
    """(report, ledger) of materialising SET for TARGET and BUILD into OUT, as the command line does. BUILDS:
    {recipe: its staged make.sh output} (make_outputs)."""
    patches = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
    ledger_mod = runpy.run_path(str(TOP / 'pipeline' / 'ledger.py'))
    defs = patches['load_packs']()
    selected = patches['detect_packs'](target, defs) if packs == 'auto' else packs.split(',')
    ledger = ledger_mod['build'](setfile, target, '%s/%s' % (golden, build) if golden else build)
    Path(out).mkdir(parents=True, exist_ok=True)
    private = LOCK['private_dir'](str(out))      # the run's checked row copies, removed when it is done
    try:
        rows = CheckedRows(repo_locks(build, golden), private)
        if expanded:
            rows = Expanded(rows, expanded)
        member = {r: n for n, d in defs.items() for r in d.get('recipes', [])}
        pack_of = lambda recipe: member.get(recipe) if member.get(recipe) in selected else None
        phase_of = lambda pack: defs[pack]['phase']
        report = materialize(ledger, TOP / 'patches', Sources.from_repo(rows, system, make_outputs(private, builds),
                                                                        base_root),
                             out,
                             store or str(Path(out) / 'store'), pack_of, phase_of, only=set(only) if only else None,
                             platform_data=SPEC.load_platform_data(target=target))
    finally:
        shutil.rmtree(private, ignore_errors=True)
    return report, ledger


def main(argv):
    p = argparse.ArgumentParser(prog='materialize.py', description=__doc__,
                                formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument('set'); p.add_argument('target'); p.add_argument('build')
    p.add_argument('--out', required=True); p.add_argument('--store'); p.add_argument('--system')
    p.add_argument('--packs', default='auto'); p.add_argument('--json', action='store_true')
    p.add_argument('--base-root', help='the volume the overlay goes onto (a Recovery\'s BaseSystem, read only): '
                   'the bytes of a file a recipe moves (origin "moved_from")')
    p.add_argument('--golden', metavar='BUILD', help='read Golden Gate rows from pipeline/inputs/golden/BUILD only')
    p.add_argument('--only', action='append', metavar='PATH', help='make only this declared path (repeatable)')
    a = p.parse_args(argv)
    report, _ = run(a.set, a.target, a.build, a.out, a.store, a.system, a.packs, a.only, a.golden,
                    base_root=a.base_root)
    counts = {}
    for r in report:
        counts[r['outcome']] = counts.get(r['outcome'], 0) + 1
    if a.json:
        print(json.dumps({'counts': counts, 'report': report}, indent=1))
    else:
        for r in report:
            if r['outcome'] != 'made':
                print('%-10s %s: %s%s' % (r['outcome'], r['path'], r['reason'],
                                          ' (after %s)' % ', '.join(r['after']) if r.get('after') else ''))
        print('\nmaterialize: %s' % ', '.join('%d %s' % (n, k) for k, n in sorted(counts.items())))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
