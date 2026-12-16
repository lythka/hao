"""metal-adapter: the installed probe of the device-side shims a driver loads weakly (tests/devshims_probe.m).
python3.14 -I -B -m unittest discover -s metal/adapter/tests -k Devshims

On the installed HD 4000 system (copy the probe there and run it as the logged-in user):
  devshims_probe > out.json
reports, for each library the driver image loads weakly (the pack's libargbuf, libmetal-framebuffer and
libhd4000-planes), whether it is loaded, the image path dyld loaded, its UUID, version and file sha256 (to compare with
the pack's manifest), and the image answering the selector the shim is known by; then three functional checks on the
default device: an argument buffer read and written by a kernel, a fragment function reading its colour attachment, and
plane 1 of a two-plane IOSurface with another row pitch read through a texture.

Here: the functional checks on this host's own GPU (the control: Metal's own answers, no shim), and the driver section
on a fake driver image (tests/selectors_fake_driver.m) loading three fake shims weakly, each answering its selector
with a block as the real ones do, one of them missing."""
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
SHIMS = {'libargbuf.dylib': 'newIndirectArgumentEncoderWithLayout:',
         'libmetal-framebuffer.dylib': 'newRenderPipelineStateWithDescriptor:options:reflection:error:',
         'libhd4000-planes.dylib': 'newTextureWithDescriptor:iosurface:plane:'}
FAKE_SHIM = r'''
#import <Foundation/Foundation.h>
#import <objc/runtime.h>
__attribute__((constructor)) static void init(void) {
  Class c = objc_getClass("FakeIGAccelDevice");
  if (c) class_replaceMethod(c, sel_registerName(SELNAME), imp_implementationWithBlock(^id(id s) { (void)s; return nil; }), "@@:@");
}
'''


@unittest.skipUnless(INST['have_clang']() and INST['rosetta'](), 'needs Xcode and Rosetta')
class Devshims(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        cls.probe = cls.tmp / 'devshims_probe'
        subprocess.run(KIT['CC'] + ['-fobjc-arc', str(HERE / 'devshims_probe.m'), '-framework', 'Foundation', '-framework',
                                    'Metal', '-framework', 'IOSurface', '-o', str(cls.probe)], check=True)
        (cls.tmp / 'shim.m').write_text(FAKE_SHIM)
        libs = cls.tmp / 'libs'
        libs.mkdir()
        for leaf, sel in SHIMS.items():
            subprocess.run(KIT['CC'] + ['-fobjc-arc', '-dynamiclib', f'-DSELNAME="{sel}"', '-install_name', str(libs / leaf),
                                        str(cls.tmp / 'shim.m'), '-framework', 'Foundation', '-o', str(libs / leaf)], check=True)
        d = cls.tmp / f'{KIT["HD4000"]}.bundle/Contents/MacOS'
        d.mkdir(parents=True)
        cls.driver = d / KIT['HD4000']
        subprocess.run(KIT['CC'] + ['-dynamiclib', '-install_name', f'@loader_path/{KIT["HD4000"]}',
                                    str(HERE / 'selectors_fake_driver.m'), '-framework', 'Foundation', '-framework', 'Metal',
                                    *(f'-Wl,-weak_library,{libs / leaf}' for leaf in SHIMS), '-o', str(cls.driver)], check=True)
        KIT['sign'](cls.probe, cls.driver, *(libs / leaf for leaf in SHIMS))
        (libs / 'libhd4000-planes.dylib').unlink()          # one shim missing
        cls.libs = libs

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def run_probe(self, *args):
        r = subprocess.run([str(self.probe), *args], capture_output=True, text=True, timeout=300)
        self.assertEqual(r.returncode, 0, r.stderr[-2000:])
        return json.loads(r.stdout)

    def test_driver_weak_shims(self):
        out = self.run_probe('--load', str(self.driver), '--class', 'FakeIGAccelDevice')
        weak = {Path(w['name']).name: w for w in out['driver']['weak']}
        self.assertEqual(set(weak), set(SHIMS))
        for leaf in ('libargbuf.dylib', 'libmetal-framebuffer.dylib'):
            w = weak[leaf]
            self.assertTrue(w['loaded'])
            self.assertEqual(Path(w['path']).resolve(), (self.libs / leaf).resolve())
            self.assertEqual(w['selector'], SHIMS[leaf])
            self.assertTrue(w['answered_by_it'], w)                       # a block IMP, attributed to its image
            self.assertEqual(w['sha256'], KIT['MAKE']['sha'](self.libs / leaf))
            self.assertRegex(w['uuid'], r'^[0-9A-F-]{36}$')
        planes = weak['libhd4000-planes.dylib']
        self.assertFalse(planes['loaded'])
        self.assertFalse(planes['answered_by_it'])

    def test_functional_on_this_gpu(self):
        out = self.run_probe()
        f = out['functional']
        self.assertEqual(f['argbuf']['result'], 'PASS', f['argbuf'])
        self.assertEqual(f['framebuffer']['result'], 'PASS', f['framebuffer'])
        self.assertEqual(f['plane']['result'], 'PASS', f['plane'])
        self.assertNotEqual(f['plane']['rows'][0], f['plane']['rows'][1])   # the planes' pitches differ


if __name__ == '__main__':
    unittest.main()
