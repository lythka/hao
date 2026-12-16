#!/usr/bin/env python3.14
"""replyseed.py: the Metal27 compile-reply seed, made on the build host from captured first-boot requests.

  replyseed.py view OUT [--set SET --target TARGET --build BUILD --golden GOLDEN]
      OUT/System/...   the image's compiler stack as the image installs it: every file of OCLP's MTLCompiler and
                       GPUCompiler 3802/31001 trees and of every kStack path, from the row oclp_hardware (its install
                       map), then the declared files of the set's recipes for those paths (pipeline/materialize.py:
                       metal-compiler-compat's 31001 libLLVM edit and library, the quad runtime, the argbuf iCBE, an
                       IGIL-filter variant when the set has one)
  replyseed.py stack ROOT [--json]
      the stack's components (label, System path, kind, identity) and digest, as the stand-in measures them
  replyseed.py hostrt OUT --view VIEW --metal27 DIR
      a host replay runtime made from VIEW (relinked into OUT, signed ad hoc) and the metal27_installed row DIR
      (Metal27 and its shim): the image's own compiler stack, run under Rosetta
  replyseed.py build OUT --view VIEW --metal27 DIR --captures DIR [DIR...] [--dumps DIR...] [--jobs N]
      replays every captured request through the stand-in (tests/standin_harness.c, built here with the stand-in's
      stamp) and the host runtime, and writes OUT/metal27-replies.tar (System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies: one entry per
      key and manifest.json), OUT/manifest.json (the same file), OUT/keys.json (the key parts, the stack and every
      entry's key, request and reply size: no reply bytes), OUT/timings.json (host compile times; not in the tar),
      OUT/replyseed.json (inputs and counts)
  replyseed.py captures OUT [--captures DIR...] [--dumps DIR...]
      a capture set (a row): every record once, named PROCESS-PID-SEQ.cap, and index.json

The seed's key parts (manifest.json "key"): the stand-in's source stamp (make.py standin_source_sha), the template,
the OS build (the host's kern.osversion: it must be the image's), the LC_UUIDs of Golden Gate's own Metal and
GPUCompiler 32023 LLVM (the host's, which build refuses unless the host's Metal is --metal27's), the switches, and the
stack digest of VIEW (keys.json: the deterministic part, what release/build/build locks; 3802's replies carry heap
pointers and the compile time, so the entries' bytes differ from run to run). A seed
answers only requests whose key matches all of them, so it must be remade whenever one changes: the stand-in's
sources, the template, OCLP's compilers, metal-compiler-compat, the plugin, libIGIL-Metal, iCBE, the IGIL runtime.
patches/golden-gate-metal27-replies refuses an image whose stack differs from the manifest's.

Captures: the capture build's records (PROG-PID-NNNNN.cap, make.py capture) or, with --dumps, the older dump folders
(PROG-PID-NNN.reqT with PROG-PID.log and PROG-PID-000.targetdata). Identical requests (same key) are compiled once.
A request that fails (status != 0) or crashes the harness is listed under "not_kept" and not kept. Output is
deterministic: entries and the tar depend only on the requests and the stack (timings.json aside).
"""
import argparse
import concurrent.futures
import hashlib
import io
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
SEED_PATH = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies'
FORMAT = 1
TREES = ['System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802',
         'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/31001',
         'System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802',
         'System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001']
PLUGIN = '/System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/libMTLIntelCompilerPlugin.dylib'
SWITCHES = 'reflection=1 stitch=1 binds=1 compat=1'   # the stand-in's defaults (standin.c rc_ready)


def make():
    return runpy.run_path(str(HERE / 'make.py'))


def stack_table():
    """[(label, System path)] of replycache.c's kStack, in order."""
    src = (HERE / 'src' / 'replycache.c').read_text()
    block = src.split('// REPLY-STACK-BEGIN', 1)[1].split('// REPLY-STACK-END', 1)[0]
    rows = re.findall(r'\{"([^"]+)", "([^"]+)"\},', block)
    if not rows:
        raise SystemExit('replycache.c: no kStack rows')
    return rows


def sha256(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


# --- identities, as replycache.c computes them -----------------------------------------------------------------------
def code_ident(data):
    """replycache.c code_ident: the code identity (32 bytes) of the x86_64 Mach-O DATA, or None."""
    be = lambda o: struct.unpack_from('>I', data, o)[0]
    base, slen = 0, len(data)
    if len(data) < 32:
        return None
    if be(0) == 0xcafebabe:
        nf = be(4)
        if nf > 64:
            return None
        for k in range(nf):
            a = 8 + 20 * k
            if be(a) == 0x01000007:
                base, slen = be(a + 8), be(a + 12)
                break
        else:
            return None
        if base + slen > len(data):
            return None
    s = data[base:base + slen]
    if len(s) < 32 or struct.unpack_from('<I', s, 0)[0] != 0xfeedfacf:
        return None
    ncmds, sizeofcmds = struct.unpack_from('<II', s, 16)
    hn = 32 + sizeofcmds
    if sizeofcmds > 1 << 24 or hn > len(s):
        return None
    hd = bytearray(s[:hn])
    sigoff = sigsz = 0
    at = 32
    for _ in range(ncmds):
        if at + 8 > hn:
            break
        cmd, size = struct.unpack_from('<II', hd, at)
        if size < 8 or at + size > hn:
            break
        if cmd == 0x1d and size >= 16:          # LC_CODE_SIGNATURE: dataoff, datasize
            sigoff, sigsz = struct.unpack_from('<II', hd, at + 8)
            hd[at + 12:at + 16] = bytes(4)
        elif cmd == 0x19 and size >= 72:        # LC_SEGMENT_64
            if hd[at + 8:at + 24].rstrip(b'\0') == b'__LINKEDIT':
                hd[at + 32:at + 40] = bytes(8)      # vmsize
                hd[at + 48:at + 56] = bytes(8)      # filesize
        at += size
    if not sigsz or sigsz > 64 << 20 or sigoff + sigsz > len(s):
        return None
    sb = s[sigoff:sigoff + sigsz]
    if len(sb) < 12 or struct.unpack_from('>I', sb, 0)[0] != 0xfade0cc0:
        return None
    count = struct.unpack_from('>I', sb, 8)[0]
    cd = None
    for k in range(count):
        if 12 + 8 * (k + 1) > len(sb):
            break
        typ, off = struct.unpack_from('>II', sb, 12 + 8 * k)
        if not (typ == 0 or 0x1000 <= typ < 0x1005) or off + 44 > len(sb):
            continue
        if struct.unpack_from('>I', sb, off)[0] != 0xfade0c02:
            continue
        ln = struct.unpack_from('>I', sb, off + 4)[0]
        if ln >= 44 and off + ln <= len(sb) and sb[off + 37] == 2 and sb[off + 36] == 32:
            cd = off
            break
    if cd is None:
        return None
    ln, hoff = struct.unpack_from('>I', sb, cd + 4)[0], struct.unpack_from('>I', sb, cd + 16)[0]
    nslots, limit = struct.unpack_from('>II', sb, cd + 28)
    pshift = sb[cd + 39]
    if not 12 <= pshift <= 16 or not nslots or hoff + 32 * nslots > ln or limit > sigoff:
        return None
    page = 1 << pshift
    first = min(limit, page)
    if first < hn:
        return None
    h = hashlib.sha256(b'hao-code-1\0')
    h.update(bytes(hd)); h.update(s[hn:first])
    h.update(struct.pack('<III', limit, page, nslots))
    h.update(sb[cd + hoff + 32:cd + hoff + 32 * nslots])
    return h.digest()


def ident_file(path):
    """(kind, identity bytes): 0 absent, 1 code identity, 2 SHA-256 of the file (replycache.c ident_file)."""
    p = Path(path)
    if not p.is_file():
        return 0, bytes(32)
    data = p.read_bytes()
    c = code_ident(data)
    if c is not None:
        return 1, c
    return 2, hashlib.sha256(data).digest()


KINDS = ['absent', 'code', 'sha256']


def stack(root):
    """{'digest', 'components': [{label, path, kind, identity, sha256}]} of the files under ROOT."""
    h = hashlib.sha256(b'hao-metal27-stack-2\0')
    comps = []
    for label, path in stack_table():
        f = Path(root) / path.lstrip('/')
        kind, ident = ident_file(f)
        h.update(label.encode() + b'\0'); h.update(bytes([kind])); h.update(ident)
        comps.append({'label': label, 'path': path, 'kind': KINDS[kind], 'identity': ident.hex(),
                      'sha256': sha256(f) if kind else None})
    return {'digest': h.hexdigest(), 'components': comps}


# --- the image view ---------------------------------------------------------------------------------------------------
def oclp_view(oclp, want_trees, want_files, out):
    """Copy what OCLP's install map puts at WANT_TREES (folders) and WANT_FILES into OUT (later entries win)."""
    imap = json.loads((Path(oclp) / 'install-map.json').read_text())
    entries = imap['entries']
    payload = Path(oclp) / 'payload'
    for e in entries:
        dest = e['destination'].lstrip('/')
        src = payload / e['support_package_relative_path']
        for want in want_trees + want_files:
            if want == dest or want.startswith(dest + '/'):
                s = src / want[len(dest):].lstrip('/') if want != dest else src
                if s.is_dir():
                    for f in sorted(s.rglob('*')):
                        if f.is_file() or f.is_symlink():
                            t = Path(out) / want / f.relative_to(s)
                            t.parent.mkdir(parents=True, exist_ok=True)
                            if t.exists() or t.is_symlink():
                                t.unlink()
                            if f.is_symlink():
                                t.symlink_to(os.readlink(f))
                            else:
                                shutil.copyfile(f, t)
                elif s.is_file():
                    t = Path(out) / want
                    t.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(s, t)


def view(out, setfile=None, target=None, build='25G342', golden='26B131'):
    """The image's compiler stack under OUT (see the module doc); returns a record of where each file came from."""
    setfile = setfile or str(REPO / 'pipeline' / 'sets' / 'golden-gate-26B131.txt')
    target = target or str(REPO / 'pipeline' / 'targets' / 'mbp92.json')
    out = Path(out)
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    out.mkdir(parents=True)
    mat = runpy.run_path(str(REPO / 'pipeline' / 'materialize.py'))
    lock = runpy.run_path(str(REPO / 'pipeline' / 'lock.py'))
    locks = mat['repo_locks'](build, golden)
    oclp = Path(lock['where'](str(locks['oclp_hardware']), 'oclp_hardware'))
    files = [p.lstrip('/') for _, p in stack_table()]
    oclp_view(oclp, TREES, files, out)
    tmp = Path(tempfile.mkdtemp(prefix='replyseed-mat-'))
    try:
        report, _ = mat['run'](setfile, target, build, str(tmp / 'm'), golden=golden, only=files)
        made = {}
        for pack in sorted(p for p in (tmp / 'm').iterdir() if (p / 'files').is_dir()):
            for f in sorted((pack / 'files').rglob('*')):
                if f.is_file():
                    rel = str(f.relative_to(pack / 'files'))
                    if rel in made:
                        raise SystemExit(f'{rel} is in two overlays ({made[rel]}, {pack.name})')
                    made[rel] = pack.name
                    t = out / rel
                    t.parent.mkdir(parents=True, exist_ok=True)
                    if t.exists():
                        t.unlink()
                    shutil.copyfile(f, t)
        bad = sorted(r['path'] for r in report if r.get('outcome') not in ('made',))
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    rec = {'set': os.path.relpath(setfile, REPO), 'target': os.path.relpath(target, REPO), 'build': build,
           'golden': golden, 'oclp_hardware': oclp.name, 'overlays': made}
    if bad:
        raise SystemExit(f'materialize did not make {bad}')
    (out / 'view.json').write_text(json.dumps(rec, indent=1, sort_keys=True) + '\n')
    return rec


# --- the host runtime -------------------------------------------------------------------------------------------------
def is_macho(p):
    if p.is_symlink() or not p.is_file():
        return False
    with open(p, 'rb') as f:
        return f.read(4) in (b'\xcf\xfa\xed\xfe', b'\xca\xfe\xba\xbe')


def section_identity(path):
    """SHA-256 of a Mach-O's x86_64 section contents (no header, load commands or __LINKEDIT): what relinking and
    re-signing leave alone. The host runtime's copy of a stack file must have its view file's."""
    data = Path(path).read_bytes()
    base = 0
    if struct.unpack_from('>I', data, 0)[0] == 0xcafebabe:
        for k in range(struct.unpack_from('>I', data, 4)[0]):
            if struct.unpack_from('>I', data, 8 + 20 * k)[0] == 0x01000007:
                base = struct.unpack_from('>I', data, 8 + 20 * k + 8)[0]
    s = data[base:]
    ncmds = struct.unpack_from('<I', s, 16)[0]
    h = hashlib.sha256()
    at = 32
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<II', s, at)
        if cmd == 0x19:
            name = s[at + 8:at + 24].rstrip(b'\0')
            nsects = struct.unpack_from('<I', s, at + 64)[0]
            for j in range(nsects):
                o = at + 72 + 80 * j
                sect = s[o:o + 16].rstrip(b'\0')
                size64, off, flags = struct.unpack_from('<Q', s, o + 40)[0], struct.unpack_from('<I', s, o + 48)[0], \
                    struct.unpack_from('<I', s, o + 64)[0]
                if name == b'__LINKEDIT' or (flags & 0xff) in (1, 0xc, 0x12):   # zerofill kinds
                    continue
                h.update(name + b'/' + sect + struct.pack('<Q', size64)); h.update(s[off:off + size64])
        at += size
    return h.hexdigest()


def interposer(ip):
    """IP: this checkout's host replay interposer (metal/shaders/src/interpose.c), x86_64, ad hoc signed (also
    make.py host-runtime's)."""
    shaders = REPO / 'metal' / 'shaders' / 'src'
    subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=13.0', '-O1', '-dynamiclib',
                    str(shaders / 'interpose.c'), str(shaders / 'IOAccelerator.tbd'), '-framework', 'IOKit',
                    '-install_name', str(ip), '-o', str(ip)], check=True, capture_output=True)
    subprocess.run(['codesign', '-f', '-s', '-', str(ip)], check=True, capture_output=True)


def hostrt(out, viewdir, metal27):
    """A host replay runtime from VIEWDIR (see the module doc). Returns {System path: RT path} for kStack."""
    out, viewdir, metal27 = Path(out), Path(viewdir), Path(metal27)
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    where = {}
    for t in TREES:
        rel = t.replace('System/Library/PrivateFrameworks/', 'fw/')
        shutil.copytree(viewdir / t, out / rel, symlinks=True)
    for _, p in stack_table():
        src = viewdir / p.lstrip('/')
        if not src.is_file():
            continue
        if p.startswith('/System/Library/PrivateFrameworks/'):
            where[p] = out / p.replace('/System/Library/PrivateFrameworks/', 'fw/')
        elif '.bundle/Contents/MacOS/' in p and p.startswith('/System/Library/Extensions/'):
            where[p] = out / 'dl' / Path(p).name
        elif p.startswith('/System/Library/Extensions/'):
            where[p] = out / 'root' / p.lstrip('/')
        else:
            continue   # /Library/GPUBundles: absent on the image, and so in the runtime
        where[p].parent.mkdir(parents=True, exist_ok=True)
        if not where[p].exists():
            shutil.copyfile(src, where[p])
    m = out / 'fw/Metal.framework/Versions/A'
    m.mkdir(parents=True)
    shutil.copyfile(metal27 / 'root/System/Library/Frameworks/Metal.framework/Versions/A/Metal', m / 'Metal')
    shim = make()['SHIM_INSTALLED']   # found in dl/ by its leaf name (DYLD_LIBRARY_PATH)
    shutil.copyfile(metal27 / 'root' / shim.lstrip('/'), out / 'dl' / Path(shim).name)
    prep = runpy.run_path(str(REPO / 'metal' / 'shaders' / 'lib' / 'prepare.py'))
    log = io.StringIO()
    bins = prep['relink'](str(out), log)
    for p in sorted(set(bins) | {str(x) for x in out.rglob('*') if is_macho(x)}):
        os.chmod(p, 0o755)
        subprocess.run(['codesign', '-f', '-s', '-', p], check=True, capture_output=True)
    (out / 'bin').mkdir()
    interposer(out / 'bin' / 'ip.dylib')
    # the runtime's stack is the view's: the same sections in every Mach-O (only links and signatures moved), the
    # same bytes in the rest
    mism = []
    for p, f in where.items():
        v = viewdir / p.lstrip('/')
        same = section_identity(v) == section_identity(f) if is_macho(v) else sha256(v) == sha256(f)
        if not same:
            mism.append(p)
    if mism:
        raise SystemExit('host runtime differs from the view in ' + ', '.join(mism))
    (out / 'relink.log').write_text(log.getvalue())
    (out / 'stack-map.json').write_text(json.dumps({p: str(f.relative_to(out)) for p, f in where.items()}, indent=1,
                                                   sort_keys=True) + '\n')
    return where


# --- captures ---------------------------------------------------------------------------------------------------------
def read_cap(path):
    d = Path(path).read_bytes()
    if len(d) < 112 or d[:8] != b'HAOCAP01':
        raise ValueError(f'{path}: not a capture record')
    typ, plugin, seq, pid = struct.unpack_from('<IIII', d, 8)
    rq, tl = struct.unpack_from('<QQ', d, 88)
    pl, gl = struct.unpack_from('<II', d, 104)
    if 112 + gl + pl + tl + rq != len(d):
        raise ValueError(f'{path}: size does not check')
    o = 112
    prog = d[o:o + gl].decode(errors='replace'); o += gl
    pp = d[o:o + pl].decode(errors='replace'); o += pl
    td = d[o:o + tl]; o += tl
    return {'type': typ, 'plugin': plugin, 'seq': seq, 'pid': pid, 'key': d[24:56].hex(), 'stack': d[56:88].hex(),
            'process': prog, 'plugin_path': pp, 'target_data': td, 'request': d[o:], 'file': str(path)}


def write_cap(path, c):
    prog, pp = c['process'].encode(), c['plugin_path'].encode()
    keys = bytes.fromhex(c.get('key') or '00' * 32) + bytes.fromhex(c.get('stack') or '00' * 32)   # the device's
    h = b'HAOCAP01' + struct.pack('<IIII', c['type'], c['plugin'], c['seq'], c['pid']) + keys + \
        struct.pack('<QQII', len(c['request']), len(c['target_data']), len(pp), len(prog))
    Path(path).write_bytes(h + prog + pp + c['target_data'] + c['request'])


def from_dumps(folder):
    """Capture records from the older dump folders (PROG-PID-NNN.reqT, PROG-PID.log, PROG-PID-000.targetdata)."""
    out = []
    folder = Path(folder)
    for log in sorted(folder.glob('*.log')):
        stem = log.name[:-4]
        prefix = stem[len('hao-metal27-'):] if stem.startswith('hao-metal27-') else stem
        prog, pid = prefix.rsplit('-', 1)
        td = folder / f'{stem}-000.targetdata'
        tdb = td.read_bytes() if td.is_file() else b''
        for line in log.read_text().splitlines():
            m = re.match(r'#(\d+) start type=(\d+) plugin=(-?\d+) size=(\d+)', line)
            if not m:
                continue
            i, typ, plugin, size = int(m[1]), int(m[2]), int(m[3]), int(m[4])
            req = folder / f'{stem}-{i:03d}.req{typ}'
            if not req.is_file() or req.stat().st_size != size:
                continue
            bound = plugin != -1
            out.append({'type': typ, 'plugin': plugin & 0xffffffff, 'seq': i, 'pid': int(pid), 'key': '00' * 32,
                        'stack': '00' * 32, 'process': prog, 'plugin_path': PLUGIN if bound else '',
                        'target_data': tdb if bound else b'', 'request': req.read_bytes(), 'file': str(req)})
    return out


# --- the seed ---------------------------------------------------------------------------------------------------------
def harness(work, stamp):
    h = work / 'standin_harness'
    subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-Wall',
                    '-Wno-unused-function', f'-DHAO_STANDIN_SOURCE_SHA256="{stamp}"', str(HERE / 'tests' / 'standin_harness.c'),
                    '-o', str(h)], check=True)
    subprocess.run(['codesign', '-f', '-s', '-', str(h)], check=True, capture_output=True)
    return h


def run_env(rt, template, digest, entries, modcache):
    return {'HOME': os.environ.get('HOME', '/'), 'PATH': '/usr/bin:/bin',
            'DYLD_INSERT_LIBRARIES': str(rt / 'bin/ip.dylib'), 'DYLD_FRAMEWORK_PATH': str(rt / 'fw'),
            'DYLD_LIBRARY_PATH': str(rt / 'dl'), 'RP_ROOT': str(rt / 'root'),
            'HAO_MTLCOMPILER_3802': str(rt / 'fw/MTLCompiler.framework/Versions/3802/MTLCompiler'),
            'HAO_MTLCOMPILER_31001': str(rt / 'fw/MTLCompiler.framework/Versions/31001/MTLCompiler'),
            'HAO_LLVM_HELPER_31001': str(rt / 'fw/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib'),
            'HAO_METAL_COMPAT': str(rt / 'fw/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib'),
            'HAO_DOWNGRADE_TEMPLATE': str(template), 'HAO_REPLY_STACK': digest,
            'HAO_REPLY_CACHE': 'cache', 'HAO_REPLY_CACHE_DIR': str(entries), 'HAO_REPLY_CACHE_MB': '100000',
            'HAO_FE_MODULE_CACHE': str(modcache)}


def replay_one(h, env, cap, out):
    r = subprocess.run([str(h), 'replay', str(cap), str(out)], env=env, capture_output=True, text=True, timeout=1800)
    key = re.search(r'\[harness\] key (\S+) captured (\S+)', r.stderr)
    ms = re.search(r'\[harness\] compile ([\d.]+) ms status (-?\d+)', r.stderr)
    err = re.search(r'reply error: (.*)', r.stderr)
    return {'rc': r.returncode, 'key': key[1] if key else None, 'ms': float(ms[1]) if ms else None,
            'status': int(ms[2]) if ms else None, 'error': err[1][:300] if err else None,
            'tail': r.stderr[-1500:] if r.returncode not in (0, 1) else ''}


def deterministic_tar(folder, members, tar):
    """TAR of FOLDER's MEMBERS (relative paths, sorted): uid/gid 0, mtime 0, 0755 folders, 0644 files."""
    with tarfile.open(tar, 'w', format=tarfile.PAX_FORMAT) as t:
        dirs = set()
        for m in members:
            parts = Path(m).parts
            for k in range(1, len(parts)):
                dirs.add('/'.join(parts[:k]))
        for name in sorted(dirs) + sorted(members):
            p = Path(folder) / name
            ti = tarfile.TarInfo(name)
            ti.uid = ti.gid = 0; ti.uname = ti.gname = ''; ti.mtime = 0
            if name in dirs:
                ti.type, ti.mode = tarfile.DIRTYPE, 0o755
                t.addfile(ti)
            else:
                ti.mode, ti.size = 0o644, p.stat().st_size
                with open(p, 'rb') as f:
                    t.addfile(ti, f)


# Families (standin.c family_bytes): a render-stage request's descriptor hash and color pixel format do not change the
# HD 4000 compile. A family entry is written only when the family's request, compiled with each of FAMILY_FORMATS and
# with another hash, gives the representative's reply apart from 3802's volatile bytes, and the stand-in gives every
# such variant the same family key.
FAMILY_FORMATS = (10, 30, 70, 71, 80, 81, 90, 94, 110, 115, 125)   # R8, RG8, RGBA8(+sRGB), BGRA8(+sRGB), RGB10A2,
FMT_TAG = bytes([6, 0, 8, 0, 6, 0, 6, 0, 0, 0, 0, 0])               # BGR10A2, RGBA16, RGBA16F, RGBA32F


def format_fields(req):
    """(block u16 offset, AIRP byte offset, format) of a render-stage request, as standin.c family_bytes finds them,
    or None."""
    if len(req) < 0x68:
        return None
    w = struct.unpack_from('<26I', req)
    bo, bl, mo, ms = w[4], w[7], w[24], w[25]
    if bl < 18 or bo < 88 or bo + 18 > len(req) or mo + ms > len(req):
        return None
    fmt = struct.unpack_from('<H', req, bo + 16)[0] >> 4
    if not 0 < fmt <= 255:
        return None
    hits = [i for i in range(mo + ms + 12, len(req)) if req[i] == fmt and req[i - 12:i] == FMT_TAG]
    return (bo + 16, hits[0], fmt) if len(hits) == 1 else None


def with_format(req, fmt=None, hash_byte=None):
    b = bytearray(req)
    u, at, _ = format_fields(req)
    if fmt is not None:
        low = struct.unpack_from('<H', b, u)[0] & 0xf
        struct.pack_into('<H', b, u, (fmt << 4) | low)
        b[at] = fmt
    if hash_byte is not None:
        b[56:88] = bytes([hash_byte]) * 32
    return bytes(b)


def volatile_equal(a, b):
    """A and B are the same reply apart from what 3802 writes differently each time (heap pointers, the compile
    time): same size, every difference inside at most 4 aligned 8-byte words, at most 16 bytes in all (seen: 8 to 11)."""
    if len(a) != len(b):
        return False
    diff = [i for i in range(len(a)) if a[i] != b[i]]
    return len(diff) <= 16 and len({i // 8 for i in diff}) <= 4


def entry_payload(path):
    b = Path(path).read_bytes()
    el = struct.unpack_from('<I', b, 44)[0]
    return b[88:88 + el], b[88 + el:]


def entry_bytes(key_hex, reply, err=b''):
    body = err + reply
    return (b'HAOREPL1' + bytes.fromhex(key_hex) + struct.pack('<IIQ', 0, len(err), len(reply)) +
            hashlib.sha256(body).digest() + body)


def families(h, env, work, seed_dir, kept, reqfile, jobs):
    """Validated family entries into SEED_DIR; returns the manifest's "families" list."""
    def fkey(cap):
        o = work / 'fk.txt'
        r = subprocess.run([str(h), 'family', str(cap), str(o)], env=env, capture_output=True, text=True)
        return o.read_text() if r.returncode == 0 else None
    fams = {}
    for key, e in sorted(kept.items()):
        if e['type'] != 1 or not e['bound']:
            continue
        cap = reqfile[key]
        if format_fields(read_cap(cap)['request']) is None:
            continue
        fk = fkey(cap)
        if fk:
            fams.setdefault(fk, []).append(key)
    vdir = work / 'family-variants'
    vdir.mkdir()
    off = dict(env, HAO_REPLY_CACHE='0')
    jobs_list, plan = [], {}
    for fk, members in sorted(fams.items()):
        rep = members[0]
        c = read_cap(reqfile[rep])
        variants = [(f'f{f}', with_format(c['request'], fmt=f)) for f in FAMILY_FORMATS] + \
                   [('hash', with_format(c['request'], hash_byte=0x5a))]
        plan[fk] = []
        for tag, req in variants:
            p = vdir / f'{fk[:16]}-{tag}.cap'
            write_cap(p, dict(c, request=req))
            plan[fk].append((tag, p))
            jobs_list.append(p)
    def compile_one(p):
        r = subprocess.run([str(h), 'replay', str(p), str(p.with_suffix('.reply'))], env=off, capture_output=True,
                           text=True, timeout=1800)
        return p, r.returncode
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs or os.cpu_count()) as ex:
        done = dict(ex.map(compile_one, jobs_list))
    out = []
    for fk, members in sorted(fams.items()):
        rep_err, rep_reply = entry_payload(seed_dir / members[0])
        why = []
        for m in members[1:]:
            if not volatile_equal(entry_payload(seed_dir / m)[1], rep_reply):
                why.append(f'member {m[:12]} differs')
        for tag, p in plan[fk]:
            if fkey(p) != fk:
                why.append(f'{tag}: another family key')
            elif done[p] != 0 or not p.with_suffix('.reply').is_file():
                why.append(f'{tag}: compile failed')
            elif not volatile_equal(p.with_suffix('.reply').read_bytes(), rep_reply):
                why.append(f'{tag}: another reply')
        if not why:
            (seed_dir / fk).write_bytes(entry_bytes(fk, rep_reply, rep_err))
        out.append({'key': fk, 'members': members, 'checked': [t for t, _ in plan[fk]],
                    'kept': not why, 'why': why})
        print(f'replyseed: family {fk[:12]} ({len(members)} seen) {"kept" if not why else "refused: " + "; ".join(why)}',
              file=sys.stderr)
    return out


def macho_uuid(path):
    """LC_UUID of a thin x86_64 Mach-O, as 32 lowercase hex digits (None: not one)."""
    b = Path(path).read_bytes()
    if len(b) < 32 or struct.unpack_from('<I', b)[0] != 0xfeedfacf:
        return None
    off = 32
    for _ in range(struct.unpack_from('<I', b, 16)[0]):
        cmd, size = struct.unpack_from('<II', b, off)
        if cmd == 0x1b:
            return b[off + 8:off + 24].hex()
        off += size
    return None


def build(out, viewdir, metal27, captures=(), dumps=(), jobs=None, rt=None):
    out, viewdir, metal27 = Path(out), Path(viewdir), Path(metal27)
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    work = out / 'work'
    work.mkdir(parents=True)
    M = make()
    stamp = M['standin_source_sha']()
    template = work / 'downgrade-template.req7'
    template.write_bytes(M['template_bytes']())
    st = stack(viewdir)
    osb = subprocess.run(['sysctl', '-n', 'kern.osversion'], capture_output=True, text=True, check=True).stdout.strip()
    rt = Path(rt) if rt else work / 'hostrt'
    if not (rt / 'stack-map.json').is_file():
        hostrt(rt, viewdir, metal27)
    h = harness(work, stamp)
    caps = []
    for c in captures:
        caps += [read_cap(p) for p in sorted(Path(c).rglob('*.cap'))]
    for d in dumps:
        caps += from_dumps(d)
    # the request files the harness replays (dump conversions written as records)
    reqs = work / 'requests'
    reqs.mkdir()
    entries = work / 'entries'
    modcache = work / 'module-cache'
    modcache.mkdir()
    env = run_env(rt, template, st['digest'], entries, modcache)
    # parts check: the harness's own description of the key must name this stamp, template and stack
    r = subprocess.run([str(h), 'describe', 'x', str(work / 'describe.txt')], env=env, capture_output=True, text=True)
    if r.returncode:
        raise SystemExit('harness describe failed: ' + r.stderr[-800:])
    desc = (work / 'describe.txt').read_text()
    if f'translator {stamp}\n' not in desc or f'stack {st["digest"]} (given)' not in desc or f'os {osb}\n' not in desc \
            or f'switches {SWITCHES}\n' not in desc:
        raise SystemExit('the harness keys with other parts:\n' + desc)
    tmpl_sha = re.search(r'^template (\S+)$', desc, re.M)[1]
    # Golden Gate's own Metal and 32023 LLVM are key parts (replycache.c kApple): the harness measures the host's.
    # They must be the image's, so the host's Metal must be the one in DIR (Metal27 keeps Apple's LC_UUID).
    apple = {m[1]: m[2] for m in re.finditer(r'^apple (\S+) (\S+) \S+$', desc, re.M)}
    want = macho_uuid(metal27 / 'root/System/Library/Frameworks/Metal.framework/Versions/A/Metal')
    if apple.get('metal') != want:
        raise SystemExit(f'the host\'s Metal is {apple.get("metal")}, the image\'s (--metal27) {want}: a seed is '
                         'made on a host of the image\'s own build')
    # one replay per distinct request (process name aside): keys are computed by the harness
    groups = {}
    for i, c in enumerate(caps):
        ident = hashlib.sha256(b'%d %d\0' % (c['type'], c['plugin'] != 0xffffffff) + c['plugin_path'].encode() + b'\0' +
                               hashlib.sha256(c['target_data']).digest() + c['request']).hexdigest()
        groups.setdefault(ident, []).append(c)
    todo = []
    for ident in sorted(groups):
        c = groups[ident][0]
        p = reqs / f'{ident}.cap'
        write_cap(p, c)
        todo.append((ident, p))
    results = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs or os.cpu_count()) as ex:
        futs = {ex.submit(replay_one, h, env, p, work / f'{ident}.reply'): ident
                for ident, p in todo}
        for f in concurrent.futures.as_completed(futs):
            results[futs[f]] = f.result()
            r = results[futs[f]]
            print(f'replyseed: {futs[f][:12]} key {str(r["key"])[:12]} status {r["status"]} {r["ms"]} ms', file=sys.stderr)
    seed = work / 'seed'
    (seed / SEED_PATH).mkdir(parents=True)
    kept, not_kept, timings, reqfile = {}, [], [], {}
    for ident in sorted(groups):
        r, cs = results[ident], groups[ident]
        srcs = sorted({(c['process'], c['pid'], c['seq']) for c in cs})
        src = [{'process': a, 'pid': b, 'seq': s} for a, b, s in srcs]
        c0 = cs[0]
        timings.append({'key': r['key'], 'ms': r['ms'], 'status': r['status'], 'type': c0['type'],
                        'request_size': len(c0['request']), 'sources': src})
        # a device key made with the same stand-in and stack (another stand-in's keys differ by design)
        mism = sorted({c['key'] for c in cs if c['key'] != '00' * 32 and c['stack'] == st['digest'] and
                       c['key'] != r['key']})
        e = entries / (r['key'] or '-')
        source = 'host'
        if (r['rc'] != 0 or r['status'] != 0 or not e.is_file()) and r['key'] and any(
                (Path(cd) / 'entries' / r['key']).is_file() and verify_entry(Path(cd) / 'entries' / r['key'], r['key'])
                for cd in captures):
            # the host could not compile it; a device compiled it with this stand-in and stack (same key)
            e = next(Path(cd) / 'entries' / r['key'] for cd in captures if (Path(cd) / 'entries' / r['key']).is_file())
            source = 'device'
        elif r['rc'] != 0 or r['status'] != 0:
            e = Path('-')
        if not r['key'] or not e.is_file():
            not_kept.append({'request_sha256': hashlib.sha256(c0['request']).hexdigest(), 'type': c0['type'],
                             'rc': r['rc'], 'status': r['status'], 'error': r['error'], 'sources': src,
                             'tail': r['tail'][-400:]})
            continue
        ent = kept.setdefault(r['key'], {'key': r['key'], 'type': c0['type'], 'bound': c0['plugin'] != 0xffffffff,
                                         'plugin_path': c0['plugin_path'] or None,
                                         'request_size': len(c0['request']),
                                         'request_sha256': hashlib.sha256(c0['request']).hexdigest(),
                                         'entry_size': e.stat().st_size, 'entry_sha256': sha256(e), 'source': source,
                                         'sources': [], 'device_keys_differ': []})
        ent['sources'] = sorted(ent['sources'] + src, key=lambda x: (x['process'], x['pid'], x['seq']))
        ent['device_keys_differ'] = sorted(set(ent['device_keys_differ']) | set(mism))
        shutil.copyfile(e, seed / SEED_PATH / r['key'])
        reqfile.setdefault(r['key'], reqs / f'{ident}.cap')
    fam = families(h, env, work, seed / SEED_PATH, kept, reqfile, jobs)
    manifest = {
        'format': FORMAT, 'what': 'Metal27 compile-reply seed (metal/adapter/replyseed.py)', 'path': '/' + SEED_PATH,
        'key': {'translator': stamp, 'template_sha256': tmpl_sha, 'os': osb, 'switches': SWITCHES,
                'stack': st['digest'], 'apple': apple},
        'stack': st['components'],
        'entries': [kept[k] for k in sorted(kept)],
        'not_kept': sorted(not_kept, key=lambda x: x['request_sha256']),
        'families': fam,
    }
    manifest['key']['template_hex'] = template.read_bytes().hex()
    text = json.dumps(manifest, indent=1, sort_keys=True) + '\n'
    (seed / SEED_PATH / 'manifest.json').write_text(text)
    (out / 'manifest.json').write_text(text)
    (seed / SEED_PATH / 'stack.txt').write_text(''.join(f"{c['label']} {c['kind']} {c['identity']}\n"
                                                        for c in st['components']))
    members = [f'{SEED_PATH}/{k}' for k in sorted(set(kept) | {f['key'] for f in fam if f['kept']})] + \
        [f'{SEED_PATH}/manifest.json', f'{SEED_PATH}/stack.txt']
    deterministic_tar(seed, members, out / 'metal27-replies.tar')
    keys = {'format': FORMAT, 'key': manifest['key'],
            'stack': [{k: c[k] for k in ('label', 'path', 'kind', 'identity')} for c in st['components']],
            'entries': [{k: e[k] for k in ('key', 'type', 'bound', 'plugin_path', 'request_sha256', 'request_size',
                                           'sources', 'source')} | {'reply_size': struct.unpack_from('<Q', (seed / SEED_PATH / e['key']).read_bytes(), 48)[0]}
                        for e in manifest['entries']],
            'not_kept': [{k: n[k] for k in ('request_sha256', 'type', 'status', 'sources')} for n in manifest['not_kept']],
            'families': fam}
    (out / 'keys.json').write_text(json.dumps(keys, indent=1, sort_keys=True) + '\n')
    (out / 'timings.json').write_text(json.dumps(sorted(timings, key=lambda x: -(x['ms'] or 0)), indent=1) + '\n')
    record = {'tool': 'metal/adapter/replyseed.py build', 'view': json.loads((viewdir / 'view.json').read_text())
              if (viewdir / 'view.json').is_file() else None,
              'metal27_installed': metal27.name, 'captures': [Path(c).name for c in captures],
              'dumps': [Path(d).name for d in dumps],
              'requests': len(caps), 'distinct': len(groups), 'kept': len(kept), 'not_kept': len(not_kept),
              'tar_sha256': sha256(out / 'metal27-replies.tar')}
    (out / 'replyseed.json').write_text(json.dumps(record, indent=1, sort_keys=True) + '\n')
    print(json.dumps({k: record[k] for k in ('requests', 'distinct', 'kept', 'not_kept', 'tar_sha256')}), file=sys.stderr)
    return record


def verify_entry(path, key=None):
    """PATH is a checked reply entry (HAOREPL1, its own key, status 0, the reply's SHA-256), under KEY if given."""
    b = Path(path).read_bytes()
    if len(b) < 88 or b[:8] != b'HAOREPL1':
        return False
    k = b[8:40].hex()
    status, el, rl = struct.unpack_from('<IIQ', b, 40)
    return (status == 0 and len(b) == 88 + el + rl and hashlib.sha256(b[88:]).digest() == b[56:88] and
            k == Path(path).name and (key is None or k == key))


def captures(out, caps=(), dumps=(), entries=()):
    """A capture-set folder OUT: each distinct record of CAPS (folders of .cap) and DUMPS (older dump folders) as
    PROCESS-PID-SEQ.cap, and index.json."""
    out = Path(out)
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    out.mkdir(parents=True)
    recs, stamp = [], make()['standin_source_sha']()
    for n, c in enumerate(caps):
        for p in sorted(Path(c).rglob('*.cap')):
            r = read_cap(p)
            r['boot'] = f'c{n:02d}-'   # pids repeat across boots: each capture folder is its own name space
            # the device key stays only when the stand-in that made it is this checkout's (PROG-PID.stack)
            st = p.with_name(p.stem.rsplit('-', 1)[0] + '.stack')
            if not (st.is_file() and f'translator {stamp}\n' in st.read_text()):
                r['key'] = r['stack'] = '00' * 32
            recs.append(r)
    for d in dumps:
        recs += from_dumps(d)
    index, seen = [], set()
    for c in sorted(recs, key=lambda c: (c.get('boot', ''), c['process'], c['pid'], c['seq'])):
        name = f"{c.get('boot', '')}{re.sub(r'[^A-Za-z0-9._-]', '_', c['process'])}-{c['pid']}-{c['seq']:05d}.cap"
        if name in seen:
            raise SystemExit(f'{name} twice')
        seen.add(name)
        write_cap(out / name, c)
        index.append({'file': name, 'type': c['type'], 'bound': c['plugin'] != 0xffffffff, 'size': len(c['request']),
                      'request_sha256': hashlib.sha256(c['request']).hexdigest()})
    # replies the devices kept (their writable caches) for records whose device key this checkout's stand-in makes:
    # the seed takes one when the host cannot compile the request itself
    keys = {c['key'] for c in recs} - {'00' * 32}
    took = []
    for d in entries:
        for f in sorted(Path(d).rglob('*')):
            if f.is_file() and f.name in keys and f.name not in took and verify_entry(f):
                (out / 'entries').mkdir(exist_ok=True)
                shutil.copyfile(f, out / 'entries' / f.name)
                took.append(f.name)
    (out / 'index.json').write_text(json.dumps(index, indent=1) + '\n')
    return index


def target(out):
    """release/build/build metal27-replies: the seed from the pinned rows metal27_capture_set (the requests) and
    metal27_installed (Metal27 and its shim for the host runtime), with the image view of the set golden-gate-26B131
    (rows through pipeline/materialize.py) and this checkout's stand-in sources."""
    B = runpy.run_path(str(REPO / 'release' / 'build' / 'build'))
    caps, metal27 = Path(B['row']('metal27_capture_set')), Path(B['row']('metal27_installed'))
    work = Path(tempfile.mkdtemp(prefix='replyseed-'))
    try:
        view(work / 'view')
        build(work / 'seed', work / 'view', metal27, captures=[caps])
        for name in ('keys.json', 'metal27-replies.tar', 'manifest.json', 'timings.json', 'replyseed.json'):
            shutil.copyfile(work / 'seed' / name, Path(out) / name)
        shutil.copyfile(work / 'view' / 'view.json', Path(out) / 'view.json')
    finally:
        shutil.rmtree(work, ignore_errors=True)


def check(manifest, root):
    """Problems (list of text) of an image ROOT against a seed MANIFEST (dict): each stack component's kind and
    identity, and the stack digest."""
    st = stack(root)
    bad = []
    want = {c['label']: c for c in manifest['stack']}
    for c in st['components']:
        w = want.get(c['label'])
        if not w:
            bad.append(f'{c["label"]}: not in the seed manifest')
        elif (w['kind'], w['identity']) != (c['kind'], c['identity']):
            bad.append(f'{c["label"]} ({c["path"]}): image {c["kind"]} {c["identity"][:16]}, seed {w["kind"]} {w["identity"][:16]}')
    for label in set(want) - {c['label'] for c in st['components']}:
        bad.append(f'{label}: in the seed manifest, not in the stand-in\'s stack')
    if st['digest'] != manifest['key']['stack'] and not bad:
        bad.append('stack digest differs')
    return bad


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    v = sub.add_parser('view'); v.add_argument('out'); v.add_argument('--set'); v.add_argument('--target')
    v.add_argument('--build', default='25G342'); v.add_argument('--golden', default='26B131')
    s = sub.add_parser('stack'); s.add_argument('root')
    r = sub.add_parser('hostrt'); r.add_argument('out'); r.add_argument('--view', required=True)
    r.add_argument('--metal27', required=True)
    b = sub.add_parser('build'); b.add_argument('out'); b.add_argument('--view', required=True)
    b.add_argument('--metal27', required=True); b.add_argument('--captures', nargs='*', default=[])
    b.add_argument('--dumps', nargs='*', default=[]); b.add_argument('--jobs', type=int)
    b.add_argument('--hostrt', help='a runtime hostrt made from the same view (reused)')
    c = sub.add_parser('check'); c.add_argument('manifest'); c.add_argument('root')
    k = sub.add_parser('captures'); k.add_argument('out'); k.add_argument('--captures', nargs='*', default=[])
    k.add_argument('--dumps', nargs='*', default=[]); k.add_argument('--entries', nargs='*', default=[])
    a = ap.parse_args(argv)
    if a.cmd == 'view':
        print(json.dumps(view(a.out, a.set, a.target, a.build, a.golden), indent=1))
    elif a.cmd == 'stack':
        print(json.dumps(stack(a.root), indent=1))
    elif a.cmd == 'hostrt':
        hostrt(a.out, a.view, a.metal27)
    elif a.cmd == 'build':
        build(a.out, a.view, a.metal27, a.captures, a.dumps, a.jobs, a.hostrt)
    elif a.cmd == 'captures':
        print(len(captures(a.out, a.captures, a.dumps, a.entries)), 'records', file=sys.stderr)
    elif a.cmd == 'check':
        bad = check(json.loads(Path(a.manifest).read_text()), a.root)
        print('\n'.join(bad) or 'stack matches the seed')
        return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
