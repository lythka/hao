"""ccguard.py (the guards and their function starts) and cc_guards.py (the program the image installs), on a synthetic
arm64e slice laid out as ControlCenter's: the stubs, the redirected call sites, the function starts and the moved
__LINKEDIT, and every refusal. The stub words are checked against STUB_ASM assembled again where Xcode is present.
python3.14 -I -B -m unittest discover -s patches/golden-gate-control-center-guards/tests

With real inputs (never committed): CONTROL_CENTER_ORIGINAL (26B131's ControlCenter), CONTROL_CENTER_EMBEDDED (the
same as hao-runtime's payload embedded it) and CONTROL_CENTER_CONTENTS (its bundle's Contents folder) make the program
twice and check it; CONTROL_CENTER_REFERENCE (optional) is a file to compare it with byte for byte, e.g. the output of
hao-runtime's tools/hao-embed on the guarded arm slices."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import sys
import tempfile
import unittest

PATCH = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(PATCH/'src'))
import ccguard as G      # noqa: E402
import cc_guards as C    # noqa: E402

TEXT_START = 0x1000049c0                       # __text as in the original
FS_LAST = 0x1006ad3fc                          # the last function the original lists


def uleb(v):
    return G.enc_uleb(v)


def synthetic(uuid=G.UUID, extra_cmd=None):
    """A thin arm64e MH_EXECUTE laid out as ControlCenter's slice where ccguard looks: __TEXT to 0x850000 with
    __text and __eh_frame, the expected words at the call sites, a zero cave, then __LINKEDIT holding function
    starts, an empty data-in-code, a symbol table, strings and a stand-in signature."""
    text = bytearray(G.TEXT_END - G.BASE)
    for kind, va, want, _ in G.SITES:
        if kind == 'adrp_add':
            struct.pack_into('<II', text, va - G.BASE, *want)
        else:
            struct.pack_into('<I', text, va - G.BASE, want)
    starts = [TEXT_START, 0x1002dc930, 0x1002dc9e0, 0x1002dcb58, 0x1002dcc08, 0x1002dccb8, 0x1002dce00, FS_LAST]
    fs, last = bytearray(), G.BASE
    for a in starts:
        fs += uleb(a - last)
        last = a
    fs += b'\0'
    fs += bytes(-len(fs) % 8)
    symtab, strings, sig = bytes(range(32)) * 2, b'\0_main\0' + bytes(9), b'\xfa\xde\x0c\xc0' + bytes(60)
    link_off = len(text)
    fs_off = link_off
    sym_off = fs_off + len(fs)
    str_off = sym_off + len(symtab)
    sig_off = (str_off + len(strings) + 15) & ~15
    linkedit = bytearray(fs) + symtab + strings + bytes(sig_off - str_off - len(strings)) + sig
    cmds = []

    def seg(name, vmaddr, vmsize, fileoff, filesize, prot, sects):
        body = struct.pack('<16sQQQQiiII', name, vmaddr, vmsize, fileoff, filesize, prot, prot, len(sects), 0)
        for sname, addr, size in sects:
            body += struct.pack('<16s16sQQIIIIIIII', sname, name, addr, size, addr - G.BASE, 2, 0, 0, 0, 0, 0, 0)
        return struct.pack('<II', 0x19, 8 + len(body)) + body
    eh = G.EH_FRAME_END - 0x16414
    cmds.append(seg(b'__TEXT', G.BASE, G.TEXT_END - G.BASE, 0, len(text), 5,
                    [(b'__text', TEXT_START, 0x6a8a6c), (b'__eh_frame', eh, 0x16414)]))
    cmds.append(seg(b'__LINKEDIT', G.TEXT_END, 0x4000, link_off, len(linkedit), 1, []))
    cmds.append(struct.pack('<II16s', 0x1b, 24, bytes.fromhex(uuid)))
    cmds.append(struct.pack('<IIII', 0x26, 16, fs_off, len(fs)))
    cmds.append(struct.pack('<IIII', 0x29, 16, sym_off, 0))
    cmds.append(struct.pack('<IIIIII', 0x2, 24, sym_off, len(symtab) // 16, str_off, len(strings)))
    dysym = [0] * 18
    dysym[12], dysym[13] = sym_off + 16, 2                     # indirectsymoff, nindirectsyms
    cmds.append(struct.pack('<II18I', 0xb, 80, *dysym))
    if extra_cmd:
        cmds.append(extra_cmd)
    cmds.append(struct.pack('<IIII', 0x1d, 16, sig_off, len(sig)))
    body = b''.join(cmds)
    header = struct.pack('<IiIIIIII', 0xfeedfacf, 0x0100000c, 0x80000002, 2, len(cmds), len(body), 0, 0)
    text[:len(header) + len(body)] = header + body
    return bytes(text + linkedit), dict(fs_off=fs_off, fs_size=len(fs), sym_off=sym_off, str_off=str_off,
                                         sig_off=sig_off, tail=bytes(linkedit[len(fs):]))


def branch_target(word, pc):
    imm = word & 0x3ffffff
    if imm & (1 << 25):
        imm -= 1 << 26
    return pc + 4 * imm


def adrp_add_target(w0, w1, pc):
    imm = ((w0 >> 29) & 3) | (((w0 >> 5) & 0x7ffff) << 2)
    if imm & (1 << 20):
        imm -= 1 << 21
    return ((pc >> 12) + imm << 12) + ((w1 >> 10) & 0xfff)


class Guards(unittest.TestCase):
    def setUp(self):
        self.data, self.layout = synthetic()
        self.out, self.stubs = G.patch(self.data)

    def cmd(self, data, which):
        return [at for cmd, at, _ in G.commands(data) if cmd == which][0]

    def test_six_stubs_in_the_cave_and_every_site_goes_to_its_stub(self):
        self.assertEqual(list(self.stubs.values()), [G.CAVE + G.STUB_SIZE * k for k in range(6)])
        steps = {name: step for name, step, *_ in G.STEPS}
        for kind, va, _, name in G.SITES:
            if kind == 'adrp_add':
                w0, w1 = struct.unpack_from('<II', self.out, va - G.BASE)
                self.assertEqual(adrp_add_target(w0, w1, va), self.stubs[name], name)
            else:
                w = struct.unpack_from('<I', self.out, va - G.BASE)[0]
                self.assertEqual(w >> 26, 0x25 if kind == 'bl' else 0x05, name)
                self.assertEqual(branch_target(w, va), self.stubs[name], name)
        for name, at in self.stubs.items():           # each stub's last branch is its step, its calls the getter and release
            words = struct.unpack_from('<%dI' % (G.STUB_SIZE // 4), self.out, at - G.BASE)
            self.assertEqual(words[0], 0xd503237f)    # pacibsp
            self.assertEqual(branch_target(words[14], at + 56), G.GETTER)
            self.assertEqual(branch_target(words[26], at + 104), G.RELEASE)
            self.assertEqual(branch_target(words[40], at + 160), steps[name])
            self.assertEqual(words[41], 0xd65f03c0)   # ret

    def test_only_the_cave_and_the_sites_change_in_text(self):
        lc = 32 + struct.unpack_from('<I', self.data, 20)[0]
        changed = [i for i in range(lc, G.TEXT_END - G.BASE) if self.out[i] != self.data[i]]
        allowed = set(range(G.CAVE - G.BASE, G.CAVE - G.BASE + 6 * G.STUB_SIZE))
        for kind, va, _, _ in G.SITES:
            allowed |= set(range(va - G.BASE, va - G.BASE + (8 if kind == 'adrp_add' else 4)))
        self.assertTrue(set(changed) <= allowed)

    def test_function_starts_list_the_stubs_and_linkedit_moves(self):
        fs = self.cmd(self.out, 0x26)
        off, size = struct.unpack_from('<II', self.out, fs + 8)
        self.assertEqual((off, size), (self.layout['fs_off'], self.layout['fs_size'] + G.GROW))
        starts, _ = G.function_starts(self.out, off, size)
        self.assertEqual(starts[-6:], sorted(self.stubs.values()))
        self.assertEqual(starts[-7], FS_LAST)
        self.assertEqual(self.out[off + size:], self.layout['tail'])
        symtab = self.cmd(self.out, 0x2)
        self.assertEqual(struct.unpack_from('<I', self.out, symtab + 8)[0], self.layout['sym_off'] + G.GROW)
        self.assertEqual(struct.unpack_from('<I', self.out, symtab + 16)[0], self.layout['str_off'] + G.GROW)
        self.assertEqual(struct.unpack_from('<I', self.out, self.cmd(self.out, 0xb) + 56)[0],
                         self.layout['sym_off'] + 16 + G.GROW)
        self.assertEqual(struct.unpack_from('<I', self.out, self.cmd(self.out, 0x29) + 8)[0],
                         self.layout['sym_off'] + G.GROW)
        self.assertEqual(struct.unpack_from('<I', self.out, self.cmd(self.out, 0x1d) + 8)[0],
                         self.layout['sig_off'] + G.GROW)
        self.assertEqual(len(self.out), len(self.data) + G.GROW)

    def test_refusals(self):
        with self.assertRaisesRegex(G.Refused, 'LC_UUID'):
            G.patch(synthetic(uuid='00' * 16)[0])
        for kind, va, _, _ in G.SITES:
            bad = bytearray(self.data)
            bad[va - G.BASE] ^= 1
            with self.assertRaisesRegex(G.Refused, 'expected'):
                G.patch(bytes(bad))
        bad = bytearray(self.data)
        bad[G.CAVE - G.BASE + 100] = 1
        with self.assertRaisesRegex(G.Refused, 'cave'):
            G.patch(bytes(bad))
        with self.assertRaisesRegex(G.Refused, 'not one this knows'):
            G.patch(synthetic(extra_cmd=struct.pack('<IIQQ', 0x31, 24, 0, 0))[0])
        with self.assertRaisesRegex(G.Refused, 'cave'):
            G.patch(self.out)                          # patched once already

    def test_stub_words_are_the_assembly(self):
        try:
            subprocess.run(['xcrun', '--find', 'clang'], check=True, capture_output=True)
        except (OSError, subprocess.CalledProcessError):
            self.skipTest('needs Xcode (xcrun clang) to assemble STUB_ASM')
        for name, step, selfreg, modreg, tag in G.STEPS:
            src = G.STUB_ASM.format(self='x%d' % selfreg, tag=tag,
                                    module='mov x19, x%d' % modreg if modreg is not None else 'mov x19, #0')
            src = src.replace('GETTER', '_getter').replace('RELEASE', '_release').replace('STEP', '_step')
            words = assemble(src)
            mine = struct.unpack_from('<42I', G.stub(G.CAVE, step, selfreg, modreg, tag))
            for k, (a, b) in enumerate(zip(words, mine)):
                if G.STUB_WORDS[k] in ('GETTER', 'RELEASE', 'STEP'):
                    self.assertEqual(a & 0xfc000000, b & 0xfc000000, (name, k))
                else:
                    self.assertEqual(a, b, (name, k))


def assemble(src):
    """The __text words of SRC assembled for arm64e (branches to undefined symbols keep a zero offset)."""
    with tempfile.TemporaryDirectory() as d:
        s, o = os.path.join(d, 's.s'), os.path.join(d, 's.o')
        Path(s).write_text('.text\n.p2align 2\n' + src)
        subprocess.run(['xcrun', 'clang', '-arch', 'arm64e', '-c', s, '-o', o], check=True, capture_output=True)
        obj = Path(o).read_bytes()
        n, at = struct.unpack_from('<I', obj, 16)[0], 32
        for _ in range(n):
            cmd, size = struct.unpack_from('<II', obj, at)
            if cmd == 0x19:
                for k in range(struct.unpack_from('<I', obj, at + 64)[0]):
                    sec = at + 72 + 80 * k
                    if obj[sec:sec + 16].rstrip(b'\0') == b'__text':
                        size_, off = struct.unpack_from('<QI', obj, sec + 40)
                        return struct.unpack_from('<%dI' % (size_ // 4), obj, off)
            at += size
    raise AssertionError('no __text')


class Fat(unittest.TestCase):
    def test_layout_round_trip(self):
        parts = [(C.CPU_ARM64, 0x80000002, b'a' * 20000), (C.CPU_ARM64, 0x80000003, b'b' * 100),
                 (C.CPU_X86_64, 3, b'c' * 5000)]
        data = C.fat_build(parts)
        self.assertEqual(C.fat_slices(data), parts)
        self.assertEqual(struct.unpack_from('>I', data, 8 + 8)[0], 1 << 14)
        self.assertEqual(len(data), struct.unpack_from('>I', data, 8 + 40 + 8)[0] + 5000)


class Declaration(unittest.TestCase):
    def test_the_step_writes_what_patch_json_declares(self):
        p = json.loads((PATCH/'patch.json').read_text())
        paths = {f['path'] for f in p['files']}
        self.assertEqual(paths, {C.PATH, C.RECORD})
        self.assertEqual(set(p['target_step']['writes']), paths)
        self.assertFalse(any(f['origin'].get('row') for f in p['files']))     # made on the target, never an overlay
        self.assertIn('"$H/cc_guards.py" install "$S"', (PATCH/'src/kc-hook.sh').read_text())
        self.assertEqual(p['inputs'], ['golden_gate_userspace'])
        self.assertIn('golden_gate_userspace', (PATCH/'src/read-from-share.txt').read_text().split())

    def test_native_identities_lists_the_program_with_its_arm_slice(self):
        line = [l for l in (PATCH.parent/'golden-gate-native-identities/src/programs.txt').read_text().splitlines()
                if l.startswith(C.PATH + '  ')]
        self.assertEqual(len(line), 1)
        self.assertIn('  golden-gate-control-center-guards  @arm64e  ', line[0])


def env_path(name):
    value = os.environ.get(name)
    return Path(value) if value else None


@unittest.skipUnless(env_path('CONTROL_CENTER_ORIGINAL') and env_path('CONTROL_CENTER_EMBEDDED')
                     and env_path('CONTROL_CENTER_CONTENTS'),
                     'set CONTROL_CENTER_ORIGINAL, CONTROL_CENTER_EMBEDDED and CONTROL_CENTER_CONTENTS')
class RealProgram(unittest.TestCase):
    def test_make(self):
        original = env_path('CONTROL_CENTER_ORIGINAL').read_bytes()
        embedded = env_path('CONTROL_CENTER_EMBEDDED').read_bytes()
        contents = env_path('CONTROL_CENTER_CONTENTS')
        args = (embedded, original, (contents/'Info.plist').read_bytes(),
                (contents/'_CodeSignature/CodeResources').read_bytes())
        with tempfile.TemporaryDirectory() as w1, tempfile.TemporaryDirectory() as w2:
            out, facts = C.make(*args, w1)
            again, _ = C.make(*args, w2)
        self.assertEqual(out, again)                   # the same bytes every time on one Mac
        self.assertEqual(facts['arm64e']['apple_cdhash'], '713f97c2c077480ef63e09d23d1538448524248f')
        slices = C.fat_slices(out)
        arm = slices[0][2]
        self.assertEqual(C.code_part(arm), C.code_part(G.patch(C.fat_slices(original)[0][2])[0]))
        self.assertEqual(slices[1], C.fat_slices(original)[1])
        self.assertTrue(C.already(out, original))
        reference = env_path('CONTROL_CENTER_REFERENCE')
        if reference:
            self.assertEqual(hashlib.sha256(out).hexdigest(), hashlib.sha256(reference.read_bytes()).hexdigest())


if __name__ == '__main__':
    unittest.main()
