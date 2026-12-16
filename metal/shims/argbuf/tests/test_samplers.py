"""Host test for libargbuf's argument-buffer sampler handles (src/device/argbuf.m samplerTake, agb_sampler_install).
The HD 4000 binds argument-buffer samplers at AGB_SAMP_COUNT (6) fixed slots. Handles were once per sampler object
ever seen in the process, and the seventh object took slot 0, the first sampler's. Now each slot is held by the live
samplers of one descriptor. Installed on the host GPU's device class (tests/sampler_probe.m, under Rosetta):
  - the device answers maxArgumentBufferSamplerCount 6;
  - six samplers of six descriptors (supportArgumentBuffers) take slots 0..5; a seventh descriptor is not made (nil);
  - a sampler of an equivalent descriptor shares its slot;
  - a sampler made without supportArgumentBuffers is made; at the limit it gets no slot (-1: refused when encoded,
    never another sampler's slot);
  - a slot is free again when the last object holding it is deallocated (shown with objects the probe owns: the host's
    Metal may keep its sampler states alive).
Run: python3.14 -I -B -m unittest discover -s metal/shims/argbuf/tests
"""
import platform
import subprocess
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
SRC = HERE.parent / 'src' / 'device'
X86 = ['-arch', 'x86_64', '-mmacosx-version-min=11.7']


@unittest.skipUnless(platform.system() == 'Darwin', 'needs macOS (x86_64 build, Rosetta)')
class Samplers(unittest.TestCase):
    def test_limit_and_limit_plus_one(self):
        with tempfile.TemporaryDirectory() as t:
            lib, probe = Path(t) / 'libargbuf.dylib', Path(t) / 'sampler_probe'
            subprocess.run(['xcrun', 'clang', *X86, '-fobjc-arc', '-O1', '-Wall', '-Wextra', '-Wno-unused-parameter',
                            '-Wno-protocol', '-Wno-mismatched-parameter-types', '-Wl,-no_warn_inits', '-dynamiclib',
                            *(str(SRC / f) for f in ('argbuf.m', 'astc.m', 'heap.m', 'trace.m', 'argbuf_tramp.s')),
                            '-framework', 'Foundation', '-framework', 'Metal', '-late', '-o', str(lib)], check=True)
            subprocess.run(['xcrun', 'clang', *X86, '-fobjc-arc', str(HERE / 'sampler_probe.m'), str(lib),
                            '-framework', 'Foundation', '-framework', 'Metal', '-o', str(probe)], check=True)
            for f in (lib, probe):
                subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)
            out = subprocess.run([str(probe)], check=True, capture_output=True, text=True).stdout
        got = dict(line.split() for line in out.splitlines())
        if 'no_device' in got:
            self.skipTest('no Metal device')
        self.assertEqual(got, {'max': '6', 'objects': '0,1,2,3,4,5,-1', 'object_after_free': '4',
                               'handles': '0,1,2,3,4,5', 'seventh': 'nil', 'equivalent': '2', 'plain_made': 'yes',
                               'plain_handle': '-1'})


if __name__ == '__main__':
    unittest.main()
