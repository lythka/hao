"""metal-adapter: src/airpass.c, the stand-in's AIR translation before the 31001 downgrade and its runtime check after.
python3.14 -I -B -m unittest discover -s metal/adapter/tests -p test_airpass.py

Native (Xcode with 27's Metal toolchain; this host's own GPUCompiler 32023 libLLVM): tests/airpass_driver.c runs
air_rewrite and air_unresolved on AIR that `xcrun metal` makes from tests/air/*.metal. The translated declarations
must be the ones the same toolchain writes for the macOS 15 target, which OCLP's 31001 takes.

With METAL_ADAPTER_HOSTRT (make.py host-runtime) and METAL_ADAPTER_BUNDLE (make.py bundle, its stand-ins built from
this source), every kernel of tests/air/{reads,fence,logging,matrix}.metal and the render pipeline of grads.metal go
through the host replay (host-replay.sh: 31001 downgrade, 3802 and the Intel plugin) and must give its pipeline,
with METAL_ADAPTER_COMPAT (metal-compiler-compat, which the installed route binds into 3802; the threadgroup barrier
of matrix.metal needs its repair). The host runtime needs the extended Intel runtime (metal/shaders/metallib
runtime-build) for matrix.metal."""
import ctypes
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
LLVM32023 = Path('/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/libLLVM.dylib')


def tools():
    if not shutil.which('xcrun'):
        return False
    return all(subprocess.run(['xcrun', '--find', t], capture_output=True).returncode == 0 for t in ('clang', 'metal'))


def llvm32023():
    try:
        ctypes.CDLL(str(LLVM32023))  # in the dyld shared cache, not on disk
        return True
    except OSError:
        return False


def kernels(src):
    return re.findall(r'^(?:\[\[[^\]]*\]\] )?kernel void (\w+)\(', src.read_text(), re.M)


def split(names):
    """A runtime.igil64.split with one (empty) block per name: count, (name, NUL, offset), blocks."""
    head = struct.pack('<I', len(names)) + b''.join(n.encode() + b'\0' + b'\0\0\0\0' for n in names)
    return head


@unittest.skipUnless(tools() and llvm32023(), 'needs Xcode with the Metal toolchain and a macOS 27 host')
class AirPass(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp(prefix='airpass-'))
        cls.driver = cls.tmp / 'airpass_driver'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', str(HERE / 'airpass_driver.c'),
                        '-o', str(cls.driver)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.driver)], check=True, capture_output=True)
        subprocess.run(['xcrun', 'metal', '-fmetal-enable-logging', '-c', str(HERE / 'air' / 'logging.metal'), '-o',
                        str(cls.tmp / 'logging-27.air')], check=True)
        subprocess.run(['xcrun', 'metal', '-c', str(HERE / 'air' / 'grads.metal'), '-o', str(cls.tmp / 'grads-27.air')],
                       check=True)
        for src in ('matrix', 'matrix_elements', 'ms_array', 'bfloat_external', 'float_cas'):
            subprocess.run(['xcrun', 'metal', '-c', str(HERE / 'air' / f'{src}.metal'), '-o', str(cls.tmp / f'{src}-27.air')],
                           check=True)
        subprocess.run(['xcrun', 'metal-as', str(HERE / 'air' / 'tg_bool.ll'), '-o', str(cls.tmp / 'tg_bool-27.air')],
                       check=True)
        for tag, flags in (('27', []), ('safe', ['-fmetal-math-mode=safe'])):
            subprocess.run(['xcrun', 'metal', *flags, '-c', str(HERE / 'air' / 'bfloat.metal'), '-o',
                            str(cls.tmp / f'bfloat-{tag}.air')], check=True)
        for src in ('reads', 'fence'):
            for tag, flags in (('27', []), ('15', ['-mmacos-version-min=15.0'])):
                subprocess.run(['xcrun', 'metal', *flags, '-c', str(HERE / 'air' / f'{src}.metal'), '-o',
                                str(cls.tmp / f'{src}-{tag}.air')], check=True)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def run_driver(self, *args, env=None):
        e = dict(os.environ, **(env or {}))
        return subprocess.run([str(self.driver), *map(str, args)], capture_output=True, text=True, env=e)

    def decls(self, path):
        r = self.run_driver('decls', path)
        self.assertEqual(r.returncode, 0, r.stderr)
        return {n: (int(d), int(p), int(k)) for n, d, p, k in (l.split() for l in r.stdout.splitlines())}

    def test_sampler_form_reads_become_the_legacy_declarations(self):
        out = self.tmp / 'reads-27x.air'
        r = self.run_driver('rewrite', self.tmp / 'reads-27.air', out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('15 sampler-form read declaration(s)', r.stderr)
        got, want, before = self.decls(out), self.decls(self.tmp / 'reads-15.air'), self.decls(self.tmp / 'reads-27.air')
        reads = sorted(n for n in want if n.startswith('air.read_'))
        self.assertEqual(len(reads), 15)  # 2d with and without lod, and 3d read and read_write, share one
        for n in reads:
            self.assertEqual(got[n], want[n], n)
            self.assertNotEqual(before[n], want[n], n)
        self.assertNotIn('air.get_read_sampler', got)
        self.assertIn('air.get_read_sampler', before)
        self.assertEqual(sorted(n for n in got if n.startswith('air.')), sorted(n for n in want if n.startswith('air.')))

    def test_fence_takes_the_runtime_signature(self):
        out = self.tmp / 'fence-27x.air'
        r = self.run_driver('rewrite', self.tmp / 'fence-27.air', out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.decls(self.tmp / 'fence-27.air')['air.atomic.fence'], (1, 3, 0))  # void (i32, i32, i32)
        self.assertEqual(self.decls(out)['air.atomic.fence'], (1, 4, 8))                     # i32 (i32, i32, i32, i1)

    def test_os_log_is_dropped(self):
        before = self.decls(self.tmp / 'logging-27.air')
        self.assertIn('air.os_log', before)
        out = self.tmp / 'logging-27x.air'
        r = self.run_driver('rewrite', self.tmp / 'logging-27.air', out)
        self.assertEqual(r.returncode, 0, r.stderr)
        after = self.decls(out)
        self.assertNotIn('air.os_log', after)
        self.assertFalse([n for n in after if 'os_log' in n])
        self.assertIn('logged', after)

    def test_compare_with_gradients_becomes_the_level_form(self):
        out = self.tmp / 'grads-27x.air'
        r = self.run_driver('rewrite', self.tmp / 'grads-27.air', out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('4 compare-with-gradient declaration(s)', r.stderr)
        got = self.decls(out)
        self.assertFalse([n for n in got if n.endswith('_grad.f32')])
        # 27's level forms, as MSL's level() writes them (tests/air/grads.metal has no level() call)
        self.assertEqual({n: got[n][1] for n in got if n.startswith('air.sample_compare_depth_')},
                         {'air.sample_compare_depth_2d.f32': 11, 'air.sample_compare_depth_2d_array.f32': 12,
                          'air.sample_compare_depth_cube.f32': 9, 'air.sample_compare_depth_cube_array.f32': 10})
        for n in ('air.get_width_depth_2d', 'air.get_height_depth_2d', 'air.get_width_depth_cube', 'air.fast_log2.f32'):
            self.assertIn(n, got)

    def text(self, path):
        return subprocess.run(['xcrun', 'metal-objdump', '--disassemble', str(path)], capture_output=True, text=True,
                              check=True).stdout

    def test_bfloat_becomes_i16_with_float_arithmetic(self):
        # the type keyword, not names or metadata strings (air.arg_type_name stays "bfloat")
        keyword = re.compile(r'(?<![\w.$%@"!-])bfloat(?![\w.$"])')
        for tag in ('27', 'safe'):
            src, out = self.tmp / f'bfloat-{tag}.air', self.tmp / f'bfloat-{tag}x.air'
            self.assertTrue(keyword.search(self.text(src)))
            r = self.run_driver('rewrite', src, out)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("the module's bfloat, 1 max_work_group_size entry translated", r.stderr)
            text = self.text(out)
            code = [l for l in text.splitlines() if l.startswith(('  ', 'define', 'declare', '@', '%'))]
            self.assertFalse([l for l in code if keyword.search(l)], tag)
            got = self.decls(out)
            self.assertFalse([n for n in got if 'bf16' in n], tag)
            for n in ('air.convert.f.f32.s.i32', 'air.convert.s.i32.f.f32', 'air.convert.u.i1.f.f32',
                      'air.convert.f.f32.f.f16', 'air.convert.f.f16.f.f32'):
                self.assertIn(n, got)
            self.assertNotIn('air.convert.f.v4f32.f.v4f32', got)  # bfloat4 -> float4: the widening itself
            if tag == 'safe':
                self.assertIn('llvm.fmuladd.f32', got)
                self.assertIn('llvm.fmuladd.v4f32', got)

    def test_max_work_group_size_is_dropped(self):
        src = self.tmp / 'bfloat-27.air'
        self.assertIn('!"air.max_work_group_size", i32 64', self.text(src))
        out = self.tmp / 'bfloat-mwg.air'
        self.assertEqual(self.run_driver('rewrite', src, out).returncode, 0)
        text = self.text(out)
        self.assertNotIn('air.max_work_group_size', text)
        self.assertTrue([l for l in text.splitlines() if l.startswith('!') and '* @wg_limited, ' in l])  # still a kernel

    def test_bfloat_without_a_float_version_is_refused(self):
        r = self.run_driver('rewrite', self.tmp / 'bfloat_external-27.air', self.tmp / 'ext.air')
        self.assertEqual(r.returncode, 5, r.stderr)
        self.assertIn('no bfloat: no float version of _Z9ext_scaleDF16b', r.stdout)

    def test_bfloat_results_match_27s_own_on_this_gpu(self):
        tool = self.tmp / 'bfloat_gpu'
        subprocess.run(['xcrun', 'clang', '-fobjc-arc', '-O1', '-Wall', '-framework', 'Foundation', '-framework', 'Metal',
                        str(HERE / 'bfloat_gpu.m'), '-o', str(tool)], check=True)
        for tag, extra in (('safe', []), ('27', ['--fast'])):
            src, out = self.tmp / f'bfloat-{tag}.air', self.tmp / f'bfloat-{tag}g.air'
            self.assertEqual(self.run_driver('rewrite', src, out).returncode, 0)
            libs = []
            for air in (src, out):
                lib = air.with_suffix('.metallib')
                subprocess.run(['xcrun', 'metallib', str(air), '-o', str(lib)], check=True)
                libs.append(lib)
            r = subprocess.run([str(tool), *map(str, libs), *extra], capture_output=True, text=True)
            if r.returncode == 3:
                self.skipTest('no Metal device')
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            if tag == 'safe':  # every output bit for bit: 1,245,184 words
                self.assertEqual(r.stdout.count(': 0 of '), 6, r.stdout)

    def test_float_compare_exchange_takes_the_integer_form(self):
        src, out = self.tmp / 'float_cas-27.air', self.tmp / 'float_cas-27x.air'
        self.assertEqual(self.decls(src)['air.atomic.global.cmpxchg.weak.f32'][2], 2)  # float
        r = self.run_driver('rewrite', src, out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('1 float compare-and-exchange declaration(s)', r.stderr)
        got = self.decls(out)
        self.assertNotIn('air.atomic.global.cmpxchg.weak.f32', got)
        self.assertEqual(got['air.atomic.global.cmpxchg.weak.i32'], (1, 8, 8))  # i32 (i32*, i32*, i32, ...)
        tool = self.tmp / 'cas_gpu'
        subprocess.run(['xcrun', 'clang', '-fobjc-arc', '-O1', '-Wall', '-framework', 'Foundation', '-framework', 'Metal',
                        str(HERE / 'cas_gpu.m'), '-o', str(tool)], check=True)
        for air in (src, out):  # this Mac's GPU: 27's own and the translation give MSL's results
            lib = air.with_suffix('.metallib')
            subprocess.run(['xcrun', 'metallib', str(air), '-o', str(lib)], check=True)
            g = subprocess.run([str(tool), str(lib)], capture_output=True, text=True)
            if g.returncode == 3:
                self.skipTest('no Metal device')
            self.assertEqual(g.returncode, 0, g.stdout + g.stderr)

    def test_threadgroup_i1_global_becomes_a_byte(self):
        src, out = self.tmp / 'tg_bool-27.air', self.tmp / 'tg_bool-27x.air'
        r = self.run_driver('rewrite', src, out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('1 threadgroup bool(s)', r.stderr)
        text = self.text(out)
        self.assertIn('addrspace(3) global i8 undef', text)
        self.assertNotIn('i1 addrspace(3)*', text)
        self.assertEqual(text.count('store i8 '), 2)

    def test_guard_refuses_simdgroup_matrix_elements(self):
        for src, refused in (('matrix', False), ('matrix_elements', True)):
            mod = self.tmp / f'{src}-27.air'
            names = sorted(n.replace('.', '_') for n, (d, p, k) in self.decls(mod).items() if n.startswith('air.') and d)
            rt = self.tmp / f'{src}.split'
            rt.write_bytes(split(names))
            r = self.run_driver('check', mod, rt)
            self.assertEqual(r.returncode, 4 if refused else 0, r.stdout + r.stderr)
            if refused:
                self.assertIn('thread_elements', r.stdout)

    def test_multisample_arrays_are_refused_before_the_downgrade(self):
        r = self.run_driver('rewrite', self.tmp / 'ms_array-27.air', self.tmp / 'ms.air')
        self.assertEqual(r.returncode, 5, r.stderr)
        self.assertIn('multisample array texture', r.stdout)

    def test_nothing_to_translate_is_left_alone(self):
        once = self.tmp / 'once.air'
        self.assertEqual(self.run_driver('rewrite', self.tmp / 'reads-27.air', once).returncode, 0)
        self.assertEqual(self.run_driver('rewrite', once, self.tmp / 'twice.air').returncode, 3)
        self.assertEqual(self.run_driver('rewrite', self.tmp / 'reads-15.air', self.tmp / 'x.air').returncode, 3)
        self.assertEqual(self.run_driver('rewrite', self.tmp / 'reads-27.air', self.tmp / 'y.air',
                                         env={'HAO_STANDIN_AIR': '0'}).returncode, 1)

    def test_guard_names_the_first_declaration_the_runtime_lacks(self):
        mod = self.tmp / 'reads-15.air'
        names = sorted(n.replace('.', '_') for n, (d, p, k) in self.decls(mod).items() if n.startswith('air.') and d)
        full, short = self.tmp / 'full.split', self.tmp / 'short.split'
        full.write_bytes(split(names))
        short.write_bytes(split([n for n in names if n != 'air_read_texture_3d_v4f32']))
        self.assertEqual(self.run_driver('check', mod, full).returncode, 0)
        r = self.run_driver('check', mod, short)
        self.assertEqual(r.returncode, 4)
        self.assertIn('no implementation of air.read_texture_3d.v4f32', r.stdout)
        junk = self.tmp / 'junk.bc'
        junk.write_bytes(b'BC\xc0\xde' + bytes(64))
        self.assertEqual(self.run_driver('check', junk, full).returncode, 4)
        self.assertEqual(self.run_driver('check', mod, self.tmp / 'missing.split').returncode, 0)


@unittest.skipUnless(tools() and all(os.environ.get(k) for k in ('METAL_ADAPTER_HOSTRT', 'METAL_ADAPTER_BUNDLE',
                                                                   'METAL_ADAPTER_COMPAT')),
                     'set METAL_ADAPTER_HOSTRT (make.py host-runtime with the extended runtime), METAL_ADAPTER_BUNDLE and '
                     'METAL_ADAPTER_COMPAT (macOS 27 host)')
class HostReplay(unittest.TestCase):
    def test_every_probe_compiles(self):
        hostrt, bundle = os.environ['METAL_ADAPTER_HOSTRT'], Path(os.environ['METAL_ADAPTER_BUNDLE'])
        extra = [f'HAO_METAL_COMPAT={os.environ["METAL_ADAPTER_COMPAT"]}']  # as installed: 3802 with its repairs bound
        with tempfile.TemporaryDirectory(prefix='airpass-replay-') as d:
            d = Path(d)
            bad = []
            for src in ('reads', 'fence', 'logging', 'grads', 'matrix', 'bfloat', 'float_cas', 'tg_bool'):
                air, lib = d / f'{src}.air', d / f'{src}.metallib'
                if src == 'tg_bool':  # IR (the global optimizer's i1 form)
                    subprocess.run(['xcrun', 'metal-as', str(HERE / 'air' / 'tg_bool.ll'), '-o', str(air)], check=True)
                else:
                    subprocess.run(['xcrun', 'metal', '-fmetal-enable-logging', '-c', str(HERE / 'air' / f'{src}.metal'),
                                    '-o', str(air)], check=True)
                subprocess.run(['xcrun', 'metallib', str(air), '-o', str(lib)], check=True)
                rel = os.path.relpath(lib, bundle / 'lib')
                for k in (['tg_flag'] if src == 'tg_bool' else kernels(HERE / 'air' / f'{src}.metal')) or [f'{src}-render']:
                    case = 'render-color' if k.endswith('-render') else k  # a fragment file: tri_vertex, solid_fragment
                    r = subprocess.run([str(HERE.parent / 'host-replay.sh'), hostrt, str(bundle), str(d / 'runs'), k, case,
                                        rel, *extra], capture_output=True, text=True)
                    if 'status=COMPILE-OK' not in r.stdout:
                        bad.append(r.stdout.strip())
            self.assertEqual(bad, [])
