"""census27.py without Apple files: the lenient MTLB function reader, the driver-log parser and classifier, the
baseline comparison, and the committed baselines' consistency. Run:
python3.14 -I -B -m unittest discover -s metal/shaders/census27/tests"""
import argparse
import contextlib
import importlib.util
import io
import json
from pathlib import Path
import struct
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('census27', HERE.parent / 'census27.py')
census27 = importlib.util.module_from_spec(spec); spec.loader.exec_module(census27)


def tag(name, payload):
    return name + struct.pack('<H', len(payload)) + payload


def mtlb(functions):
    """A minimal MTLB: header, function list (NAME, TYPE, VERS), nothing else; enough for mtlb_types."""
    entries = b''
    for name, ftype, lang in functions:
        body = tag(b'NAME', name.encode() + b'\0') + tag(b'TYPE', bytes([ftype])) + \
            tag(b'VERS', struct.pack('<4H', 2, 9, *lang)) + b'ENDT'
        entries += struct.pack('<I', 4 + len(body)) + body
    flist = struct.pack('<I', len(functions)) + entries
    header = b'MTLB' + struct.pack('<HHH', 0x8001, 2, 9) + bytes(6)
    header += struct.pack('<9Q', 88 + len(flist), 88, len(flist) - 4, 0, 0, 0, 0, 0, 0)
    return header + flist


class Reader(unittest.TestCase):
    def test_types_and_language(self):
        data = mtlb([('v', 0, (4, 1)), ('f', 1, (3, 2)), ('k', 2, (2, 4)), ('linked', 3, (4, 1))])
        self.assertEqual(census27.mtlb_types(data), [('v', 0, '4.1'), ('f', 1, '3.2'), ('k', 2, '2.4'), ('linked', 3, '4.1')])

    def test_not_a_library(self):
        self.assertEqual(census27.mtlb_types(b'\x00' * 100), [])
        self.assertEqual(census27.partner_hints(b'junk', []), {})


LOG = '''[census] device Intel HD Graphics 4000
[census] LIB 0 status=OK functions=6
[census] BEGIN 0 0 good_kernel
[census] FN 0 0 type=3 constants=0
[census] END 0 0 status=OK stage=compute err=-
[census] BEGIN 0 1 blend_fragment
[census] FN 0 1 type=2 constants=0
[census] END 0 1 status=FAIL stage=fragment err=CompilerError/2 the legacy compiler cannot read this function: error: unresolved visible function reference: custom_blend | x
[census] BEGIN 0 2 lonely_fragment
[census] FN 0 2 type=2 constants=0
[standin] #7 downgrade: type 7 to 31001, 100 B, module 80 B, name lonely_fragment, 0 linked function(s)
[standin] #7 3802 reply status=0 size=100 err=-
[standin] #8 downgrade: type 7 to 31001, 100 B, module 80 B, name census_vertex, 0 linked function(s)
[standin] #8 3802 reply status=2 size=0 err=Link failed: fragment input uv was not found in vertex shader outputs
[census] END 0 2 status=FAIL stage=fragment-no-partner err=CompilerError/2 Link failed: fragment input uv was not found in vertex shader outputs
[census] BEGIN 0 3 tile_kernel
[census] FN 0 3 type=3 constants=0
[q2log] error MTLCompiler fmt="LLVM ERROR: %s" arg0="undefined reference to `air_imageblock_data()'"
[census] CRASH 0 3 signal=6
7   libIGIL-Metal.dylib                  0x1 _ZN24IGILErrorMessageHandlers39reportUnsupportedFunctionReferenceErrorEN4llvm9StringRefE + 0
[census] BEGIN 0 4 linked_only
[census] END 0 4 status=SKIP stage=no-stage err=-
[census] BEGIN 0 6 bf16_kernel
[census] FN 0 6 type=3 constants=0
[census] END 0 6 status=FAIL stage=compute err=CompilerError/2 the legacy compiler cannot read this function: the downgraded module is not readable (a type the HD 4000 compiler lacks, such as bfloat)
[census] BEGIN 0 7 interp_fragment
[census] FN 0 7 type=2 constants=0
[census] END 0 7 status=FAIL stage=fragment err=CompilerError/2 the legacy compiler cannot read this function: the HD 4000 compiler has no implementation of air.interpolate_center_perspective.v4f32
[census] BEGIN 0 8 ms_array_kernel
[census] FN 0 8 type=3 constants=0
[census] END 0 8 status=FAIL stage=compute err=CompilerError/2 the legacy compiler cannot read this function: the HD 4000 compilers cannot take air.read_texture_2d_ms_array.v4f32 (a multisample array texture)
[census] BEGIN 0 9 rt_kernel
[census] FN 0 9 type=3 constants=0
[census] END 0 9 status=FAIL stage=compute err=CompilerError/2 the legacy compiler cannot read this function: the HD 4000 compilers cannot take air.intersect.instancing (ray tracing)
[census] BEGIN 0 10 endless_kernel
[census] FN 0 10 type=3 constants=27
[census] END 0 10 status=FAIL stage=compute err=CompilerError/2 the legacy compiler cannot read this function: endless_kernel has a loop that never exits with a branch inside it
[census] BEGIN 0 11 checked_kernel
[census] FN 0 11 type=3 constants=0
[census] END 0 11 status=FAIL stage=compute err=CompilerError/2 the legacy compiler cannot read this function: the HD 4000 compiler has no implementation of mtl.force_not_checked.load.i64.p1
[census] BEGIN 0 12 bins_kernel
[census] FN 0 12 type=3 constants=27
[census] LOOP-RETRY constants=numbers-1 err=CompilerError/2 the legacy compiler cannot read this function: bins_kernel has a loop that never exits with a branch inside it
[census] END 0 12 status=OK stage=compute err=-
[census] BEGIN 0 13 bvh_kernel
[census] FN 0 13 type=3 constants=27
[standin] #9 air: bvh_kernel has a loop that never exits with a branch inside it
[census] LOOP-RETRY constants=numbers-1 err=CompilerError/2 the legacy compiler cannot read this function: bvh_kernel has a loop that never exits with a branch inside it
[census] END 0 13 status=FAIL stage=compute err=CompilerError/2 the legacy compiler cannot read this function: the HD 4000 compilers cannot take air.intersect.instancing (ray tracing)
[census] BEGIN 0 14 stage_in_kernel
[census] FN 0 14 type=3 constants=0
[census] END 0 14 status=FAIL stage=stage-input-descriptor err=stage_in type 60
[census] BEGIN 0 15 picked_kernel
[census] FN 0 15 type=3 constants=3
[census] REFUSED constants=0 err=MTLLibraryErrorDomain/3 error: texture argument a has invalid location (<0,1>) in picked_kernel
[census] RETRY constants=1
[census] REFUSED constants=1 err=MTLLibraryErrorDomain/3 error: texture argument a has invalid location (<1,1>) in picked_kernel
[census] RETRY constants=required-0
[census] END 0 15 status=OK stage=compute err=-
[census] BEGIN 0 16 mma_kernel
[census] FN 0 16 type=3 constants=0
[census] END 0 16 status=FAIL stage=compute err=CompilerError/2 the HD 4000 compiler built this simdgroup_matrix kernel for 16 lanes; simdgroup_matrix needs a 32-lane SIMD-group
[census] BEGIN 0 5 hangs
[census] FN 0 5 type=3 constants=0
rosetta error: unexpectedly need to EmulateForward on a synchronous exception
'''


class Parse(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        out = Path(self.tmp.name)
        libs = [dict(path='/System/A.metallib', kind='MTLB', size=1, function_language={'good_kernel': '4.1'}),
                dict(path='/System/archive.metallib', kind='fat', size=1),
                dict(path='/System/index.metallib', kind='indexed-LLVM', size=1),
                dict(path='/System/Library/Extensions/AGXMetalG14X.bundle/Contents/Resources/tensor.metallib', kind='MTLB', size=1)]
        (out / 'inventory.json').write_text(json.dumps(dict(system_build='27X1', libraries=libs)))
        shard = out / 'shard-00'
        shard.mkdir()
        (shard / 'libs.txt').write_text('/root/System/A.metallib\t\x1f\n/root/System/archive.metallib\t\n/root/System/index.metallib\t\n'
                                       '/root/System/Library/Extensions/AGXMetalG14X.bundle/Contents/Resources/tensor.metallib\t\n')
        (shard / 'attempt-000.txt').write_text(LOG)
        (shard / 'attempt-001.txt').write_text('[census] LIB 1 status=FAIL err=MTLLibraryErrorDomain/1 no AIR slice\n'
                                               '[census] ARCHIVE 1 status=OK pipeline=OK err=-\n'
                                               '[census] LIB 2 status=OK functions=0\n[census] ARCHIVE 2 status=OK pipeline=OK err=-\n'
                                               '[census] LIB 3 status=OK functions=2\n[census] BEGIN 3 0 agx_runtime\n'
                                               '[census] FN 3 0 type=3 constants=0\n'
                                               '[census] END 3 0 status=FAIL stage=compute err=CompilerError/2 unable to copy bitcode for function \n'
                                               '[census] BEGIN 3 1 agx_linked\n[census] END 3 1 status=SKIP stage=no-stage err=-\n'
                                               '[census] DONE\n')
        self.out = out

    def tearDown(self):
        self.tmp.cleanup()

    def test_crash_form_refusals(self):
        for why, cls in (('the HD 4000 compilers cannot take f (a call through a function cast to another parameter list)',
                          'refused-function-cast'),
                         ('the HD 4000 compilers cannot take v (a pointer loaded from device memory in a vertex or '
                          'fragment function)', 'refused-device-pointer'),
                         ('the HD 4000 compilers cannot take f (a stencil value written by the fragment function: the HD '
                          '4000 cannot export stencil)', 'refused-stencil-export')):
            record = dict(status='FAIL', stage='vertex', notes=[],
                          err='CompilerError/2 the legacy compiler cannot read this function: ' + why)
            self.assertEqual(census27.classify(record)[0], cls)

    def test_classes(self):
        _, _, records = census27.parse(self.out)
        got = {name: census27.classify(r)[0] for (_, name), r in records.items()}
        self.assertEqual(got, {'good_kernel': 'ok', 'blend_fragment': 'visible-function', 'lonely_fragment': 'ok-fragment-unlinked',
                               'tile_kernel': 'crash-igil-unsupported-function', 'linked_only': 'not-a-pipeline-stage',
                               'hangs': 'host-rosetta', 'bf16_kernel': 'refused-unreadable-module',
                               'interp_fragment': 'compile-intrinsic', 'ms_array_kernel': 'refused-multisample-array',
                               'rt_kernel': 'refused-ray-tracing', 'endless_kernel': 'refused-endless-loop',
                               'checked_kernel': 'compile-intrinsic', 'bins_kernel': 'ok', 'bvh_kernel': 'refused-ray-tracing',
                               'stage_in_kernel': 'census-vertex-descriptor', 'picked_kernel': 'ok',
                               'agx_runtime': 'compile-other', 'agx_linked': 'not-a-pipeline-stage',
                               'mma_kernel': 'refused-matrix-width'})
        bins = next(r for (_, n), r in records.items() if n == 'bins_kernel')
        self.assertTrue(bins['notes'][0].startswith('[census] LOOP-RETRY'))
        checked = next(r for (_, n), r in records.items() if n == 'checked_kernel')
        self.assertEqual(census27.classify(checked)[1], 'mtl.force_not_checked_load')
        interp = next(r for (_, n), r in records.items() if n == 'interp_fragment')
        self.assertEqual(census27.classify(interp)[1], 'air.interpolate_center_perspective')
        for name in ('air.load.implicit_imageblock.v4f32', 'air_load_implicit_imageblock_v4f32'):
            self.assertEqual(census27.family(name), 'air.load_implicit_imageblock')
        self.assertEqual(census27.family('air.map_screen_to_physical_coordinates.p2i8'),
                         census27.family('air_map_screen_to_physical_coordinates_p2i8'))
        tile = next(r for (_, n), r in records.items() if n == 'tile_kernel')
        self.assertEqual(census27.classify(tile)[1], 'air_imageblock_data')

    def test_baseline_and_verdicts(self):
        base = self.out / 'base.json'
        census27.summary(argparse.Namespace(out=self.out, baseline=base))
        b = json.loads(base.read_text())
        d = b['libraries_detail']
        self.assertEqual(d['/System/A.metallib']['verdict'], 'fails')
        self.assertEqual(sorted(census27.failing_of(d['/System/A.metallib'])),
                         ['bf16_kernel', 'blend_fragment', 'bvh_kernel', 'checked_kernel', 'endless_kernel', 'hangs',
                          'interp_fragment', 'mma_kernel', 'ms_array_kernel', 'rt_kernel', 'stage_in_kernel', 'tile_kernel'])
        self.assertEqual(d['/System/archive.metallib']['verdict'], 'binary-archive')
        self.assertEqual(d['/System/index.metallib']['verdict'], 'llvm-module-index')
        self.assertEqual(b['by_language']['4.1'], {'ok': 1})
        agx = d['/System/Library/Extensions/AGXMetalG14X.bundle/Contents/Resources/tensor.metallib']
        # an Apple GPU driver's resource: its failures are not applicable on this GPU and not failing
        self.assertEqual(agx['verdict'], 'agx-driver-resource')
        self.assertEqual(agx['counts'], {'agx-driver-resource': 1, 'not-a-pipeline-stage': 1})
        self.assertNotIn('failing', agx)
        self.assertEqual(b['classes']['agx-driver-resource'], 1)
        self.assertEqual(b['loop_retry'], {'ok': 1, 'refused-ray-tracing': 1})

    def test_compare_finds_new_failures(self):
        old, new = self.out / 'old.json', self.out / 'new.json'
        census27.summary(argparse.Namespace(out=self.out, baseline=old))
        b = json.loads(old.read_text())
        b['libraries_detail']['/System/A.metallib']['failing'].setdefault('crash-llvm-fatal', {})['x'] = ['good_kernel']
        new.write_text(json.dumps(b))
        self.assertEqual(census27.compare(argparse.Namespace(old=old, new=new)), 1)
        self.assertEqual(census27.compare(argparse.Namespace(old=new, new=old)), 0)
        # a function failing in both with another class is listed, not a new failure
        b = json.loads(old.read_text())
        a = b['libraries_detail']['/System/A.metallib']['failing']
        rt = a.pop('refused-ray-tracing')
        a.setdefault('compile-other', {}).update(rt)
        new.write_text(json.dumps(b))
        listing = io.StringIO()
        with contextlib.redirect_stdout(listing):
            self.assertEqual(census27.compare(argparse.Namespace(old=old, new=new)), 0)
        self.assertIn('changed /System/A.metallib bvh_kernel: refused-ray-tracing -> compile-other', listing.getvalue())


class Baselines(unittest.TestCase):
    def test_committed_baselines_add_up(self):
        files = sorted(HERE.parent.glob('baseline-*.json'))
        for f in files:
            b = json.loads(f.read_text())
            self.assertEqual(b['format'], 1)
            self.assertEqual(f.name, f'baseline-{b["system_build"]}.json')
            self.assertEqual(len(b['libraries_detail']), b['libraries'])
            self.assertEqual(sum(b['classes'].values()), b['functions'])
            counted = {}
            for lib in b['libraries_detail'].values():
                for k, v in lib['counts'].items():
                    counted[k] = counted.get(k, 0) + v
                for fn, cls in census27.failing_of(lib).items():
                    self.assertNotIn(cls, census27.PASSING + census27.NOT_APPLICABLE, fn)
            self.assertEqual(counted, b['classes'])
            self.assertLess(f.stat().st_size, 1 << 20)   # the repository's file size limit


if __name__ == '__main__':
    unittest.main()
