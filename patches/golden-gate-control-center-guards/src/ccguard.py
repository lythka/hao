"""ccguard: state guards for Control Center's transition steps, in the arm64e slice of 27.2.1's ControlCenter.

  ccguard.py THIN_IN THIN_OUT      patch one thin arm64e slice (unsigned result: the caller re-signs it)

Control Center's _BentoTransitionCoordinator advances a module's expand or collapse one step at a time. Its update
method queues each step on the main queue (DispatchQueue.main.async), and each step writes the next TransitionState
without checking the current one. A dismissal, or another transition, that the main thread handles between a step's
scheduling and its execution is overwritten: the panel then expands after the user clicked away, or vanishes
without its closing animation. The window is the main thread's backlog, so a slow CPU makes it wide.

Each queued step is sent through a guard stub placed in __TEXT padding after __eh_frame (the r-x segment is code to
the kernel and to hao). The stub reads the coordinator's state (its getter, self in x20), checks that the state still
has the case tag the step was scheduled from and, where the step carries one, the same module (compared by identity
at +0x10 of the enum's box); it releases the value it read, restores every argument register and either tail-calls
the original step (same arguments, same stack) or returns. The step functions themselves are not changed. Call sites
are redirected: three closures materialise the step's address with ADRP+ADD (their PAC signing signs the new address
unchanged), three call or branch to it directly.

The six stubs are also added to LC_FUNCTION_STARTS: they are functions, and hao's ahead-of-time translation takes
its leaders from there (three stubs are reached only through the closures' signed pointers, never by a direct
branch). The function-starts blob grows by 16 bytes and the rest of __LINKEDIT moves with it.

Refuses unless the slice's LC_UUID, every replaced instruction word, the code cave (zero, inside __TEXT and after
__eh_frame), the step functions' place in __text and the linkedit layout are exactly what this was written for.
Standard library only: it runs in the image builder (no assembler there). The stub code is assembled here once
(STUB_ASM); tests/test_ccguard.py assembles STUB_ASM again where Xcode is present and compares the words.
"""
import struct
import sys

UUID = '885273CFC3963570834A4A4048452FD9'          # ControlCenter 27.2.1 (26B131), arm64e slice
BASE = 0x100000000
EH_FRAME_END = 0x10084e3b4                          # __TEXT,__eh_frame ends here (its last section)
CAVE, TEXT_END = 0x10084e400, 0x100850000           # the stubs go here: zeros up to the end of __TEXT
GETTER, RELEASE = 0x1002d8fec, 0x1002ddb68          # TransitionState getter (self in x20), the enum's release
# (name, step function, self register, module register or None, case tag the step is scheduled from)
STEPS = [('expandStart', 0x1002dc930, 1, 2, 1),
         ('expandEnd', 0x1002dc9e0, 0, 1, 2),
         ('expanded', 0x1002dcb58, 1, 2, 3),
         ('collapseStart', 0x1002dcc08, 1, 2, 5),
         ('collapseEnd', 0x1002dccb8, 0, 1, 6),
         ('collapsed', 0x1002dce00, 1, None, 7)]
# call sites: (kind, address, expected word(s), step). adrp_add: the closure's ADRP x16 / ADD x16 pair
SITES = [('adrp_add', 0x1002ddd54, (0xf0fffff0, 0x9124c210), 'expandStart'),
         ('bl', 0x1002ddcf8, 0x97fffb3a, 'expandEnd'),
         ('adrp_add', 0x1002ddc64, (0xf0fffff0, 0x912d6210), 'expanded'),
         ('adrp_add', 0x1002ddc4c, (0xf0fffff0, 0x91302210), 'collapseStart'),
         ('b', 0x1002ddc44, 0x17fffc1d, 'collapseEnd'),
         ('b', 0x1002ddc08, 0x17fffc7e, 'collapsed')]
STUB_SIZE = 176                                     # 42 instructions, then NOPs to 16 bytes

# One stub, as assembled. {self}, {module} and {tag} are the step's; GETTER, RELEASE and STEP are the branch words
# filled in at their addresses (bl, bl, b).
STUB_ASM = """\
  pacibsp
  sub sp, sp, #0x90
  stp x29, x30, [sp, #0x80]
  add x29, sp, #0x80
  stp x0, x1, [sp, #0x0]
  stp x2, x3, [sp, #0x10]
  stp x4, x20, [sp, #0x20]
  stp d0, d1, [sp, #0x30]
  stp d2, d3, [sp, #0x40]
  stp d4, d5, [sp, #0x50]
  stp d6, d7, [sp, #0x60]
  stp x19, x21, [sp, #0x70]
  mov x20, {self}
  {module}
  bl GETTER
  lsr x9, x0, #60
  cmp x9, #{tag}
  b.ne 1f
  cbz x19, 2f
  and x10, x0, #0x0fffffffffffffff
  ldr x10, [x10, #0x10]
  cmp x10, x19
  b.ne 1f
2: mov x19, #1
  b 3f
1: mov x19, #0
3: bl RELEASE
  mov x9, x19
  ldp x0, x1, [sp, #0x0]
  ldp x2, x3, [sp, #0x10]
  ldp x4, x20, [sp, #0x20]
  ldp d0, d1, [sp, #0x30]
  ldp d2, d3, [sp, #0x40]
  ldp d4, d5, [sp, #0x50]
  ldp d6, d7, [sp, #0x60]
  ldp x19, x21, [sp, #0x70]
  ldp x29, x30, [sp, #0x80]
  add sp, sp, #0x90
  autibsp
  cbz x9, 4f
  b STEP
4: ret
"""
# STUB_ASM assembled (xcrun clang -arch arm64e), with SELF, MODULE, TAG, GETTER, RELEASE and STEP as placeholders
STUB_WORDS = ('d503237f d10243ff a9087bfd 910203fd a90007e0 a9010fe2 a90253e4 6d0307e0 6d040fe2 6d0517e4 6d061fe6 '
              'a90757f3 SELF MODULE GETTER d37cfc09 TAG 54000101 b40000b3 9240ec0a f940094a eb13015f 54000061 '
              'd2800033 14000002 d2800013 RELEASE aa1303e9 a94007e0 a9410fe2 a94253e4 6d4307e0 6d440fe2 6d4517e4 '
              '6d461fe6 a94757f3 a9487bfd 910243ff d50323ff b4000049 STEP d65f03c0').split()
NOP = 0xd503201f

LC_SEGMENT_64, LC_SYMTAB, LC_DYSYMTAB, LC_UUID = 0x19, 0x2, 0xb, 0x1b
LC_FUNCTION_STARTS, LC_CODE_SIGNATURE = 0x26, 0x1d
LINKEDIT_DATA = {0x1d, 0x1e, 0x26, 0x29, 0x2b, 0x2e, 0x80000033, 0x80000034}   # dataoff/datasize commands
NO_OFFSETS = {0xc, 0x80000018, 0x8000001f, 0x20, 0x80000023,       # libraries
              0xe, 0x1b, 0x2a, 0x32, 0x80000028, 0x8000001c, 0x24, 0x25, 0x2f, 0x30}
GROW = 16                                            # keeps every later offset (and the signature) 16-aligned


class Refused(Exception):
    pass


def mov_reg(rd, rn):
    return 0xaa0003e0 | (rn << 16) | rd


def b26(op, pc, target):
    off = target - pc
    if off % 4 or not -(1 << 27) <= off < (1 << 27):
        raise Refused('branch from %#x to %#x out of range' % (pc, target))
    return op | ((off >> 2) & 0x3ffffff)


def adrp(rd, pc, target):
    imm = (target >> 12) - (pc >> 12)
    return 0x90000000 | ((imm & 3) << 29) | (((imm >> 2) & 0x7ffff) << 5) | rd


def add_imm(rd, rn, imm12):
    return 0x91000000 | (imm12 << 10) | (rn << 5) | rd


def stub(address, step, selfreg, modreg, tag):
    """The bytes of one guard stub at ADDRESS (STUB_SIZE long)."""
    fill = {'SELF': mov_reg(20, selfreg), 'MODULE': mov_reg(19, modreg) if modreg is not None else 0xd2800013,
            'TAG': 0xf100013f | (tag << 10)}
    out = bytearray()
    for k, w in enumerate(STUB_WORDS):
        pc = address + 4 * k
        word = fill.get(w)
        if w == 'GETTER':
            word = b26(0x94000000, pc, GETTER)
        elif w == 'RELEASE':
            word = b26(0x94000000, pc, RELEASE)
        elif w == 'STEP':
            word = b26(0x14000000, pc, step)
        elif word is None:
            word = int(w, 16)
        out += struct.pack('<I', word)
    while len(out) < STUB_SIZE:
        out += struct.pack('<I', NOP)
    return bytes(out)


def commands(data):
    """[(cmd, offset, size)] of a thin 64-bit Mach-O's load commands."""
    if data[:4] != b'\xcf\xfa\xed\xfe':
        raise Refused('not a thin 64-bit Mach-O')
    cputype, subtype, filetype, ncmds, sizeofcmds = struct.unpack_from('<iIIII', data, 4)
    if cputype != 0x0100000c or subtype & 0xff != 2 or filetype != 2:
        raise Refused('not an arm64e executable')
    out, at = [], 32
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<II', data, at)
        if size < 8 or at + size > 32 + sizeofcmds:
            raise Refused('bad load command at %#x' % at)
        out.append((cmd, at, size))
        at += size
    return out


def segments(data, cmds):
    """{name: (vmaddr, vmsize, fileoff, filesize, initprot, {sectname: (addr, size)})}"""
    out = {}
    for cmd, at, _ in cmds:
        if cmd != LC_SEGMENT_64:
            continue
        name = data[at + 8:at + 24].rstrip(b'\0').decode()
        vmaddr, vmsize, fileoff, filesize, _, initprot, nsects = struct.unpack_from('<QQQQiiI', data, at + 24)
        sects = {}
        for k in range(nsects):
            s = at + 72 + 80 * k
            sects[data[s:s + 16].rstrip(b'\0').decode()] = struct.unpack_from('<QQ', data, s + 32)
        out[name] = (vmaddr, vmsize, fileoff, filesize, initprot, sects)
    return out


def uleb(data, at):
    value, shift = 0, 0
    while True:
        byte = data[at]
        at += 1
        value |= (byte & 0x7f) << shift
        shift += 7
        if byte < 0x80:
            return value, at


def enc_uleb(value):
    out = bytearray()
    while True:
        byte, value = value & 0x7f, value >> 7
        out.append(byte | (0x80 if value else 0))
        if not value:
            return bytes(out)


def function_starts(data, offset, size):
    """The addresses an LC_FUNCTION_STARTS blob lists and where its terminating zero is."""
    starts, addr, at, end = [], BASE, offset, offset + size
    while at < end:
        delta, nxt = uleb(data, at)
        if delta == 0:
            return starts, at
        addr += delta
        starts.append(addr)
        at = nxt
    raise Refused('LC_FUNCTION_STARTS has no terminator')


def check(data):
    """The slice's commands and segments, or Refused: the UUID, the cave, the step functions and every replaced word."""
    cmds = commands(data)
    uuids = [bytes(data[at + 8:at + 24]).hex().upper() for cmd, at, _ in cmds if cmd == LC_UUID]
    if uuids != [UUID]:
        raise Refused('LC_UUID %s, not %s' % (','.join(uuids) or 'none', UUID))
    segs = segments(data, cmds)
    text = segs.get('__TEXT')
    if not text or text[0] != BASE or text[2] != 0 or text[0] + text[1] != TEXT_END or text[4] != 5:
        raise Refused('__TEXT is not the r-x segment at %#x..%#x' % (BASE, TEXT_END))
    sects = text[5]
    eh = sects.get('__eh_frame')
    if not eh or eh[0] + eh[1] != EH_FRAME_END or any(a + s > CAVE for a, s in sects.values()):
        raise Refused('a __TEXT section reaches the cave (%#x)' % CAVE)
    lo, size = sects['__text']
    for _, step, *_ in STEPS:
        if not lo <= step < lo + size:
            raise Refused('step %#x is not in __text' % step)
    if any(data[CAVE - BASE:TEXT_END - BASE]):
        raise Refused('the cave at %#x is not empty' % CAVE)
    if CAVE + STUB_SIZE * len(STEPS) > TEXT_END:
        raise Refused('the stubs do not fit the cave')
    for kind, va, want, _ in SITES:
        got = struct.unpack_from('<II', data, va - BASE) if kind == 'adrp_add' else struct.unpack_from('<I', data, va - BASE)[0]
        if got != want:
            have = ' '.join('%08x' % w for w in got) if kind == 'adrp_add' else '%08x' % got
            raise Refused('%#x: words %s, not the expected ones' % (va, have))
    return cmds, segs


def add_starts(data, cmds, segs, addrs):
    """DATA (a bytearray) with ADDRS appended to LC_FUNCTION_STARTS; the blob grows by GROW bytes and everything in
    __LINKEDIT after it moves by GROW (every offset that points there with it). Refused on any layout it does not
    know."""
    fs = [(at, size) for cmd, at, size in cmds if cmd == LC_FUNCTION_STARTS]
    if len(fs) != 1:
        raise Refused('not one LC_FUNCTION_STARTS')
    off, size = struct.unpack_from('<II', data, fs[0][0] + 8)
    starts, term = function_starts(data, off, size)
    if any(data[term:off + size]):
        raise Refused('LC_FUNCTION_STARTS padding is not zero')
    if not starts or starts[-1] >= addrs[0] or sorted(addrs) != addrs:
        raise Refused('the stubs do not come after every listed function')
    blob = bytearray(data[off:term])
    last = starts[-1]
    for a in addrs:
        blob += enc_uleb(a - last)
        last = a
    blob += b'\0'
    if len(blob) > size + GROW:
        raise Refused('the new function starts do not fit %d more bytes' % GROW)
    blob += bytes(size + GROW - len(blob))
    end = off + size
    link = segs.get('__LINKEDIT')
    if not link or not link[2] <= off or link[2] + link[3] != len(data):
        raise Refused('__LINKEDIT is not the last segment, holding LC_FUNCTION_STARTS')

    def moved(value):
        return value + GROW if value >= end else value

    for cmd, at, csize in cmds:
        if cmd in LINKEDIT_DATA:
            dataoff, datasize = struct.unpack_from('<II', data, at + 8)
            if cmd == LC_FUNCTION_STARTS:
                struct.pack_into('<I', data, at + 12, size + GROW)
            elif off < dataoff + datasize and dataoff < end or (off < dataoff < end):
                raise Refused('load command %#x overlaps the function starts' % cmd)
            else:
                struct.pack_into('<I', data, at + 8, moved(dataoff))
        elif cmd == LC_SYMTAB:
            symoff, nsyms, stroff, strsize = struct.unpack_from('<IIII', data, at + 8)
            struct.pack_into('<II', data, at + 8, moved(symoff), nsyms)
            struct.pack_into('<I', data, at + 16, moved(stroff))
        elif cmd == LC_DYSYMTAB:
            for field in (32, 40, 48, 56, 64, 72):   # tocoff, modtaboff, extrefsymoff, indirectsymoff, extreloff, locreloff
                value, count = struct.unpack_from('<II', data, at + field)
                if count:
                    struct.pack_into('<I', data, at + field, moved(value))
        elif cmd == LC_SEGMENT_64:
            name = data[at + 8:at + 24].rstrip(b'\0')
            if name == b'__LINKEDIT':
                vmsize, fileoff, filesize = struct.unpack_from('<QQQ', data, at + 32)
                filesize += GROW
                struct.pack_into('<QQQ', data, at + 32, max(vmsize, (filesize + 0x3fff) & ~0x3fff), fileoff, filesize)
        elif cmd not in NO_OFFSETS:
            raise Refused('load command %#x is not one this knows' % cmd)
    return data[:off] + blob + data[end:]


def patch(slice_bytes):
    """The patched slice (unsigned: its old signature is stale and moved with __LINKEDIT) and the stubs' addresses."""
    data = bytearray(slice_bytes)
    cmds, segs = check(data)
    stubs, code = {}, bytearray()
    for name, step, selfreg, modreg, tag in STEPS:
        stubs[name] = CAVE + len(code)
        code += stub(stubs[name], step, selfreg, modreg, tag)
    data[CAVE - BASE:CAVE - BASE + len(code)] = code
    for kind, va, _, name in SITES:
        to = stubs[name]
        if kind == 'adrp_add':
            struct.pack_into('<II', data, va - BASE, adrp(16, va, to), add_imm(16, 16, to & 0xfff))
        else:
            struct.pack_into('<I', data, va - BASE, b26(0x94000000 if kind == 'bl' else 0x14000000, va, to))
    data = add_starts(data, cmds, segs, [stubs[name] for name, *_ in STEPS])
    return bytes(data), stubs


def main(argv):
    if len(argv) != 3:
        sys.exit(__doc__)
    try:
        out, stubs = patch(open(argv[1], 'rb').read())
    except Refused as e:
        sys.exit('ccguard: refused: %s' % e)
    with open(argv[2], 'wb') as f:
        f.write(out)
    for name, a in stubs.items():
        print('%-14s stub %#x' % (name, a))


if __name__ == '__main__':
    main(sys.argv)
