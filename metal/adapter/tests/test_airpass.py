"""metal-adapter: src/airpass.c, the stand-in's AIR translation before the 31001 downgrade and its runtime check after.
python3.14 -I -B -m unittest discover -s metal/adapter/tests -p test_airpass.py

Native (Xcode with 27's Metal toolchain; this host's own GPUCompiler 32023 libLLVM): tests/airpass_driver.c runs
air_rewrite and air_unresolved on AIR that `xcrun metal` makes from tests/air/*.metal. The translated declarations
must be the ones the same toolchain writes for the macOS 15 target, which OCLP's 31001 takes.

With METAL_ADAPTER_HOSTRT (make.py host-runtime) and METAL_ADAPTER_BUNDLE (make.py bundle, its stand-ins built from
this source), every kernel of tests/air/{reads,fence,logging}.metal and the render pipeline of grads.metal go
through the host replay (host-replay.sh: 31001 downgrade, 3802 and the Intel plugin) and must give its pipeline,
with METAL_ADAPTER_COMPAT (metal-compiler-compat, which the installed route binds into 3802; the threadgroup barrier
of matrix.metal needs its repair); matrix.metal's and matrix_elements.metal's kernels compile at 32 lanes or are
refused for their width. The host runtime needs the extended Intel runtime (metal/shaders/metallib runtime-build)."""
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


# Reduced modules of the forms that ended the Intel compiler's process in the census (airpass.c, end of file)
CRASH_PROBES = ('crash_atomics', 'crash_null', 'crash_unaligned', 'crash_offsets', 'crash_shift64', 'crash_private16',
                'crash_refused', 'crash_kernels', 'crash_bytes', 'crash_offset_mip')
CRASH_COUNTS = r'(\d+) float exchange\(s\), (\d+) atomic declaration\(s\) to the legacy form, (\d+) constant null compare\(s\), ' \
               r'(\d+) unaligned float store\(s\), (\d+) run-time sample offset\(s\), (\d+) 64-bit shift.*?, ' \
               r'(\d+) private 16-bit table'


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
        subprocess.run(['xcrun', 'metal-as', str(HERE / 'air' / 'mtl_load.ll'), '-o', str(cls.tmp / 'mtl_load-27.air')],
                       check=True)
        subprocess.run(['xcrun', 'metal-as', str(HERE / 'air' / 'crash_cast.ll'), '-o', str(cls.tmp / 'crash_cast-27.air')],
                       check=True)
        for src in ('inserts', 'raytracing', 'imageblock', 'argbuf_texture', 'argbuf_texture_callee', 'argbuf_sample', 'stencil', 'icb_encode', 'plain_forms', 'generic', 'generic_device',
                    'endless', 'endless_plain', 'max_threads', *CRASH_PROBES):
            subprocess.run(['xcrun', 'metal', '-c', str(HERE / 'air' / f'{src}.metal'), '-o', str(cls.tmp / f'{src}-27.air')],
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
            self.assertIn("the module's bfloat, 1 max_work_group_size entry,", r.stderr)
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
        # i32 (i32*, i32*, i32, ...), in the legacy form (the memory-flags operand dropped: airc_atomics)
        self.assertEqual(got['air.atomic.global.cmpxchg.weak.i32'], (1, 7, 8))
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

    def test_simdgroup_matrix_modules_pass_with_their_elements(self):
        # thread_elements() is vector elements 0 and 1 of a lane's value, as the runtime's blocks keep them: modules
        # that read or write them pass the check; the kernel's width decides after 3802 (air_matrix_width)
        for src in ('matrix', 'matrix_elements'):
            mod = self.tmp / f'{src}-27.air'
            names = sorted(n.replace('.', '_') for n, (d, p, k) in self.decls(mod).items() if n.startswith('air.') and d)
            rt = self.tmp / f'{src}.split'
            rt.write_bytes(split(names))
            r = self.run_driver('check', mod, rt)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn('air.simdgroup_matrix_8x8_load.v64f32.p1f32', ' '.join(self.decls(mod)))

    def test_simdgroup_matrix_kernels_need_32_lanes(self):
        def reply(simd, kernels=1, token=23, extra=b''):
            """A 3802 reply: a section list (an empty type 5, the driver section) whose kernel binary is Intel's
            program binary ("CTNI", one kernel, its patch list with the execution environment)."""
            name = b'k\0\0\0\0\0\0\0'
            env = struct.pack('<II6I', token, 32, 0, 0, 0, simd, 1 << (simd // 8 + 4), 0)  # X, Y, Z, largest SIMD, flags
            patch = struct.pack('<II', 18, 16) + bytes(8) + env + extra
            heap = bytes(64)
            kernel = struct.pack('<IQ7I', 0x12345678, 0, 0, len(name), len(patch), len(heap), 0, 32, 16)
            prog = b'CTNI' + struct.pack('<6I', 0x3ff, 9, 8, kernels, 9, 0) + kernel + name + heap + bytes(32 + 16) + patch
            data = struct.pack('<4I', 1, 3, 16, len(prog)) + prog
            out = struct.pack('<Q', 2) + struct.pack('<QQ', 5, 0) + struct.pack('<QQ', 0, len(data)) + data
            return out + bytes(-len(out) % 8)
        for simd, rc in ((32, 0), (16, 7), (8, 7)):
            f = self.tmp / f'reply{simd}'
            f.write_bytes(reply(simd))
            r = self.run_driver('width', f)
            self.assertEqual((r.stdout.split()[0], r.returncode), (str(simd), rc), r.stdout + r.stderr)
            if rc:
                self.assertIn(f'built this simdgroup_matrix kernel for {simd} lanes', r.stdout)
        for bad in (reply(32, kernels=2), reply(32, token=99), reply(32, extra=struct.pack('<II6I', 23, 32, 0, 0, 0, 16, 0, 0)),
                    reply(32)[:-60], reply(24)):
            f = self.tmp / 'reply-bad'
            f.write_bytes(bad)
            r = self.run_driver('width', f)
            self.assertEqual((r.stdout.split()[0], r.returncode), ('0', 7), r.stdout)
            self.assertIn('could not be read', r.stdout)

    def test_multisample_arrays_are_refused_before_the_downgrade(self):
        r = self.run_driver('rewrite', self.tmp / 'ms_array-27.air', self.tmp / 'ms.air')
        self.assertEqual(r.returncode, 5, r.stderr)
        self.assertIn('multisample array texture', r.stdout)
        # and before a specialization, which 31001 asserts on while it reads the module
        r = self.run_driver('specialize', self.tmp / 'ms_array-27.air')
        self.assertEqual(r.returncode, 6, r.stderr)
        self.assertIn('multisample array texture', r.stdout)
        self.assertEqual(self.run_driver('specialize', self.tmp / 'reads-27.air').returncode, 0)

    def test_dynamic_inserts_into_narrow_vectors_become_selects(self):
        src, out = self.tmp / 'inserts-27.air', self.tmp / 'inserts-27x.air'
        r = self.run_driver('rewrite', src, out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('4 dynamic narrow insert(s)', r.stderr)  # ushort4, uchar3, bool4, the scan's ushort4; not uint4
        dynamic = re.compile(r'insertelement <(\d+) x (i\d+)> \S+, i\d+ \S+, i\d+ %')  # the lane not a constant
        left = [m.groups() for m in dynamic.finditer(self.text(out))]
        self.assertEqual(left, [('4', 'i32')], left)

    def test_device_features_the_hd4000_lacks_are_refused_before_the_downgrade(self):
        for src, why in (('raytracing', '(ray tracing)'), ('imageblock', 'ib_fragment (imageblock data: tile memory)'),
                         ('argbuf_texture', 'ab_write (a write to a texture read from memory (an argument buffer))'),
                         ('argbuf_texture_callee', 'ab_write_callee (a write to a texture read from memory'),
                         ('icb_encode', 'indirect command buffers: a device feature the HD 4000 answers NO'),
                         ('stencil', 'stencil_out (a stencil value written by the fragment function: the HD 4000 cannot export stencil)'),
                         ('generic_device', 'the generic address space (a pointer from device')):
            r = self.run_driver('rewrite', self.tmp / f'{src}-27.air', self.tmp / f'{src}-x.air')
            self.assertEqual(r.returncode, 5, src + r.stdout + r.stderr)
            self.assertIn(why, r.stdout)
        # sampled, read in a callee, the kernel's own texture written in a callee: not refused (its read is translated)
        r = self.run_driver('rewrite', self.tmp / 'argbuf_sample-27.air', self.tmp / 'abs.air')
        self.assertIn(r.returncode, (0, 3), r.stdout + r.stderr)

    def test_coherent_access_and_rate_map_decoding_become_plain_operations(self):
        src, out = self.tmp / 'plain_forms-27.air', self.tmp / 'plain_forms-x.air'
        r = self.run_driver('rewrite', src, out)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn('6 coherent, unchecked or rate-map call(s) made plain operations', r.stderr)
        text = self.text(out)
        for gone in ('device_coherent', 'map_screen_to_physical', 'map_physical_to_screen'):
            self.assertNotIn(gone, text)
        self.assertEqual(text.count('load volatile'), 2, text)
        self.assertEqual(text.count('store volatile'), 2, text)

    def test_generic_address_space_from_private_becomes_private(self):
        src, out = self.tmp / 'generic-27.air', self.tmp / 'generic-27x.air'
        self.assertIn('addrspace(8)', self.text(src))
        r = self.run_driver('rewrite', src, out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("the module's generic address space translated", r.stderr)
        text = self.text(out)
        self.assertNotIn('addrspace(8)', text)
        self.assertNotIn('addrspacecast', text)

    def test_kernel_limit_is_dropped_and_kept_for_the_reply(self):
        r = self.run_driver('rewrite', self.tmp / 'max_threads-27.air', self.tmp / 'mt.air')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('1 max_work_group_size entry', r.stderr)
        self.assertNotIn('air.max_work_group_size', self.text(self.tmp / 'mt.air'))

    def test_guard_refuses_endless_loops_with_a_branch_and_mtl_loads(self):
        rt = self.tmp / 'endless.split'  # every block the modules call, so only the loops are checked
        names = {n.replace('.', '_') for src in ('endless', 'endless_plain')
                 for n, (d, p, k) in self.decls(self.tmp / f'{src}-27.air').items() if n.startswith('air.') and d}
        rt.write_bytes(split(sorted(names | {'air_wg_barrier'})))
        r = self.run_driver('check', self.tmp / 'endless-27.air', rt)
        self.assertEqual(r.returncode, 4, r.stdout + r.stderr)
        self.assertIn('endless_branch has a loop that never exits with a branch inside it', r.stdout)
        self.assertEqual(self.run_driver('check', self.tmp / 'endless_plain-27.air', rt).returncode, 0)
        r = self.run_driver('check', self.tmp / 'mtl_load-27.air', rt)
        self.assertEqual(r.returncode, 4, r.stdout + r.stderr)
        self.assertIn('no implementation of mtl.force_not_checked.load.i64.p1', r.stdout)

    def test_crash_forms_become_forms_3802_compiles(self):
        # (float exchanges, atomic declarations, null compares, unaligned stores, sample offsets, 64-bit shifts and
        # conversions, private 16-bit tables) translated per probe; crash_kernels has each graphics-only form in a
        # kernel: left alone
        want = {'crash_atomics': (1, 8, 0, 0, 0, 0, 0), 'crash_null': (0, 0, 2, 0, 0, 0, 0),
                'crash_unaligned': (0, 0, 0, 5, 0, 0, 0), 'crash_offsets': (0, 0, 0, 0, 4, 0, 0),
                'crash_shift64': (0, 0, 0, 0, 0, 10, 0), 'crash_private16': (0, 0, 0, 0, 0, 0, 6)}
        for src, counts in want.items():
            out = self.tmp / f'{src}-27x.air'
            r = self.run_driver('rewrite', self.tmp / f'{src}-27.air', out)
            self.assertEqual(r.returncode, 0, (src, r.stderr))
            self.assertEqual(tuple(map(int, re.search(CRASH_COUNTS, r.stderr).groups())), counts, src)
        d = self.decls(self.tmp / 'crash_atomics-27x.air')
        arity = {n: p for n, (_, p, _) in d.items() if n.startswith('air.atomic.')}
        self.assertNotIn('air.atomic.global.xchg.f32', arity)  # the i32 exchange on the same bits
        self.assertEqual(arity, {'air.atomic.global.xchg.i32': 5, 'air.atomic.local.store.i32': 5, 'air.atomic.local.xchg.i32': 5,
                                 'air.atomic.global.load.i32': 4, 'air.atomic.global.cmpxchg.weak.i32': 7,
                                 'air.atomic.global.add.u.i32': 5, 'air.atomic.global.max.u.i32': 5,
                                 'air.atomic.global.store.i32': 5})
        self.assertFalse([n for n in self.decls(self.tmp / 'crash_shift64-27x.air') if re.match(r'air\.convert\.[us]\.v?\d*i64\.f\.', n)])
        self.assertIn('air.get_width_texture_2d', self.decls(self.tmp / 'crash_offsets-27x.air'))  # the normalized offset
        self.assertEqual(self.run_driver('rewrite', self.tmp / 'crash_kernels-27.air', self.tmp / 'k.air').returncode, 3)

    def test_crash_forms_without_a_form_are_refused(self):
        for src, why in (('crash_refused', 'tri_vertex (a pointer loaded from device memory in a vertex or fragment function)'),
                         ('crash_cast', 'helper (a call through a function cast to another parameter list)')):
            r = self.run_driver('rewrite', self.tmp / f'{src}-27.air', self.tmp / 'x.air')
            self.assertEqual(r.returncode, 5, r.stderr)
            self.assertIn(why, r.stdout)

    def test_fragment_input_byte_store_addresses_are_copied(self):
        out = self.tmp / 'crash_bytes-27x.air'
        r = self.run_driver('rewrite', self.tmp / 'crash_bytes-27.air', out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('3 fragment input byte store address(es) translated', r.stderr)  # fq's q; fv's q and sample_id
        self.assertEqual(self.decls(out)['air.max.u.i32'], (1, 2, 8))  # i32 (i32, i32)

    def test_run_time_offset_with_a_mipmapped_sampler_is_refused(self):
        r = self.run_driver('rewrite', self.tmp / 'crash_offset_mip-27.air', self.tmp / 'x.air')
        self.assertEqual(r.returncode, 5, r.stderr)
        self.assertIn('heat (a texel offset known only at run time, with a sampler that is not a constexpr one', r.stdout)

    def test_fragment_byte_store_results_match_27s_own_on_this_gpu(self):
        tool = self.tmp / 'bytes_gpu'
        subprocess.run(['xcrun', 'clang', '-fobjc-arc', '-framework', 'Foundation', '-framework', 'Metal',
                        str(HERE / 'bytes_gpu.m'), '-o', str(tool)], check=True)
        x = self.tmp / 'crash_bytes-27y.air'
        self.assertEqual(self.run_driver('rewrite', self.tmp / 'crash_bytes-27.air', x).returncode, 0)
        for air, lib in ((self.tmp / 'crash_bytes-27.air', 'bytes-a'), (x, 'bytes-b')):
            subprocess.run(['xcrun', 'metallib', str(air), '-o', str(self.tmp / f'{lib}.metallib')], check=True)
        r = subprocess.run([str(tool), str(self.tmp / 'bytes-a.metallib'), str(self.tmp / 'bytes-b.metallib')],
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_crash_form_results_match_27s_own_on_this_gpu(self):
        # 27's build and the translation of every crash probe with a result, on this Mac's GPU: every output byte equal
        # (kernels, and tri_vertex + solid_fragment as a render pass; render:nil leaves the null-compared pointers unbound)
        tool = self.tmp / 'crash_gpu'
        subprocess.run(['xcrun', 'clang', '-fobjc-arc', '-O1', '-Wall', '-framework', 'Foundation', '-framework', 'Metal',
                        str(HERE / 'crash_gpu.m'), '-o', str(tool)], check=True)
        cases = {'crash_atomics': ['xchg_global', 'xchg_local', 'xchg_float', 'mixed'],
                 'crash_unaligned': ['packed_device', 'packed_threadgroup'],
                 'crash_offsets': ['offsets_3d', 'offsets_2d', 'offsets_normalized', 'offsets_helper'],
                 'crash_shift64': ['render'], 'crash_null': ['render', 'render:nil'], 'crash_private16': ['render']}
        for src, names in cases.items():
            libs = []
            for air in (self.tmp / f'{src}-27.air', self.tmp / f'{src}-27g.air'):
                if air.name.endswith('g.air'):
                    self.assertEqual(self.run_driver('rewrite', self.tmp / f'{src}-27.air', air).returncode, 0)
                lib = air.with_suffix('.metallib')
                subprocess.run(['xcrun', 'metallib', str(air), '-o', str(lib)], check=True)
                libs.append(lib)
            r = subprocess.run([str(tool), *map(str, libs), *names], capture_output=True, text=True)
            if r.returncode == 3:
                self.skipTest('no Metal device')
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertEqual(r.stdout.count(' 0 of '), len(names), r.stdout)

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
            for src in ('reads', 'fence', 'logging', 'grads', 'bfloat', 'float_cas', 'tg_bool', 'inserts', 'generic',
                        'argbuf_sample', 'endless_plain', 'max_threads'):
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

    def replay(self, d, src, kernel, *env):
        """host-replay.sh's line and log for KERNEL of tests/air/SRC.metal."""
        hostrt, bundle = os.environ['METAL_ADAPTER_HOSTRT'], Path(os.environ['METAL_ADAPTER_BUNDLE'])
        air, lib = d / f'{src}.air', d / f'{src}.metallib'
        if not lib.exists():
            if (HERE / 'air' / f'{src}.ll').exists():
                subprocess.run(['xcrun', 'metal-as', str(HERE / 'air' / f'{src}.ll'), '-o', str(air)], check=True)
            else:
                subprocess.run(['xcrun', 'metal', '-c', str(HERE / 'air' / f'{src}.metal'), '-o', str(air)], check=True)
            subprocess.run(['xcrun', 'metallib', str(air), '-o', str(lib)], check=True)
        name = '-'.join([kernel, *(e.split('=')[-1] for e in env)])
        r = subprocess.run([str(HERE.parent / 'host-replay.sh'), hostrt, str(bundle), str(d / 'runs'), name, kernel,
                            os.path.relpath(lib, bundle / 'lib'), f'HAO_METAL_COMPAT={os.environ["METAL_ADAPTER_COMPAT"]}',
                            *env], capture_output=True, text=True)
        return r.stdout, (d / 'runs' / name / 'log.txt').read_text(errors='replace')

    def test_refusals_are_failed_compiles_not_process_ends(self):
        with tempfile.TemporaryDirectory(prefix='airpass-replay-') as d:
            d = Path(d)
            for src, kernel, why in (('raytracing', 'rt_intersect', '(ray tracing)'),
                                     ('argbuf_texture', 'ab_write', 'a write to a texture read from memory'),
                                     ('generic_device', 'generic_device', 'the generic address space'),
                                     ('endless', 'endless_branch', 'a loop that never exits with a branch inside it')):
                line, log = self.replay(d, src, kernel)
                self.assertIn('status=NO-PIPELINE', line, log[-2000:])
                self.assertIn('exit=1 ', line)
                self.assertIn(why, line)

    def test_simdgroup_matrix_kernels_compile_only_at_32_lanes(self):
        # load, store and thread_elements() alone: 32 lanes, a pipeline; a multiply_accumulate (shuffles): 16 lanes,
        # a failed compile that names the width
        with tempfile.TemporaryDirectory(prefix='airpass-replay-') as d:
            d = Path(d)
            for src, kernel in (('matrix', 'tg'), ('matrix_elements', 'elems')):
                line, log = self.replay(d, src, kernel)
                self.assertIn('status=COMPILE-OK', line, log[-2000:])
                self.assertIn('threadExecutionWidth=32', line)
                self.assertIn('simdgroup_matrix kernel compiled for 32 lanes', log)
            line, log = self.replay(d, 'matrix', 'gemm')
            self.assertIn('status=NO-PIPELINE', line, log[-2000:])
            self.assertIn('exit=1 ', line)
            self.assertIn('built this simdgroup_matrix kernel for 16 lanes', line)

    def test_crash_forms_compile_or_are_refused(self):
        # each reduced form ended the compiler's process before: now a pipeline, or a failed compile with the reason
        with tempfile.TemporaryDirectory(prefix='airpass-replay-') as d:
            d, bad = Path(d), []
            for src, cases in (('crash_atomics', ['xchg_global', 'xchg_local', 'xchg_float', 'mixed']),
                               ('crash_unaligned', ['packed_device', 'packed_threadgroup']),
                               ('crash_offsets', ['offsets_3d', 'offsets_2d', 'offsets_normalized', 'offsets_helper']),
                               ('crash_null', ['render-color']), ('crash_shift64', ['render-color']),
                               ('crash_private16', ['render-color']),
                               ('crash_kernels', ['null_kernel', 'shift_kernel', 'device_pointer_kernel', 'table_kernel'])):
                for case in cases:
                    line, log = self.replay(d, src, case)
                    if 'status=COMPILE-OK' not in line:
                        bad.append((src, line, log[-1500:]))
            self.assertEqual(bad, [])
            for src, case, why in (('crash_refused', 'render-color', 'a pointer loaded from device memory'),
                                   ('crash_cast', 'cast_call', 'a call through a function cast')):
                line, log = self.replay(d, src, case)
                self.assertIn('status=NO-PIPELINE', line, log[-2000:])
                self.assertIn(why, line)

    def test_pipeline_maximum_is_the_least_of_driver_kernel_and_descriptor(self):
        with tempfile.TemporaryDirectory(prefix='airpass-replay-') as d:
            d = Path(d)
            for kernel, env, want in (('limited256', (), 256), ('unlimited', (), 1024),
                                      ('limited256', ('HAO_TEST_MAX_THREADS=128',), 128),
                                      ('unlimited', ('HAO_TEST_MAX_THREADS=128',), 128),
                                      ('limited256', ('HAO_TEST_MAX_THREADS=512',), 256),
                                      ('unlimited', ('HAO_TEST_MAX_THREADS=512',), 512)):
                line, log = self.replay(d, 'max_threads', kernel, *env)
                self.assertIn('status=COMPILE-OK', line, log[-2000:])
                self.assertIn(f'maxTotalThreadsPerThreadgroup={want}', line, (kernel, env))
