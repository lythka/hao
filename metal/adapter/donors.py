#!/usr/bin/env python3
"""donors.py: where a donor OS keeps a GPU bundle's executables, what they load, and cutting one out of a dyld cache.

  donors.py inventory EXTENSIONS [--name PATTERN]... [--cache DIR ARCH] [--map MAP]
      every bundle and kext under EXTENSIONS (a donor's System/Library/Extensions) whose name contains a PATTERN:
      its files and sizes, and whether its CFBundleExecutable is there. A missing executable is looked up as
      /System/Library/Extensions/<bundle>/Contents/MacOS/<executable> in the donor's dyld cache (--cache: the cache
      file that holds it, its LC_UUID and segments) or in the cache's .map (--map: segments, and the cache file
      counted from the map's mapping list, one file per executable mapping)
  donors.py closure DIR ARCH IMAGE [--root DIR]... [--target DIR ARCH] [--direct]
      IMAGE's dependencies in the cache DIR, recursively (LC_LOAD_DYLIB, weak, re-export, upward): each one's
      place in that cache, or a plain file under a --root, and whether --target (another OS's cache) has it;
      --direct: only IMAGE's own, with each one's current version in both caches
  donors.py cut DIR ARCH IMAGE OUT [--install-name PATH]
      cache-dylib extract, then check.py, then codesign -s - of a copy: OUT (signed), OUT.unsigned, OUT.report.json,
      OUT.check.json. Prints the sha256s and check.py's errors split into instructions Ivy Bridge lacks (expected in
      an x86_64h cache and harmless on Haswell and later) and every other error (structural: never expected)

Read-only on every input. cache-dylib is this checkout's release/host-tools/cache-dylib (CACHE_DYLIB names another).
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import plistlib
import re
import shutil
import struct
import subprocess
import sys

HERE = Path(__file__).resolve().parent
CACHE_DYLIB = Path(os.environ.get('CACHE_DYLIB') or HERE.parents[1] / 'release' / 'host-tools' / 'cache-dylib')
EXT = '/System/Library/Extensions'
LC_UUID = 0x1B
CPU_ERROR = 'instruction Ivy Bridge lacks'
KINDS = {0xC: 'load', 0x80000018: 'weak', 0x8000001F: 'reexport', 0x80000023: 'upward'}


def dsc():
    sys.path.insert(0, str(CACHE_DYLIB))
    try:
        import dsc as module
    finally:
        sys.path.pop(0)
    return module


def sha(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for b in iter(lambda: f.read(8 << 20), b''):
            h.update(b)
    return h.hexdigest()


def parse_map(text):
    """(mappings, images) of a dyld cache .map: mappings [(start, end, prot, file index)], the file index counting
    executable mappings (each cache file has one, first); images {path: [(segment, start, end)]}."""
    mappings, images, current, files = [], {}, None, -1
    for line in text.splitlines():
        m = re.match(r'mapping\s+(\S+)\s+\S+\s+0x([0-9A-Fa-f]+)\s+->\s+0x([0-9A-Fa-f]+)', line)
        if m:
            if 'X' in m.group(1):
                files += 1
            mappings.append((int(m.group(2), 16), int(m.group(3), 16), m.group(1), max(files, 0)))
            continue
        if line.startswith('/'):
            current = images.setdefault(line.strip(), [])
            continue
        m = re.match(r'\s+(\S+)\s+0x([0-9A-Fa-f]+)\s+->\s+0x([0-9A-Fa-f]+)', line)
        if m and current is not None:
            current.append((m.group(1), int(m.group(2), 16), int(m.group(3), 16)))
    return mappings, images


def map_file(mappings, address, stem):
    """The cache file name (STEM, STEM.01, ...) whose mapping holds ADDRESS, by the map's mapping order."""
    for start, end, _, index in mappings:
        if start <= address < end:
            return stem if index == 0 else f'{stem}.{index:02d}'
    return None


def image_uuid(image):
    body = image.command(LC_UUID)
    if body is None:
        return None
    u = body[8:24].hex().upper()
    return f'{u[:8]}-{u[8:12]}-{u[12:16]}-{u[16:20]}-{u[20:]}'


def locate(cache, path):
    """Where cache image PATH lives: {'file', 'uuid', 'segments'}, or None if the cache has no such image."""
    try:
        img = cache.image(path)
    except LookupError:
        return None
    text = next(s for s in img.segments if s.name == '__TEXT')
    return {'file': cache.locate(text.vmaddr)[2], 'uuid': image_uuid(img),
            'segments': {s.name: [hex(s.vmaddr), hex(s.end)] for s in img.segments}}


def bundles(extensions, patterns):
    ext = Path(extensions)
    for b in sorted(ext.iterdir()):
        if b.suffix in ('.bundle', '.kext', '.plugin') and (not patterns or any(p in b.name for p in patterns)):
            yield b


def inventory(extensions, patterns=(), cache=None, map_path=None):
    """One record per bundle: files with sizes, the executable's name and whether it is present, and where a
    missing one is in the cache (or map)."""
    mapped = None
    if map_path:
        mappings, images = parse_map(Path(map_path).read_text())
        stem = Path(map_path).name.removesuffix('.map')
        mapped = (mappings, images, stem)
    out = []
    for b in bundles(extensions, patterns):
        info = b / 'Contents' / 'Info.plist'
        plist = plistlib.loads(info.read_bytes()) if info.is_file() else {}
        exe = plist.get('CFBundleExecutable')
        files = {str(p.relative_to(b)): p.stat().st_size for p in sorted(b.rglob('*')) if p.is_file() and not p.is_symlink()}
        rec = {'bundle': b.name, 'version': plist.get('CFBundleShortVersionString'), 'executable': exe,
               'files': files}
        if exe:
            rel = f'Contents/MacOS/{exe}'
            rec['executable_present'] = rel in files
            if not rec['executable_present']:
                full = f'{EXT}/{b.name}/{rel}'
                if cache is not None:
                    rec['in_cache'] = locate(cache, full)
                if mapped:
                    segs = mapped[1].get(full)
                    rec['in_map'] = None if segs is None else {
                        'file': map_file(mapped[0], segs[0][1], mapped[2]),
                        'segments': {n: [hex(s), hex(e)] for n, s, e in segs}}
        out.append(rec)
    return out


def closure(cache, path, roots=(), target=None):
    """{dependency: record} for every library IMAGE loads, recursively through the donor cache's images."""
    seen, todo, out = set(), [(path, None, 0)], {}
    while todo:
        p, parent, kind = todo.pop(0)
        if p in seen:
            continue
        seen.add(p)
        rec = {'needed_by': parent, 'how': KINDS.get(kind, hex(kind)) if parent else None}
        loc = locate(cache, p)
        if loc:
            rec['donor_cache'] = {'file': loc['file'], 'uuid': loc['uuid']}
            img = cache.image(p)
            rec['loads'] = [d for _, d in img.dylibs if d != p]
            for cmd, d in img.dylibs:
                if d != p:
                    todo.append((d, p, cmd))
        else:
            files = [str(Path(r) / p.lstrip('/')) for r in roots if (Path(r) / p.lstrip('/')).is_file()]
            rec['donor_files'] = files
        if target is not None:
            tl = locate(target, p)
            rec['target_cache'] = tl['uuid'] if tl else None
        if p != path:
            out[p] = rec
    return out


def direct(cache, path, target=None):
    """IMAGE's own dependencies: how each is loaded, its current version in the donor cache and in TARGET."""
    img, out = cache.image(path), {}
    for cmd, d in img.dylibs:
        if d == path:
            continue
        rec = {'how': KINDS.get(cmd, hex(cmd)), 'donor': version(cache, d)}
        if target is not None:
            rec['target'] = version(target, d)
        out[d] = rec
    return out


def version(cache, path):
    """An image's LC_ID_DYLIB current version (a.b.c), or None if CACHE has no such image."""
    try:
        body = cache.image(path).command(0xD)
    except LookupError:
        return None
    v, = struct.unpack_from('<I', body, 16)
    return f'{v >> 16}.{(v >> 8) & 0xFF}.{v & 0xFF}'


def classify(errors):
    cpu = [e for e in errors if e.startswith(CPU_ERROR)]
    other = [e for e in errors if not e.startswith(CPU_ERROR)]
    mnemonics = {}
    for e in cpu:
        m = re.search(r':\s*\t(\S+)', e)
        k = m.group(1) if m else '?'
        mnemonics[k] = mnemonics.get(k, 0) + 1
    return {'cpu': len(cpu), 'cpu_mnemonics': dict(sorted(mnemonics.items(), key=lambda kv: -kv[1])), 'other': other}


def cut(cache_dir, arch, image, out, install_name=None):
    out = Path(out)
    unsigned, report, check = (out.with_name(out.name + s) for s in ('.unsigned', '.report.json', '.check.json'))
    cmd = [sys.executable, '-I', str(CACHE_DYLIB / 'cache_dylib.py'), 'extract', str(cache_dir), arch, image,
           str(unsigned), '--report', str(report)]
    if install_name:
        cmd += ['--install-name', install_name]
    subprocess.run(cmd, check=True, stdout=subprocess.DEVNULL)
    with open(check, 'w') as f:
        subprocess.run([sys.executable, '-I', str(CACHE_DYLIB / 'check.py'), str(unsigned), str(report)], stdout=f)
    checked = json.loads(check.read_text())
    shutil.copyfile(unsigned, out)
    subprocess.run(['codesign', '-f', '-s', '-', str(out)], check=True, capture_output=True)
    stats = json.loads(report.read_text())['stats']
    return {'image': image, 'out': str(out), 'sha256_unsigned': sha(unsigned), 'sha256_signed': sha(out),
            'rip_operands': checked.get('rip_operands'), 'got_slots_used': checked.get('got_slots_used'),
            'fixups': checked.get('fixups'), 'decoding_artifacts': len(checked.get('decoding_artifacts', [])),
            'errors': len(checked['errors']), 'errors_by_kind': classify(checked['errors']),
            'stats': {k: v for k, v in stats.items() if k != 'segments'}}


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    i = sub.add_parser('inventory')
    i.add_argument('extensions')
    i.add_argument('--name', action='append', default=[])
    i.add_argument('--cache', nargs=2, metavar=('DIR', 'ARCH'))
    i.add_argument('--map')
    c = sub.add_parser('closure')
    c.add_argument('dir')
    c.add_argument('arch')
    c.add_argument('image')
    c.add_argument('--root', action='append', default=[])
    c.add_argument('--target', nargs=2, metavar=('DIR', 'ARCH'))
    c.add_argument('--direct', action='store_true', help='only IMAGE\'s own dependencies, with versions')
    k = sub.add_parser('cut')
    k.add_argument('dir')
    k.add_argument('arch')
    k.add_argument('image')
    k.add_argument('out')
    k.add_argument('--install-name')
    a = ap.parse_args(argv)
    if a.cmd == 'inventory':
        cache = dsc().Cache(a.cache[0], a.cache[1]) if a.cache else None
        res = inventory(a.extensions, a.name, cache, a.map)
    elif a.cmd == 'closure':
        d = dsc()
        target = d.Cache(*a.target) if a.target else None
        cache = d.Cache(a.dir, a.arch)
        res = direct(cache, a.image, target) if a.direct else closure(cache, a.image, a.root, target)
    else:
        res = cut(a.dir, a.arch, a.image, a.out, a.install_name)
    print(json.dumps(res, indent=1))


if __name__ == '__main__':
    main()
