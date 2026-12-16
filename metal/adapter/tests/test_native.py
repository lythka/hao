"""metal-adapter: the native route's service lifecycle (src/native.c), built natively from src/standin.c with a fake of
27's own MTLCompiler (tests/native_fake.c) and, for the 3802 route, a fake 3802 and 31001. No Apple binary.
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests -p test_native.py

Nothing is held while 27's compiler runs or 27's reply handler is called: the handler can make a service on another
thread and compile again on its own; devices compile at once; a service destroyed during a build (or before a late
reply) goes after it; every request gets one reply; a plugin for 27's compiler never falls back to the 3802 route."""
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


@unittest.skipUnless(have_clang(), 'needs Xcode')
class Lifecycle(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        cc = ['xcrun', 'clang', '-O1', '-Wall']
        cls.h, cls.native, cls.f3802 = cls.tmp / 'native_harness', cls.tmp / 'native.dylib', cls.tmp / 'f3802.dylib'
        subprocess.run(cc + ['-Wno-unused-function', str(HERE / 'native_harness.c'), '-o', str(cls.h)], check=True)
        subprocess.run(cc + ['-dynamiclib', str(HERE / 'native_fake.c'), '-o', str(cls.native)], check=True)
        subprocess.run(cc + ['-DFAKE_3802', '-dynamiclib', str(HERE / 'native_fake.c'), '-o', str(cls.f3802)], check=True)
        (cls.tmp / 'p.c').write_text('int plugin_entry(void) { return 0; }\n')
        cls.pigc = cls.tmp / 'libMTLIGCCompilerPlugin.dylib'   # links no GPUCompiler 3802: 27's own compiler
        subprocess.run(cc + ['-arch', 'x86_64', '-dynamiclib', str(cls.tmp / 'p.c'), '-o', str(cls.pigc)], check=True)
        for f in (cls.h, cls.native, cls.f3802):
            subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def run_h(self, *args, with3802=False, **env):
        """(exit, stderr, replies, bad, fake counts: creates, destroys, builds, most at once). WITH3802: OCLP's 3802
        installed (a fake) and the service's plugin set to an IGC-like one; else no 3802 (every service native)."""
        e = {'HAO_REPLY_CACHE': '0', 'HAO_MTLCOMPILER_NATIVE': str(self.native), 'HAO_METAL_COMPAT': '0',
             'HAO_FE_MODULE_CACHE': '', 'HAO_LLVM_HELPER_31001': '/nonexistent/helper',
             'HAO_MTLCOMPILER_3802': str(self.f3802) if with3802 else '/nonexistent/3802',
             'HAO_MTLCOMPILER_31001': str(self.f3802)}
        if with3802:
            e['HARNESS_PLUGIN'] = str(self.pigc)
        r = subprocess.run([str(self.h), *map(str, args)], capture_output=True, text=True, timeout=60,
                           env={**os.environ, **e, **env})
        m = re.search(r'^\[nh\] replies=(\d+) bad=(\d+) fake=(-?\d+),(-?\d+),(-?\d+),(-?\d+)$', r.stderr, re.M)
        self.assertTrue(m, r.stderr[-3000:])
        n = list(map(int, m.groups()))
        return r.returncode, r.stderr, n[0], n[1], tuple(n[2:])

    def test_reply_handler_can_make_a_service_on_another_thread(self):
        for with3802 in (False, True):    # a native service made at Create, and one made at SetPluginPath
            with self.subTest(with3802=with3802):
                rc, err, replies, bad, fake = self.run_h('reenter', with3802=with3802)
                self.assertEqual((rc, replies, bad), (0, 1, 0), err)
                self.assertIn('[nh] reenter ok', err)

    def test_reply_handler_can_compile_again_on_the_same_service(self):
        rc, err, replies, bad, fake = self.run_h('nested')
        self.assertEqual((rc, replies, bad, fake[:3]), (0, 2, 0, (1, 1, 2)), err)

    def test_devices_compile_at_once(self):
        rc, err, replies, bad, fake = self.run_h('concurrent', 8, 10, FAKE_SLEEP_US='20000')
        self.assertEqual((rc, replies, bad, fake[:3]), (0, 80, 0, (8, 8, 80)), err)
        self.assertGreater(fake[3], 1, err)       # builds overlapped: nothing serialized them
        rc, err, replies, bad, fake = self.run_h('concurrent', 8, 10, with3802=True, FAKE_SLEEP_US='2000')
        self.assertEqual((rc, replies, bad, fake[:3]), (0, 80, 0, (8, 8, 80)), err)

    def test_destroy_during_a_build_waits_for_it(self):
        rc, err, replies, bad, fake = self.run_h('destroy-during')
        self.assertEqual((rc, replies, bad, fake[:3]), (0, 1, 0, (1, 1, 1)), err)
        self.assertIn('[nh] destroy returned, native destroys 0', err)   # not while the build ran
        self.assertIn('destroyed when its work in flight is done', err)

    def test_destroy_before_a_late_reply_waits_for_it(self):
        rc, err, replies, bad, fake = self.run_h('async', FAKE_ASYNC='1')
        self.assertEqual((rc, replies, bad, fake[:3]), (0, 1, 0, (1, 1, 1)), err)

    def test_one_reply_per_request(self):
        for env in ({'FAKE_TWICE': '1'}, {'FAKE_TWICE': '1', 'FAKE_ASYNC': '1'}):
            with self.subTest(env=env):
                rc, err, replies, bad, fake = self.run_h('async' if 'FAKE_ASYNC' in env else 'one', **env)
                self.assertEqual((rc, replies, bad), (0, 1, 0), err)
                self.assertIn('a second reply, dropped', err)

    def test_no_capacity_limit(self):
        rc, err, replies, bad, fake = self.run_h('many', 200, with3802=True)
        self.assertEqual((rc, replies, bad, fake[:3]), (0, 1, 0, (1, 0, 1)), err)
        self.assertIn('[nh] reply status 0, 6 B', err)                   # the 200th service compiled natively
        self.assertNotIn('[fake3802]', err)

    def test_without_27s_own_compiler_the_service_fails_and_3802_gets_nothing(self):
        rc, err, replies, bad, fake = self.run_h('one', with3802=True, HAO_MTLCOMPILER_NATIVE='/nonexistent/os')
        self.assertEqual((rc, replies, bad), (0, 1, 0), err)
        self.assertIn('[nh] setplugin -1', err)
        self.assertIn("[nh] reply status 1, 0 B: 27's own Metal compiler could not take", err)
        self.assertNotIn('[fake3802]', err)


if __name__ == '__main__':
    unittest.main()
