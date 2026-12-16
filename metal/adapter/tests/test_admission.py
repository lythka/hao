"""metal-adapter: device admission in the installed shim (src/shim.c hao_device_admission, src/selectors.m device_init).
python3.14 -I -B -m unittest discover -s metal/adapter/tests -k Admission

A managed driver (an importer of the shim's table, by its image's path) gets a device only when every fact the shim
holds about it is true at that device's creation; otherwise its initializer returns nil, the object it was handed is
released once (its own dealloc runs), nothing of the shim is attached to the driver's classes, and one diagnostic is
written. Devices of 27's own class and of images at no importer's path are left alone.

Installed build, no display: the shim (HAO_METAL27_INSTALLED) and fake driver images (tests/selectors_fake_driver.m,
each in a bundle folder named like an importer of a test table: the real src/ivars.inc plus fake importers) loaded under
Rosetta into tests/admission_probe.m, which makes two devices of the driver and one of 27's MTLIOAccelDevice, each with
port 0 (27's own initializer then fails to open the port, as for any device it cannot open: an admitted device is nil
too, but the shim's selectors are on its classes and no refusal is written). Negative cases: the process's Metal is
not a pinned build's (a shim pinned to another UUID); an importer whose Metal superclass, or whose bound ivar, this
Metal lacks; an ivar offset the driver binds that is not the runtime's; an importer whose donor's descriptor tables are
not in the shim; a plugin image that is not the pinned one (another UUID); a library the driver loads weakly that is
not loaded. On this host's own x86_64 Metal always; with METAL_ADAPTER_INSTALLED_26C62 (and _26B131) set to a
`make.py installed` OUT, the same cases on that build's cut Metal27 (its own ivar layout and descriptor tables), the
test shim taking the installed one's place as Metal27's re-exported libHaoMetal.dylib."""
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
ZERO = '00000000-0000-0000-0000-000000000000'
# fake importers (bits 10..15) for the negative cases, each with its own bundle folder name
EXTRA = '''
IMPORTER(10, "/HaoTestNoSuperMTLDriver.bundle/", "HaoTestNoSuper", "306.3.5")
IMPORTER(11, "/HaoTestNoIvarMTLDriver.bundle/", "HaoTestNoIvar", "306.3.5")
IMPORTER(12, "/HaoTestOffsetMTLDriver.bundle/", "HaoTestOffset", "306.3.5")
IMPORTER(13, "/HaoTestNoDonorMTLDriver.bundle/", "HaoTestNoDonor", "0.0")
IMPORTER(14, "/HaoTestWrongPluginMTLDriver.bundle/", "HaoTestWrongPlugin", "306.3.5")
IMPORTER(15, "/HaoTestWeakMTLDriver.bundle/", "HaoTestWeak", "306.3.5")
IVAR(1001, MTLIOAccelDevice, _haoNoSuchIvar, "_OBJC_IVAR_$_MTLIOAccelDevice._haoNoSuchIvar", 0x800)
IVAR(1002, MTLIOAccelDevice, _acceleratorPort, "_OBJC_IVAR_$_HaoTestOffset._acceleratorPort", 0x1000)
SUPER(HaoNoSuchMetalClass, 0x400)
PLUGIN(14, "00000000-0000-0000-0000-000000000000")
'''
CORRUPT = 'OBJC_IVAR_$_HaoTestOffset._acceleratorPort'
CASES = {   # case: (bundle, reason in the diagnostic)
    'superclass': ('HaoTestNoSuperMTLDriver', 'binds ivars or subclasses classes this Metal lacks'),
    'ivar': ('HaoTestNoIvarMTLDriver', 'binds ivars or subclasses classes this Metal lacks'),
    'offset': ('HaoTestOffsetMTLDriver', 'binds ivar MTLIOAccelDevice._acceleratorPort at offset'),
    'donor': ('HaoTestNoDonorMTLDriver', 'is built against a Metal whose descriptor tables this shim lacks'),
    'plugin': ('HaoTestWrongPluginMTLDriver', 'is not the pinned plugin (uuid '),
    'weak': ('HaoTestWeakMTLDriver', 'weakly loads '),
}


class AdmissionBase:
    build = None     # None: this host's Metal

    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        cls.target = KIT['Target'](cls.tmp, cls.build, KIT['installed_outs']().get(cls.build) if cls.build else None)
        present = KIT['weak_lib'](cls.tmp, 'libhao-test-present.dylib')
        missing = KIT['weak_lib'](cls.tmp, 'libhao-test-missing.dylib')
        cls.good = KIT['build_driver'](cls.tmp, KIT['HD4000'], weak=present)
        weak = KIT['build_driver'](cls.tmp, 'HaoTestWeakMTLDriver', weak=missing)
        missing.unlink()                                 # the weak library the driver names is gone
        uuid = ABI_UUID(cls.good)
        cls.drivers = {c: KIT['copy_driver'](cls.tmp, cls.good, b) for c, (b, _) in CASES.items() if c != 'weak'}
        cls.drivers['weak'] = weak
        cls.drivers['unrelated'] = KIT['copy_driver'](cls.tmp, cls.good, 'OtherVendorMTLDriver')
        ivars = KIT['ivars_inc'](cls.tmp / 'ivars-test.inc', {0: uuid, 15: ABI_UUID(weak)}, EXTRA)
        cls.shim = KIT['build_shim'](cls.tmp, 'shim', cls.target.uuid, ivars, cls.target.layouts)
        cls.foreign = KIT['build_shim'](cls.tmp, 'shim-foreign', ZERO, ivars, cls.target.layouts)
        cls.probe = cls.tmp / 'admission_probe'
        subprocess.run(KIT['CC'] + [str(HERE / 'admission_probe.m'), '-framework', 'Foundation', '-framework', 'Metal',
                                    '-o', str(cls.probe)], check=True)
        KIT['sign'](cls.probe)
        cls.runs = {}

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def run_probe(self, driver, shim=None, *extra):
        key = (str(driver), str(shim), extra)
        if key not in self.runs:
            env, path = self.target.env(shim or self.shim)
            r = subprocess.run(['/usr/bin/env', 'HAO_SHIM_LOG=1', *[f'{k}={v}' for k, v in env.items()], str(self.probe),
                                str(path), str(driver), *extra], capture_output=True, text=True, timeout=120)
            self.assertEqual(r.returncode, 0, r.stderr[-3000:])
            refusals = [l for l in r.stderr.splitlines() if l.startswith('[shim] REFUSE: no device of')]
            self.runs[key] = (json.loads(r.stdout), refusals, r.stderr)
        return self.runs[key]

    def assert_refused(self, out, refusals, why):
        self.assertEqual(len(refusals), 1, refusals)                       # one diagnostic for both devices
        self.assertIn(why, refusals[0])
        for d in out['devices']:
            # the driver's own initializer ran, saw nil from super, and the object was released exactly once
            self.assertEqual(d, {'device': 'nil', 'driver_init': 1, 'super': 'nil', 'dealloc': 1})
        self.assertFalse(out['attached'])
        self.assertEqual(out['apple'], 'nil')

    def test_admitted(self):
        out, refusals, err = self.run_probe(self.good)
        self.assertEqual(refusals, [], err[-2000:])
        self.assertTrue(out['attached'])
        for d in out['devices']:   # 27's own initializer cannot open port 0: nil, released by 27 (the driver's dealloc)
            self.assertEqual(d, {'device': 'nil', 'driver_init': 1, 'super': 'nil', 'dealloc': 1})

    def test_unrelated_and_apple_devices_left_alone(self):
        out, refusals, err = self.run_probe(self.drivers['unrelated'])
        self.assertEqual(refusals, [])
        self.assertFalse(out['attached'])
        self.assertEqual(out['apple'], 'nil')
        self.assertEqual(out['devices'][0]['dealloc'], 1)

    def test_metal_not_pinned(self):
        out, refusals, err = self.run_probe(self.good, self.foreign)
        self.assert_refused(out, refusals, "the loaded Metal is not a pinned build's Metal27")
        # and an unrelated driver in such a process is still left alone
        out, refusals, _ = self.run_probe(self.drivers['unrelated'], self.foreign)
        self.assertEqual(refusals, [])

    def test_superclass_missing(self):
        self.assert_refused(*self.run_probe(self.drivers['superclass'])[:2], CASES['superclass'][1])

    def test_ivar_missing(self):
        self.assert_refused(*self.run_probe(self.drivers['ivar'])[:2], CASES['ivar'][1])

    def test_ivar_offset_wrong(self):
        out, refusals, _ = self.run_probe(self.drivers['offset'])
        self.assertEqual(refusals, [])                  # as filled at load: admitted
        self.assertTrue(out['attached'])
        self.assert_refused(*self.run_probe(self.drivers['offset'], None, CORRUPT)[:2], CASES['offset'][1])

    def test_donor_tables_missing(self):
        self.assert_refused(*self.run_probe(self.drivers['donor'])[:2], CASES['donor'][1])

    def test_wrong_plugin(self):
        self.assert_refused(*self.run_probe(self.drivers['plugin'])[:2], CASES['plugin'][1])
        # the real table pins OCLP's 11.7.10 driver: the fake at its path is another plugin
        real = KIT['build_shim'](self.tmp, 'shim-real', self.target.uuid, KIT['ivars_inc'](self.tmp / 'ivars-real.inc'),
                                 self.target.layouts)
        out, refusals, _ = self.run_probe(self.good, real)
        self.assert_refused(out, refusals, 'is not the pinned plugin (uuid ')
        self.assertIn('pinned D5CE0008-CAE6-34E9-90E3-7F28F989A2CB', refusals[0])

    def test_weak_library_missing(self):
        out, refusals, _ = self.run_probe(self.drivers['weak'])
        self.assert_refused(out, refusals, 'weakly loads ')
        self.assertIn('libhao-test-missing.dylib, which is not loaded', refusals[0])


def ABI_UUID(path):
    return KIT['ABI']['macho_uuid'](path)


@unittest.skipUnless(INST['have_clang']() and INST['rosetta'](), 'needs Xcode and Rosetta')
class AdmissionHost(AdmissionBase, unittest.TestCase):
    build = None


@unittest.skipUnless(INST['have_clang']() and INST['rosetta']() and '26C62' in KIT['installed_outs'](),
                     'set METAL_ADAPTER_INSTALLED_26C62 to a make.py installed OUT for 26C62')
class Admission26C62(AdmissionBase, unittest.TestCase):
    build = '26C62'


@unittest.skipUnless(INST['have_clang']() and INST['rosetta']() and '26B131' in KIT['installed_outs'](),
                     'set METAL_ADAPTER_INSTALLED_26B131 to a make.py installed OUT for 26B131')
class Admission26B131(AdmissionBase, unittest.TestCase):
    build = '26B131'


if __name__ == '__main__':
    unittest.main()
