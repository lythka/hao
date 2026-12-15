#!/usr/bin/env python3.14
"""options31001.py: the frontend options OCLP's 31001 MTLCompiler knows, as src/options31001.inc for the stand-in.

  options31001.py LIB [OUT]     LIB: 31001's GPUCompiler.framework/Versions/31001/Libraries/libGPUCompilerImplLazy.dylib
                                (OCLP payload 13.2.1-25: inputs.json options_31001); OUT: the .inc (default: stdout)

The table is 31001's own clang OptTable (llvm::opt::OptTable::Info, 64 bytes per option in this build: prefixes,
name, help, metavar, u32 id, u8 kind, u8 param, ...), found from the entry whose name is "fpreserve-invariance" and
walked both ways while every entry's prefix list and name are strings of the file. Only the "-" and "--" spellings are
kept (the "/" ones are clang-cl's). An entry is matched exactly (flags, separate options) or as a prefix (joined
options); ARGS is how many of the next arguments an exact match consumes (separate, joined-or-separate, multi-arg).
31001's Metal driver also takes options outside its OptTable; EXTRA lists those the stand-in passes on, each
checked present as a string of the file.
"""
import hashlib
from pathlib import Path
import struct
import sys

# kinds (llvm::opt::Option::OptionClass): 0 group, 1 input, 2 unknown, 3 flag, 4 joined, 5 values, 6 separate,
# 7 remaining-args, 8 remaining-args-joined, 9 comma-joined, 10 multi-arg, 11 joined-or-separate, 12 joined-and-separate
PREFIX_KINDS = {4, 8, 9, 11, 12}
# Options 31001's Metal driver reads before clang (string in the file; host replay: a captured Mac Catalyst request,
# "-active-platform=maccatalyst", compiles with status 0 on 31001)
EXTRA = [('-active-platform=', 1, 0)]
ANCHOR = 'fpreserve-invariance'
STRIDE = 64


class MachO:
    def __init__(self, b):
        self.b, self.secs = b, []
        if struct.unpack_from('<I', b)[0] != 0xfeedfacf:
            raise SystemExit('not a thin 64-bit Mach-O')
        off = 32
        for _ in range(struct.unpack_from('<I', b, 16)[0]):
            cmd, size = struct.unpack_from('<II', b, off)
            if cmd == 0x19:
                for k in range(struct.unpack_from('<I', b, off + 64)[0]):
                    s = off + 72 + k * 80
                    addr, sz, fo = struct.unpack_from('<QQI', b, s + 32)
                    self.secs.append((b[s + 16:s + 32].rstrip(b'\0').decode(), b[s:s + 16].rstrip(b'\0').decode(),
                                      addr, sz, fo))
            off += size

    def off(self, a):
        a &= (1 << 48) - 1
        for _, _, addr, sz, fo in self.secs:
            if fo and addr <= a < addr + sz:
                return fo + a - addr
        return None

    def cstr(self, a):
        o = self.off(a)
        if o is None:
            return None
        e = self.b.find(b'\0', o)
        s = self.b[o:e]
        return s.decode('latin1') if e - o < 256 and all(32 < c < 127 for c in s) else None

    def word(self, o):
        return struct.unpack_from('<Q', self.b, o)[0]


def table(lib):
    b = Path(lib).read_bytes()
    m = MachO(b)
    cs = [s for s in m.secs if s[1] == '__cstring']
    if not cs:
        raise SystemExit('no __cstring')
    _, _, caddr, csz, cfo = cs[0]
    at = b.find(b'\0' + ANCHOR.encode() + b'\0', cfo, cfo + csz)
    if at < 0:
        raise SystemExit(f'no "{ANCHOR}" string')
    anchor = caddr + at + 1 - cfo
    hits = [o for seg, sect, addr, sz, fo in m.secs if seg.startswith('__DATA') and fo
            for o in range(fo, fo + sz - 7, 8) if m.word(o) & ((1 << 48) - 1) == anchor]
    if len(hits) != 1:
        raise SystemExit(f'"{ANCHOR}" is named by {len(hits)} table words, expected 1')

    def entry(e):  # e: file offset of an Info; None when it is not one
        if e < 0 or e + STRIDE > len(b):
            return None
        pre, name = m.word(e), m.word(e + 8)
        po, nm = m.off(pre), m.cstr(name)
        if po is None or nm is None:
            return None
        prefixes = []
        while len(prefixes) < 4:
            p = m.word(po)
            if not p:
                break
            s = m.cstr(p) if m.off(p) is not None else None
            if s is None and m.off(p) is not None and b[m.off(p)] == 0:
                s = ''
            if s is None:
                return None
            prefixes.append(s)
            po += 8
        else:
            return None
        return prefixes, nm, b[e + 36], b[e + 37]
    start = hits[0] - 8
    while entry(start - STRIDE):
        start -= STRIDE
    opts, e = {}, start
    while (x := entry(e)):
        prefixes, nm, kind, param = x
        for p in prefixes:
            if p not in ('-', '--'):
                continue
            name = p + nm
            prefix = 1 if kind in PREFIX_KINDS else 0
            args = 1 if kind in (6, 11, 12) else param if kind == 10 else 0
            old = opts.get(name, (0, 0))
            opts[name] = (old[0] | prefix, max(old[1], args))
        e += STRIDE
    n = (e - start) // STRIDE
    for name, prefix, args in EXTRA:
        if b.find(b'\0' + name.encode() + b'\0') < 0 and b.find(name.encode() + b'\0') < 0:
            raise SystemExit(f'{name} is not a string of {lib}')
        opts[name] = (prefix, args)
    return opts, n, hashlib.sha256(b).hexdigest()


def render(lib):
    opts, n, sha = table(lib)
    lines = ['// generated by options31001.py from OCLP 31001 libGPUCompilerImplLazy.dylib',
             f'// sha256 {sha}: {n} OptTable entries, {len(opts)} "-"/"--" names (with options31001.py EXTRA)',
             '// {name, match (0 exact, 1 prefix), arguments an exact match consumes}; sorted by strcmp',
             'static const struct opt31001 { const char *name; unsigned char prefix, args; } kOpt31001[] = {']
    for name in sorted(opts, key=lambda s: s.encode()):
        prefix, args = opts[name]
        lines.append('  {"%s", %d, %d},' % (name.replace('\\', '\\\\').replace('"', '\\"'), prefix, args))
    lines.append('};')
    return '\n'.join(lines) + '\n'


if __name__ == '__main__':
    if len(sys.argv) not in (2, 3):
        raise SystemExit(__doc__)
    text = render(sys.argv[1])
    if len(sys.argv) == 3:
        Path(sys.argv[2]).write_text(text)
    else:
        sys.stdout.write(text)
