"""metal-adapter: the stand-in binds 3802's dlsym import to the shader repair library's compat_dlsym (attach_compat),
so compat's repairs run in process as they did in OCLP's MTLCompilerService. Native fakes stand in for 3802 and the
library; nothing of Apple's is loaded. Needs Xcode (clang).
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests -k compat"""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent

FAKE3802 = r'''
#include <dlfcn.h>
void *MTLCodeGenServiceCreate(void) { return (void *)1; }
void *fake_resolve(const char *name) { return dlsym(RTLD_DEFAULT, name); }
'''
FAKECOMPAT = r'''
#include <dlfcn.h>
#include <string.h>
int compat_marker;
void *compat_dlsym(void *h, const char *name) {
  if (!strcmp(name, "MTLCompilerBuildRequestWithOptions")) return &compat_marker;
  return dlsym(h, name);
}
'''


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


@unittest.skipUnless(have_clang(), 'needs Xcode')
class CompatAttach(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        for name, src in (('fake3802', FAKE3802), ('fakecompat', FAKECOMPAT)):
            (cls.tmp / f'{name}.c').write_text(src)
            subprocess.run(['xcrun', 'clang', '-dynamiclib', '-O1', str(cls.tmp / f'{name}.c'),
                            '-o', str(cls.tmp / f'{name}.dylib')], check=True)
        cls.h = cls.tmp / 'harness'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', str(HERE / 'standin_harness.c'),
                        '-o', str(cls.h)], check=True)
        for f in ('fake3802.dylib', 'fakecompat.dylib', 'harness'):
            subprocess.run(['codesign', '-f', '-s', '-', str(cls.tmp / f)], check=True, capture_output=True)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def attach(self, compat):
        out = self.tmp / 'out'
        if out.exists():
            out.unlink()
        env = {**os.environ, 'HAO_MTLCOMPILER_3802': str(self.tmp / 'fake3802.dylib'), 'HAO_METAL_COMPAT': compat}
        r = subprocess.run([str(self.h), 'compat', str(self.tmp / 'fake3802.dylib'), str(out)],
                           capture_output=True, text=True, env=env)
        self.assertEqual(r.returncode, 0, r.stderr)
        return out.read_text(), r.stderr

    def test_plugin_entry_goes_through_compat(self):
        result, err = self.attach(str(self.tmp / 'fakecompat.dylib'))
        self.assertEqual(result, 'bound', err)
        self.assertIn('bound to 1 dlsym import(s) of 3802', err)

    def test_off_leaves_3802_alone(self):
        self.assertEqual(self.attach('0')[0], 'unbound')

    def test_missing_library_is_not_fatal(self):
        result, err = self.attach(str(self.tmp / 'absent.dylib'))
        self.assertEqual(result, 'unbound')
        self.assertIn('[standin] compat:', err)


if __name__ == '__main__':
    unittest.main()
