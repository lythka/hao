#!/usr/bin/env python3
"""abi.py: what OCLP's MTL drivers take from Metal by layout: the private descriptor structs the HD 4000 driver reads
by offset (MetalOld's layout against 27's), and the ivars and superclasses any driver binds (ivars.inc, drift).

  abi.py layouts METAL27 NAME=DONOR... [--out OUT/work/layouts.inc]
                                                              compare 27's structs with each donor Metal (NAME: the
                                                              donor's name in inputs.json driver_abi, 306.3.5 or 263.8)
                                                              and write the shim's translation tables
  abi.py show DONOR METAL27 STRUCT [--donor NAME]             both layouts of one struct, field by field
  abi.py drift DONOR METAL27 IMPORTER...                       what IMPORTER (a driver's Mach-O files) binds from Metal,
                                                              the Metal it was built for (DONOR) against 27's: deltas
  abi.py callers IMPORTER SELECTOR...                          the functions of IMPORTER that send SELECTOR (selrefs)

A driver asks a descriptor for its private struct (`-_descriptorPrivate` / `-descriptorPrivate`) and reads fields at
the offsets of the Metal it was built for (its donor): the 11.7.10 HD 4000 driver MetalOld's Metal 306, OCLP's 12.5
Intel and AMD drivers Metal 263.8. One table set per donor; the shim picks the set by the calling driver's image. Each class's `_private` ivar
carries the whole struct in its ObjC type encoding, field names included, so both layouts are computed from the
binaries' own metadata (`otool -ov`); nothing is guessed. A struct whose MetalOld fields all keep their place in 27
(only appended fields) needs nothing. For the others the table maps every MetalOld field to the same-named field in
27 (bytes, or bits of a bitfield); fields 27 dropped are left zero. The shim (src/shim.c) returns a MetalOld-layout
copy to callers inside the driver image only, and refuses to translate if 27's encoding is not the one in the table.

Bitfields: the encoding drops a bitfield's declared type. These runs are 32-bit units (clang starts a field that would
cross a 32-bit boundary at the next one): 27's getters read logicOp at bit 32, not 29, and the colour attachment's
writeMask at bit 32, not 28. tests/test_abi.py checks computed positions against the getters' shifts and masks.
Two 27 fields grew from 1 to 2 bits: blendingEnabled (27's getter: == 1) and alphaToCoverage/alphaToOneEnabled
(27's getters: nonzero); CONVERT gives the MetalOld bit the same meaning.

Ivars and superclasses (drift): a driver binds each Metal ivar it reads by its offset symbol
(`_OBJC_IVAR_$_Class.ivar`), which 27's Metal exports with 27's offset, and the Objective-C runtime moves the
driver's own ivars when a Metal superclass grew (non-fragile ivars). What can still break is a bound ivar that 27
no longer has or whose type changed size, and a superclass 27 no longer has: those are errors. Moved offsets, other
type changes and changed instance sizes are listed as deltas. `make.py ivars` writes src/ivars.inc (names only) from
every pinned importer's binds (inputs.json driver_abi).
"""
import argparse
import bisect
import re
import struct
import subprocess
from pathlib import Path
import sys

SIZES = {'c': 1, 'C': 1, 'B': 1, 's': 2, 'S': 2, 'i': 4, 'I': 4, 'l': 4, 'L': 4, 'f': 4, 'q': 8, 'Q': 8, 'd': 8,
         '*': 8, '#': 8, ':': 8, '@': 8, '^': 8, 'v': 0}
SELECTORS = ('_descriptorPrivate', 'descriptorPrivate')
# the structs the driver reads through those selectors (its call sites: render pipeline state, blend/PS/WM/TE/VF state,
# vertex function key, sampler, texture inits and fillTextureData, heap, render pass and its attachments)
DRIVER_READS = {'MTLRenderPipelineDescriptorPrivate', 'MTLRenderPipelineAttachmentDescriptorPrivate',
                'MTLTextureDescriptorPrivate', 'MTLSamplerDescriptorPrivate', 'MTLHeapDescriptorPrivate',
                'MTLRenderPassDescriptorPrivate', 'MTLRenderPassAttachmentDescriptorPrivate'}
# per donor, the union over the drivers built against it (tests/test_abi.py pins each driver's call sites): Metal 263.8's
# drivers also read the compute pipeline's (SKL, Bronze, X5000, X6000: the compute function key, X5000/X6000 compute
# pipeline state init) and, AMD, the motion estimator capabilities'
READS = {'306.3.5': DRIVER_READS,
         '263.8': DRIVER_READS | {'MTLComputePipelineDescriptorPrivate', 'MTLMotionEstimatorCapabilitiesPrivate'}}
CONVERT = {'blendingEnabled': 2, 'alphaToCoverageEnabled': 1, 'alphaToOneEnabled': 1}   # 1: nonzero, 2: == 1


class Enc:
    """Parse an ObjC type encoding (as otool -ov prints an ivar's type) into a tree."""
    def __init__(self, s):
        self.s, self.i = s, 0

    def name(self):
        if self.i < len(self.s) and self.s[self.i] == '"':
            j = self.s.index('"', self.i + 1)
            n, self.i = self.s[self.i + 1:j], j + 1
            return n
        return None

    def type(self):
        s, c = self.s, self.s[self.i]
        self.i += 1
        if c == '@':
            if self.i < len(s) and s[self.i] == '"' and self.i + 1 < len(s) and s[self.i + 1] in '<ABCDEFGHIJKLMNOPQRSTUVWXYZ_':
                # @"ClassName" or @"<Protocol>": the quoted class belongs to the type, a field name never starts so
                j = s.index('"', self.i + 1)
                self.i = j + 1
            return ('scalar', 8, 8)
        if c == '^':
            if s[self.i] == '?':
                self.i += 1
            else:
                self.type()
            return ('scalar', 8, 8)
        if c == 'b':
            m = re.match(r'\d+', s[self.i:])
            self.i += m.end()
            return ('bits', int(m.group()))
        if c == '[':
            m = re.match(r'\d+', s[self.i:])
            self.i += m.end()
            t = self.type()
            assert s[self.i] == ']', s[self.i:self.i + 20]
            self.i += 1
            size, align = layout_of(t)
            return ('array', int(m.group()) * size, align, t)
        if c in '{(':
            close = '}' if c == '{' else ')'
            j = s.index('=', self.i)
            tag = s[self.i:j]
            self.i = j + 1
            fields = []
            while s[self.i] != close:
                n = self.name()
                fields.append((n, self.type()))
            self.i += 1
            return ('struct' if c == '{' else 'union', tag, fields)
        if c in SIZES:
            return ('scalar', SIZES[c], SIZES[c])
        raise ValueError(f'type {c!r} at {self.i}: {s[self.i - 10:self.i + 20]}')


def layout_of(t):
    """(size, alignment) of a parsed type."""
    if t[0] in ('scalar',):
        return t[1], t[2]
    if t[0] == 'array':
        return t[1], t[2]
    leaves = []
    size = place(t, 0, '', leaves)
    align = max([a for _, a in aligns(t)] or [1])
    return size, align


def aligns(t):
    if t[0] == 'scalar':
        yield t[1], t[2]
    elif t[0] == 'array':
        yield t[1], t[2]
    elif t[0] in ('struct', 'union'):
        for _, ft in t[2]:
            if ft[0] != 'bits':
                yield from aligns(ft)
            else:
                yield 8, 8


def place(t, base, path, out):
    """Lay out struct/union T at byte offset BASE; append leaves (path, offset, size, bit, bits). Returns the size."""
    kind, _, fields = t
    off, end, bit = 0, 0, None   # bit: position (in bits from the run start offset) inside a bitfield run
    run_start = 0
    for k, (n, ft) in enumerate(fields):
        p = f'{path}.{n}' if path and n else (n or path)
        if not p and ft[0] not in ('struct', 'union'):
            p = f'#{k}'                    # an encoding without field names (the heap descriptor's): by position
        at = 0 if kind == 'union' else off
        if ft[0] == 'bits':
            if kind == 'union':
                raise ValueError('bitfield directly in a union')
            if bit is None:
                run_start, bit = off, 0
            if bit % 32 + ft[1] > 32:
                bit = (bit + 31) // 32 * 32
            out.append((p, base + run_start, 0, bit, ft[1]))
            bit += ft[1]
            off = run_start + (bit + 7) // 8
            end = max(end, off)
            continue
        if bit is not None:
            bit = None
        size, align = layout_of(ft)
        if kind == 'struct':
            at = (off + align - 1) // align * align
        if ft[0] in ('struct', 'union'):
            place(ft, base + at, p, out)
        else:
            out.append((p, base + at, size, 0, 0))
        if kind == 'struct':
            off = at + size
        end = max(end, at + size)
    align = max([a for _, a in aligns(t)] or [1])
    return (end + align - 1) // align * align


def struct_layout(enc):
    t = Enc(enc).type()
    leaves = []
    size = place(t, 0, '', leaves)
    return t[1], size, leaves


_OBJC = {}


def objc_classes(macho):
    """{class: {'super', 'start', 'size', 'ivars': {name: (offset, type, size)}, 'selectors': set, 'imps': {selector:
    address}}} for the classes MACHO defines (its __objc_classlist, as otool -ov prints it; instance side only).
    'super' is the superclass's name (bound or not), 'start'/'size' the class's instanceStart/instanceSize, an ivar's
    offset the value of its offset variable in the file, 'imps' the method addresses of a relative method list (a
    shared-cache image's). Cached per path."""
    if macho in _OBJC:
        return _OBJC[macho]
    out = subprocess.run(['otool', '-ov', macho], capture_output=True, text=True, errors='replace', check=True).stdout
    res, cur, sup, sect, pend, meta, inlist = {}, None, None, None, {}, False, False
    for l in out.splitlines():
        s = l.strip()
        if l.startswith('Contents of '):
            inlist = '__objc_classlist' in l
            cur, sect = None, None
            continue
        if not inlist:
            continue
        if re.match(r'^[0-9a-f]{16} 0x[0-9a-f]+', l) or l.startswith('Meta Class'):
            cur, sup, sect = None, None, None
            meta = l.startswith('Meta Class')
            continue
        if meta:
            continue
        if re.match(r'^ {4}superclass ', l):
            m = re.search(r'_OBJC_CLASS_\$_(\S+)$', s)
            sup = m.group(1) if m else None
            continue
        if re.match(r'^ {8}instance(Start|Size) ', l) and cur is None:
            pend[s.split()[0]] = int(s.split()[-1])
            continue
        if re.match(r'^ {8}name ', l) and cur is None:
            name = s.split()[-1]
            if name in res:                       # listed twice (a non-lazy class): the first record is the class
                cur = {'ivars': {}, 'selectors': set(), 'imps': {}}
            else:
                cur = res[name] = {'super': sup, 'start': pend.get('instanceStart'), 'size': pend.get('instanceSize'),
                                   'ivars': {}, 'selectors': set(), 'imps': {}}
            pend = {}
            continue
        if cur is None:
            continue
        if re.match(r'^ {8}baseMethods', l):
            sect = 'm'
        elif re.match(r'^ {8}ivars', l):
            sect = 'i'
        elif re.match(r'^ {8}\S', l):
            sect = None
        elif sect == 'm' and s.startswith(('name ', 'imp ')):
            m = re.search(r'[-+]\[\S+ ([^\]]+)\]', s)
            sel = m.group(1) if m else (s.split()[-1] if s.startswith('name ') and not s.endswith(')') else None)
            if sel:
                cur['selectors'].add(sel)
            if s.startswith('name '):
                pend = {'sel': sel}
            else:
                a = re.match(r'imp\s+0x[0-9a-f]+ \((0x[0-9a-f]+)\)$', s)
                if a and pend.get('sel'):
                    cur['imps'].setdefault(pend['sel'], int(a.group(1), 16))
                pend = {}
        elif sect == 'i' and s.startswith('offset '):
            v = s.split()[-1]
            pend = {'offset': int(v) if v.isdigit() else None}
        elif sect == 'i' and s.startswith('name '):
            pend['name'] = s.split()[-1]
        elif sect == 'i' and s.startswith('type ') and 'name' in pend:
            pend['type'] = s.split(None, 2)[2] if len(s.split(None, 2)) > 2 else ''
        elif sect == 'i' and s.startswith('size ') and 'name' in pend:
            cur['ivars'][pend['name']] = (pend.get('offset'), pend.get('type', ''), int(s.split()[-1]))
            pend = {}
    _OBJC[macho] = res
    return res


def classes(macho):
    """{class: {'private': encoding, 'selectors': set, 'pointer': bool}} for classes with a descriptorPrivate whose
    _private is a struct, or a pointer to one ('pointer': the encoding is the pointee's; the heap descriptor's)."""
    res = {}
    for c, v in objc_classes(macho).items():
        priv = v['ivars'].get('_private')
        sels = v['selectors'] & set(SELECTORS)
        if priv and sels and priv[1].startswith(('{', '^{')):
            res[c] = {'private': priv[1].lstrip('^'), 'selectors': sels, 'pointer': priv[1].startswith('^')}
    return res


def struct_name(enc):
    return enc[1:enc.index('=')]


def fieldmap(oenc, nenc):
    """(struct, old size, new size, [(name, oo, os, ob, obits, no, ns, nb, nbits)], any field moved) for two encodings"""
    sname, osize, ol = struct_layout(oenc)
    _, nsize, nl = struct_layout(nenc)
    nmap = {p: (o, s, b, w) for p, o, s, b, w in nl}
    bitbytes = {(o, (b + w - 1) // 8 + o) for p, o, s, b, w in ol if w}
    fields, moved = [], False
    for p, o, s, b, w in ol:
        # a union member over translated bitfields (miscHash, bits) would overwrite them: the bitfields go one by one
        if s and any(lo < o + s and o <= hi for lo, hi in bitbytes):
            continue
        n = nmap.get(p)
        if n is None:
            moved = True
            fields.append((p, o, s, b, w, None, 0, 0, 0))
            continue
        if (o, s, b, w) != n:
            moved = True
        if s and n[1] != s:
            raise ValueError(f'{sname}.{p}: {s} bytes in MetalOld, {n[1]} in 27')
        fields.append((p, o, s, b, w) + n)
    return sname, osize, nsize, fields, moved


def compare(old, new, reads=DRIVER_READS):
    """[(class, selector, struct, old_size, new_size, new_encoding, [(name, oo, os, ob, obits, no, ns, nb, nbits)])]
    for every class whose donor (OLD) fields do not all keep their place in 27, among the structs READS names.
    Refuses (ValueError) unless every struct of READS is found in both binaries under the same class (an image whose
    ObjC metadata otool cannot read gives no classes: that must not pass as "nothing moved"), and if a struct the
    driver reaches through a pointer moved (the shim translates only structs held by value)."""
    co, cn = classes(old), classes(new)
    for which, cs in (('the donor', co), ('27', cn)):
        missing = reads - {struct_name(v['private']) for v in cs.values()}
        if missing:
            raise ValueError(f'{which} ({old if cs is co else new}): no descriptor class carries '
                             f'{", ".join(sorted(missing))}; its Objective-C metadata was not read')
    tables = []
    for c in sorted(co):
        if c not in cn and struct_name(co[c]['private']) in reads:
            raise ValueError(f'{c}: in the donor, not in 27')
        if c not in cn or co[c]['private'] == cn[c]['private']:
            continue
        sname, osize, nsize, fields, moved = fieldmap(co[c]['private'], cn[c]['private'])
        if not moved:
            continue
        if sname not in reads:
            print(f'{c} {sname}: layout differs, not read by the drivers; left alone', file=sys.stderr)
            continue
        if co[c]['pointer'] or cn[c]['pointer']:
            raise ValueError(f'{c} {sname}: the driver reads it through a pointer and its fields moved')
        sel = sorted(co[c]['selectors'])[0]
        tables.append((c, sel, sname, osize, nsize, cn[c]['private'], fields, co[c]['private']))
    return tables


# ---- what a driver binds from Metal: ivars, superclasses, symbols -----------------------------------------------------
IVAR_SYM = re.compile(r'^_OBJC_IVAR_\$_([A-Za-z0-9_]+)\.([A-Za-z0-9_]+)$')
CLASS_SYM = re.compile(r'^_OBJC_(?:META)?CLASS_\$_([A-Za-z0-9_]+)$')


def metal_binds(macho, lib='Metal'):
    """(ivars {(class, ivar)}, classes {class}, symbols {other symbol}) MACHO binds from LIB: its imports and every
    bind of its fixups (dyld_info). A Mach-O cut from a shared cache (OCLP's 31001 MTLCompiler) binds GOT slots its
    code never reads, which dyld must still resolve: its imports list only what its stubs use."""
    syms = set()
    out = subprocess.run(['dyld_info', '-imports', macho], capture_output=True, text=True, check=True).stdout
    for l in out.splitlines():
        m = re.match(r'^\s+(\S+)\s+\(from ([^,)]+)', l)
        if m and m.group(2) == lib:
            syms.add(m.group(1))
    out = subprocess.run(['dyld_info', '-fixups', macho], capture_output=True, text=True, check=True).stdout
    for l in out.splitlines():
        m = re.search(r'\bbind\s+([^/\s]+)/(\S+)', l)
        if m and m.group(1) == lib:
            syms.add(m.group(2))
    ivars, cls, other = set(), set(), set()
    for sym in syms:
        if IVAR_SYM.match(sym):
            ivars.add(IVAR_SYM.match(sym).groups())
        elif CLASS_SYM.match(sym):
            cls.add(CLASS_SYM.match(sym).group(1))
        else:
            other.add(sym)
    return ivars, cls, other


def importer(files):
    """What the Mach-O FILES of one driver (its bundle's MacOS folder) take from Metal: {'ivars', 'classes',
    'symbols', 'subclasses': {Metal class: [(own class, its instanceStart)]}}."""
    ivars, cls, other, own = set(), set(), set(), {}
    for f in files:
        i, c, o = metal_binds(f)
        ivars |= i
        cls |= c
        other |= o
        own.update(objc_classes(f))
    subs = {}
    for name, v in own.items():
        if v['super'] in cls and v['super'] not in own:      # a Metal superclass (not NSObject, MPS, GPUTools ...)
            subs.setdefault(v['super'], []).append((name, v['start']))
    return {'ivars': ivars, 'classes': cls, 'symbols': other, 'subclasses': subs}


def exports(macho):
    """The symbols MACHO exports (dyld_info -exports), its re-exports included."""
    out = subprocess.run(['dyld_info', '-exports', macho], capture_output=True, text=True, check=True).stdout
    return {l.split()[1] for l in out.splitlines() if re.match(r'^\s+0x[0-9A-Fa-f]+\s+\S', l)}


def drift(donor, metal27, files, provided=()):
    """What the driver FILES bind from Metal, in DONOR (the Metal it was built for) against METAL27.
    Returns (errors, deltas), each a list of (kind, name, text). Errors: an ivar, superclass or class 27 does not
    have, an ivar whose size changed, a symbol 27 does not export (unless in PROVIDED, the shim's). Deltas: an ivar
    that moved or whose type encoding changed, a superclass whose instance size changed (with whether the runtime
    moves the driver class's ivars: 27's size above the class's instanceStart), what the donor lacks."""
    imp = importer(files)
    old, new = objc_classes(donor), objc_classes(metal27)
    errors, deltas = [], []
    for c, v in sorted(imp['ivars']):
        o = old.get(c, {}).get('ivars', {}).get(v)
        n = new.get(c, {}).get('ivars', {}).get(v)
        name = f'{c}.{v}'
        if n is None:
            errors.append(('ivar', name, 'not in 27'))
        elif o is None:
            deltas.append(('ivar', name, f'not in the donor; 27: offset {n[0]}, {n[1]}, {n[2]} B'))
        else:
            if o[2] != n[2]:
                errors.append(('ivar', name, f'{o[2]} B ({o[1]}) in the donor, {n[2]} B ({n[1]}) in 27'))
            elif o[1] != n[1]:
                deltas.append(('ivar', name, f'type {o[1]} -> {n[1]}'))
            if o[0] != n[0]:
                deltas.append(('ivar', name, f'offset {o[0]} -> {n[0]} (bound by symbol: the driver reads 27\'s)'))
    for c in sorted(imp['subclasses']):
        o, n = old.get(c), new.get(c)
        subs = sorted(imp['subclasses'][c])
        if n is None:
            errors.append(('super', c, 'not in 27; subclassed by ' + ', '.join(s for s, _ in subs)))
            continue
        if o is None:
            deltas.append(('super', c, f'not in the donor; 27: instance size {n["size"]}'))
            continue
        if o['size'] != n['size']:
            moved = [s for s, start in subs if start is not None and n['size'] > start]
            deltas.append(('super', c, f'instance size {o["size"]} -> {n["size"]}' +
                           (f'; the runtime moves the ivars of {", ".join(moved)}' if moved else '')))
    for c in sorted(imp['classes'] - set(imp['subclasses'])):
        if c not in new:
            errors.append(('class', c, 'not in 27'))
    if imp['symbols']:
        have = exports(metal27) | set(provided)
        for s in sorted(imp['symbols'] - have):
            errors.append(('symbol', s, 'not exported by 27'))
    return errors, deltas


def self_reads(macho, addr, limit=60):
    """The displacements of the memory operands based on a general register (not rip, rsp or rbp) in the first LIMIT
    instructions of the function at ADDR, up to its first ret: where a getter reads its object's ivars."""
    out = subprocess.run(['xcrun', 'llvm-objdump', '-d', '--no-show-raw-insn', f'--start-address={addr}',
                          f'--stop-address={addr + 16 * limit}', macho], capture_output=True, text=True, check=True).stdout
    insns = [x.group(1) for x in map(re.compile(r'\s*[0-9a-f]+:\s+(.*)').match, out.splitlines()) if x]
    res = []
    for t in insns[:limit]:
        res += [int(d, 16) for d in re.findall(r'\b(0x[0-9a-f]+)\(%r(?:ax|bx|cx|dx|si|di|8|9|10|11|12|13|14|15)\b', t)]
        if t.startswith('ret'):
            break
    return res


def moved_ivar_readers(cut_a, cut_b, cls='_MTLDevice'):
    """{selector: (ivar, offset in A, offset in B)} for CLS's methods that read an ivar whose offset differs between the
    two Metal cuts (the first such read in each); a method that reads different ivars in A and B is (ivar_a, ivar_b)."""
    ca, cb = objc_classes(cut_a)[cls], objc_classes(cut_b)[cls]
    moved = {n for n, v in ca['ivars'].items() if n in cb['ivars'] and cb['ivars'][n][0] != v[0]}
    res = {}
    for sel in sorted(set(ca['imps']) & set(cb['imps'])):
        got = []
        for c, cut in ((ca, cut_a), (cb, cut_b)):
            byoff = {c['ivars'][n][0]: n for n in moved}
            hit = [byoff[o] for o in self_reads(cut, c['imps'][sel]) if o in byoff]
            got.append(hit[0] if hit else None)
        if got[0] or got[1]:
            res[sel] = (got[0] if got[0] == got[1] else (got[0], got[1]),
                        ca['ivars'][got[0]][0] if got[0] else None, cb['ivars'][got[1]][0] if got[1] else None)
    return res


class MachO:
    """A thin x86_64 Mach-O: segments, sections, reads at a VM address."""
    def __init__(self, path):
        with open(path, 'rb') as f:
            self.d = f.read()
        if self.d[:4] != b'\xcf\xfa\xed\xfe':
            raise ValueError(f'{path}: not a thin 64-bit Mach-O')
        ncmds, at = struct.unpack_from('<I', self.d, 16)[0], 32
        self.segs, self.sects = [], {}
        for _ in range(ncmds):
            cmd, size = struct.unpack_from('<II', self.d, at)
            if cmd == 0x19:
                vm, vs, fo, fs = struct.unpack_from('<QQQQ', self.d, at + 24)
                self.segs.append((vm, fs, fo))
                for i in range(struct.unpack_from('<I', self.d, at + 64)[0]):
                    o = at + 72 + 80 * i
                    sn, sg = self.d[o:o + 16].rstrip(b'\0').decode(), self.d[o + 16:o + 32].rstrip(b'\0').decode()
                    addr, sz, off = struct.unpack_from('<QQI', self.d, o + 32)
                    self.sects[(sg, sn)] = (addr, sz)
            at += size

    def off(self, va):
        for vm, fs, fo in self.segs:
            if vm <= va < vm + fs:
                return fo + va - vm
        return None

    def cstr(self, va):
        o = self.off(va)
        return None if o is None else self.d[o:self.d.index(b'\0', o)].decode('latin1')

    def selrefs(self):
        """{selref address: selector}: the selector strings may be in any segment of the file (a driver extracted from
        a shared cache keeps them in a segment of its own)."""
        res = {}
        for (sg, sn), (addr, sz) in self.sects.items():
            if sn == '__objc_selrefs':
                for va in range(addr, addr + sz, 8):
                    o = self.off(va)
                    p = struct.unpack_from('<Q', self.d, o)[0] & 0xffffffffffff if o is not None else 0
                    res[va] = self.cstr(p)
        return res


def callers(macho, selectors):
    """{selector: [function]}: the functions of MACHO that load SELECTOR's selref (llvm-objdump; functions by nm and
    by the ObjC method list)."""
    refs = {a: s for a, s in MachO(macho).selrefs().items() if s in selectors}
    syms = {}
    for l in subprocess.run(['nm', '-n', macho], capture_output=True, text=True, check=True).stdout.splitlines():
        p = l.split(None, 2)
        if len(p) == 3 and p[1] in 'tT':
            syms[int(p[0], 16)] = p[2]
    addrs = sorted(syms)
    dis = subprocess.run(['xcrun', 'llvm-objdump', '-d', '--no-show-raw-insn', macho], capture_output=True, text=True,
                         check=True).stdout
    res = {s: [] for s in selectors}
    for l in dis.splitlines():
        m = re.match(r'\s*([0-9a-f]+):.*## 0x([0-9a-f]+)', l)
        if m and int(m.group(2), 16) in refs:
            i = bisect.bisect_right(addrs, int(m.group(1), 16)) - 1
            fn = syms[addrs[i]] if i >= 0 else '?'
            res[refs[int(m.group(2), 16)]].append(fn)
    return res


def protocol_gaps(rows, metal27):
    """Who answers what 27 expects of a driver's classes. ROWS: (class, superclass, protocol, required, selector,
    image, offset) as tests/protocol_dump.m writes them for every instance method of every protocol a driver class
    adopts (through its 27 superclasses); METAL27 the Metal image those offsets are into. Returns {(class, selector):
    (required, who)}, who one of driver, shim, 27, 27-stub (27's answer is abstract: it sends doesNotRecognizeSelector:
    or calls MTLReportFailure before any conditional branch), none, other. A required selector answered by 27-stub or
    by none ends the process when called."""
    m = MachO(metal27)
    base = min(vm for vm, _, fo in m.segs if fo == 0)
    dnr = {f'## {hex(a)}' for a, s in m.selrefs().items() if s == 'doesNotRecognizeSelector:'}
    dis = subprocess.run(['xcrun', 'llvm-objdump', '-d', '--no-show-raw-insn', metal27], capture_output=True, text=True,
                         errors='replace', check=True).stdout
    insn = re.compile(r'\s*([0-9a-f]+):\s+(.*)')
    lines = [(int(x.group(1), 16), x.group(2)) for x in map(insn.match, dis.splitlines()) if x]
    addrs = [a for a, _ in lines]

    def stub(off):
        a = base + off
        i = bisect.bisect_left(addrs, a)
        if i < len(addrs) and addrs[i] == a:
            body = [t for _, t in lines[i:i + 40]]
        else:                                   # linear disassembly lost the boundary (padding): from the start
            out = subprocess.run(['xcrun', 'llvm-objdump', '-d', '--no-show-raw-insn', f'--start-address={a}',
                                  f'--stop-address={a + 400}', metal27], capture_output=True, text=True, errors='replace').stdout
            body = [x.group(2) for x in map(insn.match, out.splitlines()) if x]
        for k, t in enumerate(body):
            if any(d in t for d in dnr) or t.endswith('<_MTLReportFailure>'):
                return True
            if re.match(r'j(?!mp)[a-z]+\s', t) or t.startswith('ret') or (t.startswith('jmp') and k):
                return False
        return False

    res, cache = {}, {}
    for cls, sup, proto, req, sel, img, off in rows:
        if img == '-':
            who = 'none'
        elif img.endswith('/Metal.framework/Versions/A/Metal'):
            off = int(off, 16)
            if off not in cache:
                cache[off] = '27-stub' if stub(off) else '27'
            who = cache[off]
        elif 'MTLDriver.bundle/' in img:
            who = 'driver'
        elif 'libHaoMetal' in img:                  # the bundle's libHaoMetalShim.dylib, the installed libHaoMetal.dylib
            who = 'shim'
        else:
            who = 'other'
        k = (cls, sel)
        if k not in res or int(req) > res[k][0]:
            res[k] = (int(req), who)
    return res


def write_ivars(importers, path):
    """src/ivars.inc from IMPORTERS [(match, label, files, donor)]: every ivar and Metal superclass they bind, with the
    mask of the importers that bind it (bit = position in IMPORTERS), and each importer's donor (the Metal it was built
    for, by its inputs.json name: the shim picks its descriptor tables by it). Names only."""
    ivars, supers = {}, {}
    for bit, (_, _, files, _) in enumerate(importers):
        imp = importer(files)
        for k in imp['ivars']:
            ivars[k] = ivars.get(k, 0) | 1 << bit
        for c in imp['subclasses']:
            supers[c] = supers.get(c, 0) | 1 << bit
    lines = ['// generated by make.py ivars (abi.py) from what OCLP\'s MTL drivers bind from Metal (inputs.json driver_abi);',
             '// do not edit. Interface facts only: class, ivar and symbol names.',
             '// IMPORTER(bit, match, label, donor): a driver or compiler, by a fragment of its image\'s path, and the',
             '//   Metal it was built for (inputs.json driver_abi donors)',
             '// IVAR(i, class, ivar, symbol, importers): the ivar offset symbol; importers = mask of IMPORTER bits',
             '// SUPER(class, importers): a Metal class the importers\' classes subclass',
             '// PLUGIN(bit, uuid): the LC_UUID of the importer\'s main image (its first file): the image these facts are',
             '//   for; a device of an image at the importer\'s path with another UUID is refused']
    for bit, (match, label, _, donor) in enumerate(importers):
        lines.append(f'IMPORTER({bit}, {c_string(match)}, {c_string(label)}, {c_string(donor)})')
    for i, ((c, v), mask) in enumerate(sorted(ivars.items())):
        lines.append(f'IVAR({i}, {c}, {v}, "_OBJC_IVAR_$_{c}.{v}", {mask:#x})')
    for c, mask in sorted(supers.items()):
        lines.append(f'SUPER({c}, {mask:#x})')
    for bit, (_, _, files, _) in enumerate(importers):
        u = macho_uuid(files[0])
        if u:
            lines.append(f'PLUGIN({bit}, {c_string(u)})')
    with open(path, 'w') as f:
        f.write('\n'.join(lines) + '\n')
    return len(ivars), len(supers)


def macho_uuid(path):
    """The LC_UUID of the thin x86_64 Mach-O PATH (upper case, dashed), or None."""
    import struct
    data = Path(path).read_bytes()
    magic, _, _, _, ncmds, _ = struct.unpack_from('<IiiIII', data, 0)
    if magic != 0xFEEDFACF:
        return None
    at = 32
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<II', data, at)
        if cmd == 0x1B:
            u = data[at + 8:at + 24].hex().upper()
            return f'{u[:8]}-{u[8:12]}-{u[12:16]}-{u[16:20]}-{u[20:]}'
        at += size
    return None


def c_string(s):
    return '"' + s.replace('\\', '\\\\').replace('"', '\\"') + '"'


def write_inc(donors, path):
    """layouts.inc from DONORS [(name, tables)]: a DONOR row per donor (also one whose structs all kept their place: its
    drivers need nothing), then each table (compare) under its donor's name, numbered in order."""
    lines = ['// generated by src/metal/adapter/abi.py from OCLP\'s donor Metals and a pinned 27 Metal; do not edit',
             '// DONOR(name): a donor Metal (inputs.json driver_abi) these tables were made for; a driver built against',
             '//   a donor without a row is refused at its first device',
             '// LAYOUT_BEGIN(k, class, selector, struct, donor size, 27 size, 27 encoding of _private, donor encoding, donor)',
             '// FIELD(name, donor offset, size, bit, bits, 27 offset, size, bit, bits, convert): size 0 = bitfield;',
             '//   27 offset -1 = absent (left zero); convert 1 = donor bit is (27 value != 0), 2 = (27 value == 1)',
             '']
    lines += [f'DONOR({c_string(name)})' for name, _ in donors] + ['']
    k = 0
    for name, tables in donors:
        for c, sel, sname, osize, nsize, nenc, fields, oenc in tables:
            lines.append(f'LAYOUT_BEGIN({k}, {c}, {sel}, {sname}, {osize}, {nsize}, {c_string(nenc)},\n'
                         f'  {c_string(oenc)}, {c_string(name)})')
            for p, o, s, b, w, no, ns, nb, nw in fields:
                cv = CONVERT.get(p.rsplit('.', 1)[-1], 0) if nw and nw != w else 0
                lines.append(f'  FIELD({c_string(p)}, {o}, {s}, {b}, {w}, {-1 if no is None else no}, {ns}, {nb}, {nw}, {cv})')
            lines.append(f'LAYOUT_END({k})')
            lines.append('')
            k += 1
    with open(path, 'w') as f:
        f.write('\n'.join(lines))


def donor_arg(s):
    """NAME=PATH (a donor Metal, by its inputs.json name)"""
    name, sep, path = s.partition('=')
    if not sep or name not in READS:
        raise argparse.ArgumentTypeError(f'{s}: want NAME=PATH, NAME one of {", ".join(READS)}')
    return name, path


def layouts(metal27, donors):
    """[(name, tables)] for DONORS [(name, path)] against METAL27."""
    return [(name, compare(path, metal27, READS[name])) for name, path in donors]


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    a = sub.add_parser('layouts')
    a.add_argument('metal27')
    a.add_argument('donors', nargs='+', type=donor_arg, metavar='NAME=DONOR')
    a.add_argument('--out')
    s = sub.add_parser('show')
    s.add_argument('metalold')
    s.add_argument('metal27')
    s.add_argument('struct')
    s.add_argument('--donor', default='306.3.5', choices=sorted(READS))
    args = ap.parse_args(argv)
    if args.cmd == 'layouts':
        sets = layouts(args.metal27, args.donors)
        for name, tables in sets:
            print(f'donor {name}: {len(tables)} tables')
            for c, sel, sname, osize, nsize, _, fields, _ in tables:
                moved = sum(1 for f in fields if f[5] is None or f[1:5] != f[5:9])
                print(f'  {c} -{sel} {sname}: donor {osize} B, 27 {nsize} B, {len(fields)} fields, {moved} moved or absent')
        if args.out:
            write_inc(sets, args.out)
    else:
        for c, sel, sname, osize, nsize, _, fields, _ in compare(args.metalold, args.metal27, READS[args.donor]):
            if sname != args.struct and c != args.struct:
                continue
            print(f'{c} {sname}')
            for p, o, s, b, w, no, ns, nb, nw in fields:
                mark = '' if (o, s, b, w) == (no, ns, nb, nw) else '  <--'
                print(f'  {p:55} old {o:4}+{s or str(b) + ":" + str(w):>6}  27 {no if no is not None else "-":>4}+{ns or str(nb) + ":" + str(nw):>6}{mark}')


if __name__ == '__main__':
    sys.exit(main())
