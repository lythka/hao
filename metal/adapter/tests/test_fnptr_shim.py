"""metal-adapter: the shim's half of function pointers (src/fnptr.m) on the fake HD 4000 driver.
python3.14 -I -B -m unittest discover -s metal/adapter/tests -k FnptrShim

The installed shim admits and attaches the fake driver (tests/admission_kit.py); tests/fnptr_shim_probe.m stores a
compiler output with the stand-in's names trailer on a compute pipeline and checks handles, tables and the device's
answers:
  - supportsFunctionPointers YES only when the device's compiler is OCLP's 3802 (the stand-in lowers it), the
    driver's own answer otherwise; supportsFunctionPointersFromRender always the driver's own (render stages are not
    claimed: no lowered render stage has run anywhere);
  - handles: the request's order (1, 2, 3), nil for a function the stage does not link;
  - a table of N entries: words [N, 0...]; setFunction: writes the handle's index, nil writes 0 (the null function),
    a second set at an index replaces it, an index past the end changes nothing; setFunctions:withRange: the same per
    entry, a range running past the end stops there; its resource ID is the buffer's GPU address;
  - the compute encoder binds a table as the buffer at its index (a range with a nil: nil there);
  - no buffer, or a buffer whose contents are NULL: no table (nil, the buffer released), never a plain buffer."""
import json
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
KIT = runpy.run_path(str(HERE / 'admission_kit.py'))
INST = runpy.run_path(str(HERE / 'test_installed.py'))


@unittest.skipUnless(INST['have_clang']() and INST['rosetta'](), 'needs Xcode and Rosetta')
class FnptrShim(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        cls.driver = KIT['build_driver'](cls.tmp, KIT['HD4000'])
        ivars = KIT['ivars_inc'](cls.tmp / 'ivars-test.inc', {0: KIT['ABI']['macho_uuid'](cls.driver)})
        cls.shim = KIT['build_shim'](cls.tmp, 'shim', KIT['host_metal_uuid'](cls.tmp), ivars)
        cls.probe = cls.tmp / 'probe'
        subprocess.run(KIT['CC'] + ['-fobjc-arc', str(HERE / 'fnptr_shim_probe.m'), '-framework', 'Foundation',
                                    '-framework', 'Metal', '-o', str(cls.probe)], check=True)
        KIT['sign'](cls.probe)
        cls.on = cls.run_probe(FAKE_BUFFERS='1', FAKE_LLVM='3802')

    @classmethod
    def run_probe(cls, **env):
        r = subprocess.run(['/usr/bin/env', *[f'{k}={v}' for k, v in env.items()], str(cls.probe), str(cls.shim),
                            str(cls.driver)], capture_output=True, text=True, timeout=120)
        assert r.returncode == 0, r.stderr[-3000:]
        return json.loads(r.stdout)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def test_device_answers(self):
        self.assertEqual((self.on['supportsFunctionPointers'], self.on['supportsFunctionPointersFromRender']), (1, 0))
        other = self.run_probe(FAKE_BUFFERS='1', FAKE_LLVM='3902')     # not the 3802 route: the driver's (27's) answers
        self.assertEqual((other['supportsFunctionPointers'], other['supportsFunctionPointersFromRender']), (0, 0))

    def test_handles(self):
        self.assertEqual(self.on['handles'], [1, 2, 3])
        self.assertEqual(self.on['unlinked'], 'nil')

    def test_table_updates(self):
        on = self.on
        self.assertEqual((on['table'], on['is_table']), ('table', 1))
        self.assertEqual(on['fresh'], [4, 0, 0, 0, 0])
        self.assertEqual(on['set'], [4, 3, 2, 0, 0])
        self.assertEqual(on['null_rebind'], [4, 1, 0, 0, 0])
        self.assertEqual(on['range'], [4, 1, 2, 0, 3])
        self.assertEqual(on['range_past_end'], [4, 1, 2, 0, 1])
        self.assertEqual(on['resource_id'], 0x10000)

    def test_bound_as_buffers(self):
        self.assertEqual(self.on['bound'].splitlines(), ['setBuffer:offset:atIndex: 0 5', 'setBuffer:offset:atIndex: 0 6',
                                                         'setBuffer:offset:atIndex: 0 7'])

    def test_no_table_without_a_buffer(self):
        for env in ({}, {'FAKE_BUFFERS': 'nocontents'}):
            r = self.run_probe(FAKE_LLVM='3802', **env)
            self.assertEqual(r['table'], 'nil', env)
        self.assertIn('buffer dealloc', self.run_probe(FAKE_LLVM='3802', FAKE_BUFFERS='nocontents')['log'])


if __name__ == '__main__':
    unittest.main()
