"""The assets folder: everything an image build reads, laid out as the build's store (each input row's path below
`store/`, plus the builder's own tools), so a fresh clone builds from it: `hao build-image REPO --assets DIR` links
the clone's `store` to DIR, checks every row and builds.

    make   (development) fill a new folder from our own store with APFS clones: the stand-in for `hao fetch` plus the
           producers that make each Apple-derived row on the user's Mac, until those run from the downloads
    check  every row the assembly reads is there and has its pinned hash; the builder's tools are there
    index  assets.json in the folder: every file with its size and sha256 (and every link), what a server offers
    fetch  a new folder from a server that serves an assets folder with its assets.json (the build Mac's NetBoot
           server for an installer booted over the network): each file checked by size and sha256

Rows are found as release-cut finds them (the set's recipes and the assembly's donor rows) plus the rows golden-run
always reads (KDK, both CPythons, site packages, the firmlink tool, OpenCore, PatcherSupportPkg, and OCLP's source as
the pinned oclp_source row, which a Mac without git builds from).
"""
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import runpy
import shutil
import subprocess
import urllib.parse
import urllib.request

TOP = Path(__file__).resolve().parents[3]
# golden-run's own inputs besides the set's (its used_rows), and the USB installer's Recovery (create-installer); the
# PatcherSupportPkg row follows from the OCLP commit; create-installer --netboot's booter; the disk writer a drive
# made --with-image carries (installer.ssdtools)
FIXED = ('kdk', 'python_arm64', 'python_x86_64', 'python_site', 'fl', 'tahoe_basesystem', 'oclp_source', 'installer_boot',
         'netboot_booter', 'ssdinstall', 'ssdpush_agent_x86_64')
# what the builder needs below store/ that no input row names: OCLP's source repository (git archive at the
# assembly's commit) and the builder VM (base image, tools, vmctl's Python)
TOOLS = ('oclp', 'vm/base', 'vm/bin', 'cache/vmctl-venv')
# a Mac that builds without the VM (an Intel Mac) needs none of these and no git: OCLP's source is the oclp_source row


def _lock():
    return runpy.run_path(str(TOP / 'pipeline' / 'lock.py'))


def oclp_psp(store, commit):
    """The PatcherSupportPkg version OCLP at COMMIT expects (lock.py psp), from the repository at that commit."""
    import re
    text = subprocess.run(['git', '-C', str(Path(store) / 'oclp'), 'show',
                           commit + ':opencore_legacy_patcher/constants.py'],
                          capture_output=True, text=True, check=True).stdout
    return re.search(r'patcher_support_pkg_version:\s*str\s*=\s*"([^"]+)"', text).group(1)


def rows(assembly_path, store):
    """[(row, lock folder, sha256 or '-', path relative to the repository)] for every input the build reads."""
    cut = runpy.run_path(str(TOP / 'pipeline' / 'release-cut'))
    a = json.loads(Path(assembly_path).read_text())
    folders = [TOP / 'pipeline/inputs/golden' / a['golden_build'], TOP / 'pipeline/inputs' / a['donor_build'],
               TOP / 'pipeline/inputs/common']
    lock = _lock()
    tables = [(f, lock['rows'](str(f))) for f in folders if f.is_dir()]
    names = [r for r, _ in cut['rows_for'](assembly_path)]
    import builder as BUILD     # both forms of the image (the shared cache rebuilt or Apple's): build-image asks which
    for other, _ in BUILD.cache_options(Path(assembly_path), a).values():
        if Path(other).resolve() != Path(assembly_path).resolve():
            names += [r for r, _ in cut['rows_for'](str(other))]
    names += list(FIXED) + ['opencore_' + a.get('opencore', 'release')]
    if any('efi_record' in rows for _, rows in tables):
        names += ['efi_record', 'efi_record_license', 'ocbinarydata_hfsplus', 'virtualsmc_release']
    if (Path(store) / 'oclp').exists():
        try:
            names.append('psp_' + oclp_psp(store, a['oclp']))
        except (OSError, subprocess.CalledProcessError):
            pass        # no git on this Mac: inputs.sh builds from the oclp_source row and checks its psp row itself
    out, seen = [], set()
    for name in names:
        if name in seen:
            continue
        seen.add(name)
        hit = next(((f, t[name]) for f, t in tables if name in t), None)
        if hit is None:
            out.append((name, None, None, None))
            continue
        folder, (sha, path) = hit
        out.append((name, folder, sha, os.path.relpath(path, TOP)))
    return out


def in_store(relative):
    """The path below store/ of a row path, or None for a row that is a tracked file of the checkout."""
    parts = Path(relative).parts
    return Path(*parts[1:]) if parts and parts[0] == 'store' and len(parts) > 1 else None


def check(assembly_path, store, here=False):
    """Problems, one line each: a row that is missing or has another hash, a builder tool that is missing. HERE: the
    build runs on this Mac without the builder VM, so it needs OCLP's source archive instead of the VM."""
    lock = _lock()
    problems = []
    for name, folder, sha, relative in rows(assembly_path, store):
        if folder is None:
            problems.append('%s: no input row names it' % name)
            continue
        below = in_store(relative)
        if below is None:
            # a tracked file of this checkout (the commit pins it): lock.py checks it where it is
            try:
                lock['path'](str(folder), name)
            except SystemExit as e:
                problems.append('%s: %s' % (name, e))
            continue
        # every other row is checked inside STORE, the folder named, not this checkout's store/ (a fresh clone
        # has none until build-image --assets links it)
        where = Path(store) / below
        if not where.exists():
            problems.append('%s: missing (%s)' % (name, below))
        elif sha != '-' and lock['row_hash'](str(folder), name, str(where)) != sha:   # its `# hash:` scope too
            problems.append('%s: %s is not %s' % (name, below, sha))
    if not here:
        for tool in TOOLS:
            if not (Path(store) / tool).exists():
                problems.append('builder: missing %s' % tool)
    return problems


def clone(src, dest):
    """An APFS clone of SRC (file or folder, links kept) at DEST; a plain copy where cloning is not possible."""
    dest.parent.mkdir(parents=True, exist_ok=True)
    if subprocess.run(['cp', '-c', '-R', '-p', str(src), str(dest)]).returncode:
        if src.is_dir():
            shutil.copytree(src, dest, symlinks=True)
        else:
            shutil.copy2(src, dest)


def make(dest, assembly_path, store):
    """Fill the new folder DEST from STORE: every row the assembly's build reads, at its path below store/, and the
    builder's tools. Returns [(what, path below DEST)]."""
    dest = Path(dest)
    if dest.exists() and any(dest.iterdir()):
        raise ValueError('%s is not empty' % dest)
    dest.mkdir(parents=True, exist_ok=True)
    made = []
    for name, folder, sha, relative in rows(assembly_path, store):
        below = in_store(relative) if relative else None
        if below is None or (dest / below).exists():
            continue
        src = Path(store) / below
        if not src.exists():
            raise ValueError('%s: %s is not in %s' % (name, below, store))
        clone(src, dest / below)
        made.append((name, str(below)))
    for tool in TOOLS:
        if (Path(store) / tool).exists() and not (dest / tool).exists():
            clone(Path(store) / tool, dest / tool)
            made.append(('builder', tool))
    return made


INDEX = 'assets.json'


def _sha256(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for block in iter(lambda: f.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def index(folder):
    """Write FOLDER/assets.json: {"format": 1, "files": [{path, size, sha256}], "links": [{path, target}]} for every
    regular file and symlink below FOLDER (paths relative, POSIX). Returns the index."""
    folder = Path(folder)
    files, links = [], []
    for root, dirs, names in os.walk(folder):
        dirs.sort()
        for name in sorted(names + [d for d in dirs if os.path.islink(os.path.join(root, d))]):
            path = Path(root) / name
            rel = path.relative_to(folder).as_posix()
            if rel == INDEX:
                continue
            if path.is_symlink():
                links.append(dict(path=rel, target=os.readlink(path)))
            elif path.is_file():
                files.append(dict(path=rel, size=path.stat().st_size, sha256=_sha256(path)))
    out = dict(format=1, files=files, links=links)
    (folder / INDEX).write_text(json.dumps(out, indent=1, sort_keys=True) + '\n')
    return out


def _safe(rel):
    p = PurePosixPath(rel)
    if p.is_absolute() or not p.parts or any(part in ('', '.', '..') for part in p.parts):
        raise ValueError('assets index: unsafe path %r' % rel)
    return Path(*p.parts)


def fetch(source, dest, opener=urllib.request.urlopen, on_file=None):
    """Fill DEST (new or holding an earlier, partial fetch) from SOURCE (http(s) or file URL of an assets folder that
    has assets.json): each file downloaded beside its place, checked by size and sha256, then renamed into place; a
    file already there with its sha256 is kept. Links are made as listed (inside DEST only). Returns the file count."""
    base = source.rstrip('/') + '/'
    with opener(base + INDEX) as r:
        listing = json.loads(r.read())
    if listing.get('format') != 1:
        raise ValueError('assets index format %r' % listing.get('format'))
    dest = Path(dest)
    dest.mkdir(parents=True, exist_ok=True)
    for row in listing['files']:
        target = dest / _safe(row['path'])
        if target.is_file() and target.stat().st_size == row['size'] and _sha256(target) == row['sha256']:
            continue
        target.parent.mkdir(parents=True, exist_ok=True)
        part = target.with_name(target.name + '.part')
        h, n = hashlib.sha256(), 0
        with opener(base + urllib.parse.quote(row['path'])) as r, open(part, 'wb') as f:
            for block in iter(lambda: r.read(1 << 20), b''):
                h.update(block); n += len(block); f.write(block)
        if n != row['size'] or h.hexdigest() != row['sha256']:
            part.unlink()
            raise ValueError('%s: got %d bytes, sha256 %s; the index says %d, %s'
                             % (row['path'], n, h.hexdigest(), row['size'], row['sha256']))
        os.replace(part, target)
        if on_file:
            on_file(row['path'])
    for row in listing.get('links', []):
        link = dest / _safe(row['path'])
        resolved = (link.parent / row['target']).resolve()
        if not str(resolved).startswith(str(dest.resolve()) + os.sep):
            raise ValueError('assets index: link %s leaves the folder' % row['path'])
        if not link.is_symlink():
            link.parent.mkdir(parents=True, exist_ok=True)
            link.symlink_to(row['target'])
    return len(listing['files'])
