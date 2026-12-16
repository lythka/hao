"""metal-adapter: src/frontend27.c, source requests through 27's own frontend (HAO_STANDIN_FRONTEND27), against fake
compilers built here (no Apple binary). The stand-in is built natively from tests/standin_harness.c.
python3.14 -I -B -m unittest discover -s metal/adapter/tests -p test_frontend27.py"""
import os
from pathlib import Path
import runpy
import shutil
import struct
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
T = runpy.run_path(str(HERE / 'test_standin.py'))

# 27's own MTLCompiler, fake: every request written to FAKE_DIR as NNN-fe27-TYPE.req, the service's process name
# (27's std::string, read with libc++) as fe27-name; the reply "library", or FAKE_FE27_STATUS and an error.
FAKE_FE27 = r"""
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <string>
typedef void (^reply_t)(unsigned, const void *, size_t, const char *);
static int n;
static void put(const char *name, const void *d, size_t sz) {
  char p[1024]; snprintf(p, sizeof p, "%s/%s", getenv("FAKE_DIR"), name);
  FILE *f = fopen(p, "wb"); if (f) { fwrite(d, 1, sz, f); fclose(f); }
}
extern "C" void *MTLCodeGenServiceCreate(const std::string *name) {
  put("fe27-name", name->data(), name->size()); return (void *)0x27; }
extern "C" void MTLCodeGenServiceDestroy(void *s) { (void)s; }
extern "C" int MTLCodeGenServiceSetPluginPath(void *, const char *p, const void *, size_t) { put("fe27-plugin", p, strlen(p)); return 0; }
extern "C" void MTLCodeGenServiceBuildRequest(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  char p[64]; snprintf(p, sizeof p, "%03d-fe27-%u-%x.req", ++n, type, plugin); put(p, d, sz);
  unsigned st = getenv("FAKE_FE27_STATUS") ? (unsigned)atoi(getenv("FAKE_FE27_STATUS")) : 0;
  if (st) cb(st, NULL, 0, "program_source:1:1: error: fake 27 diagnostic");
  else cb(0, "library", 7, NULL);
}
"""
FAKE_LAZY = 'int __clang_metalfe_GPUCompiler_compileFromSourceWrapper(void) { return 0; }\n'


def req13(opts, src=b'#include <metal_stdlib>\nkernel void k(device int *p) { p[0] = __METAL_VERSION__; }\n', pad=4):
    o = opts.encode() + b'\0'
    oo = (16 + len(src) + pad - 1) & ~(pad - 1)
    return struct.pack('<QQ', len(src), len(o) | (2 << 32)) + src + bytes(oo - 16 - len(src)) + o


@unittest.skipUnless(T['have_clang'](), 'needs Xcode')
class Frontend27(T['Harness']):
    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        cc = ['xcrun', 'clang', '-O1']
        (cls.tmp / 'fake.c').write_text(T['FAKE_COMPILER'])
        (cls.tmp / 'fe27.cc').write_text(FAKE_FE27)
        cls.g32023 = cls.tmp / 'g32023'
        cls.g32023.mkdir()
        (cls.tmp / 'lazy.c').write_text(FAKE_LAZY)
        cls.fake, cls.fe27 = cls.tmp / 'fake.dylib', cls.tmp / 'MTLCompilerOS.dylib'
        subprocess.run(cc + ['-dynamiclib', str(cls.tmp / 'fake.c'), '-o', str(cls.fake)], check=True)
        subprocess.run(['xcrun', 'clang++', '-O1', '-std=c++17', '-dynamiclib', str(cls.tmp / 'fe27.cc'), '-o',
                        str(cls.fe27)], check=True)
        subprocess.run(cc + ['-dynamiclib', str(cls.tmp / 'lazy.c'), '-o',
                             str(cls.g32023 / 'libGPUCompilerImplLazy.dylib')], check=True)
        for f in (cls.fake, cls.fe27, cls.g32023 / 'libGPUCompilerImplLazy.dylib'):
            subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)

    def send(self, typ, req, **env):
        out = self.tmp / 'fake-out'
        shutil.rmtree(out, ignore_errors=True)
        out.mkdir()
        e = {'HAO_REPLY_CACHE': '0', 'HAO_MTLCOMPILER_31001': str(self.fake), 'HAO_MTLCOMPILER_3802': str(self.fake),
             'HAO_MTLCOMPILER_NATIVE': str(self.fe27), 'HAO_GPUCOMPILER_32023': f'{self.g32023}/',
             'HAO_LLVM_HELPER_31001': '/nonexistent/helper', 'HAO_METAL_COMPAT': '0', 'HAO_FE_MODULE_CACHE': '',
             'HAO_DOWNGRADE_TEMPLATE': str(self.template), 'FAKE_DIR': str(out), 'HAO_STANDIN_FRONTEND27': '1', **env}
        rc, rep, err = self.run_h('send', typ, self.put('s.req', req), env=e)
        return rc, rep, err, sorted(p.name for p in out.iterdir())

    def sent(self, name):
        return (self.tmp / 'fake-out' / name).read_bytes()

    def test_newer_language_versions_go_to_27s_frontend_unchanged(self):
        for std in ('-std=metal4.1', '-std=metal3.1', '-std=macos-metal3.2', '-std=ios-metal4.0', '-std=metal3.10'):
            with self.subTest(std):
                req = req13(f'-fmetal-math-mode=safe -fmetal-math-fp32-functions=precise {std} -DX=1 -w')
                rc, rep, err, sent = self.send(13, req)
                self.assertEqual((rc, rep), (0, b'library'), err)
                self.assertEqual(sent, ['001-fe27-13-ffffffff.req', 'fe27-name'], err)   # 31001 never sees it
                self.assertEqual(self.sent('001-fe27-13-ffffffff.req'), req)          # 27's own bytes
                self.assertEqual(self.sent('fe27-name'), b'standin_harness')         # the process's name
                self.assertIn('type 13 route frontend27: the source asks for ' + std[5:], err)

    def test_versions_31001_knows_keep_the_legacy_route(self):
        for std in ('-std=metal3.0', '-std=macos-metal2.4', '-std=ios-metal1.2', '-std=metal3.0x', ''):
            with self.subTest(std):
                rc, rep, err, sent = self.send(13, req13(f'{std} -fmetal-math-mode=fast -w'))
                self.assertEqual((rc, sent), (0, ['001-13.req']), err)
                self.assertIn('-ffast-math', self.sent('001-13.req').decode('latin-1'))   # translate13 as before
                self.assertIn('type 13 route legacy', err)

    def test_round_to_zero_conversions_go_to_27s_frontend(self):
        rc, rep, err, sent = self.send(13, req13('-std=metal3.0 -fmetal-rtz-fp-conversion'))
        self.assertEqual((rc, sent), (0, ['001-fe27-13-ffffffff.req', 'fe27-name']), err)

    def test_switch_off_is_the_legacy_route(self):
        for v in ('0', ''):
            with self.subTest(v):
                rc, rep, err, sent = self.send(13, req13('-std=metal4.1'), HAO_STANDIN_FRONTEND27=v)
                self.assertEqual((rc, sent), (0, ['001-13.req']), err)
                self.assertIn('-std=metal3.0', self.sent('001-13.req').decode('latin-1'))
                self.assertNotIn('route', err)

    def test_all_sends_every_source_request(self):
        rc, rep, err, sent = self.send(13, req13('-std=metal3.0'), HAO_STANDIN_FRONTEND27='all')
        self.assertEqual((rc, sent), (0, ['001-fe27-13-ffffffff.req', 'fe27-name']), err)

    def test_type3_takes_the_same_route(self):
        rc, rep, err, sent = self.send(3, req13('-std=metal4.1', pad=8))
        self.assertEqual((rc, sent), (0, ['001-fe27-3-ffffffff.req', 'fe27-name']), err)

    def test_27s_diagnostics_are_the_answer_and_nothing_is_retried(self):
        rc, rep, err, sent = self.send(13, req13('-std=metal4.1'), FAKE_FE27_STATUS='2')
        self.assertEqual((rc, sent), (1, ['001-fe27-13-ffffffff.req', 'fe27-name']), err)   # no 31001 retry at 3.0
        self.assertIn('reply error: program_source:1:1: error: fake 27 diagnostic', err)
        self.assertNotIn('compiled as metal3.0', err)

    def test_without_27s_compiler_a_failed_compile_says_so(self):
        for env in ({'HAO_MTLCOMPILER_NATIVE': '/nonexistent/MTLCompilerOS.dylib'},
                    {'HAO_GPUCOMPILER_32023': '/nonexistent/'}):
            with self.subTest(env):
                rc, rep, err, sent = self.send(13, req13('-std=metal4.1'), **env)
                self.assertEqual((rc, sent), (1, []), err)
                self.assertIn("reply error: macOS 27's own Metal compiler is not available to compile this source", err)

    def test_module_cache_moves_and_nothing_else(self):
        opts = '-std=metal4.1 -D A=1 -working-directory "/x y" -fmodules-cache-path="/var/folders/zz/C/app/com.apple.metalfe" -w'
        req = req13(opts)
        rc, rep, err, sent = self.send(13, req, HAO_FE_MODULE_CACHE='/tmp/mc')
        self.assertEqual(rc, 0, err)
        got = self.sent('001-fe27-13-ffffffff.req')
        want = req13(opts.replace('/var/folders/zz/C/app/com.apple.metalfe', '/tmp/mc'))
        self.assertEqual(got, want)                                                  # flags (2 << 32) kept too

    def test_unrecognized_layout_keeps_the_legacy_route(self):
        rc, rep, err, sent = self.send(13, struct.pack('<QQ', 999, 4) + b'abc\0')
        self.assertEqual(sent, ['001-13.req'], err)
        self.assertIn('route legacy: layout not recognized', err)

    def test_switch_is_part_of_the_reply_key(self):
        env = {**os.environ, 'HAO_DOWNGRADE_TEMPLATE': str(self.template), 'HAO_REPLY_STACK': '0' * 64}
        parts = {}
        for v in ('0', '1'):
            out = self.tmp / f'describe-{v}'
            subprocess.run([str(self.h), 'describe', 'x', str(out)], env={**env, 'HAO_STANDIN_FRONTEND27': v},
                           check=True, capture_output=True)
            parts[v] = out.read_text()
        self.assertIn('frontend27=0', parts['0'])
        self.assertIn('frontend27=1', parts['1'])


if __name__ == '__main__':
    unittest.main()
