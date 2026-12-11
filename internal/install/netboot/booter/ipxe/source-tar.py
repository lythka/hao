#!/usr/bin/env python3.14
"""source-tar.py OUT: OUT/ipxe-v2.0.0-source.tar, the corresponding source of the NetBoot booter (iPXE, GPL-2.0).

A release that publishes the booter (row netboot_booter) publishes this file beside it (row netboot_booter_source,
release-classes.json "corresponding_source"). It holds:
  ipxe-TAG/...                        every file of iPXE at the commit build-ipxe.sh pins (TAG, COMMIT), from git
  hao-patcher/src/installer/netboot/  NOTICE.md and ipxe/ (build-ipxe.sh, quiet-banner.patch, embedded.ipxe,
                                      local-console.h): the patches, the embedded script and the build script
The archive is deterministic (release-classes.json "archive": POSIX pax, sorted, folders before their contents, mtime
0, owner 0, modes 0755/0644, links kept, no compression): the same commit and files give the same bytes on any Mac.
Source: IPXE_SRC (default store/inputs/ipxe-src/ipxe, as build-ipxe.sh), cloned at the tag when missing; the files
are read from the pinned commit's tree, never from the working tree (build-ipxe.sh patches it while it builds).
"""
import io
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile

HERE = Path(__file__).resolve().parent
NETBOOT = HERE.parent
TOP = HERE.parents[4]
OURS = ['NOTICE.md', 'ipxe/build-ipxe.sh', 'ipxe/embedded.ipxe', 'ipxe/local-console.h', 'ipxe/quiet-banner.patch']
PREFIX = 'hao-patcher/src/installer/netboot'


def pin():
    """(TAG, COMMIT) of build-ipxe.sh: one place names the iPXE the booter is built from."""
    m = re.search(r'^TAG=(\S+); COMMIT=([0-9a-f]{40})$', (HERE / 'build-ipxe.sh').read_text(), re.M)
    if not m:
        raise SystemExit('build-ipxe.sh names no TAG=...; COMMIT=... line')
    return m.group(1), m.group(2)


def git(src, *args, **kw):
    return subprocess.run(['git', '-C', str(src), *args], check=True, capture_output=True, **kw).stdout


def upstream(src, commit):
    """[(path, mode, kind, data)] of every entry of COMMIT's tree: kind 'file' or 'link' (data: the link target)."""
    out = []
    listing = git(src, 'ls-tree', '-r', '-z', '--full-tree', commit).split(b'\0')
    entries = [e for e in listing if e]
    shas = []
    for e in entries:
        meta, path = e.split(b'\t', 1)
        mode, kind, sha = meta.split(b' ')
        if kind != b'blob':
            raise SystemExit('%s: %s is a %s (iPXE has no submodules)' % (commit, path.decode(), kind.decode()))
        shas.append((path.decode('utf-8', 'surrogateescape'), mode.decode(), sha.decode()))
    batch = subprocess.run(['git', '-C', str(src), 'cat-file', '--batch'], check=True, capture_output=True,
                           input=''.join(s + '\n' for _, _, s in shas).encode()).stdout
    at = 0
    for path, mode, sha in shas:
        nl = batch.index(b'\n', at)
        got, _, size = batch[at:nl].decode().split(' ')
        if got != sha:
            raise SystemExit('git cat-file: %s, expected %s' % (got, sha))
        data = batch[nl + 1:nl + 1 + int(size)]
        at = nl + 1 + int(size) + 1
        out.append((path, mode, 'link' if mode == '120000' else 'file', data))
    return out


def members(src, tag, commit):
    """{archive path: (kind, data, executable)} of the source tar."""
    m = {}
    for path, mode, kind, data in upstream(src, commit):
        m['ipxe-%s/%s' % (tag, path)] = (kind, data, mode == '100755')
    for rel in OURS:
        p = NETBOOT / rel
        m['%s/%s' % (PREFIX, rel)] = ('file', p.read_bytes(), bool(p.stat().st_mode & 0o111))
    for path in list(m):
        parts = path.split('/')[:-1]
        for i in range(1, len(parts) + 1):
            m.setdefault('/'.join(parts[:i]), ('dir', b'', True))
    return m


def write(out, m):
    with tarfile.open(fileobj=out, mode='w', format=tarfile.PAX_FORMAT) as tar:
        for path in sorted(m):
            kind, data, executable = m[path]
            info = tarfile.TarInfo(path)
            info.mtime, info.uid, info.gid, info.uname, info.gname = 0, 0, 0, '', ''
            if kind == 'dir':
                info.type, info.mode = tarfile.DIRTYPE, 0o755
                tar.addfile(info)
            elif kind == 'link':
                info.type, info.linkname, info.mode = tarfile.SYMTYPE, data.decode('utf-8', 'surrogateescape'), 0o755
                tar.addfile(info)
            else:
                info.size, info.mode = len(data), 0o755 if executable else 0o644
                tar.addfile(info, io.BytesIO(data))


def source(tag, commit):
    src = Path(os.environ.get('IPXE_SRC') or TOP / 'store/inputs/ipxe-src/ipxe')
    if not (src / '.git').exists():
        subprocess.run(['git', 'clone', '--quiet', '--depth', '1', '--branch', tag, 'https://github.com/ipxe/ipxe.git',
                        str(src)], check=True)
    if subprocess.run(['git', '-C', str(src), 'cat-file', '-e', commit + '^{commit}'], capture_output=True).returncode:
        raise SystemExit('%s does not hold iPXE %s (%s)' % (src, tag, commit))
    return src


def build(out):
    tag, commit = pin()
    m = members(source(tag, commit), tag, commit)
    dest = Path(out) / ('ipxe-%s-source.tar' % tag)
    with open(dest, 'wb') as f:
        write(f, m)
    return dest


if __name__ == '__main__':
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    print(build(sys.argv[1]))
