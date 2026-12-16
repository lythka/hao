"""metal-adapter: src/frontend27.c, source requests through 27's own frontend (HAO_STANDIN_FRONTEND27).
Frontend27: against fake compilers built here (no Apple binary); the stand-in is built natively from
tests/standin_harness.c.
Replay (METAL_ADAPTER_HOSTRT, METAL_ADAPTER_BUNDLE and METAL_ADAPTER_NATIVE: make.py host-runtime, make.py bundle and
native.py build of one build): tests/frontend27_probe.m's cases through the bundle's Metal27 and stand-in on the fake
HD 4000, with the switch on (an empty reply cache, then the same cache), and off; __METAL_VERSION__ read from the
type-13 reply's AIR; the bfloat library's kernels, as 27's frontend made them and as airpass.c translates them, run on
this Mac's GPU and compared with tests/bfloat_model.py.
python3.14 -I -B -m unittest discover -s metal/adapter/tests -p test_frontend27.py"""
import os
import re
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
                req = req13(f'-fmetal-math-mode=fast -fmetal-math-fp32-functions=fast {std} -DX=1 -w')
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

    def test_precise_fp32_functions_keep_fast_math_off(self):
        cases = {'-fmetal-math-mode=fast -fmetal-math-fp32-functions=precise -std=metal4.1':
                 '-fmetal-math-mode=safe -fmetal-math-fp32-functions=precise -std=metal4.1',
                 '-std=metal4.1 -fmetal-math-fp32-functions=precise -fmetal-math-mode=relaxed -w':
                 '-std=metal4.1 -fmetal-math-fp32-functions=precise -fmetal-math-mode=safe -w',
                 '-std=metal4.1 -fmetal-math-fp32-functions=precise':
                 '-std=metal4.1 -fmetal-math-fp32-functions=precise -fmetal-math-mode=safe',
                 '-fmetal-math-mode=safe -fmetal-math-fp32-functions=precise -std=metal4.1': None,
                 '-fmetal-math-mode=fast -fmetal-math-fp32-functions=fast -std=metal4.1': None}
        for opts, want in cases.items():
            with self.subTest(opts):
                req = req13(opts)
                rc, rep, err, sent = self.send(13, req)
                self.assertEqual(rc, 0, err)
                self.assertEqual(self.sent('001-fe27-13-ffffffff.req'), req13(want) if want else req)
                if want:
                    self.assertIn('-fmetal-math-mode=safe', err)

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
        self.assertNotIn('frontend27', parts['0'])        # off: the key the stand-in made without frontend27.c
        self.assertIn('native=1 frontend27=1', parts['1'])


PROBE_CASES = ('version41', 'version30', 'basic41', 'precise41', 'bfloat', 'unused', 'unreachable', 'linked')


@unittest.skipUnless(T['have_clang']() and all(os.environ.get(k) for k in
                     ('METAL_ADAPTER_HOSTRT', 'METAL_ADAPTER_BUNDLE', 'METAL_ADAPTER_NATIVE')),
                     'set METAL_ADAPTER_HOSTRT, METAL_ADAPTER_BUNDLE and METAL_ADAPTER_NATIVE')
class Replay(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp()).resolve()     # the sandbox profile names real paths
        cls.hr, cls.b = Path(os.environ['METAL_ADAPTER_HOSTRT']), Path(os.environ['METAL_ADAPTER_BUNDLE'])
        cls.native = Path(os.environ['METAL_ADAPTER_NATIVE'])
        cls.probe = cls.tmp / 'frontend27_probe'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-fobjc-arc', '-framework',
                        'Foundation', '-framework', 'Metal', str(HERE / 'frontend27_probe.m'), '-o', str(cls.probe)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.probe)], check=True, capture_output=True)
        cls.runs = {}

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def run_case(self, case, name, **extra):
        """CASE through the bundle on the fake HD 4000 (host-replay.sh's environment and sandbox): RESULT, log, dumps"""
        out = self.tmp / name
        shutil.rmtree(out, ignore_errors=True)
        for sub in ('dump', 'tmp', 'cache'):
            (out / sub).mkdir(parents=True)
        h, b = self.hr, self.b
        writable = [str(out)] + [extra[k] for k in ('HAO_REPLY_CACHE_DIR',) if k in extra]
        profile = ('(version 1)\n(allow default)\n(deny file-write*)\n(allow file-write* ' +
                   ' '.join(f'(subpath "{w}")' for w in writable) +
                   ' (literal "/dev/null") (regex #"^/dev/fd/") (literal "/dev/dtracehelper"))')
        env = dict(HOME=os.environ.get('HOME', '/'), PATH='/usr/bin:/bin', TMPDIR=f'{out}/tmp/',
                   DYLD_INSERT_LIBRARIES=f'{h}/bin/ip.dylib', DYLD_FRAMEWORK_PATH=f'{b}/fw', DYLD_LIBRARY_PATH=f'{h}/dl',
                   RP_ROOT=f'{h}/root', RP_DEVICE_CLASS='MTLIGAccelDevice', RP_STEP0='9', RP_SLEEP='0',
                   RP_OUT=f'{out}/dump', RP_CACHE_DIR=f'{out}/cache/', RP_PCI_ID='0x01668086',
                   RP_REGISTRY_ID='0x100000a1f', RP_MAX_RESOURCE='1610612736', RP_SHARED_MEMORY='1610612736',
                   HAO_ACCEL_PORT='0x4d54', HAO_DEVICE_CLASS='MTLIGAccelDevice',
                   HAO_DRIVER_BUNDLE=f'{h}/bundles/AppleIntelHD4000GraphicsMTLDriver.bundle',
                   HAO_MTLCOMPILER_3802=f'{h}/fw/MTLCompiler.framework/Versions/3802/MTLCompiler',
                   HAO_MTLCOMPILER_31001=f'{h}/fw/MTLCompiler.framework/Versions/31001/MTLCompiler',
                   HAO_LLVM_HELPER_31001=f'{h}/fw/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib',
                   HAO_MTLCOMPILER_NATIVE=str(self.native / 'root/System/Library/PrivateFrameworks/MTLCompiler.framework/'
                                              'Versions/32023/Libraries/MTLCompilerOS.dylib'),
                   HAO_METAL27_INTERNAL='1', MTL_MONOLITHIC_COMPILER='1', HAO_FE_MODULE_CACHE=f'{out}/tmp/metalfe',
                   HAO_DOWNGRADE_TEMPLATE=f'{b}/lib/downgrade-template.req7', HAO_STANDIN_DUMP=f'{out}/dump',
                   HAO_REPLY_CACHE='0')
        env.update(extra)
        if (h / 'dl/libhaoMetalCompilerCompat.dylib').exists():
            env['HAO_METAL_COMPAT'] = f'{h}/dl/libhaoMetalCompilerCompat.dylib'
        r = subprocess.run(['/usr/bin/sandbox-exec', '-p', profile, '/usr/bin/env', '-i',
                            *(f'{k}={v}' for k, v in env.items()), str(self.probe), case], cwd=b, env={},
                           capture_output=True, text=True, timeout=1200)
        res = re.search(r'^RESULT case=\S+ status=(\S+)', r.stdout, re.M)
        return (res[1] if res else f'exit {r.returncode}'), r.stdout + r.stderr, out / 'dump'

    def reply_air(self, dump, name):
        """the type-13 reply's (dump 001) function NAME as LLVM text (27's Metal toolchain air-opt)"""
        mtlb = runpy.run_path(str(HERE.parent.parent / 'shaders/metallib/lib/mtlb.py'))
        r = (dump / '001.reply').read_bytes()
        at = r.find(b'MTLB')
        lib = r[at:at + struct.unpack_from('<Q', r, at + 16)[0]]
        L = mtlb['parse'](lib)
        f = next(f for f in L['fns'] if f['name'] == name)
        bc = self.tmp / f'{name}-{dump.parent.name}.air'
        bc.write_bytes(mtlb['bitcode'](lib, L, f))
        return bc, subprocess.run(['xcrun', 'air-opt', '-S', str(bc), '-o', '-'], capture_output=True, text=True,
                                  check=True).stdout

    def test_cases_with_the_switch_on_cold_and_from_persisted_replies(self):
        for case in PROBE_CASES:
            with self.subTest(case):
                cache = self.tmp / f'replies-{case}'
                cache.mkdir()
                st, log, dump = self.run_case(case, f'on-{case}', HAO_STANDIN_FRONTEND27='1', HAO_REPLY_CACHE='cache',
                                              HAO_REPLY_CACHE_DIR=str(cache))
                self.assertEqual(st, 'PASS', log[-3000:])
                self.assertNotIn('from the cache', log)
                probe = [l for l in log.splitlines() if l.startswith('[probe]')]
                st2, log2, _ = self.run_case(case, f'on-{case}', HAO_STANDIN_FRONTEND27='1', HAO_REPLY_CACHE='cache',
                                             HAO_REPLY_CACHE_DIR=str(cache))
                self.assertEqual(st2, 'PASS', log2[-3000:])
                self.assertEqual([l for l in log2.splitlines() if l.startswith('[probe]')], probe)
                self.assertNotIn('route frontend27', log2)            # every source request answered from the cache
                self.assertGreater(log2.count('from the cache'), 0)

    def test_metal_version_410_through_27s_frontend_300_without(self):
        want = {'1': ('410', '1'), '0': ('300', '2')}
        for sw, (version, branch) in want.items():
            with self.subTest(switch=sw):
                st, log, dump = self.run_case('version41', f'version-{sw}', HAO_STANDIN_FRONTEND27=sw)
                self.assertEqual(st, 'PASS', log[-3000:])
                _, ll = self.reply_air(dump, 'version_probe')
                self.assertRegex(ll, rf'store i32 {version}, i32 addrspace\(1\)\* %p,')
                self.assertRegex(ll, rf'store i32 {branch}, i32 addrspace\(1\)\* %arrayidx')
        st, log, _ = self.run_case('version30', 'version30-on', HAO_STANDIN_FRONTEND27='1')
        self.assertEqual(st, 'PASS', log[-3000:])
        self.assertIn('route legacy', log)

    def test_precise_fp32_functions_reach_the_backend_without_fast_math(self):
        st, log, dump = self.run_case('precise41', 'precise', HAO_STANDIN_FRONTEND27='1')
        self.assertEqual(st, 'PASS', log[-3000:])
        self.assertIn('compiled as -fmetal-math-mode=safe', log)
        _, ll = self.reply_air(dump, 'precise41')
        self.assertIn('call float @air.sin.f32', ll)                 # precise, not air.fast_sin, not marked fast
        self.assertNotIn('call fast', ll)
        self.assertIn('air.compile.fast_math_disable', ll)
        r = (dump / '002.reply7').read_bytes()                       # 31001's downgrade of the stage
        at = r.find(b'\xde\xc0\x17\x0b')
        off, size = struct.unpack_from('<II', r, at + 8)
        down = self.tmp / 'precise-down.bc'
        down.write_bytes(r[at:at + off + size])
        ll = subprocess.run(['xcrun', 'air-opt', '-S', str(down), '-o', '-'], capture_output=True, text=True, check=True).stdout
        self.assertIn('call float @air.sin.f32', ll)
        self.assertIn('fast_math_disable', ll)
        self.assertNotIn('"unsafe-fp-math"="true"', ll)

    def test_switch_off_keeps_31001s_answers(self):
        for case in ('bfloat', 'unused', 'unreachable', 'linked'):     # 3.1 and later constructs: 31001 cannot
            with self.subTest(case):
                st, log, _ = self.run_case(case, f'off-{case}', HAO_STANDIN_FRONTEND27='0')
                self.assertEqual(st, 'NO-LIBRARY', log[-3000:])
                self.assertIn('was compiled as metal3.0', log)

    def test_bfloat_matches_a_cpu_model_on_this_gpu(self):
        st, log, dump = self.run_case('bfloat', 'bfloat-gpu', HAO_STANDIN_FRONTEND27='1')
        self.assertEqual(st, 'PASS', log[-3000:])
        drv, gpu = self.tmp / 'airpass_driver', self.tmp / 'frontend27_bfloat'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wno-unused-function', str(HERE / 'airpass_driver.c'), '-o', str(drv)],
                       check=True)
        subprocess.run(['xcrun', 'clang', '-fobjc-arc', '-O1', '-framework', 'Foundation', '-framework', 'Metal',
                        str(HERE / 'frontend27_bfloat.m'), '-o', str(gpu)], check=True)
        model = runpy.run_path(str(HERE / 'bfloat_model.py'))
        native, translated = [], []
        for k in ('bf_round', 'bf_widen', 'bf_arith', 'bf_vec'):
            air, _ = self.reply_air(dump, k)
            x = air.with_name(air.stem + '-x.air')
            r = subprocess.run([str(drv), 'rewrite', str(air), str(x)], capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)   # translated (bfloat to i16 and float arithmetic)
            native.append(air); translated.append(x)
        for tag, airs in (('native', native), ('translated', translated)):
            with self.subTest(tag):
                lib = self.tmp / f'bf-{tag}.metallib'
                subprocess.run(['xcrun', 'metallib', *map(str, airs), '-o', str(lib)], check=True)
                r = subprocess.run([str(gpu), str(lib), str(self.tmp / f'bf-{tag}')], capture_output=True, text=True)
                if r.returncode == 3:
                    self.skipTest('no Metal device')
                self.assertEqual(r.returncode, 0, r.stderr)
                res = model['compare'](self.tmp / f'bf-{tag}')
                self.assertEqual({k: v[0] for k, v in res.items()}, dict.fromkeys(res, 0), res)


if __name__ == '__main__':
    unittest.main()
