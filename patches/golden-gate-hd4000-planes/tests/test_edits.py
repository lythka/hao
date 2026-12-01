"""The driver edit, edits/driver.json: exactly one LC_LOAD_WEAK_DYLIB /usr/lib/libhd4000-planes.dylib, after the three
weak libraries the earlier recipes add, then an ad-hoc signature with the driver's identifier.

python3.14 -I -B -m unittest discover -s patches/golden-gate-hd4000-planes/tests

With HD4000_PLANES_DRIVER_INPUT=PATH (the driver as golden-gate-metal-argbuf leaves it; laptop 1's is 68c198ea...)
it applies the spec and its signature to the real file. With HD4000_PLANES_DRIVER_EXPECT=SHA256 it also compares
the result (1a9763f5... is what ran on laptop 1, signed on the host; the builder VM's codesign may sign differently).
"""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'src/host-tools/edit-engine/src'))
import engine   # noqa: E402
import spec as S   # noqa: E402

SPEC = S.load(PATCH / 'edits/driver.json')
LIB = '/usr/lib/libhd4000-planes.dylib'
# the HD 4000 sets (golden-gate-metal27): metal-framebuffer's and metal-argbuf's; metalold-selectors' comes first on
# the OCLP fallback (pack metal-3802-extras)
EARLIER = ['/usr/lib/libmetal-framebuffer.dylib',
           '/System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/libargbuf.dylib']
SELECTORS = '/usr/lib/libmetalold-selectors.dylib'


def weak_dylibs(path):
    out = subprocess.run(['otool', '-l', str(path)], capture_output=True, text=True, check=True).stdout.splitlines()
    names = []
    for i, line in enumerate(out):
        if line.strip() == 'cmd LC_LOAD_WEAK_DYLIB':
            names.append(next(l.split()[1] for l in out[i:i + 4] if l.strip().startswith('name ')))
    return names


class Declaration(unittest.TestCase):
    def test_spec_names_the_library_the_row_and_the_signature(self):
        self.assertEqual(S.validate(SPEC), [])
        edit, = SPEC['edits']
        self.assertEqual((edit['op'], edit['args']['path'], edit['args']['weak']), ('macho.add-dylib', LIB, True))
        self.assertEqual(SPEC['sign'], {'mode': 'adhoc', 'identifier': 'AppleIntelHD4000GraphicsMTLDriver'})
        files = {f['path']: f for f in json.loads((PATCH / 'patch.json').read_text())['files']}
        self.assertEqual(files[SPEC['path']]['edits'], 'edits/driver.json')
        self.assertEqual(files[LIB[1:]]['origin']['row'], 'hd4000_planes')

    @unittest.skipUnless(os.environ.get('HD4000_PLANES_DRIVER_INPUT'), 'set HD4000_PLANES_DRIVER_INPUT to the driver after metal-argbuf')
    def test_real_driver(self):
        src = Path(os.environ['HD4000_PLANES_DRIVER_INPUT'])
        earlier = weak_dylibs(src)
        self.assertIn(earlier, (EARLIER, [SELECTORS] + EARLIER))
        out_bytes, _ = engine.apply(SPEC, src.read_bytes(), repo=str(TOP))
        with tempfile.TemporaryDirectory() as d:
            out = Path(d) / 'out'
            out.write_bytes(out_bytes)
            subprocess.run(S.codesign_args(SPEC['sign']) + [str(out)], check=True, capture_output=True)
            self.assertEqual(weak_dylibs(out), earlier + [LIB])
            subprocess.run(['codesign', '-v', str(out)], check=True)
            if os.environ.get('HD4000_PLANES_DRIVER_EXPECT'):
                self.assertEqual(hashlib.sha256(out.read_bytes()).hexdigest(), os.environ['HD4000_PLANES_DRIVER_EXPECT'])


if __name__ == '__main__':
    unittest.main()
