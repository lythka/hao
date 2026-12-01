"""edits/driver.json declares the driver's weak load command: the engine's output is byte-identical to
patches/metalold-selectors/src/add_weak_dylib.py's for this recipe's dylib (before the spec's ad-hoc signature).
python3.14 -I -B -m unittest discover -s patches/golden-gate-metal-framebuffer/tests

Real input: OCLP's driver (sha256 43ff24fc..., the HD 4000 sets) or, on the OCLP fallback, the driver after
metalold-selectors (fb453c0a...).
Always runs on a synthetic dylib with the same layout. With GOLDEN_GATE_METAL_FRAMEBUFFER_INPUT=PATH (either driver) it also runs on the real file
and checks the spec's recorded output hash."""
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
sys.path.insert(0, str(TOP / 'src/host-tools/edit-engine/tests'))
import engine   # noqa: E402
import spec as S   # noqa: E402
import fixture   # noqa: E402

SPEC = S.load(PATCH / 'edits/driver.json')
DYLIB = '/usr/lib/libmetal-framebuffer.dylib'
DRIVER = 'System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelHD4000GraphicsMTLDriver'


def script_output(data):
    d = Path(tempfile.mkdtemp())
    (d / 'in').write_bytes(data)
    r = subprocess.run([sys.executable, '-I', str(TOP / 'patches/metalold-selectors/src/add_weak_dylib.py'), str(d / 'in'), str(d / 'out'), DYLIB],
                       capture_output=True, text=True)
    if r.returncode:
        raise AssertionError(r.stderr)
    return (d / 'out').read_bytes()


class Declaration(unittest.TestCase):
    def test_spec_follows_the_format(self):
        self.assertEqual(S.validate(SPEC), [])
        self.assertEqual(SPEC['path'], DRIVER)
        files = json.loads((PATCH / 'patch.json').read_text())['files']
        entry = next(f for f in files if f['path'] == DRIVER)
        self.assertEqual(entry['edits'], 'edits/driver.json')
        self.assertEqual(entry['install'], {'mode': '0755', 'owner': 'root:wheel', 'flags': ['restricted']})
        op = SPEC['edits'][0]['args']
        self.assertEqual((op['path'], op['weak'], op['timestamp'], op.get('current_version', 0), op.get('compat_version', 0)),
                         (DYLIB, True, 2, 0, 0))

    def test_same_bytes_as_add_weak_dylib_on_a_synthetic_driver(self):
        driver = fixture.dylib(size=0x3000, text_at=0x1000, text_size=0x1000,
                               ident=b'/System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelHD4000GraphicsMTLDriver')
        # as the file is when this recipe runs: OCLP's driver (the HD 4000 sets), or with the selectors recipe's weak
        # load command already in it (the OCLP fallback)
        with_selectors, _, _ = engine.macho.add_dylib(driver, '/usr/lib/libmetalold-selectors.dylib', weak=True)
        for d in (driver, with_selectors):
            out, record = engine.apply(SPEC, d, repo=str(TOP))
            self.assertEqual(out, script_output(d))
            self.assertEqual(len(record['edits']), 1)

    @unittest.skipUnless(os.environ.get('GOLDEN_GATE_METAL_FRAMEBUFFER_INPUT'), 'set GOLDEN_GATE_METAL_FRAMEBUFFER_INPUT to OCLP\'s driver or the driver after metalold-selectors')
    def test_same_bytes_as_add_weak_dylib_on_the_real_driver(self):
        data = Path(os.environ['GOLDEN_GATE_METAL_FRAMEBUFFER_INPUT']).read_bytes()
        out, record = engine.apply(SPEC, data, repo=str(TOP))
        self.assertEqual(out, script_output(data))
        self.assertEqual(record['expected'], 'match')


if __name__ == '__main__':
    unittest.main()
