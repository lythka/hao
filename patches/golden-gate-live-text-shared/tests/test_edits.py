"""patch.json declares what the recipe installs on the System: the runtime from the row, every file whole. The runtime
attaches to every Metal client through golden-gate-metal27's installed shim, which weakly loads LiveText.dylib
(src/metal/adapter/make.py WEAK_LOADS); no Apple file and no other library is edited for it.
python3.14 -I -B -m unittest discover -s patches/golden-gate-live-text-shared/tests
  LIVE_TEXT_SHARED_FRAMEWORK=PATH  the row's framework/ folder: the declared files are exactly its runtime/
  GOLDEN_GATE_METAL27_ARTIFACT=DIR the metal27_installed row: its shim names LiveText.dylib as a weak load"""
import json
import os
from pathlib import Path
import runpy
import subprocess
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
UMBRELLA = '/usr/lib/hao-live-text/LiveText.dylib'
FILES = json.loads((PATCH / 'patch.json').read_text())['files']
SHIM = 'System/Library/Frameworks/Metal.framework/Versions/A/libHaoMetalShim.dylib'


class Declaration(unittest.TestCase):
    def test_every_file_is_the_runtime_from_the_row(self):
        for f in FILES:
            self.assertEqual(f['origin']['row'], 'live_text_framework', f['path'])
            self.assertTrue(f['path'].startswith('usr/lib/hao-live-text/'), f['path'])
            self.assertNotIn('edits', f)
        self.assertIn(UMBRELLA.lstrip('/'), {f['path'] for f in FILES})

    def test_the_metal27_shim_loads_the_umbrella(self):
        make = runpy.run_path(str(TOP / 'src/metal/adapter/make.py'))
        self.assertEqual(make['WEAK_LOADS'], [UMBRELLA])
        order = [l.split('#', 1)[0].strip() for l in (TOP / 'pipeline/order.txt').read_text().splitlines()]
        self.assertLess(order.index('golden-gate-live-text-shared'), order.index('golden-gate-metal27'))

    @unittest.skipUnless(os.environ.get('GOLDEN_GATE_METAL27_ARTIFACT'), 'set GOLDEN_GATE_METAL27_ARTIFACT')
    def test_the_installed_shim_weakly_loads_the_umbrella(self):
        shim = Path(os.environ['GOLDEN_GATE_METAL27_ARTIFACT']) / 'root' / SHIM
        out = subprocess.run(['xcrun', 'otool', '-l', str(shim)], capture_output=True, text=True, check=True).stdout
        block = out.split('LC_LOAD_WEAK_DYLIB', 1)[1].split('Load command', 1)[0]
        self.assertIn(UMBRELLA, block)

    @unittest.skipUnless(os.environ.get('LIVE_TEXT_SHARED_FRAMEWORK'), 'set LIVE_TEXT_SHARED_FRAMEWORK')
    def test_declared_runtime_files_are_exactly_the_runtime_folder(self):
        folder = Path(os.environ['LIVE_TEXT_SHARED_FRAMEWORK']) / 'runtime'
        installed = {'usr/lib/hao-live-text/' + str(p.relative_to(folder)) for p in folder.rglob('*') if p.is_file()}
        declared = {f['path'] for f in FILES}
        self.assertEqual(declared, installed)
        manifest = json.loads((folder / 'build.json').read_text())
        self.assertEqual(installed, {'usr/lib/hao-live-text/' + n for n in manifest['files']} |
                         {'usr/lib/hao-live-text/build.json'})


if __name__ == '__main__':
    unittest.main()
