"""The Swift metadata provider ABI the producer shares with hao-runtime, and the check that both sides agree.

The producer writes what libhao reads: the provider header (vendored C, tools/hao/swmd_provider.{h,c}, compiled into
the witness runtime) and the guest-record region, region file, graph v2 entry header and family sidecar (written by
guest_region.py from Python constants). hao-runtime defines the same layouts in include/hao/swmd_provider.h,
swmd_region.h, swmd_graph.h, swmd.h, src/swmd_provider.c, src/swmd_region.c and the sidecar reader in
src/swmd_graph_runtime.inc.

tools/hao/runtime-abi.json is the ABI extracted from those runtime files at a named commit: macros, enums, struct
fields with their LP64 offsets and sizes, prototypes, one hash per function body, and a few literals the runtime
checks inline (sidecar name, magic and version; region file version; FNV-1a constants; region alignment). Comments
and whitespace are not part of the ABI, so a comment-only change in hao-runtime is not drift.

check() compares the vendored C and guest_region.py with that snapshot and names every differing field;
extract_runtime() re-derives the snapshot from a runtime checkout, so the snapshot itself can be compared with
hao-runtime (tools/hao/runtime-abi --runtime CHECKOUT [--ref REF])."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import struct
import subprocess
import sys

# Runtime files that define the ABI, as their paths in hao-runtime.
RUNTIME_FILES = ('include/hao/swmd.h', 'include/hao/swmd_graph.h', 'include/hao/swmd_provider.h',
                 'include/hao/swmd_region.h', 'src/swmd_provider.c', 'src/swmd_region.c',
                 'src/swmd_graph_runtime.inc')
# The vendored copies and the runtime file each must equal (ABI, not bytes: the copies carry a provenance line).
VENDORED = {'tools/hao/swmd_provider.h': 'include/hao/swmd_provider.h',
            'tools/hao/swmd_provider.c': 'src/swmd_provider.c'}

SCALAR = {'char': 1, 'uint8_t': 1, 'int8_t': 1, 'uint16_t': 2, 'int16_t': 2, 'uint32_t': 4, 'int32_t': 4,
          'unsigned': 4, 'int': 4, 'uint64_t': 8, 'int64_t': 8, 'uintptr_t': 8, 'size_t': 8, 'off_t': 8, 'bool': 1}


class AbiError(Exception):
    pass


def strip_comments(text):
    """TEXT without comments (strings kept), each comment replaced by one space."""
    out, i, n = [], 0, len(text)
    while i < n:
        c = text[i]
        if c == '"' or c == "'":
            j = i + 1
            while j < n and text[j] != c:
                j += 2 if text[j] == '\\' else 1
            out.append(text[i:j + 1]); i = j + 1
        elif text.startswith('/*', i):
            j = text.find('*/', i + 2)
            if j < 0:
                raise AbiError('unterminated comment')
            out.append(' '); i = j + 2
        elif text.startswith('//', i):
            j = text.find('\n', i)
            i = n if j < 0 else j
        else:
            out.append(c); i += 1
    return ''.join(out)


def normalize(code):
    """CODE as one line of tokens: comments gone, whitespace only where two words meet."""
    code = re.sub(r'\s+', ' ', strip_comments(code)).strip()
    return re.sub(r' ?([^\w\s"]) ?', r'\1', code)


def _int(expr):
    e = re.sub(r'UINT64_C\(([^)]*)\)', r'(\1)', expr)
    e = re.sub(r'\b(0x[0-9a-fA-F]+|\d+)(?:[uU]?[lL]{0,2}|[lL]{1,2}[uU]?)\b', r'\1', e)
    if not re.fullmatch(r'[\s0-9a-fA-Fx()+\-*<>|&~]*', e):
        return None
    try:
        return int(eval(e, {'__builtins__': {}}))           # digits and operators only (checked above)
    except Exception:
        return None


def _macros(text):
    out = {}
    for m in re.finditer(r'^[ \t]*#[ \t]*define[ \t]+(\w+)[ \t]+(.+?)[ \t]*$', text, re.M):
        name, value = m.groups()
        if re.fullmatch(r'"[^"]*"', value):
            out[name] = value
        else:
            v = _int(value)
            out[name] = v if v is not None else normalize(value)
    return out


def _enums(text):
    out = {}
    for m in re.finditer(r'\benum\s*\w*\s*\{([^}]*)\}', text):
        value = -1
        for item in [s.strip() for s in m.group(1).split(',') if s.strip()]:
            name, _, expr = item.partition('=')
            value = _int(expr) if expr.strip() else value + 1
            out[name.strip()] = value
    return out


def _fields(body):
    """[(type, name, count)] of a struct body; count is the array length (1 for a scalar)."""
    fields = []
    for decl in [d.strip() for d in body.split(';') if d.strip()]:
        decl = re.sub(r'\bconst\b|\bvolatile\b', ' ', decl)
        m = re.match(r'((?:struct\s+)?\w+)\s+(.*)$', decl.strip(), re.S)
        if not m:
            raise AbiError('cannot read field %r' % decl)
        base, rest = m.group(1).replace('struct ', ''), m.group(2)
        for d in [d.strip() for d in rest.split(',')]:
            pointer = d.startswith('*')
            d = d.lstrip('* ').strip()
            dm = re.fullmatch(r'(\w+)((?:\s*\[[^\]]+\])*)', d)
            if not dm:
                raise AbiError('cannot read declarator %r' % d)
            count = 1
            for dim in re.findall(r'\[([^\]]+)\]', dm.group(2)):
                n = _int(dim)
                if n is None:
                    raise AbiError('array length %r is not a constant' % dim)
                count *= n
            fields.append(('pointer' if pointer else base, dm.group(1), count))
    return fields


def _structs(text):
    """{name: [(type, field, count)]}: typedef struct [tag] {...} name; and struct tag {...};"""
    out = {}
    for m in re.finditer(r'\btypedef\s+struct\s*(\w*)\s*\{([^{}]*)\}\s*(\w+)\s*;', text):
        out[m.group(3)] = _fields(m.group(2))
    for m in re.finditer(r'(?<!typedef )\bstruct\s+(\w+)\s*\{([^{}]*)\}\s*;', text):
        out.setdefault(m.group(1), _fields(m.group(2)))
    return out


def layout(structs, name):
    """(size, align, [(dotted field, type, offset, size)]) of struct NAME under LP64 (macOS x86_64 and arm64)."""
    rows, offset, align = [], 0, 1
    for ftype, fname, count in structs[name]:
        if ftype == 'pointer':
            fsize, falign, sub = 8, 8, None
        elif ftype in SCALAR:
            fsize = falign = SCALAR[ftype]; sub = None
        elif ftype in structs:
            fsize, falign, sub = layout(structs, ftype)
        else:
            raise AbiError('%s.%s: unknown type %s' % (name, fname, ftype))
        offset = (offset + falign - 1) // falign * falign
        if sub and count == 1:
            rows += [('%s.%s' % (fname, n), t, offset + o, s) for n, t, o, s in sub]
        else:
            rows.append((fname, ftype if count == 1 else '%s[%d]' % (ftype, count), offset, fsize * count))
        offset += fsize * count
        align = max(align, falign)
    return (offset + align - 1) // align * align, align, rows


def _functions(code):
    """({name: prototype}, {name: body hash}) of top-level declarations and definitions in comment-free CODE."""
    protos, bodies, depth, start, i = {}, {}, 0, 0, 0
    while i < len(code):
        c = code[i]
        if c == '"':
            i = code.index('"', i + 1) + 1 if '"' in code[i + 1:] else len(code)
            continue
        if c == '{':
            if depth == 0:
                head, open_at = code[start:i], i
            depth += 1
        elif c == '}':
            depth -= 1
            if depth == 0:
                head = '\n'.join(l for l in head.split('\n') if not l.lstrip().startswith('#'))
                m = re.search(r'(\w+)\s*\([^()]*\)\s*$', head) if '(' in head else None
                if m and not re.search(r'\b(struct|enum|typedef)\b\s*\w*\s*$', head):
                    bodies[m.group(1)] = hashlib.sha256(normalize(code[open_at:i + 1]).encode()).hexdigest()[:16]
                    protos.setdefault(m.group(1), normalize(head.strip()))
                start = i + 1
        elif c == ';' and depth == 0:
            stmt = code[start:i]
            line = '\n'.join(l for l in stmt.split('\n') if not l.lstrip().startswith('#'))
            m = re.search(r'(\w+)\s*\(([^()]|\([^()]*\))*\)\s*$', line)
            if m and not re.search(r'\btypedef\b', line):
                protos[m.group(1)] = normalize(line.strip())
            start = i + 1
        i += 1
    return protos, bodies


def c_abi(text):
    """The ABI a C header or source defines: macros, enums, structs (fields and layout), prototypes, body hashes."""
    code = strip_comments(text)
    structs = _structs(code)
    protos, bodies = _functions(code)
    return dict(macros=_macros(code), enums=_enums(code), structs={k: [list(f) for f in v] for k, v in structs.items()},
                prototypes=protos, bodies=bodies)


def _sidecar(code):
    """The sidecar reader's own definitions in src/swmd_graph_runtime.inc: its struct, file name, magic, version."""
    m = re.search(r'struct\s*\{([^{}]*)\}\s*side\s*;', code)
    name = re.search(r'"%s(hao-cache-provider[^"]*)"', code)
    magic = re.search(r'memcmp\(side\.magic,\s*"([^"]*)",\s*(\d+)\)', code)
    version = re.search(r'side\.version\s*!=\s*(\d+)', code)
    if not (m and name and magic and version):
        raise AbiError('src/swmd_graph_runtime.inc: sidecar reader not found (struct side, name, magic, version)')
    return dict(fields=[list(f) for f in _fields(m.group(1))], name=name.group(1),
                magic=magic.group(1), magic_bytes=int(magic.group(2)), version=int(version.group(1)))


def _literals(region_c):
    """Values src/swmd_region.c checks inline: region file version, FNV-1a basis and prime, entry alignment."""
    fv = re.search(r'hao_swmd_region_file\b.*?h->version\s*!=\s*(\d+)', region_c, re.S)
    basis = re.search(r'hash\s*=\s*(\d+)ull', region_c)
    prime = re.search(r'\*\s*(\d+)ull', region_c)
    align = re.search(r'index_offset\s*%\s*(\d+)', region_c)
    if not (fv and basis and prime and align):
        raise AbiError('src/swmd_region.c: region file version, FNV-1a constants or alignment not found')
    return dict(region_file_version=int(fv.group(1)), fnv_basis=int(basis.group(1)), fnv_prime=int(prime.group(1)),
                region_align=int(align.group(1)))


def extract_runtime(read):
    """The snapshot body from hao-runtime files: READ(path) gives a file's text."""
    texts = {p: read(p) for p in RUNTIME_FILES}
    abi = {p: c_abi(texts[p]) for p in RUNTIME_FILES if p.endswith(('.h', '.c'))}
    for p in ('src/swmd_region.c', 'src/swmd_provider.c'):
        abi[p] = dict(prototypes=abi[p]['prototypes'], bodies=abi[p]['bodies'])
    inc = strip_comments(texts['src/swmd_graph_runtime.inc'])
    abi['sidecar'] = _sidecar(inc)
    abi['literals'] = _literals(strip_comments(texts['src/swmd_region.c']))
    files = {p: hashlib.sha256(texts[p].encode()).hexdigest() for p in RUNTIME_FILES}
    return dict(files=files, abi=abi)


# ---- comparison -------------------------------------------------------------------------------------------------

def _diff_dict(what, want, have, out):
    for k in sorted(set(want) | set(have)):
        if k not in have:
            out.append('%s %s: missing (runtime: %r)' % (what, k, want[k]))
        elif k not in want:
            out.append('%s %s: not in the runtime (here: %r)' % (what, k, have[k]))
        elif want[k] != have[k]:
            out.append('%s %s: runtime %r, here %r' % (what, k, want[k], have[k]))


def _all_structs(abi):
    s = {}
    for p, a in abi.items():
        s.update({k: [tuple(f) for f in v] for k, v in a.get('structs', {}).items()})
    return s


def compare_c(want, have, label, wctx=None, hctx=None):
    """Differences between two c_abi() results (WANT from the runtime, HAVE the vendored copy). WCTX and HCTX: every
    struct each side knows ({name: fields}), for struct fields whose type another header defines."""
    out = []
    for kind in ('macros', 'enums', 'prototypes'):
        _diff_dict('%s %s' % (label, kind[:-1]), want.get(kind, {}), have.get(kind, {}), out)
    for name, h in sorted(set(want.get('bodies', {}).items()) ^ set(have.get('bodies', {}).items())):
        if name in want.get('bodies', {}) and name in have.get('bodies', {}):
            out.append('%s function %s: body differs' % (label, name))
        elif name in want.get('bodies', {}):
            out.append('%s function %s: missing' % (label, name))
        else:
            out.append('%s function %s: not in the runtime' % (label, name))
    out[:] = sorted(set(out))
    ws, hs = want.get('structs', {}), have.get('structs', {})
    for name in sorted(set(ws) | set(hs)):
        if name not in hs or name not in ws:
            out.append('%s struct %s: %s' % (label, name, 'missing' if name not in hs else 'not in the runtime'))
            continue
        wstructs = dict(wctx or {}, **_all_structs({'w': want}))
        hstructs = dict(hctx or {}, **_all_structs({'h': have}))
        out += compare_struct('%s %s' % (label, name), wstructs, name, hstructs, name)
    return out


def compare_struct(label, wstructs, wname, hstructs, hname):
    """Field-by-field differences (name, type, offset, size) between two struct layouts."""
    try:
        wsize, _, wrows = layout(wstructs, wname)
        hsize, _, hrows = layout(hstructs, hname)
    except AbiError as e:
        return ['%s: %s' % (label, e)]
    out = []
    wmap, hmap = {r[0]: r[1:] for r in wrows}, {r[0]: r[1:] for r in hrows}
    for f in [r[0] for r in wrows] + [r[0] for r in hrows if r[0] not in wmap]:
        if f not in hmap:
            out.append('%s.%s: missing (runtime: %s at %d, %d bytes)' % ((label, f) + wmap[f]))
        elif f not in wmap:
            out.append('%s.%s: not in the runtime (here: %s at %d, %d bytes)' % ((label, f) + hmap[f]))
        elif wmap[f] != hmap[f]:
            out.append('%s.%s: runtime %s at %d, %d bytes; here %s at %d, %d bytes' % ((label, f) + wmap[f] + hmap[f]))
    if [r[0] for r in wrows if r[0] in hmap] != [r[0] for r in hrows if r[0] in wmap]:
        out.append('%s: field order differs' % label)
    if wsize != hsize:
        out.append('%s: size runtime %d, here %d' % (label, wsize, hsize))
    return out


def py_rows(fmt):
    """[(offset, size, code)] of a little-endian struct format, one row per field."""
    rows, offset = [], 0
    for count, code in re.findall(r'(\d*)([xcbB?hHiIlLqQnNefdspP])', fmt.lstrip('<>=!@')):
        count = int(count or 1)
        if code == 's':
            rows.append((offset, count, 's')); offset += count
        else:
            size = struct.calcsize('<' + code)
            for _ in range(count):
                rows.append((offset, size, code)); offset += size
    return rows


def compare_py_struct(label, fmt, structs, name, names=None):
    """Differences between the Python struct format FMT and C struct NAME, per C field (offset and size)."""
    try:
        size, _, rows = layout(structs, name)
    except AbiError as e:
        return ['%s: %s' % (label, e)]
    prow = py_rows(fmt)
    out = []
    if len(prow) != len(rows):
        out.append('%s: %d fields here (%s), runtime %s has %d (%s)' % (
            label, len(prow), fmt, name, len(rows), ', '.join(r[0] for r in rows)))
    for i, (field, ftype, offset, fsize) in enumerate(rows):
        if i >= len(prow):
            break
        po, ps, code = prow[i]
        if (po, ps) != (offset, fsize):
            out.append('%s field %d (%s.%s): runtime offset %d size %d, here offset %d size %d' % (
                label, i, name, field, offset, fsize, po, ps))
    if struct.calcsize(fmt) != size:
        out.append('%s: size runtime %d (sizeof %s), here %d' % (label, size, name, struct.calcsize(fmt)))
    return out


def _cstring(macro, width):
    """A C string macro ("ABC") as the WIDTH bytes a char[WIDTH] holds (NUL padded)."""
    if not isinstance(macro, str) or not macro.startswith('"'):
        return None
    return macro[1:-1].encode().ljust(width, b'\0')


def offset_of(structs, name, field):
    for f, _, o, _ in layout(structs, name)[2]:
        if f == field:
            return o
    raise AbiError('%s has no field %s' % (name, field))


def compare_producer(snapshot, gr):
    """Differences between guest_region (module GR) and the runtime snapshot."""
    abi = snapshot['abi']
    structs = _all_structs(abi)
    m = {}
    for p in ('include/hao/swmd.h', 'include/hao/swmd_graph.h', 'include/hao/swmd_provider.h',
              'include/hao/swmd_region.h'):
        m.update(abi[p]['macros'])
    out = []

    def same(what, runtime, here):
        if runtime != here:
            out.append('guest_region %s: runtime %r, here %r' % (what, runtime, here))

    def field(what, name, dotted, here):
        try:
            same(what, offset_of(structs, name, dotted), here)
        except AbiError as e:
            out.append('guest_region %s: %s' % (what, e))

    same('PROVIDER_MAGIC (HAO_SWMD_PROVIDER_MAGIC)', m.get('HAO_SWMD_PROVIDER_MAGIC'), gr.PROVIDER_MAGIC)
    same('PROVIDER_VERSION (HAO_SWMD_PROVIDER_VERSION)', m.get('HAO_SWMD_PROVIDER_VERSION'), gr.PROVIDER_VERSION)
    same('PROVIDER_SIZE (sizeof hao_swmd_provider)', layout(structs, 'hao_swmd_provider')[0], gr.PROVIDER_SIZE)
    out += compare_py_struct('guest_region PROVIDER', gr.PROVIDER.format, structs, 'hao_swmd_provider')
    same('REGION_MAX (HAO_SWMD_REGION_MAX)', m.get('HAO_SWMD_REGION_MAX'), gr.REGION_MAX)

    same('REGION_MAGIC (HAO_SWMD_REGION_MAGIC)', _cstring(m.get('HAO_SWMD_REGION_MAGIC'), 8), gr.REGION_MAGIC)
    same('REGION_VERSION (HAO_SWMD_REGION_VERSION)', m.get('HAO_SWMD_REGION_VERSION'), gr.REGION_VERSION)
    same('RECORD_VERSION (HAO_SWMD_REGION_RECORD_VERSION)', m.get('HAO_SWMD_REGION_RECORD_VERSION'), gr.RECORD_VERSION)
    same('RECORD_VERSION (HAO_SWMD_GRAPH_VERSION)', m.get('HAO_SWMD_GRAPH_VERSION'), gr.RECORD_VERSION)
    same('LAYOUT_CONTRACT (HAO_SWMD_REGION_LAYOUT)', m.get('HAO_SWMD_REGION_LAYOUT'), gr.LAYOUT_CONTRACT)
    out += compare_py_struct('guest_region HEADER', gr.HEADER.format, structs, 'hao_swmd_region_header')
    out += compare_py_struct('guest_region INDEX', gr.INDEX.format, structs, 'hao_swmd_region_index')
    same('ENTRY_MAX (HAO_SWMD_REGION_ENTRY_MAX)', m.get('HAO_SWMD_REGION_ENTRY_MAX'), gr.ENTRY_MAX)
    same('ENTRY_MAX (HAO_SWMD_GRAPH_MAX_BYTES)', m.get('HAO_SWMD_GRAPH_MAX_BYTES'), gr.ENTRY_MAX)
    same('ENTRY_OBJECTS_MAX (HAO_SWMD_GRAPH_MAX_OBJECTS)', m.get('HAO_SWMD_GRAPH_MAX_OBJECTS'), gr.ENTRY_OBJECTS_MAX)
    lit = abi['literals']
    same('ALIGN (region index and entry alignment)', lit['region_align'], gr.ALIGN)
    same('fnv1a64 (FNV-1a of b"a")', _fnv_ref(lit), _fnv(gr))
    field('region hash field offset (hao_swmd_region_header.hash)', 'hao_swmd_region_header', 'hash', 56)

    same('GRAPH_MAGIC (HAO_SWMD_MAGIC)', _cstring(m.get('HAO_SWMD_MAGIC'), 8), gr.GRAPH_MAGIC)
    same('GRAPH_HEADER (sizeof hao_swmd_graph_header)', layout(structs, 'hao_swmd_graph_header')[0], gr.GRAPH_HEADER)
    for const, dotted in (('GUEST', 'base.identity.guest'), ('GENERATOR', 'base.identity.generator'),
                          ('CACHE', 'base.identity.cache'), ('SWIFT', 'base.identity.swift'),
                          ('CDHASH', 'base.identity.cdhash'), ('HASH_TYPE', 'base.identity.hash_type'),
                          ('RECORDS', 'base.records'), ('FILE_SIZE', 'base.file_size'),
                          ('PAYLOAD_HASH', 'base.payload_hash'), ('PROVIDER_OFFSET', 'provider_offset')):
        field('%s (offsetof hao_swmd_graph_header.%s)' % (const, dotted), 'hao_swmd_graph_header', dotted,
              getattr(gr, const))

    same('FILE_MAGIC (HAO_SWMD_REGION_FILE_MAGIC)', _cstring(m.get('HAO_SWMD_REGION_FILE_MAGIC'), 8), gr.FILE_MAGIC)
    same('FILE_VERSION (hao_swmd_region_file)', lit['region_file_version'], gr.FILE_VERSION)
    out += compare_py_struct('guest_region FILE_HEADER', gr.FILE_HEADER.format, structs, 'hao_swmd_region_file_header')

    side = abi['sidecar']
    same('SIDECAR_NAME (sidecar reader)', side['name'], gr.SIDECAR_NAME)
    same('SIDECAR_MAGIC (sidecar reader)', side['magic'].encode().ljust(side['magic_bytes'], b'\0'), gr.SIDECAR_MAGIC)
    same('SIDECAR_VERSION (sidecar reader)', side['version'], gr.SIDECAR_VERSION)
    out += compare_py_struct('guest_region SIDECAR', gr.SIDECAR.format, {'sidecar': [tuple(f) for f in side['fields']]},
                             'sidecar')
    return out


def _fnv(gr):
    return gr.fnv1a64(b'a')


def _fnv_ref(lit):
    return ((lit['fnv_basis'] ^ ord('a')) * lit['fnv_prime']) & 0xffffffffffffffff


def compare_vendored(snapshot, read_vendored):
    """Differences between each vendored C file (READ_VENDORED(path) gives its text) and the runtime snapshot."""
    out = []
    for path, runtime_path in VENDORED.items():
        want = snapshot['abi'][runtime_path]
        have = c_abi(read_vendored(path))
        if runtime_path.endswith('.c'):
            have = dict(prototypes=have['prototypes'], bodies=have['bodies'])
        out += compare_c(want, have, path)
    return out


def compare_snapshots(want, have):
    """Differences between two snapshots' ABI (file hashes are provenance, not ABI)."""
    out = []
    wctx = _all_structs({p: a for p, a in want['abi'].items() if p.endswith('.h')})
    hctx = _all_structs({p: a for p, a in have['abi'].items() if p.endswith('.h')})
    for p in sorted(set(want['abi']) | set(have['abi'])):
        w, h = want['abi'].get(p), have['abi'].get(p)
        if w is None or h is None:
            out.append('%s: %s' % (p, 'missing in the snapshot' if w is None else 'not in the runtime'))
        elif p == 'sidecar' or p == 'literals':
            _diff_dict(p, w, h, out)
        elif w != h or p.endswith('.h'):          # a header's layout also moves with structs other headers define
            out += compare_c(w, h, p, wctx, hctx)
    return out


# ---- command ------------------------------------------------------------------------------------------------------

SHARED = Path(__file__).resolve().parents[2]
SWIFT_DIR = SHARED.parent / 'swift'
RUNTIME_DIR = SHARED.parents[1] / 'runtime'

MONOREPO_FILES = {
    'include/hao/swmd.h': SWIFT_DIR / 'hao/swmd.h',
    'include/hao/swmd_graph.h': SWIFT_DIR / 'hao/swmd_graph.h',
    'include/hao/swmd_provider.h': SWIFT_DIR / 'hao/swmd_provider.h',
    'include/hao/swmd_region.h': SWIFT_DIR / 'hao/swmd_region.h',
    'src/swmd_provider.c': SWIFT_DIR / 'hao/swmd_provider.c',
    'src/swmd_region.c': RUNTIME_DIR / 'src/bridge/swift/swmd_region.c',
    'src/swmd_graph_runtime.inc': RUNTIME_DIR / 'src/bridge/swift/swmd_graph_runtime.inc',
}


def from_monorepo():
    """Extract the live ABI directly from cryptex/swift/ and runtime/ in this unified repository."""
    def read(path):
        p = MONOREPO_FILES[path]
        if not p.is_file():
            raise AbiError('missing shared ABI file %s' % p)
        return p.read_text()
    return dict(runtime='monorepo', **extract_runtime(read))


def check(snapshot_path=None, shared=SHARED, gr=None):
    """(abi_info, differences) of guest_region against the live shared headers in cryptex/swift/ + runtime/."""
    if gr is None:
        from . import guest_region as gr
    if snapshot_path is not None:
        snap = json.loads(Path(snapshot_path).read_text())
        diffs = compare_vendored(snap, lambda p: (Path(shared) / p).read_text())
        diffs += compare_producer(snap, gr)
        return snap, diffs
    live = from_monorepo()
    diffs = compare_producer(live, gr)
    return live, diffs


def from_runtime(checkout, ref):
    """The snapshot of hao-runtime CHECKOUT at REF."""
    commit = subprocess.run(['git', '-C', str(checkout), 'rev-parse', '--verify', ref + '^{commit}'],
                            capture_output=True, text=True)
    if commit.returncode:
        raise AbiError('%s: no commit %s' % (checkout, ref))
    commit = commit.stdout.strip()

    def read(path):
        p = subprocess.run(['git', '-C', str(checkout), 'show', '%s:%s' % (commit, path)], capture_output=True, text=True)
        if p.returncode:
            raise AbiError('hao-runtime %s has no %s' % (commit[:12], path))
        return p.stdout
    return dict(runtime='hao-runtime', commit=commit, **extract_runtime(read))


def main(argv=None):
    ap = argparse.ArgumentParser(prog='make provider-abi', description=__doc__.split('\n')[0])
    ap.add_argument('--runtime', type=Path, help='optional external hao-runtime checkout to compare against')
    ap.add_argument('--ref', default='HEAD')
    a = ap.parse_args(argv)
    try:
        if a.runtime:
            live = from_runtime(a.runtime, a.ref)
            here = from_monorepo()
            diffs = compare_snapshots(live, here)
            head = 'provider-abi: external hao-runtime %s vs cryptex/swift + runtime' % live['commit'][:12]
        else:
            _, diffs = check()
            head = 'provider-abi: producer vs cryptex/swift + runtime'
    except AbiError as e:
        print('provider-abi: %s' % e, file=sys.stderr)
        return 1
    print('%s: %s' % (head, 'equal' if not diffs else '%d difference%s' % (len(diffs), 's' * (len(diffs) != 1))))
    for d in diffs:
        print('  ' + d)
    return 1 if diffs else 0
