#!/usr/bin/env python3
"""oracle.py TOOLS CORPUS [--dump DIR]: what hao-runtime's Python says about every test case, for codesig_test.go.

TOOLS is the tools folder of an unpacked hao-runtime public archive (hao_fat.py, hao_codesig.py, hao_macho.py,
hao-runtime-on-mac). For each file of CORPUS/{codesig,macho,fat}, in name order, one line "KIND/NAME CASES SHA256":
the sha256 of the text describe() gives for the file's cases. The Go test makes the same cases and the same text
with package codesig and compares the lines with testdata/golden.txt. --dump writes each file's text to DIR.
"""
import hashlib, importlib.machinery, importlib.util, os, struct, sys

tools, corpus = sys.argv[1], sys.argv[2]
dump = sys.argv[4] if len(sys.argv) > 4 else None
sys.path.insert(0, tools)
sys.dont_write_bytecode = True
import hao_codesig, hao_fat, hao_macho  # noqa: E402
ld = importlib.machinery.SourceFileLoader('onmac', os.path.join(tools, 'hao-runtime-on-mac'))
onmac = importlib.util.module_from_spec(importlib.util.spec_from_loader('onmac', ld))
ld.exec_module(onmac)

STUB = struct.pack('<IIIIIIII', hao_fat.MH_MAGIC_64, hao_fat.CPU_X86_64, 3, 2, 0, 0, 0, 0) + b'\0' * 32


def h16(b):
    return hashlib.sha256(b).hexdigest()[:16]


def attempt(f):
    try:
        return f()
    except ValueError as e:
        return 'err:%s' % e


def quiet(f):
    """a reader whose refusal is compared, not its words"""
    try:
        return f()
    except Exception:
        return 'err'


def sig_text(s):
    return '%s flags=0x%x platform=%d team=%s dlv=%d ident=%s type=%d shift=%d limit=%d special=%d code=%d sealed=%s' % (
        s['cdhash'].hex(), s['flags'], s['platform'], (s['team'] or b'').hex(), int(s['dlv']), s['ident'].hex(),
        s['hash_type'], s['page_shift'], s['code_limit'], s['n_special'], s['n_code_slots'],
        ','.join('%d:%s' % (k, h16(v)) for k, v in sorted(s['sealed'].items())))


def ents_text(e):
    def kind(v):
        return {bool: lambda: 'true' if v else 'false', str: lambda: 'str', int: lambda: 'int', list: lambda: 'list',
                dict: lambda: 'dict'}.get(type(v), lambda: 'other')()
    return ','.join('%s=%s' % (k, kind(v)) for k, v in sorted(e.items()))


def image_text(mo):
    im = hao_macho.Image(lambda o, n: mo[o:o + n], 0, 'x')
    imp = quiet(lambda: ';'.join('%d,%s,%d' % (o, hashlib.sha256(n.encode()).hexdigest()[:8], int(w)) for o, n, w in im.imports()))
    return '%x %d id=%s deps=%s rpaths=%s uuid=%s imports=%s' % (
        im.cputype & 0xffffffff, im.filetype, im.id or '', ';'.join('%s:%s' % d for d in im.deps), ';'.join(im.rpaths),
        im.uuid or '', imp)


def thin(mo, out):
    def sigrange():
        r = hao_codesig.signature_range(mo)
        return 'none' if r is None else '%d,%d' % r
    out.append(' sigrange ' + attempt(sigrange))

    def check():
        c = hao_codesig.check(bytes(mo))
        return c['verdict'] + (' ' + sig_text(c) if c['verdict'] == 'valid' else ' ' + c.get('why', ''))
    out.append(' check ' + attempt(check))
    i = hao_codesig.info(mo)
    out.append(' info ' + ('none' if i is None else '%d 0x%x %d %s %d [%s] lv=%d env=%d' % (
        i['signed'], i['flags'], i['platform'], i['team'] or '', i['dlv'], ents_text(i['entitlements']),
        hao_codesig.library_validated(i), hao_codesig.dyld_env_blocked(i))))
    out.append(' cds ' + attempt(lambda: ';'.join('%d:%d:%d:%d:%d' % c for c in hao_codesig.code_directories(mo))))
    for slot in (1, 3):
        out.append(' slot%d ' % slot + attempt(lambda: ';'.join(
            '%d:%s' % (t, v.hex()) for t, v in sorted(hao_codesig.special_slots(mo, slot).items()))))
    out.append(' bind ' + attempt(lambda: h16(hao_codesig.bind_special_slots(mo, {1: b'info', 3: None}))))
    out.append(' constraints ' + attempt(lambda: ';'.join(
        '%d:%s' % (k, h16(v)) for k, v in sorted(hao_codesig.constraints(mo).items()))))

    def unsealed():
        r = hao_codesig.signature_range(mo)
        return 'unsigned' if r is None else str(hao_codesig.unsealed_use(mo, r[0]))
    out.append(' unsealed ' + attempt(unsealed))
    out.append(' image ' + quiet(lambda: image_text(mo)))

    def trims():
        r = hao_codesig.signature_range(mo)
        if r is None or r[0] + 8 > len(mo):
            return 'none'
        # the Python goes through as many pages as a damaged CodeDirectory claims (hours for 2^32): only a
        # signature whose CodeDirectories read and claim at most 4096 pages is tried
        for cd, _, _, _, _ in hao_codesig.code_directories(mo):
            if struct.unpack_from('>I', mo, cd + 28)[0] > 4096:
                return 'skip'
        length = (struct.unpack_from('>I', mo, r[0] + 4)[0] + 15) & ~15
        res = []
        for want in (length, length + 16, r[1]):
            try:
                t = onmac.trim_signature(mo, want)
            except Exception:
                t = None
            res.append('-' if t is None else h16(t))
        return ','.join(res)
    out.append(' trim ' + quiet(trims))


def describe(data):
    out = []
    sl = hao_fat.slices(data)
    out.append('slices ' + ('none' if sl is None else ';'.join('%x:%x:%d:%s' % (c, s, len(p), h16(p)) for c, s, p in sl)))
    for drop in (False, True):
        out.append('combine%d ' % drop + attempt(lambda: h16(hao_fat.combine(data, STUB, drop_x86_64=drop))))
    out.append('replace ' + attempt(lambda: h16(hao_fat.replace_slice(data, hao_fat.CPU_ARM64, b'payload'))))
    out.append('header ' + ';'.join('%x:%x:%d' % s for s in hao_macho.header_slices(data[:4096])))
    for k, (c, s, p) in enumerate((sl or []) + [(0, 0, data)]):
        out.append('thin %d' % k)
        thin(bytes(p), out)

    def blob():
        return 'valid ' + sig_text(hao_codesig.parse(data))
    out.append('blob ' + attempt(blob))
    return '\n'.join(out) + '\n'


def arm_slice(data):
    best, rank = None, 0
    for cpu, sub, payload in hao_fat.slices(data) or []:
        if cpu != hao_fat.CPU_ARM64:
            continue
        r = (3 if sub & 0xFF000000 in (0, 0x80000000) else 2) if sub & 0xFFFFFF == 2 else 1
        if r > rank:
            best, rank = payload, r
    return best


def signature_command(mo):
    try:
        for cmd, off, size in hao_fat.load_commands(mo, 'Mach-O'):
            if cmd == 0x1D and size >= 16:
                return (off,) + struct.unpack_from('<II', mo, off + 8)
    except ValueError:
        pass
    return None


def blob_cases(blob):
    for at in range(min(len(blob), 400)):
        for change in (lambda b: b ^ 0x01, lambda b: b ^ 0x80, lambda b: 0x00, lambda b: 0xFF):
            m = bytearray(blob)
            if change(m[at]) != m[at]:
                m[at] = change(m[at])
                yield bytes(m)
    yield blob[:len(blob) // 2]


def macho_cases(mo):
    """tests/tools/test_codesig.py's cases for a signed thin Mach-O, without its unsealed_cases (below)"""
    sig = signature_command(mo)
    if not sig:
        return
    cmd, off, size = sig
    if off + min(size, 256) > len(mo) or off < 1:
        return
    for at in range(off, off + min(size, 256)):
        for x in (0x01, 0x80):
            m = bytearray(mo)
            m[at] ^= x
            yield bytes(m)
    for at in (0x40, off // 2, off - 1):
        m = bytearray(mo)
        m[at] ^= 0x04
        yield bytes(m)
    yield mo + b'\0'
    yield mo[:-1]
    for field, delta in ((8, 16), (8, -16), (12, 16), (12, -16)):
        m = bytearray(mo)
        struct.pack_into('<I', m, cmd + field, (struct.unpack_from('<I', m, cmd + field)[0] + delta) & 0xffffffff)
        yield bytes(m)
    yield from unsealed_cases(mo, sig)
    ncmds, sizeofcmds = struct.unpack_from('<II', mo, 16)
    if 32 + sizeofcmds + 16 <= len(mo):
        m = bytearray(mo)
        m[32 + sizeofcmds:32 + sizeofcmds + 16] = mo[cmd:cmd + 16]
        struct.pack_into('<II', m, 16, ncmds + 1, sizeofcmds + 16)
        yield bytes(m)


def unsealed_cases(mo, sig):
    cmds = list(hao_fat.load_commands(mo, 'Mach-O'))
    seg = {}
    for cmd, off, size in cmds:
        if cmd == 0x19 and size >= 72:
            seg[mo[off + 8:off + 24].rstrip(b'\0')] = (off, size)
    for cmd, off, size in cmds:
        m = bytearray(mo)
        if cmd == 0x19 and size >= 72 and mo[off + 8:off + 24].rstrip(b'\0') == b'__TEXT':
            struct.pack_into('<Q', m, off + 48, (sig[1] + 16 - struct.unpack_from('<Q', mo, off + 40)[0]) & (2**64 - 1))
        elif cmd in (0x26, 0x2) and size >= 12:
            struct.pack_into('<I', m, off + 8, sig[1])
        else:
            continue
        yield bytes(m)
    if b'__LINKEDIT' not in seg:
        return
    le, lsize = seg[b'__LINKEDIT']
    if b'__DATA' in seg:
        m = bytearray(mo)
        d = seg[b'__DATA'][0]
        m[d + 40:d + 56] = mo[le + 40:le + 56]
        yield bytes(m)
    m = bytearray(mo)
    for at in (56, 60):
        struct.pack_into('<I', m, le + at, struct.unpack_from('<I', mo, le + at)[0] | 2)
    yield bytes(m)
    sizeofcmds = struct.unpack_from('<I', mo, 20)[0]
    end = 32 + sizeofcmds
    for name, flags in ((b'__init_offsets', 0x16), (b'__objc_classlist', 0x1)):
        if end + 80 > sig[1]:
            break
        vm, _, fo = struct.unpack_from('<QQQ', mo, le + 24)
        sect = struct.pack('<16s16sQQIIIIIIII', name, b'__LINKEDIT', (vm + sig[1] - fo) & (2**64 - 1), 8, sig[1], 0, 0, 0, flags, 0, 0, 0)
        m = bytearray(mo[:le + lsize] + sect + mo[le + lsize:end] + mo[end + 80:])
        struct.pack_into('<I', m, le + 4, lsize + 80)
        struct.pack_into('<I', m, le + 64, struct.unpack_from('<I', mo, le + 64)[0] + 1)
        struct.pack_into('<I', m, 20, sizeofcmds + 80)
        yield bytes(m)
    m = bytearray(mo)
    m[le + 8 + 11] = ord('X')
    yield bytes(m)


def cases(kind, data):
    yield data
    for i in range(1, 16):
        yield data[:len(data) * i // 16]
    for at in range(min(len(data), 512)):
        for v in (data[at] ^ 0x01, 0xFF):
            if v != data[at]:
                m = bytearray(data)
                m[at] = v
                yield bytes(m)
    if kind == 'codesig':
        yield from blob_cases(data)
    else:
        mo = arm_slice(data)
        if mo is not None:
            yield from macho_cases(bytes(mo))


for kind in ('codesig', 'fat', 'macho'):
    for name in sorted(os.listdir(os.path.join(corpus, kind))):
        data = open(os.path.join(corpus, kind, name), 'rb').read()
        text, n = [], 0
        for c in cases(kind, data):
            text.append('case %d %d\n' % (n, len(c)) + describe(c))
            n += 1
        text = ''.join(text).encode('utf-8', 'surrogateescape')
        if dump:
            os.makedirs(dump, exist_ok=True)
            open(os.path.join(dump, kind + '-' + name), 'wb').write(text)
        print('%s/%s %d %s' % (kind, name, n, hashlib.sha256(text).hexdigest()))
