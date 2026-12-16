"""metal-adapter: the shim's Metal27 selector table (src/selectors.m).
python3.14 -I -B -m unittest discover -s metal/adapter/tests -k Selectors

Without Apple binaries (Xcode and Rosetta needed): the installed shim (built with an empty layout table, as in
test_installed.py) and a fake driver image (tests/selectors_fake_driver.m: classes named and placed like OCLP's HD 4000
driver, each a direct subclass of the 27 base class the real one subclasses, in a FakeGraphicsMTLDriver.bundle) are
loaded under Rosetta into a process whose Metal is the host's own x86_64 27 Metal, which has the same abstract stubs.
tests/selectors_probe.m installs the table with that Metal as 27's, makes a device of the fake driver (the attach runs
from 27's -[MTLIOAccelDevice initWithAcceleratorPort:], as on the target) and calls every selector of the table on
the fake driver's objects.

Checked: before, 27's stubs answer (and raise) or nothing answers; after, every selector answers from the shim without
raising: residency sets no-ops, newResidencySetWithDescriptor: and the other unsupported factories nil with
NSCocoaErrorDomain/NSFeatureUnsupportedError, the stride setters forwarded to the static calls with their arguments,
barriers on every encoder kind, compute useHeap(s), depth bounds, texture views from a descriptor (format, type, ranges,
swizzle), sparse tiers none, firstMipmapInTail/tailSizeInBytes, forwardProgressUsage, the metalold-selectors device
answers (stret tile sizes, newBufferWithDescriptor:), the IOSurface slice rule, the target architecture of zeros (and
no recompiled-archive lookup or record), no indirect command buffer and the execute calls ignored, counters, splits,
object and mesh stage state and function tables ignored, function handles and binary-function pipelines nil (with
the error), commitWithDeadline: forwarded to commit; the protocol gaps 27 leaves on these classes (dashboards, tensor
copies, the colour attachment map, tools SPI, threadgroup packing, sparseSurfaceDefaultValue, persistent threadgroups,
the specialization descriptor, the depth-stencil state's IDs, heap backing swaps); the driver's own answer and another
image's answer (libargbuf's hook) are kept, a subclass inherits, a class without a table entry is untouched, a second
attach adds nothing, HAO_METAL27_SELECTORS=0 adds nothing; the shim links neither Foundation nor Metal.
With METAL_ADAPTER_HOSTRT and METAL_ADAPTER_BUNDLE: RenderBox's binary archive through the real driver, and every
protocol method the real driver's classes owe 27 answered by the driver, 27's own code or the shim (none left to an
abstract stub or to nobody)."""
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
TOOL = HERE.parent
MAKE = runpy.run_path(str(TOOL / 'make.py'))
INST = runpy.run_path(str(HERE / 'test_installed.py'))
CC = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-Wall']
NSERR = {'domain': 'NSCocoaErrorDomain', 'code': 3328}


@unittest.skipUnless(INST['have_clang']() and INST['rosetta'](), 'needs Xcode and Rosetta')
class Selectors(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        (cls.tmp / 'layouts.inc').write_text('')
        cls.shim = cls.tmp / 'shim-installed.dylib'
        subprocess.run(CC + ['-Wno-gnu-empty-initializer', '-Wno-zero-length-array', '-dynamiclib',
                             '-install_name', '@loader_path/shim-installed.dylib',
                             '-DMETAL27_UUID="00000000-0000-0000-0000-000000000000"', '-DHAO_METAL27_INSTALLED',
                             f'-I{cls.tmp}', f'-I{TOOL / "src"}', *(str(TOOL / 'src' / n) for n in MAKE['SHIM_SOURCES']),
                             '-o', str(cls.shim), '-lobjc', '-framework', 'CoreFoundation'], check=True)
        d = cls.tmp / 'FakeGraphicsMTLDriver.bundle/Contents/MacOS'
        d.mkdir(parents=True)
        cls.driver = d / 'FakeGraphicsMTLDriver'
        subprocess.run(CC + ['-dynamiclib', '-install_name', '@loader_path/FakeGraphicsMTLDriver',
                             str(HERE / 'selectors_fake_driver.m'), '-framework', 'Foundation', '-framework', 'Metal',
                             '-o', str(cls.driver)], check=True)
        cls.probe = cls.tmp / 'probe'
        subprocess.run(CC + [str(HERE / 'selectors_probe.m'), '-framework', 'Foundation', '-framework', 'Metal',
                             '-o', str(cls.probe)], check=True)
        INST['sign'](cls.shim, cls.driver, cls.probe)
        cls.on = cls.run_probe()
        cls.off = cls.run_probe(HAO_METAL27_SELECTORS='0')
        cls.capable = cls.run_probe(FAKE_CAPABLE='1')

    @classmethod
    def run_probe(cls, **env):
        r = subprocess.run(['/usr/bin/env', *[f'{k}={v}' for k, v in env.items()], str(cls.probe), str(cls.shim),
                            str(cls.driver)], capture_output=True, text=True, timeout=120)
        assert r.returncode == 0, r.stderr
        return json.loads(r.stdout)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def test_gaps_before(self):
        before = self.on['before']
        self.assertEqual(before['FakeIGAccelCommandQueue addResidencySet:'], 'metal')        # 27's abstract stub
        self.assertEqual(before['FakeIGAccelRenderCommandEncoder setDepthTestMinBound:maxBound:'], 'missing')
        self.assertEqual(self.on['before_call'], 'raised NSInvalidArgumentException')

    def test_every_selector_answers_from_the_shim(self):
        self.assertEqual(self.on['install'], 1)
        self.assertEqual(self.on['device_init'], 'ok')
        self.assertTrue(self.on['driver_init_ran'])
        for k, v in self.on['after'].items():
            if k in ('FakeIGAccelRenderCommandEncoder useResidencySet:', 'FakeIGAccelComputeCommandEncoder2 useHeap:'):
                continue
            self.assertEqual(v, 'shim', k)
        for k, v in self.on['calls'].items():
            self.assertTrue(v.startswith('ok'), (k, v))

    def test_no_ops_and_forwards(self):
        c = self.on['calls']
        self.assertEqual(c['vertex stride'].split('\n')[1:5], ['setVertexBuffer:offset:atIndex: 16 3',
                         'setVertexBuffers:offsets:withRange: 64 1 2', 'setVertexBufferOffset:atIndex: 32 4',
                         'setVertexBytes:length:atIndex: 4 5'])
        self.assertEqual(c['compute stride'].split('\n')[1:5], ['setBuffer:offset:atIndex: 16 3',
                         'setBuffers:offsets:withRange: 64 1 2', 'setBufferOffset:atIndex: 32 4',
                         'setBytes:length:atIndex: 4 5'])
        # MTLPixelFormatBGRA8Unorm 80, MTLTextureType2DArray 3, swizzle (blue, green, red, one) = 4 3 2 1
        self.assertIn('newTextureViewWithPixelFormat:textureType:levels:slices:swizzle: 80 3 1+2 3+4 4321', c['texture view'])
        self.assertIn('newTextureViewWithPixelFormat:textureType:levels:slices: 80 2 2+1 1+1', c['compressed view'])
        self.assertEqual(self.on['texture'], {'sparseTextureTier': 0, 'firstMipmapInTail': 5, 'tailSizeInBytes': 0})
        self.assertEqual(self.on['buffer'], {'sparseBufferTier': 0, 'tensor': 'nil', 'error': NSERR})
        self.assertEqual(self.on['forwardProgressUsage'], 0)

    def test_device(self):
        d = self.on['device']
        self.assertEqual(d['nil'], 1)
        self.assertEqual(d['errors'], [NSERR] * 4)          # residency set, graphs, CI filters, graphs SPI
        self.assertEqual(d['nil factory count'], 8)
        self.assertIn('newTextureWithDescriptor:iosurface:plane: 0x1234 1', d['iosurface slice 0'])
        self.assertEqual(d['buffer descriptor'].split('\n')[1:], ['newBufferWithLength:options: 4096 32', ''])
        # the fake device reports no sparse textures: no tile, whatever the driver's own method would say (the 11.7.10
        # driver's asserts); with FAKE_CAPABLE=1 the driver's answer is kept
        self.assertEqual(d['tile sizes'], [[0, 0, 0], [0, 0, 0]])
        self.assertNotIn('sparseTileSize', d['tile size'])

    def test_compute_pipeline_maximum_is_the_least_of_driver_kernel_and_descriptor(self):
        # kernel (compiler output trailer) / descriptor -> answer; the driver's own is 1024
        self.assertEqual(self.on['limits'], {'256/0': 256, '0/0': 1024, '256/128': 128, '2048/0': 1024, '0/512': 512})

    def test_answers_follow_the_capabilities(self):
        g = self.on['device']['gated answers']
        self.assertEqual(g, {'tile': [0, 0, 0], 'as': [0, 0, 0], 'heap as': [0, 0], 'sparse bytes': [0, 0], 'counters': False,
                             'as object': 'nil', 'dylib': 'nil', 'dylib error': NSERR})
        self.assertEqual(self.on['device']['gated'], 'ok\n')            # the driver's own size methods not called
        c = self.capable['device']
        self.assertEqual(c['gated answers']['tile'], [11, 22, 33])
        self.assertEqual(c['gated answers']['as'], [1, 2, 3])
        self.assertEqual(c['gated answers']['heap as'], [4096, 256])
        self.assertEqual(c['gated answers']['sparse bytes'][0], 65536)
        self.assertFalse(c['gated answers']['counters'])                   # still no counter set: NO
        self.assertIn('accelerationStructureSizesWithDescriptor:', c['gated'])
        self.assertEqual(c['tile sizes'], [[11, 22, 33], [11, 22, 33]])

    def test_features_the_device_does_not_have(self):
        """Indirect command buffers, counters, mesh and object state, function tables and handles, splits and the
        deadline commit: 27's answers raise (abstract stubs); the shim's do nothing, return nil (with the error where
        the call takes one) or forward (commitWithDeadline: to the driver's commit)."""
        b = self.on['before_calls']
        for k in ('render execute', 'mesh buffer', 'compute function table', 'blit counters', 'insertSplit',
                  'commitWithDeadline', 'device function handle'):
            self.assertEqual(b[k], 'raised NSInvalidArgumentException', k)
        c = self.on['calls']
        self.assertEqual(c['commit with deadline'], 'ok commit\n')
        for k in ('indirect command buffers', 'counters', 'splits', 'object and mesh state', 'function tables',
                  'function pointers'):
            self.assertEqual(c[k], 'ok', k)
        self.assertEqual(self.on['no features'], {'nil handles': 15, 'nil pipelines': 1, 'errors': [NSERR] * 6, 'icb': 'nil'})

    def test_protocol_gaps(self):
        """What 27 sends to the driver's classes and answers only with an abstract stub, or not at all (measured on the
        host replay with the real 11.7.10 driver): SPI no-ops, tensors and the attachment map reported once, the
        depth-stencil state's IDs, one persistent threadgroup, no specialization descriptor, no heap backing swap."""
        b = self.on['before']
        self.assertEqual(b['FakeIGDepthStencilState gpuResourceID'], 'metal')
        self.assertEqual(b['FakeIGAccelTexture sparseSurfaceDefaultValue'], 'missing')
        self.assertEqual(self.on['calls']['gaps'], 'ok')
        self.assertEqual(self.on['gaps'], {'sparseSurfaceDefaultValue': 0, 'persistent': 1, 'specialization': 'nil',
                                           'depthStencil': [0, 0, 1], 'heap': [0, 0]})

    def test_target_architecture(self):
        """27 answers nil for the device's target architecture and asserts on that when it loads or writes a binary
        archive; the shim's is all zeros (what MetalOld's patched-out assert left), and the two readers that test it
        for nil keep the nil answer."""
        self.assertEqual(self.on['before']['FakeIGAccelDevice targetDeviceArchitecture'], 'metal')
        d = self.on['device']
        self.assertEqual(d['architecture'], 'ok')
        self.assertEqual(d['architecture values'], ['MTLTargetDeviceArchitecture', 1, 0, 0, 0, 0, 1])
        self.assertEqual(self.off['after']['FakeIGAccelDevice targetDeviceArchitecture'], 'metal')

    def test_kept_inherited_and_untouched(self):
        a = self.on['after']
        self.assertEqual(a['FakeIGAccelRenderCommandEncoder useResidencySet:'], 'driver')
        self.assertIn('driver useResidencySet:', self.on['calls']['driver residency kept'])
        self.assertEqual(a['FakeIGAccelComputeCommandEncoder2 useHeap:'], 'other')
        self.assertEqual(a['FakeIGAccelComputeCommandEncoder2 useHeaps:count:'], 'shim')
        self.assertEqual(self.on['subclass_methods'], 0)
        self.assertEqual(self.on['subclass_answers'], 'shim')
        self.assertEqual(self.on['depth_stencil_added'], 3)      # gpuResourceID, resourceIndex, uniqueIdentifier
        self.assertEqual(self.on['sampler_unchanged'], 1)
        self.assertEqual(self.on['again'], 0)

    def test_kill_switch(self):
        self.assertEqual(self.off['install'], 0)
        self.assertEqual(self.off['after']['FakeIGAccelCommandQueue addResidencySet:'], 'metal')
        self.assertEqual(self.off['after']['FakeIGAccelRenderCommandEncoder setDepthTestMinBound:maxBound:'], 'missing')

    def test_links_neither_foundation_nor_metal(self):
        libs = subprocess.run(['otool', '-L', str(self.shim)], capture_output=True, text=True, check=True).stdout
        self.assertNotIn('/Foundation.framework', libs)
        self.assertNotIn('/Metal.framework', libs)


@unittest.skipUnless(os.environ.get('METAL_ADAPTER_HOSTRT') and os.environ.get('METAL_ADAPTER_BUNDLE') and
                     Path(MAKE['RENDERBOX_ARCHIVE']).is_file(),
                     'set METAL_ADAPTER_HOSTRT (make.py host-runtime) and METAL_ADAPTER_BUNDLE (macOS 27 host)')
class HostReplayBinaryArchive(unittest.TestCase):
    """The real driver under Rosetta (host-replay.sh), 27's Metal and the bundle's shim: RenderBox's own
    archive.metallib through -newBinaryArchiveWithDescriptor:error:, as iconservicesagent, the Dock's extra service and
    Siri load it; then a compute pipeline that names the archive."""
    def replay(self, name, *env):
        out = Path(tempfile.mkdtemp())
        try:
            r = subprocess.run([str(TOOL / 'host-replay.sh'), os.environ['METAL_ADAPTER_HOSTRT'],
                                os.environ['METAL_ADAPTER_BUNDLE'], str(out), name, 'binary-archive',
                                'renderbox-archive.metallib', 'HAO_ARCHIVE_KERNELS=lib/kernels-27.metallib', *env],
                               capture_output=True, text=True)
            return r.stdout, (out / name / 'log.txt').read_text(errors='replace')
        finally:
            shutil.rmtree(out, ignore_errors=True)

    def test_archive_loads_and_a_pipeline_names_it(self):
        line, log = self.replay('archive')
        self.assertIn('status=PASS', line, log[-2000:])
        self.assertIn('url=1 archive=1 error=-/0 architecture=1 pipeline=1', line)   # MetalOld's answer (host-control.sh)

    def test_without_the_table_27_asserts(self):
        line, log = self.replay('archive-off', 'HAO_METAL27_SELECTORS=0')
        self.assertIn('status=CRASH signal=6', line)
        self.assertIn('Target device architecture is nil', log)


@unittest.skipUnless(os.environ.get('METAL_ADAPTER_HOSTRT') and os.environ.get('METAL_ADAPTER_BUNDLE'),
                     'set METAL_ADAPTER_HOSTRT (make.py host-runtime) and METAL_ADAPTER_BUNDLE')
class HostReplayProtocolGaps(unittest.TestCase):
    """abi-imp-3: the real 11.7.10 driver under the bundle's 27 Metal and shim (host-replay.sh, a render pipeline):
    every instance method of every protocol the driver's classes adopt through their 27 superclasses, and who answers
    it (tests/protocol_dump.m, abi.py protocol_gaps). With the selector table no required one is left to an abstract
    stub of 27's or to nobody; without it, many are."""
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        cls.dump = cls.tmp / 'protocol_dump.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-fobjc-arc', '-dynamiclib',
                        str(HERE / 'protocol_dump.m'), '-framework', 'Foundation', '-o', str(cls.dump)], check=True)
        INST['sign'](cls.dump)
        cls.bundle, cls.hostrt = Path(os.environ['METAL_ADAPTER_BUNDLE']), Path(os.environ['METAL_ADAPTER_HOSTRT'])
        abi = runpy.run_path(str(TOOL / 'abi.py'))
        cls.gaps = {}
        for name, env in (('on', []), ('off', ['HAO_METAL27_SELECTORS=0'])):
            tsv = cls.tmp / 'runs' / name / 'protocols.tsv'
            subprocess.run([str(TOOL / 'host-replay.sh'), str(cls.hostrt), str(cls.bundle), str(cls.tmp / 'runs'), name,
                            'render-color', 'render-27.metallib',
                            f'DYLD_INSERT_LIBRARIES={cls.hostrt}/bin/ip.dylib:{cls.bundle}/bin/q2log.dylib:{cls.dump}',
                            f'HAO_PROTOCOL_DUMP={tsv}', *env], capture_output=True, text=True, check=True)
            rows = [l.split('\t')[:7] for l in tsv.read_text().splitlines()]
            cls.gaps[name] = abi['protocol_gaps'](rows, str(cls.bundle / 'fw/Metal.framework/Versions/A/Metal'))

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def required(self, name, who):
        return sorted(k for k, (req, w) in self.gaps[name].items() if req and w == who)

    def test_no_required_gap_with_the_table(self):
        self.assertEqual(self.required('on', '27-stub'), [])
        self.assertEqual(self.required('on', 'none'), [])
        self.assertEqual(sorted(k for k, (req, w) in self.gaps['on'].items() if w == '27-stub'), [])   # optional too

    def test_without_the_table(self):
        self.assertGreater(len(self.required('off', '27-stub')), 50)
        self.assertIn(('MTLIGDepthStencilState', 'gpuResourceID'), self.required('off', '27-stub'))
        self.assertIn(('MTLIGAccelTexture', 'sparseSurfaceDefaultValue'), self.required('off', 'none'))
        self.assertGreater(len(self.required('on', 'driver')), 150)


if __name__ == '__main__':
    unittest.main()
