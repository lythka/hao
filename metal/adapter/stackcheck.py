"""stackcheck.py SYSTEM: refuse an image the Metal27 reply seed was not made for (golden-gate-metal27-replies).

Reads SYSTEM/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies/manifest.json (metal/adapter/replyseed.py) and checks, on the System
being built:
  - every compiler-stack component: the identity of the file at its path (the code identity of a signed x86_64
    Mach-O, else the SHA-256 of the file, else absent) is the manifest's; the stand-in keys every reply by them
  - both stand-ins (MTLCompiler 32023, 32024) carry the manifest's source stamp and its downgrade template
  - the System's ProductBuildVersion is the manifest's OS build
  - the System's Metal (Metal27) on disk has the LC_UUID the key names (format 3: the image's compiler service keys
    with the Metal it loads); a Metal the shared-cache fold took off the disk is checked by the fold
  - stack.txt lists the manifest's components, and every entry the manifest lists is there, under its own key
Prints what differs and exits 1, else one line and 0. Python 3.9 or later (the builder kit's), standard library only;
code_ident is replyseed.py's (tests/test_recipe.py checks they agree)."""
import hashlib
import json
import plistlib
import struct
import sys
from pathlib import Path

SEED = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies'
STANDINS = ['System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/MTLCompiler',
            'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32024/MTLCompiler']
KINDS = ['absent', 'code', 'sha256']


def code_ident(data):
    """The code identity (32 bytes) of the x86_64 Mach-O DATA (replycache.c code_ident), or None."""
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
        if cmd == 0x1d and size >= 16:
            sigoff, sigsz = struct.unpack_from('<II', hd, at + 8)
            hd[at + 12:at + 16] = bytes(4)
        elif cmd == 0x19 and size >= 72 and hd[at + 8:at + 24].rstrip(b'\0') == b'__LINKEDIT':
            hd[at + 32:at + 40] = bytes(8)
            hd[at + 48:at + 56] = bytes(8)
        at += size
    if not sigsz or sigsz > 64 << 20 or sigoff + sigsz > len(s):
        return None
    sb = s[sigoff:sigoff + sigsz]
    if len(sb) < 12 or struct.unpack_from('>I', sb, 0)[0] != 0xfade0cc0:
        return None
    cd = None
    for k in range(struct.unpack_from('>I', sb, 8)[0]):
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


def ident(path):
    if not path.is_file() or path.is_symlink():
        return 'absent', '00' * 32
    data = path.read_bytes()
    c = code_ident(data)
    return ('code', c.hex()) if c is not None else ('sha256', hashlib.sha256(data).hexdigest())


METAL = 'System/Library/Frameworks/Metal.framework/Versions/A/Metal'


def macho_uuid(data):
    """LC_UUID (32 hex digits) of the x86_64 Mach-O DATA (thin, or a fat file's slice), or None."""
    base = 0
    if len(data) >= 8 and struct.unpack_from('>I', data, 0)[0] == 0xcafebabe:
        base = None
        for k in range(min(struct.unpack_from('>I', data, 4)[0], 64)):
            if struct.unpack_from('>I', data, 8 + 20 * k)[0] == 0x01000007:
                base = struct.unpack_from('>I', data, 8 + 20 * k + 8)[0]
        if base is None:
            return None
    if len(data) < base + 32 or struct.unpack_from('<I', data, base)[0] != 0xfeedfacf:
        return None
    ncmds, at = struct.unpack_from('<I', data, base + 16)[0], base + 32
    for _ in range(ncmds):
        if at + 8 > len(data):
            return None
        cmd, size = struct.unpack_from('<II', data, at)
        if cmd == 0x1b and at + 24 <= len(data):
            return data[at + 8:at + 24].hex()
        if size < 8:
            return None
        at += size
    return None


def problems(system):
    system = Path(system)
    seed = system / SEED
    try:
        m = json.loads((seed / 'manifest.json').read_text())
    except (OSError, ValueError) as e:
        return [f'{SEED}/manifest.json: {e}']
    bad = []
    digest = hashlib.sha256(b'hao-metal27-stack-2\0')
    for c in m['stack']:
        kind, idn = ident(system / c['path'].lstrip('/'))
        digest.update(c['label'].encode() + b'\0' + bytes([KINDS.index(kind)]) + bytes.fromhex(idn))
        if (kind, idn) != (c['kind'], c['identity']):
            bad.append(f"{c['label']} ({c['path']}): the image has {kind} {idn[:16]}, the seed was made for "
                       f"{c['kind']} {c['identity'][:16]}")
    if not bad and digest.hexdigest() != m['key']['stack']:
        bad.append('the stack digest differs from the manifest\'s')
    stamp, tmpl = m['key']['translator'].encode(), bytes.fromhex(m['key'].get('template_hex', ''))
    if hashlib.sha256(tmpl).hexdigest() != m['key']['template_sha256']:
        bad.append('the manifest\'s template does not match its sha256')
    for s in STANDINS:
        p = system / s
        data = p.read_bytes() if p.is_file() else b''
        if stamp not in data:
            bad.append(f'{s}: not the stand-in the seed was made with (source stamp {stamp[:16].decode()})')
        if not tmpl or tmpl not in data:
            bad.append(f'{s}: does not carry the seed\'s downgrade template')
    try:
        build = plistlib.loads((system / 'System/Library/CoreServices/SystemVersion.plist').read_bytes())['ProductBuildVersion']
    except (OSError, KeyError, ValueError) as e:
        build = f'unreadable ({e})'
    if build != m['key']['os']:
        bad.append(f"the System is {build}, the seed was made on {m['key']['os']}")
    metal, want_metal = system / METAL, m['key'].get('apple', {}).get('metal')
    if m['key'].get('format', 2) >= 3 and metal.is_file() and macho_uuid(metal.read_bytes()) != want_metal:
        bad.append(f"{METAL}: LC_UUID {macho_uuid(metal.read_bytes())}, the seed was made for the Metal {want_metal}")
    want = ''.join(f"{c['label']} {c['kind']} {c['identity']}\n" for c in m['stack'])
    if not (seed / 'stack.txt').is_file() or (seed / 'stack.txt').read_text() != want:
        bad.append(f'{SEED}/stack.txt does not list the manifest\'s components')
    for e in m['entries']:
        f = seed / e['key']
        head = f.read_bytes()[:40] if f.is_file() else b''
        if head[:8] != b'HAOREPL1' or head[8:40].hex() != e['key']:
            bad.append(f"{SEED}/{e['key']}: missing or not its own entry")
    return bad


def main(argv):
    if len(argv) != 2:
        print('usage: stackcheck.py SYSTEM', file=sys.stderr)
        return 2
    bad = problems(argv[1])
    for b in bad:
        print('metal27-replies: ' + b, file=sys.stderr)
    if bad:
        print('metal27-replies: the seed (row metal27_replies) was not made for this image; remake it '
              '(release/build/build metal27-replies) from this image\'s rows', file=sys.stderr)
        return 1
    m = json.loads((Path(argv[1]) / SEED / 'manifest.json').read_text())
    print(f"metal27-replies: {len(m['entries'])} replies for stack {m['key']['stack'][:16]}, stand-in "
          f"{m['key']['translator'][:16]}, {m['key']['os']}")
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
