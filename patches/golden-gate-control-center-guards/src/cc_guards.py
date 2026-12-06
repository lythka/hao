"""cc_guards: give the image's ControlCenter the transition-step guards (ccguard.py), after hao-runtime embedded it.

  cc_guards.py install SYSTEM --original ROOT [--record FILE]    in the image (the recipe's target step)
  cc_guards.py make EMBEDDED ORIGINAL CONTENTS OUT               the same bytes from files (CONTENTS: the bundle's
                                                                 Contents folder, for Info.plist and the resource seal)

The file the image has at PATH is Apple's ControlCenter with hao-runtime's x86_64 stub slice (hao-install.py, the
recipe hao-runtime or its variant). This makes, from Apple's original at the same path under ROOT (the build's
pristine System):

1. the arm64e slice with the guards and their function starts (ccguard.patch), signed ad hoc as Apple's identifier
   with Apple's entitlements (the original's own XML blob) and the hardened runtime (an ad hoc signature carries no
   platform identifier; the runtime keeps dyld's environment variables out, as the platform binary did), then bound
   to the bundle's Info.plist and resource seal in special slots -1 and -3, whose hashes must be the ones Apple's
   signature binds;
2. the installed stub, its __TEXT,__hao_slice record naming the new slice's cdhash instead of Apple's, its LC_UUID
   recomputed by hao-embed's rule (stub_uuid; the installed stub's own LC_UUID must follow that rule, or nothing is
   made), signed again with its own identifier, entitlements and flags and bound to the same two files;
3. the universal file in the installed file's slice order and layout (the arm64e.x1 slice unchanged).

Refuses unless the original is the pinned 26B131 file, the installed file's arm slices are exactly the original's,
its stub names Apple's arm64e slice, and every signature reads back as made. Nothing is written on a refusal.
install writes the file in place (same inode, as hao-install.py does) and a record (RECORD). The x86_64 stub is the
payload's; only its slice record, LC_UUID and signature change. Standard library and codesign only.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import stat
import struct
import subprocess
import sys
import tempfile
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ccguard  # noqa: E402

PATH = 'System/Library/CoreServices/ControlCenter.app/Contents/MacOS/ControlCenter'
CONTENTS = 'System/Library/CoreServices/ControlCenter.app/Contents'
RECORD = 'System/Library/CoreServices/golden-gate-control-center-guards.json'
ORIGINAL_SHA256 = '78e729cc88503073c448a3ba8e832416aecd791e99971c514e4ce5b4043a868d'   # 26B131's ControlCenter
CPU_ARM64, CPU_X86_64 = 0x0100000c, 0x01000007
ALIGN_LOG2 = 14
SLICE_SECTION = (b'__TEXT', b'__hao_slice')
SLICE_MAGIC = b'haoslice'
STUB_UUID_NAMESPACE = uuid.UUID('6c1f2a4e-9b0d-5e2f-8a51-3d7c0e94b6a1')   # hao-runtime tools/hao-embed
CS_ADHOC, CS_RUNTIME = 0x2, 0x10000
HASHES = {1: hashlib.sha1, 2: hashlib.sha256, 3: hashlib.sha256, 4: hashlib.sha384}
INFO_SLOT, RESOURCES_SLOT = 1, 3


class Refused(Exception):
    pass


def fat_slices(data):
    """[(cputype, cpusubtype, bytes)] of a fat32 file, in order, or Refused."""
    if data[:4] != b'\xca\xfe\xba\xbe':
        raise Refused('not a fat32 file')
    n = struct.unpack_from('>I', data, 4)[0]
    if not 1 <= n <= 8:
        raise Refused('bad fat header')
    out = []
    for k in range(n):
        cpu, sub, off, size, align = struct.unpack_from('>iIIII', data, 8 + 20 * k)
        if off + size > len(data):
            raise Refused('a slice runs past the file')
        out.append((cpu, sub, data[off:off + size]))
    return out


def fat_build(parts):
    """[(cputype, cpusubtype, bytes)] -> fat32 bytes: 16 KiB aligned, in order, no padding after the last (the
    layout hao-runtime's hao_fat.combine writes)."""
    align = 1 << ALIGN_LOG2
    head = struct.pack('>II', 0xcafebabe, len(parts))
    offset, table, body = align, b'', b''
    for k, (cpu, sub, payload) in enumerate(parts):
        table += struct.pack('>iIIII', cpu, sub, offset, len(payload), ALIGN_LOG2)
        pad = -len(payload) % align if k + 1 < len(parts) else 0
        body += payload + b'\0' * pad
        offset += len(payload) + pad
    head += table
    return head + b'\0' * (align - len(head)) + body


def load_commands(mo):
    if mo[:4] != b'\xcf\xfa\xed\xfe':
        raise Refused('not a thin 64-bit Mach-O')
    ncmds, sizeofcmds = struct.unpack_from('<II', mo, 16)
    at, out = 32, []
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<II', mo, at)
        if size < 8 or at + size > 32 + sizeofcmds:
            raise Refused('bad load command')
        out.append((cmd, at, size))
        at += size
    return out


def macho_uuid(mo):
    found = [bytes(mo[at + 8:at + 24]) for cmd, at, size in load_commands(mo) if cmd == 0x1b and size >= 24]
    if len(found) != 1:
        raise Refused('not one LC_UUID')
    return found[0]


def section(mo, seg, sect):
    """(file offset, size) of SEG,SECT."""
    for cmd, at, _ in load_commands(mo):
        if cmd != 0x19:
            continue
        for k in range(struct.unpack_from('<I', mo, at + 64)[0]):
            s = at + 72 + 80 * k
            if mo[s + 16:s + 32].rstrip(b'\0') == seg and mo[s:s + 16].rstrip(b'\0') == sect:
                return struct.unpack_from('<I', mo, s + 48)[0], struct.unpack_from('<Q', mo, s + 40)[0]
    raise Refused('no %s,%s section' % (seg.decode(), sect.decode()))


def sections_digest(mo):
    """hao-runtime tools/hao-embed sections_digest: SHA-256 over every section (names, address, size, type and,
    unless zero-fill, bytes)."""
    h = hashlib.sha256()
    for cmd, off, size in load_commands(mo):
        if cmd != 0x19:
            continue
        nsect = int.from_bytes(mo[off + 64:off + 68], 'little')
        for k in range(min(nsect, (size - 72) // 80)):
            so = off + 72 + 80 * k
            ssize = int.from_bytes(mo[so + 40:so + 48], 'little')
            foff = int.from_bytes(mo[so + 48:so + 52], 'little')
            kind = mo[so + 64]
            h.update(bytes(mo[so:so + 48]) + bytes([kind]))
            if kind not in (1, 12, 18):
                h.update(bytes(mo[foff:foff + ssize]))
    return h.hexdigest()


def stub_uuid(arm, stub):
    """hao-runtime tools/hao-embed stub_uuid: the LC_UUID of the stub STUB of a program whose arm slice is ARM."""
    name = 'arm64-uuid:' + uuid.UUID(bytes=macho_uuid(arm)).hex
    return uuid.uuid5(STUB_UUID_NAMESPACE, name + ';x86_64-sections:' + sections_digest(stub)).bytes


def set_uuid(mo, u):
    out = bytearray(mo)
    for cmd, at, size in load_commands(out):
        if cmd == 0x1b:
            out[at + 8:at + 24] = u
    return bytes(out)


def signature(mo):
    """The slice's signature: dict(cdhash, hash_type, flags, identifier, special {slot: hash}, entitlements (XML
    blob payload or None), cds [(offset in MO, hash_type, hash_size, n_special, hash_offset)]), from the one
    CodeDirectory the kernel prefers (and every CodeDirectory's place, for binding)."""
    sig = [at for cmd, at, size in load_commands(mo) if cmd == 0x1d]
    if len(sig) != 1:
        raise Refused('not one LC_CODE_SIGNATURE')
    dataoff, datasize = struct.unpack_from('<II', mo, sig[0] + 8)
    blob = mo[dataoff:dataoff + datasize]
    magic, _, count = struct.unpack_from('>III', blob, 0)
    if magic != 0xfade0cc0:
        raise Refused('no SuperBlob')
    best, cds, ents = None, [], None
    rank = {1: 1, 3: 2, 2: 3, 4: 4}
    for k in range(count):
        kind, off = struct.unpack_from('>II', blob, 12 + 8 * k)
        bmagic, blen = struct.unpack_from('>II', blob, off)
        if bmagic == 0xfade0c02:
            cd = blob[off:off + blen]
            flags, hash_off, ident_off, n_special, n_code, limit = struct.unpack_from('>IIIIII', cd, 12)
            hash_size, hash_type, _, page = cd[36], cd[37], cd[38], cd[39]
            cds.append((dataoff + off, hash_type, hash_size, n_special, hash_off))
            if hash_type in rank and (best is None or rank[hash_type] > rank[best['hash_type']]):
                best = dict(cdhash=HASHES[hash_type](cd).digest()[:20], hash_type=hash_type, flags=flags,
                            identifier=cd[ident_off:cd.index(b'\0', ident_off)].decode(), limit=limit, page=page,
                            n_code=n_code,
                            special={i: bytes(cd[hash_off - hash_size * i:hash_off - hash_size * (i - 1)])
                                     for i in range(1, n_special + 1)},
                            code=[bytes(cd[hash_off + hash_size * i:hash_off + hash_size * (i + 1)])
                                  for i in range(n_code)])
        elif bmagic == 0xfade7171:
            ents = bytes(blob[off + 8:off + blen])
    if best is None:
        raise Refused('no CodeDirectory')
    best['cds'], best['entitlements'] = cds, ents
    return best


def code_valid(mo, sig):
    """Every code page hash of the CodeDirectory matches the slice's bytes."""
    page = 1 << sig['page']
    h = HASHES[sig['hash_type']]
    for i, want in enumerate(sig['code']):
        if h(mo[i * page:min((i + 1) * page, sig['limit'])]).digest()[:len(want)] != want:
            return False
    return sig['n_code'] == (sig['limit'] + page - 1) // page


def bind(mo, by_slot):
    """MO with special slot -N of every CodeDirectory set to the hash of by_slot[N] (hao-runtime hao_codesig
    bind_special_slots): only the slot hashes change; an ad hoc signature has no CMS over the CodeDirectory."""
    out = bytearray(mo)
    for cd, hash_type, hash_size, n_special, hash_off in signature(mo)['cds']:
        for slot, data in by_slot.items():
            if slot > n_special:
                raise Refused('a CodeDirectory has no special slot -%d' % slot)
            at = cd + hash_off - slot * hash_size
            out[at:at + hash_size] = HASHES[hash_type](data).digest()[:hash_size]
    return bytes(out)


def codesign(mo, identifier, entitlements, runtime, work, name):
    """MO signed ad hoc by codesign as IDENTIFIER with the XML ENTITLEMENTS (bytes, as they are) and, if RUNTIME,
    the hardened runtime; the result must verify on its own (before any special slot is bound)."""
    path, ents = Path(work)/name, Path(work)/(name + '.entitlements')
    path.write_bytes(mo)
    ents.write_bytes(entitlements)
    cmd = ['codesign', '-f', '-s', '-', '-i', identifier, '--entitlements', str(ents)]
    cmd += ['-o', 'runtime'] if runtime else []
    run = subprocess.run(cmd + [str(path)], capture_output=True, text=True)
    if run.returncode:
        raise Refused('codesign %s: %s' % (name, run.stderr.strip()))
    check = subprocess.run(['codesign', '--verify', '--strict', str(path)], capture_output=True, text=True)
    if check.returncode:
        raise Refused('codesign --verify %s: %s' % (name, check.stderr.strip()))
    return path.read_bytes()


def slice_record(mo, sig):
    return SLICE_MAGIC + bytes([1, sig['hash_type'], 0, 0]) + sig['cdhash']


def make(embedded, original, info_plist, resources, work):
    """(the new ControlCenter, facts) from the installed EMBEDDED file, Apple's ORIGINAL and the bundle's Info.plist
    and CodeResources bytes; Refused on anything not exactly as expected."""
    if hashlib.sha256(original).hexdigest() != ORIGINAL_SHA256:
        raise Refused('the original is not 26B131\'s ControlCenter (sha256 %s)' % hashlib.sha256(original).hexdigest())
    orig, inst = fat_slices(original), fat_slices(embedded)
    if fat_build(inst) != embedded:
        raise Refused('the installed file is not laid out as hao-runtime lays out an embedded program')
    stubs = [s for s in inst if s[0] == CPU_X86_64]
    arms = [s for s in inst if s[0] != CPU_X86_64]
    if len(stubs) != 1 or arms != orig or inst[-1] != stubs[0]:
        raise Refused('the installed file is not Apple\'s slices followed by one x86_64 stub')
    arm64e = [k for k, (cpu, sub, _) in enumerate(orig) if cpu == CPU_ARM64 and sub & 0xff == 2 and not sub & 0x00ffff00]
    first = [k for k, (cpu, _, _) in enumerate(orig) if cpu == CPU_ARM64]
    if not arm64e or arm64e[0] != first[0]:
        raise Refused('the arm64e slice is not the first arm slice (the one hao runs)')
    k = arm64e[0]
    apple, stub = orig[k][2], stubs[0][2]
    asig = signature(apple)
    if asig['hash_type'] != 2 or asig['entitlements'] is None:
        raise Refused('the original slice has no SHA-256 CodeDirectory or no entitlements')
    bound = {INFO_SLOT: info_plist, RESOURCES_SLOT: resources}
    for slot, data in bound.items():
        if asig['special'].get(slot) != hashlib.sha256(data).digest():
            raise Refused('the bundle file of special slot -%d is not the one Apple\'s signature binds' % slot)
    ssig = signature(stub)
    rec_off, rec_size = section(stub, *SLICE_SECTION)
    if rec_size != 32 or stub[rec_off:rec_off + 32] != slice_record(apple, asig):
        raise Refused('the installed stub does not name Apple\'s arm64e slice')
    if macho_uuid(stub) != stub_uuid(apple, stub):
        raise Refused('the installed stub\'s LC_UUID does not follow hao-embed\'s rule (not a stub this can rebind)')
    if ssig['flags'] & ~(CS_ADHOC | CS_RUNTIME) or not ssig['flags'] & CS_ADHOC or ssig['entitlements'] is None \
            or ssig['identifier'] != asig['identifier']:
        raise Refused('the installed stub is not signed ad hoc as hao-embed signs it')
    for slot, data in bound.items():
        if ssig['special'].get(slot) != hashlib.sha256(data).digest():
            raise Refused('the installed stub does not bind the bundle file of special slot -%d' % slot)

    patched, stubs_at = ccguard.patch(apple)
    signed = codesign(patched, asig['identifier'], asig['entitlements'], True, work, 'arm64e')
    signed = bind(signed, bound)
    nsig = signature(signed)
    if not code_valid(signed, nsig) or nsig['flags'] != CS_ADHOC | CS_RUNTIME or nsig['identifier'] != asig['identifier'] \
            or nsig['entitlements'] != asig['entitlements'] or nsig['hash_type'] != 2:
        raise Refused('the signed arm64e slice does not read back as made')

    restub = bytearray(stub)
    restub[rec_off:rec_off + 32] = slice_record(signed, nsig)
    restub = set_uuid(bytes(restub), stub_uuid(signed, bytes(restub)))
    restub = codesign(restub, ssig['identifier'], ssig['entitlements'], bool(ssig['flags'] & CS_RUNTIME), work, 'x86_64')
    restub = bind(restub, bound)
    rsig = signature(restub)
    if not code_valid(restub, rsig) or rsig['flags'] != ssig['flags'] or rsig['entitlements'] != ssig['entitlements'] \
            or restub[rec_off:rec_off + 32] != slice_record(signed, nsig):
        raise Refused('the re-signed stub does not read back as made')

    parts = [(cpu, sub, signed if n == k else (restub if cpu == CPU_X86_64 else data))
             for n, (cpu, sub, data) in enumerate(inst)]
    out = fat_build(parts)
    facts = dict(path=PATH, original_sha256=ORIGINAL_SHA256, installed_sha256=hashlib.sha256(embedded).hexdigest(),
                 sha256=hashlib.sha256(out).hexdigest(), uuid=ccguard.UUID,
                 arm64e=dict(apple_cdhash=asig['cdhash'].hex(), cdhash=nsig['cdhash'].hex()),
                 stub=dict(installed_cdhash=ssig['cdhash'].hex(), cdhash=rsig['cdhash'].hex(),
                           uuid=str(uuid.UUID(bytes=macho_uuid(restub))).upper()),
                 guards={name: '%#x' % a for name, a in stubs_at.items()})
    return out, facts


def code_part(mo):
    """A slice's bytes up to its code signature, with the fields signing rewrites zeroed (the signature's size,
    __LINKEDIT's sizes): equal for the unsigned edit output and for it signed by any codesign."""
    mo = bytearray(mo)
    dataoff = None
    for cmd, at, size in load_commands(mo):
        if cmd == 0x1d:
            dataoff = struct.unpack_from('<I', mo, at + 8)[0]
            struct.pack_into('<I', mo, at + 12, 0)
        elif cmd == 0x19 and mo[at + 8:at + 24].rstrip(b'\0') == b'__LINKEDIT':
            struct.pack_into('<QQ', mo, at + 32, 0, 0)
            struct.pack_into('<Q', mo, at + 48, 0)
    if dataoff is None:
        raise Refused('no code signature')
    return bytes(mo[:dataoff])


def already(installed, original):
    """True if INSTALLED is already this recipe's output for ORIGINAL (a step run again): Apple's other slices, the
    arm64e slice ccguard.patch makes (signed by whoever ran it), and a stub that names it."""
    try:
        orig, inst = fat_slices(original), fat_slices(installed)
        stubs = [s for s in inst if s[0] == CPU_X86_64]
        arms = [s for s in inst if s[0] != CPU_X86_64]
        if len(stubs) != 1 or len(arms) != len(orig) or hashlib.sha256(original).hexdigest() != ORIGINAL_SHA256:
            return False
        for (cpu, sub, data), (ocpu, osub, odata) in zip(arms, orig):
            if (cpu, sub) != (ocpu, osub):
                return False
            if data != odata and (cpu != CPU_ARM64 or sub & 0xff != 2 or sub & 0x00ffff00
                                  or code_part(data) != code_part(ccguard.patch(odata)[0])):
                return False
        new = next(d for c, s, d in arms if c == CPU_ARM64 and s & 0xff == 2 and not s & 0x00ffff00)
        off, size = section(stubs[0][2], *SLICE_SECTION)
        return size == 32 and stubs[0][2][off:off + 32] == slice_record(new, signature(new))
    except (Refused, ccguard.Refused, struct.error, ValueError, IndexError):
        return False


def write_in_place(path, data):
    """DATA as PATH's whole content, in place as hao-install.py embedded it (same inode, so mode, owner and flags
    stay); never through a link."""
    if not stat.S_ISREG(os.lstat(path).st_mode):
        raise SystemExit('cc-guards: %s is not a plain file; nothing written' % path)
    fd = os.open(path, os.O_WRONLY | os.O_NOFOLLOW)
    try:
        view = memoryview(data)
        while view:
            view = view[os.write(fd, view):]
        os.ftruncate(fd, len(data))
        os.fsync(fd)
    finally:
        os.close(fd)


def install(system, original_root, record=None):
    system, original_root = Path(system), Path(original_root)
    target, contents = system/PATH, system/CONTENTS
    for p in (target, contents/'Info.plist', contents/'_CodeSignature/CodeResources'):
        if p.is_symlink() or not p.is_file():
            raise SystemExit('cc-guards: %s is missing or a link; nothing written' % p)
    with tempfile.TemporaryDirectory() as work:
        try:
            out, facts = make(target.read_bytes(), (original_root/PATH).read_bytes(),
                              (contents/'Info.plist').read_bytes(),
                              (contents/'_CodeSignature/CodeResources').read_bytes(), work)
        except Refused as e:
            if already(target.read_bytes(), (original_root/PATH).read_bytes()):
                print('cc-guards: %s already has the guards (%s); nothing written' % (PATH, e), flush=True)
                return None
            raise SystemExit('cc-guards: refused: %s; nothing written' % e)
    write_in_place(target, out)
    if hashlib.sha256(target.read_bytes()).hexdigest() != facts['sha256']:
        raise SystemExit('cc-guards: %s does not read back as written' % target)
    path = Path(record) if record else system/RECORD
    if path.is_symlink():
        raise SystemExit('cc-guards: %s is a link; no record written' % path)
    path.write_text(json.dumps(facts, indent=1) + '\n')
    os.chmod(path, 0o644)
    return facts


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest='command', required=True)
    i = sub.add_parser('install')
    i.add_argument('system', type=Path)
    i.add_argument('--original', type=Path, required=True, help='the pristine System root holding Apple\'s original')
    i.add_argument('--record', type=Path)
    m = sub.add_parser('make')
    m.add_argument('embedded', type=Path)
    m.add_argument('original', type=Path)
    m.add_argument('contents', type=Path, help='the bundle\'s Contents folder (Info.plist, _CodeSignature)')
    m.add_argument('out', type=Path)
    args = parser.parse_args()
    if args.command == 'install':
        facts = install(args.system, args.original, args.record)
        if facts is None:
            return
    else:
        with tempfile.TemporaryDirectory() as work:
            try:
                out, facts = make(args.embedded.read_bytes(), args.original.read_bytes(),
                                  (args.contents/'Info.plist').read_bytes(),
                                  (args.contents/'_CodeSignature/CodeResources').read_bytes(), work)
            except Refused as e:
                sys.exit('cc-guards: refused: %s' % e)
        args.out.write_bytes(out)
    print('cc-guards: %s %s (arm64e %s, stub %s)' % (PATH, facts['sha256'], facts['arm64e']['cdhash'],
                                                     facts['stub']['cdhash']), flush=True)
    for name, a in facts['guards'].items():
        print('cc-guards: guard %-13s %s' % (name, a), flush=True)


if __name__ == '__main__':
    main()
