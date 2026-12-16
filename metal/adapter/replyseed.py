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
  replyseed.py hostrt OUT --view VIEW [--metal27 DIR]
      a host replay runtime made from VIEW (relinked into OUT, signed ad hoc) and VIEW's Metal27 and shim (or the
      metal27_installed row DIR's): the image's own compiler stack, run under Rosetta
  replyseed.py identity BUILD --view VIEW [--cache DIR]
      the identities BUILD's installed compiler service keys by, each checked against BUILD's record in inputs.json
  replyseed.py build OUT --view VIEW --captures DIR [DIR...] [--build BUILD] [--cache DIR] [--other-engine]
                     [--expect FILE] [--metal27 DIR] [--dumps DIR...] [--jobs N] [--hostrt RT]
      replays every captured request through the stand-in (tests/standin_harness.c, built here with the stand-in's
      stamp) and the host runtime, each in a process of its own, and writes OUT/metal27-replies.tar
      (System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies: one
      entry per key and manifest.json), OUT/manifest.json (the same file), OUT/keys.json (the key parts, the stack and
      every entry's key, request and reply size: no reply bytes), OUT/timings.json and OUT/outcomes.json (host compile
      times and each request's outcome; not in the tar), OUT/replyseed.json (inputs and counts)
  replyseed.py captures OUT [--captures DIR...] [--dumps DIR...]
      a capture set (a row): every record once, named PROCESS-PID-SEQ.cap, and index.json

VIEW is the image's compiler stack at its System paths with its Metal27: a gpu-hd4000-metal27 pack tree
(metal/pack), or `view`'s output with the metal27_installed row's Metal27 (target). The key (replycache.c, format 3)
is the one the image's own installed compiler service derives, never the host's: the stand-in's source stamp, the
template, BUILD (default the host's kern.osversion), the switches, the stack digest and the plugin file measured on
VIEW, the image's Metal27 as dyld loads it there (VIEW's file: the cut's LC_UUID), and GPUCompiler 32023's LLVM and
Impl as BUILD's own x86_64 cache records them (inputs.json). `identity` checks each of these separately against
BUILD's one record: the image's Metal27 is the installed file (SHA-256) with the cut's UUID, not Apple's Metal or
another build's; --cache, BUILD's x86_64 cache, has the pinned cache UUID and image UUIDs; the replay engine's 32023 is
BUILD's. The harness's description of the key (format, translator, os, switches, stack, Golden Gate's images,
profile) must equal replyseed.py's own derivation, and every key the harness gives must equal request_key's: the
seed's keys are shown, request by request, to be the installed service's.

The replay engine's GPUCompiler 32023 (31001's fixIr and the stand-in's AIR passes read 27's AIR with it) is the
host's: another build's does not load on this host (26C62's libLLVM binds a libSystem symbol 26B131 lacks).
--other-engine accepts the host's for another BUILD; the manifest records it (build.replay_engine_32023).

Only validated successes are seeded: a compile that gave status 0 in a process that ended normally, the outcome
--expect (the recorded-request suite, tests/recorded) records for it on BUILD (any other outcome refuses the build),
its entry checking under the key both derivations agree on. A seed answers only requests whose key matches all of its
parts, so it must be remade whenever one changes: the stand-in's sources, the template, OCLP's compilers,
metal-compiler-compat, the plugin, libIGIL-Metal, iCBE, the IGIL runtime, Metal27, the build. metal/pack refuses a
seed whose stamp, template, stack, Metal27 or profile the pack's own tree does not give;
patches/golden-gate-metal27-replies refuses an image whose stack differs from the manifest's.

Captures: the capture build's records (PROG-PID-NNNNN.cap, make.py capture) or, with --dumps, the older dump folders
(PROG-PID-NNN.reqT with PROG-PID.log and PROG-PID-000.targetdata). Identical requests (same key) are compiled once.
A request that fails (status != 0) or ends its process is listed under "not_kept" with its outcome. keys.json is
deterministic; 3802 writes heap pointers and the compile time into its replies, so the entries' bytes differ from
run to run.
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
FORMAT = 2   # the manifest's (key format 3: replycache.h HAO_RC_FORMAT)
KEY_FORMAT = 3
TREES = ['System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802',
         'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/31001',
         'System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802',
         'System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/31001']
PLUGIN = '/System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/libMTLIntelCompilerPlugin.dylib'
# the stand-in's defaults (standin.c key_switches): every switch that changes a reply
SWITCHES = 'reflection=1 stitch=1 binds=1 compat=1 layouts=1 fnptr=1 air=1 types=0 link=0 native=1'
APPLE = ('metal', 'gpucompiler-32023-llvm', 'gpucompiler-32023-impl')   # replycache.c kApple, in order
METAL = 'System/Library/Frameworks/Metal.framework/Versions/A/Metal'
SHIM = 'System/Library/Frameworks/Metal.framework/Versions/A/libHaoMetal.dylib'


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


# --- the key, as replycache.c derives it ------------------------------------------------------------------------------
def uuid_hex(u):
    """A UUID as 32 lowercase hex digits (the pins are written 8-4-4-4-12)."""
    return u.replace('-', '').lower()


def apple_digest(apple):
    """replycache.c's digest of Golden Gate's images: APPLE {name: 32 hex digits, or None absent}."""
    h = hashlib.sha256(b'hao-metal27-apple-1\0')
    for name in APPLE:
        h.update(name.encode() + b'\0'); h.update(bytes.fromhex(apple.get(name) or '00' * 16))
    return h.digest()


def profile_digest(parts):
    """replycache.c profile_digest: PARTS {format, translator, template_sha256, os, apple, switches, stack}."""
    h = hashlib.sha256(b'hao-metal27-profile-3\0')
    h.update(struct.pack('<I', parts['format'])); h.update(parts['translator'].encode() + b'\0')
    h.update(bytes.fromhex(parts['template_sha256'])); h.update(parts['os'].encode() + b'\0')
    h.update(apple_digest(parts['apple'])); h.update(parts['switches'].encode() + b'\0')
    h.update(bytes.fromhex(parts['stack']))
    return h.hexdigest()


def request_key(profile, cap, root, type_=None, request=None):
    """replycache.c hao_rc_key for the capture record CAP (read_cap) under PROFILE (hex), the plugin file measured
    under the image root ROOT; TYPE_ and REQUEST replace the record's (a family key)."""
    bound = cap['plugin'] != 0xffffffff
    req = cap['request'] if request is None else request
    h = hashlib.sha256(b'hao-metal27-reply-key-3\0')
    h.update(bytes.fromhex(profile))
    h.update(struct.pack('<II', 1 if bound else 0, cap['type'] if type_ is None else type_))
    if bound:
        kind, ident = ident_file(Path(root) / cap['plugin_path'].lstrip('/'))
        td = cap['target_data']
        h.update(cap['plugin_path'].encode() + b'\0'); h.update(bytes([kind])); h.update(ident)
        h.update(struct.pack('<Q', len(td))); h.update(hashlib.sha256(td).digest())
    h.update(struct.pack('<Q', len(req))); h.update(req)
    return h.hexdigest()


def describe_parts(text):
    """The parts of a harness describe (hao_rc_describe) as a dict."""
    d = {'apple': {}, 'apple_how': {}}
    for line in text.splitlines():
        w = line.split()
        if not w:
            continue
        if w[0] == 'apple':
            d['apple'][w[1]] = None if w[2] == 'absent' else w[2]
            d['apple_how'][w[1]] = w[3]
        elif w[0] in ('format', 'translator', 'os', 'template', 'stack', 'profile', 'process-cache'):
            d[w[0]] = w[1]
        elif w[0] == 'switches':
            d['switches'] = line.split(' ', 1)[1]
    d['format'] = int(d.get('format', 0))
    return d


# --- one build's identities -------------------------------------------------------------------------------------------
def build_record(build):
    """BUILD's pinned identities (inputs.json): its x86_64 cache and the images in it the key names, Apple's Metal, the
    Metal27 cut and the installed (signed) Metal27 file."""
    builds = make()['BUILDS']
    if build not in builds:
        raise SystemExit(f'inputs.json has no build {build} (builds: {", ".join(sorted(builds))})')
    c, m = builds[build]['x86_64_cache'], builds[build]['metal27']
    if 'images' not in c:
        raise SystemExit(f'inputs.json: build {build} pins no cache images')
    return {'build': build, 'cache_uuid': uuid_hex(c['uuid']),
            'cache_images': {k: uuid_hex(v) for k, v in c['images'].items()},
            'metal_uuid': uuid_hex(m['lc_uuid']), 'cut_uuid': uuid_hex(m['cut_uuid']), 'cut_sha256': m['cut_sha256'],
            'installed_sha256': m['installed'][f'root/{METAL}']}


def cache_image_uuids(cache_dir, paths):
    """{path: LC_UUID hex} of the images at PATHS in the x86_64 dyld cache CACHE_DIR, and the cache's UUID."""
    sys.path.insert(0, str(make()['CACHE_DYLIB']))
    import dsc   # noqa: E402  release/host-tools/cache-dylib
    c = dsc.Cache(str(cache_dir), 'x86_64')
    out = {}
    for addr, path in c.image_list:
        if path in paths:
            head = c.read(addr, 32)
            ncmds, size = struct.unpack_from('<II', head, 16)
            lc, at = c.read(addr + 32, size), 0
            for _ in range(ncmds):
                cmd, sz = struct.unpack_from('<II', lc, at)
                if cmd == 0x1b:
                    out[path] = lc[at + 8:at + 24].hex()
                at += sz
    return c.uuid.hex(), out


def apple_paths():
    """{name: System path} of replycache.c's kApple."""
    src = (HERE / 'src' / 'replycache.c').read_text()
    block = src.split('kApple[][2] = {', 1)[1].split('};', 1)[0]
    rows = dict(re.findall(r'\{"([^"]+)", "([^"]+)"\}', block))
    if tuple(rows) != APPLE:
        raise SystemExit(f'replycache.c kApple is {tuple(rows)}, replyseed.py knows {APPLE}')
    return rows


def identity(build, tree, cache=None, engine=None):
    """The identities BUILD's installed compiler service keys by, each checked on its own against BUILD's record:
    the image's Metal (TREE's file: the installed file's SHA-256, the cut's LC_UUID, neither Apple's Metal nor another
    build's), Apple's Metal and GPUCompiler 32023 in the build's cache (record; CACHE, the build's x86_64 dyld cache
    folder, read when given: its UUID and the images'), and the replay engine's 32023 (ENGINE {'cache': the cache it
    is from, 'images': {name: LC_UUID hex}}: what the harness loads, the build's own). Returns {'record', 'apple' (the key's), 'how', 'checked'}; SystemExit on any
    other combination."""
    rec = build_record(build)
    bad, checked = [], []
    others = [build_record(b) for b in make()['BUILDS'] if b != build]
    if rec['metal_uuid'] == rec['cut_uuid']:
        bad.append(f'{build}: the record\'s Metal and its cut have one UUID')
    if rec['cache_images'].get('metal') != rec['metal_uuid']:
        bad.append(f'{build}: the record\'s cache Metal {rec["cache_images"].get("metal")} is not its Metal {rec["metal_uuid"]}')
    for o in others:
        for k in ('cache_uuid', 'metal_uuid', 'cut_uuid', 'installed_sha256'):
            if o[k] == rec[k]:
                bad.append(f'{build} and {o["build"]} pin the same {k} {rec[k]}')
        for name, u in rec['cache_images'].items():
            if o['cache_images'].get(name) == u:
                bad.append(f'{build} and {o["build"]} pin the same {name} {u}')
    metal = Path(tree) / METAL
    if not metal.is_file():
        bad.append(f'{metal}: no Metal27 in the image')
    else:
        got_sha, got_uuid = sha256(metal), macho_uuid(metal)
        if got_sha != rec['installed_sha256']:
            bad.append(f'{metal}: sha256 {got_sha[:16]}, {build}\'s installed Metal27 is {rec["installed_sha256"][:16]}')
        if got_uuid == rec['metal_uuid']:
            bad.append(f'{metal}: Apple\'s own Metal ({got_uuid}), not Metal27')
        elif any(got_uuid in (o['cut_uuid'], o['metal_uuid']) for o in others):
            bad.append(f'{metal}: LC_UUID {got_uuid} is another build\'s')
        elif got_uuid != rec['cut_uuid']:
            bad.append(f'{metal}: LC_UUID {got_uuid}, {build}\'s cut is {rec["cut_uuid"]}')
        checked.append(f'image Metal27 sha256 {got_sha} LC_UUID {got_uuid}')
    paths = apple_paths()
    if cache:
        cu, imgs = cache_image_uuids(cache, set(paths.values()))
        if cu != rec['cache_uuid']:
            bad.append(f'{cache}: cache UUID {cu}, {build}\'s is {rec["cache_uuid"]}')
        for name, path in paths.items():
            if imgs.get(path) != rec['cache_images'].get(name):
                bad.append(f'{cache}: {name} {imgs.get(path)}, {build}\'s is {rec["cache_images"].get(name)}')
        checked.append(f'cache {cu}: ' + ', '.join(f'{n} {imgs.get(p)}' for n, p in paths.items()))
    if engine:   # {'cache': the x86_64 cache the replay engine's 32023 is from, 'images': {name: uuid}}
        if engine['cache'] != rec['cache_uuid']:
            bad.append(f'the replay engine\'s GPUCompiler 32023 is from the cache {engine["cache"]}, {build}\'s is '
                       f'{rec["cache_uuid"]}')
        for name, u in (engine.get('images') or {}).items():
            if u != rec['cache_images'].get(name):
                bad.append(f'the replay engine\'s {name} is {u}, {build}\'s is {rec["cache_images"].get(name)}')
        checked.append(f'replay engine: GPUCompiler 32023 of the cache {engine["cache"]}' +
                       ''.join(f', {n} {u}' for n, u in (engine.get('images') or {}).items()))
    if bad:
        raise SystemExit('identities do not make one build record:\n  ' + '\n  '.join(bad))
    # the installed service: Metal27 on disk (or folded into the cache, the same image), 32023 from the cache
    apple = {'metal': rec['cut_uuid'], **{n: rec['cache_images'][n] for n in APPLE if n != 'metal'}}
    how = {'metal': 'disk', **{n: 'given' for n in APPLE if n != 'metal'}}
    return {'record': rec, 'apple': apple, 'how': how, 'checked': checked}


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


def hostrt(out, viewdir, metal27=None):
    """A host replay runtime from VIEWDIR (see the module doc). Returns {System path: RT path} for kStack. METAL27: a
    make.py installed output whose Metal27 and shim the runtime takes (default: VIEWDIR's own, a pack tree). The
    runtime's GPUCompiler 32023 (31001's fixIr and the stand-in's AIR passes read 27's AIR with it) is the host's own:
    another build's cannot load here (26C62's libLLVM binds _exclaves_indicator_chillpill_state, which 26B131's
    libSystem does not export)."""
    out, viewdir = Path(out), Path(viewdir)
    mroot = Path(metal27) / 'root' if metal27 else viewdir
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
    shutil.copyfile(mroot / METAL, m / 'Metal')
    shim = make()['SHIM_INSTALLED']   # found in dl/ by its leaf name (DYLD_LIBRARY_PATH)
    shutil.copyfile(mroot / shim.lstrip('/'), out / 'dl' / Path(shim).name)
    # the compilers also open their own files by System path (3802's frontend its precompiled headers when the Intel
    # plugin compiles a vertex fetch, libGPUCompiler its libGPUCompilerImplLazy.dylib): the replay interposer maps a
    # /System path to root/'s copy when there is one. Without these links 3802's frontend finds no header and the
    # plugin asserts (hsModule) on every vertex function whose fetch it compiles from source.
    pf = out / 'root/System/Library/PrivateFrameworks'
    pf.mkdir(parents=True, exist_ok=True)
    for fw in ('GPUCompiler.framework', 'MTLCompiler.framework'):
        (pf / fw).symlink_to(os.path.relpath(out / 'fw' / fw, pf))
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


def run_env(rt, template, entries, modcache, image=None, os_build=None, apple=None, digest=None):
    """The harness's environment on the host runtime RT. The key is the one IMAGE's (a pack tree) own compiler service
    derives: its stack, plugin and Metal27 measured under IMAGE, OS_BUILD its build, APPLE {name: LC_UUID hex} the
    identities of the images it does not have on disk (its build's cache's). DIGEST gives the stack digest instead
    (tests)."""
    rt = Path(rt)
    env = {'HOME': os.environ.get('HOME', '/'), 'PATH': '/usr/bin:/bin',
           'DYLD_INSERT_LIBRARIES': str(rt / 'bin/ip.dylib'), 'DYLD_FRAMEWORK_PATH': str(rt / 'fw'),
           'DYLD_LIBRARY_PATH': str(rt / 'dl'), 'RP_ROOT': str(rt / 'root'),
           'HAO_MTLCOMPILER_3802': str(rt / 'fw/MTLCompiler.framework/Versions/3802/MTLCompiler'),
           'HAO_MTLCOMPILER_31001': str(rt / 'fw/MTLCompiler.framework/Versions/31001/MTLCompiler'),
           'HAO_LLVM_HELPER_31001': str(rt / 'fw/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib'),
           'HAO_METAL_COMPAT': str(rt / 'fw/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib'),
           'HAO_DOWNGRADE_TEMPLATE': str(template),
           'HAO_REPLY_CACHE': 'cache', 'HAO_REPLY_CACHE_DIR': str(entries), 'HAO_REPLY_CACHE_MB': '100000',
           'HAO_FE_MODULE_CACHE': str(modcache)}
    if image:
        env['HAO_REPLY_STACK_ROOT'] = str(image)
    if os_build:
        env['HAO_REPLY_OS'] = os_build
    if apple:
        env['HAO_REPLY_APPLE'] = ','.join(f'{k}={v}' for k, v in sorted(apple.items()))
    if digest:
        env['HAO_REPLY_STACK'] = digest
    return env


def outcome(rc, status, error):
    """What one replay in its own process gave: ok (status 0), refused (the stand-in's or a compiler's failed compile,
    answered to 27), abort (the process ended by a signal or another exit: a crash, an assertion), timeout."""
    if rc == 0 and status == 0:
        return 'ok'
    if rc == 1 and status not in (None, 0):
        return 'refused'
    return 'timeout' if rc == 'timeout' else 'abort'


def replay_one(h, env, cap, out, timeout=1800):
    """CAP through the harness in a process of its own (a crash ends only that process)."""
    try:
        r = subprocess.run([str(h), 'replay', str(cap), str(out)], env=env, capture_output=True, text=True,
                           timeout=timeout, errors='replace')
        rc, err_text = r.returncode, r.stderr
    except subprocess.TimeoutExpired as e:
        rc, err_text = 'timeout', (e.stderr or b'').decode(errors='replace') if isinstance(e.stderr, bytes) else (e.stderr or '')
    key = re.search(r'\[harness\] key (\S+) captured (\S+)', err_text)
    ms = re.search(r'\[harness\] compile ([\d.]+) ms status (-?\d+)', err_text)
    err = re.search(r'reply error: (.*)', err_text)
    status = int(ms[2]) if ms else None
    errline = err[1][:300] if err else None
    if errline is None and rc not in (0, 1):
        tail = [l for l in err_text.splitlines() if l.strip() and not l.startswith('[')]
        errline = tail[-1][:300] if tail else f'exit {rc}'
    engine = sorted(set(re.findall(r'-> (\S+/Versions/32023/Libraries/lib\w+\.dylib)', err_text)))
    return {'rc': rc, 'key': key[1] if key else None, 'ms': float(ms[1]) if ms else None, 'status': status,
            'error': errline, 'outcome': outcome(rc, status, errline), 'engine': engine,
            'tail': err_text[-1500:] if rc not in (0, 1) else ''}


def group_id(c):
    """The identity of a distinct request (everything of the key a record carries: type, binding, plugin path, target
    data, request bytes; the process aside)."""
    return hashlib.sha256(b'%d %d\0' % (c['type'], c['plugin'] != 0xffffffff) + c['plugin_path'].encode() + b'\0' +
                          hashlib.sha256(c['target_data']).digest() + c['request']).hexdigest()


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


FAMILY_TYPE = 0x80000000   # standin.c: a family key is keyed as type | FAMILY_TYPE


def family_request(req):
    """standin.c family_bytes: the request with the descriptor hash and both format fields zeroed, or None."""
    f = format_fields(req)
    if f is None:
        return None
    u, at, _ = f
    b = bytearray(req)
    b[56:88] = bytes(32)
    struct.pack_into('<H', b, u, struct.unpack_from('<H', b, u)[0] & 0xf)
    b[at] = 0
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


def host_build():
    return subprocess.run(['sysctl', '-n', 'kern.osversion'], capture_output=True, text=True, check=True).stdout.strip()


def load_captures(captures=(), dumps=()):
    caps = []
    for c in captures:
        caps += [read_cap(p) for p in sorted(Path(c).rglob('*.cap'))]
    for d in dumps:
        caps += from_dumps(d)
    return caps


def prepare(work, viewdir, metal27=None, rt=None, target=None, cache=None, other_engine=False):
    """The harness, the host runtime and the environment that derive TARGET's installed key for the image VIEWDIR (a
    pack tree), every identity checked against TARGET's build record (identity). The replay engine's GPUCompiler 32023
    (31001's fixIr and the stand-in's AIR passes read 27's AIR with it) is the host's: it must be TARGET's, unless
    OTHER_ENGINE accepts the host's for another build (recorded in the manifest; the key still names TARGET's).
    Returns a dict: h, env, rt, desc (describe_parts), parts (the profile's parts), identity, stamp, template (path),
    engine, host, target."""
    work, viewdir = Path(work).resolve(), Path(viewdir).resolve()
    M = make()
    stamp = M['standin_source_sha']()
    host = host_build()
    target = target or host
    template = work / 'downgrade-template.req7'
    template.write_bytes(M['template_bytes']())
    rt = Path(rt) if rt else work / 'hostrt'
    if not (rt / 'stack-map.json').is_file():
        hostrt(rt, viewdir, metal27)
    h = harness(work, stamp)
    for d in ('entries', 'module-cache'):
        (work / d).mkdir(exist_ok=True)
    host_env = run_env(rt, template, work / 'entries', work / 'module-cache')
    r = subprocess.run([str(h), 'describe', 'x', str(work / 'host-describe.txt')], env=host_env, capture_output=True,
                       text=True)
    if r.returncode:
        raise SystemExit('harness describe failed: ' + r.stderr[-800:])
    hd = describe_parts((work / 'host-describe.txt').read_text())
    eng = {'build': host, 'cache': hd.get('process-cache'), 'images': {n: hd['apple'][n] for n in APPLE if n != 'metal'}}
    if target != host and not other_engine:
        raise SystemExit(f'the host is {host}: its GPUCompiler 32023 is not {target}\'s (--other-engine accepts it as the '
                         'replay engine; the key still names the image\'s)')
    idn = identity(target, viewdir, cache, eng if target == host else None)
    apple_given = {n: u for n, u in idn['apple'].items() if idn['how'][n] == 'given'}
    env = run_env(rt, template, work / 'entries', work / 'module-cache', image=viewdir, os_build=target, apple=apple_given)
    r = subprocess.run([str(h), 'describe', 'x', str(work / 'describe.txt')], env=env, capture_output=True, text=True)
    if r.returncode:
        raise SystemExit('harness describe failed: ' + r.stderr[-800:])
    desc = describe_parts((work / 'describe.txt').read_text())
    st = stack(viewdir)
    want = {'format': KEY_FORMAT, 'translator': stamp, 'os': target, 'switches': SWITCHES, 'stack': st['digest'],
            'apple': idn['apple'], 'apple_how': idn['how'], 'template': sha256(template)}
    differ = [k for k, v in want.items() if desc.get(k) != v]
    if differ:
        raise SystemExit('the harness keys with other parts (' + ', '.join(differ) + '):\n' +
                         (work / 'describe.txt').read_text())
    parts = {'format': KEY_FORMAT, 'translator': stamp, 'template_sha256': desc['template'], 'os': target,
             'apple': idn['apple'], 'switches': SWITCHES, 'stack': st['digest']}
    if profile_digest(parts) != desc['profile']:
        raise SystemExit(f'profile: the harness {desc["profile"]}, replyseed.py {profile_digest(parts)}')
    return {'h': h, 'env': env, 'rt': rt, 'desc': desc, 'parts': parts, 'identity': idn, 'stamp': stamp,
            'template': template, 'stack': st, 'engine': eng, 'host': host, 'target': target}


def replay_groups(P, groups, work, jobs=None, quiet=False):
    """Every distinct request of GROUPS ({group id: [records]}) through the harness of P (prepare), each in its own
    process, the cache writing to work/entries. {group id: replay_one's result + 'pykey'}."""
    reqs = work / 'requests'
    reqs.mkdir(exist_ok=True)
    todo = []
    for ident in sorted(groups):
        c = groups[ident][0]
        f = reqs / f'{ident}.cap'
        write_cap(f, c)
        todo.append((ident, f))
    results = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs or os.cpu_count()) as ex:
        futs = {ex.submit(replay_one, P['h'], P['env'], f, work / f'{ident}.reply'): ident for ident, f in todo}
        for f in concurrent.futures.as_completed(futs):
            ident = futs[f]
            r = results[ident] = f.result()
            r['pykey'] = request_key(P['desc']['profile'], groups[ident][0], P['env']['HAO_REPLY_STACK_ROOT'])
            (work / f'{ident}.reply').unlink(missing_ok=True)
            if not quiet:
                print(f'replyseed: {ident[:12]} key {str(r["key"])[:12]} {r["outcome"]} {r["ms"]} ms', file=sys.stderr)
    return results


def engine_problems(P, results):
    """Every compile must have read 27's AIR with the host's own GPUCompiler 32023, the one prepare checked."""
    return sorted({p for r in results.values() for p in r['engine'] if not p.startswith('/System/')})


def build(out, viewdir, metal27=None, captures=(), dumps=(), jobs=None, rt=None, target=None, cache=None,
          other_engine=False, expect=None):
    out, viewdir = Path(out).resolve(), Path(viewdir).resolve()   # absolute: the frontend's module cache is a path
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    work = out / 'work'
    work.mkdir(parents=True)
    P = prepare(work, viewdir, metal27, rt, target, cache, other_engine)
    target, st, h, env = P['target'], P['stack'], P['h'], P['env']
    caps = load_captures(captures, dumps)
    groups = {}
    for c in caps:
        groups.setdefault(group_id(c), []).append(c)
    results = replay_groups(P, groups, work, jobs)
    # the key the harness derived is the one replyseed.py derives from the image's files and the build record
    keyerr = sorted(i for i, r in results.items() if r['key'] and r['key'] != r['pykey'])
    if keyerr:
        raise SystemExit(f'{len(keyerr)} keys differ between the harness and replyseed.py (first {keyerr[0][:16]})')
    bad_engine = engine_problems(P, results)
    if bad_engine:
        raise SystemExit('a compile loaded GPUCompiler 32023 from elsewhere: ' + ', '.join(bad_engine))
    exp = json.loads(Path(expect).read_text()) if expect else None
    unexpected = []
    if exp:
        want = {g: e['outcome'].get(target) for g, e in exp['requests'].items()}
        for ident, r in results.items():
            w = want.get(ident)
            if w and r['outcome'] != w:
                unexpected.append({'request_group': ident, 'expected': w, 'outcome': r['outcome'], 'error': r['error']})
        if unexpected:
            (out / 'unexpected.json').write_text(json.dumps(unexpected, indent=1) + '\n')
            raise SystemExit(f'{len(unexpected)} requests did not give their recorded outcome ({out / "unexpected.json"})')
    entries = work / 'entries'
    seed = work / 'seed'
    (seed / SEED_PATH).mkdir(parents=True)
    kept, not_kept, timings, reqfile = {}, [], [], {}
    for ident in sorted(groups):
        r, cs = results[ident], groups[ident]
        srcs = sorted({(c['process'], c['pid'], c['seq']) for c in cs})
        src = [{'process': a, 'pid': b, 'seq': s} for a, b, s in srcs]
        c0 = cs[0]
        timings.append({'key': r['key'], 'ms': r['ms'], 'status': r['status'], 'outcome': r['outcome'],
                        'type': c0['type'], 'request_size': len(c0['request']), 'sources': src})
        e = entries / (r['key'] or '-')
        # only a validated success: the compile gave status 0 in a process that ended normally, the recorded suite
        # expects it to (when given), and the entry checks under the key both derivations agree on
        if r['outcome'] != 'ok' or not e.is_file() or not verify_entry(e, r['key']):
            not_kept.append({'request_group': ident, 'request_sha256': hashlib.sha256(c0['request']).hexdigest(),
                             'type': c0['type'], 'outcome': r['outcome'], 'rc': r['rc'], 'status': r['status'],
                             'error': r['error'], 'sources': src})
            continue
        ent = kept.setdefault(r['key'], {'key': r['key'], 'type': c0['type'], 'bound': c0['plugin'] != 0xffffffff,
                                         'plugin_path': c0['plugin_path'] or None, 'request_group': ident,
                                         'request_size': len(c0['request']),
                                         'request_sha256': hashlib.sha256(c0['request']).hexdigest(),
                                         'entry_size': e.stat().st_size, 'source': 'host', 'sources': []})
        ent['sources'] = sorted(ent['sources'] + src, key=lambda x: (x['process'], x['pid'], x['seq']))
        shutil.copyfile(e, seed / SEED_PATH / r['key'])
        reqfile.setdefault(r['key'], work / 'requests' / f'{ident}.cap')
    fam = families(h, env, work, seed / SEED_PATH, kept, reqfile, jobs)
    for f in fam:   # the family key, derived the same way
        c = read_cap(reqfile[f['members'][0]])
        fb = family_request(c['request'])
        if f['kept'] and request_key(P['desc']['profile'], c, viewdir, c['type'] | FAMILY_TYPE, fb) != f['key']:
            raise SystemExit(f'family {f["key"][:16]}: the harness and replyseed.py derive other keys')
    idn = P['identity']
    manifest = {
        'format': FORMAT, 'what': 'Metal27 compile-reply seed (metal/adapter/replyseed.py)', 'path': '/' + SEED_PATH,
        'key': {'format': KEY_FORMAT, 'translator': P['stamp'], 'template_sha256': P['parts']['template_sha256'],
                'os': target, 'switches': SWITCHES, 'stack': st['digest'], 'apple': idn['apple'],
                'apple_how': idn['how'], 'profile': P['desc']['profile'],
                'template_hex': P['template'].read_bytes().hex()},
        'build': {'record': idn['record'], 'checked': idn['checked'], 'replay_host': P['host'],
                  'replay_engine_32023': P['engine']},
        'stack': st['components'],
        'entries': [kept[k] for k in sorted(kept)],
        'not_kept': sorted(not_kept, key=lambda x: x['request_group']),
        'families': fam,
    }
    text = json.dumps(manifest, indent=1, sort_keys=True) + '\n'
    (seed / SEED_PATH / 'manifest.json').write_text(text)
    (out / 'manifest.json').write_text(text)
    (seed / SEED_PATH / 'stack.txt').write_text(''.join(f"{c['label']} {c['kind']} {c['identity']}\n"
                                                        for c in st['components']))
    members = [f'{SEED_PATH}/{k}' for k in sorted(set(kept) | {f['key'] for f in fam if f['kept']})] + \
        [f'{SEED_PATH}/manifest.json', f'{SEED_PATH}/stack.txt']
    deterministic_tar(seed, members, out / 'metal27-replies.tar')
    keys = {'format': FORMAT, 'key': manifest['key'], 'build': manifest['build'],
            'stack': [{k: c[k] for k in ('label', 'path', 'kind', 'identity')} for c in st['components']],
            'entries': [{k: e[k] for k in ('key', 'type', 'bound', 'plugin_path', 'request_group', 'request_sha256',
                                           'request_size', 'sources', 'source')} |
                        {'reply_size': struct.unpack_from('<Q', (seed / SEED_PATH / e['key']).read_bytes(), 48)[0]}
                        for e in manifest['entries']],
            'not_kept': [{k: n[k] for k in ('request_group', 'request_sha256', 'type', 'outcome', 'sources')}
                         for n in manifest['not_kept']],
            'families': fam}
    (out / 'keys.json').write_text(json.dumps(keys, indent=1, sort_keys=True) + '\n')
    (out / 'timings.json').write_text(json.dumps(sorted(timings, key=lambda x: -(x['ms'] or 0)), indent=1) + '\n')
    (out / 'outcomes.json').write_text(json.dumps({i: {k: r[k] for k in ('outcome', 'rc', 'status', 'error', 'ms', 'key')}
                                                   for i, r in sorted(results.items())}, indent=1) + '\n')
    record = {'tool': 'metal/adapter/replyseed.py build', 'build': target, 'replay_host': P['host'],
              'view': json.loads((viewdir / 'view.json').read_text()) if (viewdir / 'view.json').is_file() else None,
              'metal27_installed': Path(metal27).name if metal27 else None,
              'captures': [Path(c).name for c in captures], 'dumps': [Path(d).name for d in dumps],
              'requests': len(caps), 'distinct': len(groups), 'kept': len(kept), 'not_kept': len(not_kept),
              'families_kept': sum(1 for f in fam if f['kept']), 'profile': P['desc']['profile'],
              'tar_sha256': sha256(out / 'metal27-replies.tar')}
    (out / 'replyseed.json').write_text(json.dumps(record, indent=1, sort_keys=True) + '\n')
    print(json.dumps({k: record[k] for k in ('build', 'requests', 'distinct', 'kept', 'not_kept', 'tar_sha256')}),
          file=sys.stderr)
    return record


def hits(seed_out, viewdir, captures, process='WindowServer', target=None, cache=None, other_engine=False, rt=None,
         jobs=None, misses=True):
    """The seed SEED_OUT (a build output) as the image's installed compiler service reads it: every request of the
    capture folders CAPTURES that PROCESS sent (all with PROCESS None) replayed with the cache reading the seed only
    must be answered from the seed (exact or family entry), without a compile. MISSES: then request #REP (the
    slowest of them) must miss, and compile, after each code-generating input changes (a switch, the OS build,
    Metal27, the stack, the plugin's target data, the plugin path), and when its entry is damaged or holds another
    key's reply. Returns a report dict; SystemExit when any check fails."""
    seed_out = Path(seed_out).resolve()
    m = json.loads((seed_out / 'manifest.json').read_text())
    work = Path(tempfile.mkdtemp(prefix='replyseed-hits-'))
    try:
        P = prepare(work, viewdir, None, rt or (seed_out / 'work/hostrt'), target or m['key']['os'], cache, other_engine)
        if P['desc']['profile'] != m['key']['profile']:
            raise SystemExit(f'the image derives the profile {P["desc"]["profile"]}, the seed was made for {m["key"]["profile"]}')
        sd = work / 'seed'
        sd.mkdir()
        subprocess.run(['tar', '-xf', str(seed_out / 'metal27-replies.tar'), '-C', str(sd)], check=True)
        seed_dir = sd / SEED_PATH
        env = dict(P['env'], HAO_REPLY_CACHE='seed', HAO_REPLY_SEED=str(seed_dir))
        caps = load_captures(captures)
        groups = {}
        for c in caps:
            if process is None or c['process'] == process:
                groups.setdefault(group_id(c), []).append(c)
        reqs = work / 'requests'
        reqs.mkdir()

        def one(ident, e=env, cap=None):
            f = cap or reqs / f'{ident}.cap'
            if not f.exists():
                write_cap(f, groups[ident][0])
            r = subprocess.run([str(P['h']), 'replay', str(f), str(work / f'{ident}.reply')], env=e, capture_output=True,
                               text=True, errors='replace', timeout=1800)
            src = re.search(r'reply \S+ from the (seed|family)', r.stderr)
            ms = re.search(r'\[harness\] compile ([\d.]+) ms status (-?\d+)', r.stderr)
            compiled = bool(re.search(r'\[standin\] #\d+ BuildRequest service=', r.stderr))   # build(): a compile
            return {'from': src[1] if src else None, 'ms': float(ms[1]) if ms else None, 'rc': r.returncode,
                    'compiled': compiled, 'ignored': 'does not check, ignored' in r.stderr}
        with concurrent.futures.ThreadPoolExecutor(max_workers=jobs or os.cpu_count()) as ex:
            got = dict(zip(sorted(groups), ex.map(one, sorted(groups))))
        missed = sorted(i for i, g in got.items() if not g['from'] or g['compiled'] or g['rc'])
        report = {'process': process, 'requests': len(groups), 'records': sum(len(g) for g in groups.values()),
                  'served': {k: sum(1 for g in got.values() if g['from'] == k) for k in ('seed', 'family')},
                  'missed': missed, 'max_ms': max((g['ms'] or 0) for g in got.values()) if got else 0}
        if misses and groups:
            t = {x['key']: x['ms'] for x in json.loads((seed_out / 'timings.json').read_text()) if x.get('ms')}
            keyof = {e['request_group']: e['key'] for e in m['entries']}
            rep = max(groups, key=lambda i: t.get(keyof.get(i), 0))
            c = groups[rep][0]
            checks = {}
            checks['switch HAO_STANDIN_LAYOUTS=0'] = one(rep, dict(env, HAO_STANDIN_LAYOUTS='0'))
            checks['OS build'] = one(rep, dict(env, HAO_REPLY_OS='26A1'))
            checks['Metal27'] = one(rep, dict(env, HAO_REPLY_APPLE=env['HAO_REPLY_APPLE'] + ',metal=' + '00' * 16))
            img = work / 'image'
            shutil.copytree(Path(viewdir) / 'System/Library/Extensions/AppleIntelGraphicsShared.bundle',
                            img / 'System/Library/Extensions/AppleIntelGraphicsShared.bundle', symlinks=True)
            rf = img / 'System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split'
            rf.write_bytes(rf.read_bytes() + b'\0')
            for lbl, path in stack_table():   # the rest of the image as it is
                src, dst = Path(viewdir) / path.lstrip('/'), img / path.lstrip('/')
                if src.is_file() and not dst.exists():
                    dst.parent.mkdir(parents=True, exist_ok=True)
                    os.symlink(src, dst)
            mt = img / METAL
            mt.parent.mkdir(parents=True, exist_ok=True)
            os.symlink(Path(viewdir) / METAL, mt)
            checks['stack (the IGIL runtime)'] = one(rep, dict(env, HAO_REPLY_STACK_ROOT=str(img)))
            if c['plugin'] != 0xffffffff:
                f = work / 'td.cap'; write_cap(f, dict(c, target_data=c['target_data'][:-1] + bytes([c['target_data'][-1] ^ 1])))
                checks['target data (another GPU)'] = one(rep, env, f)
                f = work / 'pp.cap'; write_cap(f, dict(c, plugin_path=c['plugin_path'].replace('HD4000', 'HD5000')))
                checks['plugin path (another driver)'] = one(rep, env, f)
            key = keyof[rep]
            damaged = work / 'damaged'
            shutil.copytree(seed_dir, damaged)
            b = bytearray((damaged / key).read_bytes()); b[-1] ^= 1; (damaged / key).write_bytes(bytes(b))
            checks['damaged entry'] = one(rep, dict(env, HAO_REPLY_SEED=str(damaged)))
            stale = work / 'stale'
            shutil.copytree(seed_dir, stale)
            other = next(e['key'] for e in m['entries'] if e['key'] != key)
            shutil.copyfile(seed_dir / other, stale / key)
            checks['another key\'s entry under its name'] = one(rep, dict(env, HAO_REPLY_SEED=str(stale)))
            report['miss_request'] = {'group': rep, 'captures': [Path(x['file']).name for x in groups[rep]],
                                      'seed_ms': got[rep]['ms']}
            report['misses'] = {k: {'from': v['from'], 'compiled': v['compiled'], 'ms': v['ms'],
                                    'entry_ignored': v['ignored']} for k, v in checks.items()}
            # a changed input misses and compiles; a damaged or misplaced entry is ignored (the request's validated
            # family entry, if it has one, may answer instead)
            entry = ('damaged entry', 'another key\'s entry under its name')
            bad = [k for k, v in checks.items() if k not in entry and (v['from'] or not v['compiled'])]
            bad += [k for k in entry if not checks[k]['ignored'] or checks[k]['from'] == 'seed']
            if bad:
                missed.append('misses: ' + ', '.join(bad))
        if missed:
            raise SystemExit(f'seed {seed_out}: {json.dumps(report, indent=1)}')
        return report
    finally:
        shutil.rmtree(work, ignore_errors=True)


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
        for f in (METAL, SHIM):   # the image's Metal27, which the key names
            (work / 'view' / f).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(metal27 / 'root' / f, work / 'view' / f)
        build(work / 'seed', work / 'view', metal27, captures=[caps], expect=HERE / 'tests' / 'recorded' / '26B131.json')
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
    r.add_argument('--metal27')
    i = sub.add_parser('identity'); i.add_argument('build'); i.add_argument('--view', required=True)
    i.add_argument('--cache')
    b = sub.add_parser('build'); b.add_argument('out'); b.add_argument('--view', required=True)
    b.add_argument('--metal27'); b.add_argument('--captures', nargs='*', default=[])
    b.add_argument('--dumps', nargs='*', default=[]); b.add_argument('--jobs', type=int)
    b.add_argument('--hostrt', help='a runtime hostrt made from the same view (reused)')
    b.add_argument('--build', dest='target', help='the image\'s OS build (default: the host\'s)')
    b.add_argument('--cache', help='the build\'s x86_64 dyld cache folder (its identities are checked)')
    b.add_argument('--other-engine', action='store_true',
                   help='replay another build\'s image with the host\'s GPUCompiler 32023 (recorded in the manifest)')
    b.add_argument('--expect', help='the recorded-request suite\'s expectations (tests/recorded/BUILD.json)')
    t = sub.add_parser('hits'); t.add_argument('seed'); t.add_argument('--view', required=True)
    t.add_argument('--captures', nargs='+', required=True); t.add_argument('--process', default='WindowServer')
    t.add_argument('--all', action='store_true'); t.add_argument('--build'); t.add_argument('--cache')
    t.add_argument('--other-engine', action='store_true'); t.add_argument('--hostrt'); t.add_argument('--jobs', type=int)
    t.add_argument('--no-misses', action='store_true')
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
    elif a.cmd == 'identity':
        print(json.dumps(identity(a.build, a.view, a.cache), indent=1))
    elif a.cmd == 'build':
        build(a.out, a.view, a.metal27, a.captures, a.dumps, a.jobs, a.hostrt, a.target, a.cache, a.other_engine,
              a.expect)
    elif a.cmd == 'hits':
        print(json.dumps(hits(a.seed, a.view, a.captures, None if a.all else a.process, a.build, a.cache,
                              a.other_engine, a.hostrt, a.jobs, not a.no_misses), indent=1))
    elif a.cmd == 'captures':
        print(len(captures(a.out, a.captures, a.dumps, a.entries)), 'records', file=sys.stderr)
    elif a.cmd == 'check':
        bad = check(json.loads(Path(a.manifest).read_text()), a.root)
        print('\n'.join(bad) or 'stack matches the seed')
        return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
