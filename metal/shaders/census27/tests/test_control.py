"""control.py without Apple files: the driver's weak load commands and the release pins it reads. Run:
python3.14 -I -B -m unittest discover -s metal/shaders/census27/tests"""
import importlib.util
from pathlib import Path
import struct
import unittest

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('control', HERE.parent / 'control.py')
control = importlib.util.module_from_spec(spec); spec.loader.exec_module(control)


def image():
    """a thin x86_64 Mach-O: one LC_SEGMENT_64 with one section whose content starts at 0x1000"""
    section = b'__text'.ljust(16, b'\0') + b'__TEXT'.ljust(16, b'\0') + struct.pack('<QQIIIIIIII', 0, 16, 0x1000, 0, 0, 0, 0, 0, 0, 0)
    seg = struct.pack('<II', 0x19, 72 + 80) + b'__TEXT'.ljust(16, b'\0') + struct.pack('<QQQQiiII', 0, 0x2000, 0, 0x2000, 5, 5, 1, 0)
    cmds = seg + section
    header = struct.pack('<IiiIIIII', 0xFEEDFACF, 0x01000007, 3, 6, 1, len(cmds), 0, 0)
    return (header + cmds).ljust(0x1010, b'\0')


class WeakLoads(unittest.TestCase):
    def test_appends_in_order(self):
        data = image()
        for p in control.WEAK:
            data = control.add_weak_dylib(data, p)
        ncmds, size = struct.unpack_from('<II', data, 16)
        self.assertEqual(ncmds, 4)
        at, found = 32, []
        for _ in range(ncmds):
            cmd, csize = struct.unpack_from('<II', data, at)
            if cmd == 0x80000018:
                self.assertEqual(struct.unpack_from('<IIII', data, at + 8), (24, 2, 0, 0))   # name offset, timestamp 2, versions 0
                found.append(data[at + 24:at + csize].split(b'\0')[0].decode())
            at += csize
        self.assertEqual(found, control.WEAK)
        self.assertEqual(at, 32 + size)
        with self.assertRaises(SystemExit):
            control.add_weak_dylib(data, control.WEAK[0])

    def test_refuses_without_room(self):
        with self.assertRaises(SystemExit):
            control.add_weak_dylib(image(), '/usr/lib/' + 'x' * 5000)   # past the first section's content


class Pins(unittest.TestCase):
    def test_rows_resolve_to_the_store(self):
        repo = HERE.parents[3]
        for row in ('oclp_hardware', 'metal_quad_runtime_golden_gate', 'metal_compiler_compat', 'metalold_selectors',
                    'metal_framebuffer', 'metal_argbuf'):
            digest, path = control.pin(repo, row)
            self.assertRegex(digest, '^[0-9a-f]{64}$')
            self.assertTrue(path.startswith('artifacts/'), path)


if __name__ == '__main__':
    unittest.main()
