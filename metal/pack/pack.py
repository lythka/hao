#!/usr/bin/env python3
"""pack.py: the metal27 stack as an installer hardware pack, a file tree rooted at the target volume.

  pack.py build SPEC OUT --store STORE --build BUILD [--metal27 DIR] [--system SYSTEM] [--input NAME=DIR ...]
                [--with OPTION ...]
  pack.py check OUT
  pack.py pin SPEC --store STORE [--build BUILD --metal27 DIR --system SYSTEM]   (maintainers: refresh the pins)

build: OUT/<pack>/ (the tree hao-installer finalize copies onto the target volume as it is) and OUT/<pack>.manifest.json
(every file and link of the tree: path, sha256 or link target, mode, source). Every input is checked against SPEC's pin
for BUILD before anything is written; any mismatch, a missing required input, or an input made for another build
stops the build and OUT is not left behind. Inputs come from the store (STORE/<path> as SPEC names it), from a
local build (--metal27: make.py installed's output; --input NAME=DIR for any other input), and from the target System
(--system, read only: its build, and the sha256 of each library a repaired metallib replaces).
A pack with the compiler stand-in and OCLP's 3802 must carry an Intel runtime holding every helper block this checkout
generates.
check: OUT/<pack> against its manifest: every file's sha256, mode and link, and nothing more.

SPEC entries (`files`):
  {"to": PATH, "from": "INPUT:PATH", "sha256": HEX | {BUILD: HEX}}          one file
  {"to": PATH, "from": "INPUT:PATH", "tree": DIGEST}                          a folder (files, links, modes)
  {"to": PATH, "edit": "weak-dylibs", "add": [PATH...]}                       LC_LOAD_WEAK_DYLIB commands, ad hoc re-sign
  {"to": PATH, "edit": "bytes", "find": HEX, "replace": HEX}                  one exact match, ad hoc re-sign
  "builds": [BUILD...] limits an entry to those builds; "option": NAME only with --with NAME.
`inputs`: NAME -> {"store": PATH} | {"store_by_build": {BUILD: PATH}} | {"local": OPTION}; "required": false lets a
build without that input leave its entries out (recorded in the manifest's `omitted`).
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import sys
import tempfile

MH_MAGIC_64, CPU_X86_64 = 0xFEEDFACF, 0x01000007
LC_SEGMENT_64, LC_LOAD_WEAK_DYLIB, LC_CODE_SIGNATURE = 0x19, 0x80000018, 0x1D
DYLIB_COMMANDS = {0xC, 0x80000018, 0x8000001F, 0x80000023, 0x20}


class Refused(Exception):
    pass


def sha(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for block in iter(lambda: f.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def tree_entries(root):
    """(relative path, kind, sha256 or link target, mode) for everything under ROOT, sorted; ROOT may be a file."""
    root = Path(root)
    if root.is_symlink() or root.is_file():
        return [('', 'link' if root.is_symlink() else 'file',
                 os.readlink(root) if root.is_symlink() else sha(root), oct(root.lstat().st_mode & 0o7777))]
    out = []
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort()
        for name in sorted(dirnames + filenames):
            p = Path(dirpath) / name
            rel = str(p.relative_to(root))
            mode = oct(p.lstat().st_mode & 0o7777)
            if p.is_symlink():
                out.append((rel, 'link', os.readlink(p), mode))
            elif p.is_file():
                out.append((rel, 'file', sha(p), mode))
            elif p.is_dir():
                out.append((rel, 'dir', '', mode))
    return sorted(out)


def tree_digest(root):
    h = hashlib.sha256()
    for rel, kind, value, mode in tree_entries(root):
        if kind == 'dir':
            continue  # folder modes are the installer's; files and links are what the pack carries
        h.update(f'{rel}\0{kind}\0{value}\0{mode if kind == "file" else ""}\n'.encode())
    return h.hexdigest()


def system_build(system):
    p = Path(system) / 'System/Library/CoreServices/SystemVersion.plist'
    m = re.search(r'<key>ProductBuildVersion</key>\s*<string>([^<]+)</string>', p.read_text()) if p.exists() else None
    return m.group(1) if m else None


# ---- Mach-O edits ------------------------------------------------------------------------------------------------
def _commands(data):
    magic, cpu, _, _, ncmds, sizeofcmds = struct.unpack_from('<IiiIII', data, 0)
    if magic != MH_MAGIC_64 or cpu != CPU_X86_64:
        raise Refused('not a thin x86_64 Mach-O')
    at, cmds, first = 32, [], len(data)
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<II', data, at)
        if size < 8 or at + size > 32 + sizeofcmds:
            raise Refused('malformed load commands')
        cmds.append((cmd, at, size))
        if cmd == LC_SEGMENT_64:
            fileoff, filesize = struct.unpack_from('<QQ', data, at + 40)
            if fileoff and filesize:
                first = min(first, fileoff)
            nsects, = struct.unpack_from('<I', data, at + 64)
            for i in range(nsects):
                s = at + 72 + i * 80
                off, = struct.unpack_from('<I', data, s + 48)
                ssize, = struct.unpack_from('<Q', data, s + 40)
                if off and ssize and struct.unpack_from('<I', data, s + 64)[0] & 0xff not in (1, 0xc, 0x12):
                    first = min(first, off)
        at += size
    return cmds, 32 + sizeofcmds, first


def dylib_names(data):
    cmds, _, _ = _commands(data)
    names = []
    for cmd, at, size in cmds:
        if cmd in DYLIB_COMMANDS:
            off, = struct.unpack_from('<I', data, at + 8)
            names.append((cmd, data[at + off:at + size].split(b'\0')[0].decode()))
    return names


def add_weak_dylibs(data, paths):
    """PATHS as LC_LOAD_WEAK_DYLIB after every existing command (ordinals unchanged), into zero header padding.
    The old signature's command stays; codesign replaces the signature afterwards."""
    data = bytearray(data)
    have = {n for _, n in dylib_names(data)}
    paths = [p for p in paths if p not in have]
    if not paths:
        return bytes(data), []
    cmds, end, first = _commands(data)
    body = bytearray()
    for p in paths:
        name = p.encode() + b'\0'
        size = (24 + len(name) + 7) & ~7
        body += struct.pack('<6I', LC_LOAD_WEAK_DYLIB, size, 24, 2, 0, 0) + name + bytes(size - 24 - len(name))
    sig = [c for c in cmds if c[0] == LC_CODE_SIGNATURE]
    if sig and sig[0][1] + sig[0][2] == end:  # keep LC_CODE_SIGNATURE last: insert before it
        at = sig[0][1]
        moved = bytes(data[at:end])
        if end + len(body) > first or any(data[end:end + len(body)]):
            raise Refused(f'no room for {len(body)} bytes of load commands')
        data[at:at + len(body)] = body
        data[at + len(body):at + len(body) + len(moved)] = moved
    else:
        if end + len(body) > first or any(data[end:end + len(body)]):
            raise Refused(f'no room for {len(body)} bytes of load commands')
        data[end:end + len(body)] = body
    ncmds, sizeofcmds = struct.unpack_from('<II', data, 16)
    struct.pack_into('<II', data, 16, ncmds + len(paths), sizeofcmds + len(body))
    return bytes(data), paths


def adhoc_sign(path, identifier=None):
    args = ['codesign', '-f', '-s', '-', '--preserve-metadata=entitlements,flags,runtime']
    if identifier:
        args += ['-i', identifier]
    r = subprocess.run(args + [str(path)], capture_output=True, text=True)
    if r.returncode:
        raise Refused(f'codesign {path}: {r.stderr.strip()}')


def signing_identifier(path):
    r = subprocess.run(['codesign', '-d', '-v', str(path)], capture_output=True, text=True)
    m = re.search(r'^Identifier=(.+)$', r.stderr, re.M)
    return m.group(1) if m else None


# ---- build -------------------------------------------------------------------------------------------------------
def resolve_inputs(spec, args, build):
    roots, omitted = {}, []
    local = dict(kv.split('=', 1) for kv in (args.input or []))
    if args.metal27:
        local['metal27'] = args.metal27
    for name, inp in spec['inputs'].items():
        root = None
        if name in local:
            root = Path(local[name])
        elif 'store' in inp:
            root = Path(args.store) / inp['store'] if args.store else None
        elif 'store_by_build' in inp and build in inp['store_by_build']:
            root = Path(args.store) / inp['store_by_build'][build] if args.store else None
        if root is None or not root.exists():
            if inp.get('required', True):
                raise Refused(f'input {name}: none for {build}' + (f' ({root} missing)' if root else ''))
            omitted.append(dict(input=name, reason=f'no input for {build}'))
            continue
        roots[name] = root.resolve()
    return roots, omitted


def check_metal27(spec, roots, build):
    """Local builds cut from a build's own x86_64 cache (metal27: make.py installed; native: metal/adapter native.py
    build): each input with `cache_uuid` pins must name BUILD's cache in its build.json and hold every file it lists;
    `layout_donors` (metal27), when the spec names them, must all be in the shim (a 12.5 driver needs 263.8's tables)."""
    for name, inp in spec['inputs'].items():
        if 'cache_uuid' not in inp or name not in roots:
            continue
        rec = json.loads((roots[name] / 'build.json').read_text())
        want = inp['cache_uuid'].get(build)
        got = rec.get('inputs', {}).get('x86_64_cache_uuid')
        if not want:
            raise Refused(f'{name}: no pinned x86_64 cache for {build}')
        if got != want:
            raise Refused(f'{name}: cut from x86_64 cache {got}, {build} has {want}')
        for f in rec.get('files', []):
            if not (roots[name] / 'root' / f).is_file():
                raise Refused(f'{name}: {f} missing')
        missing = [d for d in inp.get('layout_donors', []) if d not in rec.get('inputs', {}).get('layout_donors', [])]
        if missing:
            raise Refused(f'{name}: the shim has no descriptor tables for donor {", ".join(missing)} (build it with --psp)')


def check_repairs(spec, roots, build, system):
    """A repaired metallib replaces one library of one build: its build record names BUILD, and with --system each
    replaced library's sha256 is SYSTEM's own (the SOURCES list the repair tool writes)."""
    for name, inp in spec['inputs'].items():
        if not inp.get('replaces_system') or name not in roots:
            continue
        if not system:
            raise Refused(f'{name}: --system is needed to check the libraries it replaces')
        root = roots[name]
        rec = json.loads((root / 'build.json').read_text()) if (root / 'build.json').exists() else {}
        if rec.get('system_build') != build:
            raise Refused(f'{name}: made from {rec.get("system_build")}, not {build}')
        if not (root / 'SOURCES').exists():
            raise Refused(f'{name}: no SOURCES list')
        for line in (root / 'SOURCES').read_text().splitlines():
            digest, rel = line.split(None, 1)
            target = Path(system) / rel
            if not target.is_file() or sha(target) != digest:
                raise Refused(f'{name}: {rel} is not the library the repair was made from')


# ---- provenance -----------------------------------------------------------------------------------------------------
REPO = Path(__file__).resolve().parents[2]


def record_digests(rec, recdir, root):
    """{relative path: sha256} a build record names for its outputs: `outputs`, `files`, `output`/`output_sha256`, and
    a SHA256SUMS beside the record or in the input's root."""
    out = {}
    for key in ('outputs', 'files'):
        if isinstance(rec.get(key), dict):
            out.update({k.lstrip('./'): v for k, v in rec[key].items() if isinstance(v, str)})
    if isinstance(rec.get('output'), str) and isinstance(rec.get('output_sha256'), str):
        out[rec['output']] = rec['output_sha256']
    for sums in {recdir / 'SHA256SUMS', root / 'SHA256SUMS'}:
        if sums.is_file():
            for line in sums.read_text().splitlines():
                parts = line.split(None, 1)
                if len(parts) == 2:
                    out.setdefault(parts[1].strip().lstrip('*').lstrip('./'), parts[0])
    return out


def record_sources(rec):
    """[(path as recorded, sha256)] of the source files a build record names: `sources`, `inputs` (a map, or a list of
    {path, sha256}), `source_sha256` (a map), `source`/`source_sha256`."""
    out = []
    for key in ('sources', 'inputs', 'source_sha256'):
        v = rec.get(key)
        if isinstance(v, dict):
            out += [(k, d) for k, d in v.items() if isinstance(d, str) and re.fullmatch(r'[0-9a-f]{64}', d)]
        elif isinstance(v, list):
            out += [(x['path'], x['sha256']) for x in v if isinstance(x, dict) and 'path' in x and 'sha256' in x]
    if isinstance(rec.get('source'), str) and isinstance(rec.get('source_sha256'), str):
        out.append((rec['source'], rec['source_sha256']))
    return out


def declared_sources(paths):
    """The checkout's files under PATHS (repo-relative), sorted; no caches."""
    files = []
    for rel in paths:
        p = REPO / rel
        if p.is_file():
            files.append(rel)
        elif p.is_dir():
            files += [str(f.relative_to(REPO)) for f in sorted(p.rglob('*'))
                      if f.is_file() and '__pycache__' not in f.parts and f.name != '.DS_Store']
        else:
            files.append(rel)   # declared but absent: reported as such
    return sorted(set(files))


def repo_path(recorded, declared):
    """The checkout path a recorded source path names: `metal/...` as it is; an absolute path through its `/metal/`
    folder (another worktree of this repository); a bare file name by the declared source of that name. None: outside
    the repository (an input file, an older layout)."""
    if recorded.startswith('metal/'):
        return recorded
    if '/' not in recorded:
        hits = [d for d in declared if Path(d).name == recorded]
        return hits[0] if len(hits) == 1 else None
    for m in re.finditer(r'/metal/', recorded):
        cand = 'metal/' + recorded[m.end():]
        if (REPO / cand).exists() or any(cand == d or cand.startswith(d.rstrip('/') + '/') for d in declared):
            return cand
    return None


def git_unchanged(commit, files):
    """The files of FILES that differ between COMMIT and the checkout (None: no git, or COMMIT unknown)."""
    if not files:
        return []
    try:
        r = subprocess.run(['git', '-C', str(REPO), 'diff', '--name-only', commit, '--', *files], capture_output=True, text=True)
        u = subprocess.run(['git', '-C', str(REPO), 'ls-files', '--others', '--exclude-standard', '--', *files],
                           capture_output=True, text=True)
    except OSError:
        return None
    if r.returncode or u.returncode:
        return None
    return sorted(set(r.stdout.split()) | set(u.stdout.split()))


def check_provenance(spec, roots, build, takes):
    """Every input the pack takes a built file from carries a build record (`built.record`, relative to the input's
    root): each file taken is in the record with the same sha256 (contents), and each declared source (`built.sources`,
    files and folders of this checkout) is the record's: by its recorded sha256, else unchanged since the record's
    `commit` (git; the record not dirty). A mismatch refuses the pack unless the input says why it is a deliberate
    reuse (`reuse`); OCLP's and other third-party payloads (`third_party`) are pinned by sha256 alone, and an input
    checked elsewhere names its check (`verified_by`). With `"provenance": "required"` every input must be one of
    these. Returns the manifest's provenance record."""
    out = {}
    for name, inp in spec['inputs'].items():
        if name not in roots:
            continue
        if inp.get('third_party'):
            out[name] = dict(status='third-party')
            continue
        if 'verified_by' in inp:
            out[name] = dict(status='verified-by', check=inp['verified_by'])
            continue
        built = inp.get('built')
        if not built:
            if spec.get('provenance') == 'required':
                raise Refused(f'input {name}: no build record declared (built), and not third_party or verified_by')
            continue
        root = roots[name]
        recfile = (root / built.get('record', 'build.json')).resolve()
        problems, verified = [], 0
        rec = json.loads(recfile.read_text()) if recfile.is_file() else None
        if rec is None:
            problems.append(f'no build record {built.get("record", "build.json")}')
            rec = {}
        digests = record_digests(rec, recfile.parent, root)
        prefix, strip = built.get('prefix', ''), built.get('strip', '')
        for rel in takes.get(name, []):
            f = root / rel
            got = sha(f) if f.is_file() else None
            key = rel[len(strip):] if strip and rel.startswith(strip) else rel
            want = next((digests[k] for k in (prefix + key, key, Path(rel).name) if k in digests), None)
            if want is None:
                problems.append(f'{rel}: not in its build record')
            elif got != want:
                problems.append(f'{rel}: sha256 {str(got)[:16]}, its build record says {want[:16]}')
        declared = declared_sources(built.get('sources', []))
        recorded = {}
        for path, digest in record_sources(rec):
            rp = repo_path(path, declared)
            if rp:
                recorded[rp] = digest
        by_commit = []
        for rel in declared:
            if rel in recorded:
                here = sha(REPO / rel) if (REPO / rel).is_file() else None
                if here != recorded[rel]:
                    problems.append(f'source {rel}: {"absent" if here is None else "changed"} since the build')
                else:
                    verified += 1
            else:
                by_commit.append(rel)
        if by_commit:
            commit = rec.get('commit')
            changed = git_unchanged(commit, by_commit) if commit and not rec.get('dirty') else None
            if changed is None:
                problems.append(f'{len(by_commit)} declared source(s) not in the record and no clean commit to compare '
                                f'(first: {by_commit[0]})')
            else:
                problems += [f'source {c}: changed since {commit[:12]}' for c in changed]
                verified += len(by_commit) - len(changed)
        if not declared:
            problems.append('no sources declared')
        entry = dict(record=str(recfile.relative_to(root)) if recfile.is_relative_to(root) else built.get('record'),
                     commit=rec.get('commit'), files=len(takes.get(name, [])), sources=len(declared),
                     sources_verified=verified)
        if problems and not inp.get('reuse'):
            raise Refused(f'input {name} does not match its build record and source: ' + '; '.join(problems[:4]) +
                          (f' (+{len(problems) - 4} more)' if len(problems) > 4 else '') +
                          ' (rebuild it, or label it a deliberate reuse with "reuse": WHY)')
        out[name] = dict(entry, status='reused' if problems else 'verified',
                         **({'reuse': inp['reuse'], 'differs': problems} if problems else {}))
    return out


def takes_from(spec, build, options):
    """{input: [relative path]} of the files SPEC's entries take from each input for BUILD (not trees)."""
    takes = {}
    for entry in spec['files']:
        if 'from' not in entry or 'tree' in entry or ('builds' in entry and build not in entry['builds']):
            continue
        if 'option' in entry and entry['option'] not in options:
            continue
        name, _, rel = entry['from'].partition(':')
        takes.setdefault(name, []).append(rel)
    return takes


def source_path(roots, ref):
    name, _, rel = ref.partition(':')
    if name not in roots:
        return None, name
    return roots[name] / rel, name


def pinned(entry, build):
    p = entry.get('sha256')
    return p.get(build) if isinstance(p, dict) else p


def copy_entry(src, dst):
    dst.parent.mkdir(parents=True, exist_ok=True)
    if src.is_symlink() or src.is_file():
        if dst.exists() or dst.is_symlink():
            dst.unlink()
        if src.is_symlink():
            os.symlink(os.readlink(src), dst)
        else:
            shutil.copy2(src, dst, follow_symlinks=False)
    else:
        shutil.copytree(src, dst, symlinks=True, dirs_exist_ok=True)


def build(args):
    spec = json.loads(Path(args.spec).read_text())
    bld = args.build
    if args.system:
        sb = system_build(args.system)
        if sb != bld:
            raise Refused(f'--system is {sb}, not {bld}')
    if bld not in spec['builds']:
        raise Refused(f'{spec["pack"]} has no pins for {bld} (builds: {", ".join(spec["builds"])})')
    unknown = set(args.with_ or []) - {e['option'] for e in spec['files'] if 'option' in e}
    if unknown:
        raise Refused(f'{spec["pack"]} has no option {", ".join(sorted(unknown))}')
    roots, omitted = resolve_inputs(spec, args, bld)
    check_metal27(spec, roots, bld)
    check_repairs(spec, roots, bld, args.system)
    provenance = check_provenance(spec, roots, bld, takes_from(spec, bld, args.with_ or []))
    out = Path(args.out)
    if out.exists():
        raise Refused(f'{out} exists')
    stage = Path(tempfile.mkdtemp(prefix='.pack-', dir=out.parent if out.parent.exists() else None))
    tree = stage / spec['pack']
    tree.mkdir()
    sources, edits = {}, []
    try:
        for entry in spec['files']:
            if 'builds' in entry and bld not in entry['builds']:
                continue
            if 'option' in entry and entry['option'] not in (args.with_ or []):
                continue
            dst = tree / entry['to']
            if 'edit' in entry:
                if not dst.is_file():
                    raise Refused(f'edit {entry["to"]}: not in the pack')
                ident = signing_identifier(dst) or entry.get('identifier')
                data = dst.read_bytes()
                if entry['edit'] == 'weak-dylibs':
                    new, added = add_weak_dylibs(data, entry['add'])
                    detail = dict(edit='weak-dylibs', added=added)
                elif entry['edit'] == 'bytes':
                    find, repl = bytes.fromhex(entry['find']), bytes.fromhex(entry['replace'])
                    if len(find) != len(repl) or data.count(find) != 1:
                        raise Refused(f'edit {entry["to"]}: the pattern is found {data.count(find)} times, not once')
                    new, detail = data.replace(find, repl), dict(edit='bytes', at=data.index(find))
                else:
                    raise Refused(f'unknown edit {entry["edit"]}')
                dst.write_bytes(new)
                adhoc_sign(dst, ident)
                edits.append(dict(path=entry['to'], identifier=ident, **detail))
                sources[entry['to']] = sources.get(entry['to'], '') + f' +edit:{entry["edit"]}'
                continue
            src, name = source_path(roots, entry['from'])
            if src is None:
                if spec['inputs'][name].get('required', True):
                    raise Refused(f'{entry["to"]}: input {name} missing')
                continue
            if not (src.exists() or src.is_symlink()):
                raise Refused(f'{entry["to"]}: {entry["from"]} not in the input')
            if 'tree' in entry:
                got = tree_digest(src)
                want = entry['tree'].get(bld) if isinstance(entry['tree'], dict) else entry['tree']
                if want != got:
                    raise Refused(f'{entry["to"]}: tree digest {got[:16]}, pinned {str(want)[:16]}')
            else:
                if src.is_symlink() or not src.is_file():
                    raise Refused(f'{entry["to"]}: {entry["from"]} is not a file')
                # a local build is checked by its build record (check_metal27, check_repairs), not by bytes
                if entry.get('verify') != 'build-record':
                    want, got = pinned(entry, bld), sha(src)
                    if want != got:
                        raise Refused(f'{entry["to"]}: sha256 {got[:16]}, pinned {str(want)[:16]}')
            copy_entry(src, dst)
            if 'mode' in entry:
                os.chmod(dst, int(entry['mode'], 8))
            for rel, kind, _, _ in tree_entries(dst):
                if kind != 'dir':
                    sources[str(Path(entry['to']) / rel) if rel else entry['to']] = entry['from'] + (f'/{rel}' if rel else '')
        runtime = check_runtime(tree)
        seeds = check_seeds(spec, roots, tree, bld, omitted)
        files = []
        for rel, kind, value, mode in tree_entries(tree):
            if kind == 'dir':
                continue
            row = dict(path=rel, mode=mode, source=sources.get(rel, '?'))
            row['link' if kind == 'link' else 'sha256'] = value
            files.append(row)
        manifest = dict(format=1, pack=spec['pack'], build=bld, spec=Path(args.spec).name,
                        spec_sha256=sha(args.spec), options=sorted(args.with_ or []),
                        inputs={n: str(r) for n, r in sorted(roots.items())}, omitted=omitted, edits=edits,
                        **({'provenance': provenance} if provenance else {}),
                        seeds=seeds, **({'runtime': runtime} if runtime else {}), files=files)
        out.mkdir(parents=True)
        os.replace(tree, out / spec['pack'])
        (out / f'{spec["pack"]}.manifest.json').write_text(json.dumps(manifest, indent=1) + '\n')
    finally:
        shutil.rmtree(stage, ignore_errors=True)
    print(f'{spec["pack"]} for {bld}: {len(files)} files, {len(edits)} edits, {len(omitted)} omitted -> {out}')
    return 0


def replyseed():
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent / 'adapter'))
    import replyseed  # noqa: E402
    return replyseed


def stack_identity(tree):
    """The compiler stack's digest as the stand-in computes it (metal/adapter/replyseed.py stack(): replycache.c's
    kStack, code identity for Mach-O files), measured on the pack's tree."""
    return replyseed().stack(tree)


def seed_profile_problem(tree, key, stack):
    """Why the pack's installed compiler service would not derive the seed's profile (replycache.c format 3), or None:
    the key's Metal is the pack's Metal27 (its LC_UUID: what the service loads), and the profile replyseed.py derives
    from the key's parts with the pack's own stack digest is the key's."""
    rs = replyseed()
    if key.get('format') != rs.KEY_FORMAT:
        return f'key format {key.get("format")}, the stand-in derives format {rs.KEY_FORMAT}'
    metal = rs.macho_uuid(tree / rs.METAL) if (tree / rs.METAL).is_file() else None
    if key.get('apple', {}).get('metal') != metal:
        return f'made for the Metal {key.get("apple", {}).get("metal")}, the pack\'s Metal27 is {metal}'
    parts = {'format': key['format'], 'translator': key['translator'], 'template_sha256': key['template_sha256'],
             'os': key['os'], 'apple': key['apple'], 'switches': key['switches'], 'stack': stack}
    if rs.profile_digest(parts) != key.get('profile'):
        return 'its profile is not the one its parts give'
    return None


RUNTIME = 'System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split'
STANDIN = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/MTLCompiler'
STANDINS = (STANDIN, 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32024/MTLCompiler')
COMPILER_3802 = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/MTLCompiler'


def runtime_blocks(data):
    """The block names of an Intel runtime.igil64.split (u32 count, then count x (name, NUL, u32 offset))."""
    if len(data) < 4:
        raise Refused(f'{RUNTIME}: no block table')
    count, pos, names = struct.unpack_from('<I', data)[0], 4, set()
    for _ in range(count):
        end = data.find(b'\0', pos)
        if end < 0 or end + 5 > len(data):
            raise Refused(f'{RUNTIME}: block table cut short')
        names.add(data[pos:end].decode('latin-1'))
        pos = end + 5
    return names


def generated_helpers():
    """Every helper metal/shaders/metallib adds to the runtime (lib/quad_runtime.py with --compiler, the quad-runtime
    worker's helpers.py): the quad-shuffle .ll files, collective_runtime.py and air_runtime.py."""
    lib = Path(__file__).resolve().parent.parent / 'shaders' / 'metallib'
    sys.path.insert(0, str(lib / 'lib'))
    import air_runtime  # noqa: E402
    import collective_runtime  # noqa: E402
    names = {m for f in sorted((lib / 'quad-shuffle').glob('*.ll'))
             for m in re.findall(r'^define .*? @(air_quad_\w+)\(', f.read_text(), re.M)}
    names |= set(collective_runtime.sources())
    return names | set(air_runtime.sources(set(names)))


def check_runtime(tree):
    """The stand-in fails a compile whose downgraded module calls an `air.*` function the runtime has no block for
    (metal/adapter src/airpass.c), and its AIR translation calls the runtime's helper blocks: a pack with the stand-in
    and OCLP's 3802 compiler (the route that downgrades) carries a runtime holding every helper this checkout
    generates. A pack without 3802 compiles with 27's own compiler only (src/native.c): no runtime check."""
    if not (tree / STANDIN).is_file() or not (tree / COMPILER_3802).is_file():
        return None
    if not (tree / RUNTIME).is_file():
        raise Refused(f'{RUNTIME}: not in the pack, which has the compiler stand-in')
    blocks, helpers = runtime_blocks((tree / RUNTIME).read_bytes()), generated_helpers()
    missing = sorted(helpers - blocks)
    if missing:
        raise Refused(f'{RUNTIME}: {len(missing)} of the {len(helpers)} generated helpers missing ({", ".join(missing[:4])}); '
                      'rebuild it (metal/shaders/metallib runtime-build)')
    return dict(blocks=len(blocks), helpers=len(helpers))


def check_seeds(spec, roots, tree, build, omitted):
    """A compile-reply seed answers only under the key it was made with: the OS build, the stand-in that made it (its
    source stamp, the key's translator, and its downgrade template), the compiler stack's digest and the Metal27 the
    service loads. The pack must be for the seed's build, both its stand-ins must carry the seed's stamp and template
    (as metal/adapter stackcheck.py checks an image), the pack's own stack must give the seed's digest, its Metal27
    the key's Metal and the key's parts its profile, or the seed is left out."""
    seeds = []
    for entry in spec.get('seeds', []):
        name = entry['input']
        if name not in roots:
            continue
        manifest = json.loads((roots[name] / 'manifest.json').read_text())
        key = manifest.get('key', {})
        if key.get('os') != build:
            omitted.append(dict(input=name, reason=f'seed made for {key.get("os")}'))
            continue
        stamp, template = key.get('translator', ''), bytes.fromhex(key.get('template_hex', ''))
        standins = [(tree / p).read_bytes() if (tree / p).is_file() else b'' for p in STANDINS]
        if not stamp or not all(stamp.encode() in s for s in standins):
            omitted.append(dict(input=name, reason=f'made by another stand-in (source stamp {stamp[:16]})'))
            continue
        if not template or not all(template in s for s in standins):
            omitted.append(dict(input=name, reason='the stand-ins do not carry the seed\'s downgrade template'))
            continue
        stack = stack_identity(tree)
        if stack['digest'] != key.get('stack'):
            theirs = {c['path']: c['identity'] for c in manifest['stack']}
            differ = [c['path'] for c in stack['components'] if theirs.get(c['path']) != c['identity']]
            omitted.append(dict(input=name, reason='compiler stack differs: ' + ', '.join(differ[:6])))
            continue
        why = seed_profile_problem(tree, key, stack['digest'])
        if why:
            omitted.append(dict(input=name, reason=why))
            continue
        listing = subprocess.run(['tar', '-tf', str(roots[name] / entry['tar'])], capture_output=True, text=True)
        members = [m for m in listing.stdout.splitlines() if m and not m.endswith('/')]
        if listing.returncode or not members or any(not m.startswith(entry['to'] + '/') or '..' in m for m in members):
            raise Refused(f'seed {name}: its tar holds more than {entry["to"]}')
        r = subprocess.run(['tar', '-xf', str(roots[name] / entry['tar']), '-C', str(tree)], capture_output=True, text=True)
        if r.returncode:
            raise Refused(f'seed {name}: {r.stderr.strip()}')
        seeds.append(dict(input=name, entries=len(members), stack=stack['digest'], profile=key['profile'],
                          metal=key['apple']['metal'], to=entry['to']))
    return seeds


def check(args):
    out = Path(args.out)
    manifests = sorted(out.glob('*.manifest.json'))
    if len(manifests) != 1:
        raise Refused(f'{out}: expected one manifest')
    m = json.loads(manifests[0].read_text())
    tree = out / m['pack']
    want = {f['path']: f for f in m['files']}
    have = {rel: (kind, value, mode) for rel, kind, value, mode in tree_entries(tree) if kind != 'dir'}
    bad = [p for p in want if p not in have] + [p for p in have if p not in want]
    for p, f in want.items():
        if p in have:
            kind, value, mode = have[p]
            if ('link' in f) != (kind == 'link') or value != f.get('link', f.get('sha256')) or (kind == 'file' and mode != f['mode']):
                bad.append(p)
    for p in bad:
        print('MISMATCH', p)
    print(f'{m["pack"]} {m["build"]}: {len(want)} files, {len(bad)} mismatches')
    return 1 if bad else 0


def pin(args):
    """Rewrite SPEC's pins from the inputs as they are (store, and --build's local inputs)."""
    spec = json.loads(Path(args.spec).read_text())
    builds = [args.build] if args.build else spec['builds']
    for bld in builds:
        roots, _ = resolve_inputs(spec, argparse.Namespace(store=args.store, input=args.input, metal27=args.metal27), bld) \
            if args.build else resolve_store_only(spec, args.store, bld)
        for entry in spec['files']:
            if 'edit' in entry or entry.get('verify') == 'build-record' or ('builds' in entry and bld not in entry['builds']):
                continue
            src, _ = source_path(roots, entry['from'])
            if src is None or not (src.exists() or src.is_symlink()):
                continue
            if 'tree' in entry:
                value = tree_digest(src)
                key = 'tree'
            else:
                value = sha(src)
                key = 'sha256'
            old = entry.get(key)
            if isinstance(old, dict) or entry.get('per_build'):
                entry[key] = dict(old or {}, **{bld: value})
            else:
                entry[key] = value
    Path(args.spec).write_text(json.dumps(spec, indent=1) + '\n')
    return 0


def resolve_store_only(spec, store, build):
    roots = {}
    for name, inp in spec['inputs'].items():
        path = inp.get('store') or inp.get('store_by_build', {}).get(build)
        if path and (Path(store) / path).exists():
            roots[name] = Path(store) / path
    return roots, []


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    a = sub.add_parser('build')
    a.add_argument('spec'); a.add_argument('out')
    a.add_argument('--store'); a.add_argument('--build', required=True); a.add_argument('--metal27')
    a.add_argument('--system'); a.add_argument('--input', action='append')
    a.add_argument('--with', dest='with_', action='append')
    a = sub.add_parser('check'); a.add_argument('out')
    a = sub.add_parser('pin'); a.add_argument('spec'); a.add_argument('--store', required=True)
    a.add_argument('--build'); a.add_argument('--metal27'); a.add_argument('--system'); a.add_argument('--input', action='append')
    args = ap.parse_args(argv)
    try:
        return dict(build=build, check=check, pin=pin)[args.cmd](args)
    except Refused as e:
        print(f'pack: refused: {e}', file=sys.stderr)
        return 2


if __name__ == '__main__':
    sys.exit(main())
