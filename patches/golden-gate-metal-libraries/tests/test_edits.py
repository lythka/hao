"""patch.json "files" declares what the recipe installs: the repaired metallibs, and the two runtime files. All are
prebuilt and installed whole (nothing is edited in place), so each is an origin entry from its row, not an edit spec;
metallib.rewrite is therefore not used. No byte test exists for the metallib rewrite itself (src/cache/metallib/metallib, its
own tests).
python3.14 -I -B -m unittest discover -s patches/golden-gate-metal-libraries/tests

Always: the declared paths and rows, and compiler_mask.py's path among the runtime files. With real inputs:
  METALLIB_REPAIRS_ROW   a metallib_repairs_golden_gate artifact folder: its shipped libraries (SOURCES, SHA256SUMS
                         and the files on disk) must all be declared; for
                         the 26B131 artifact the set must equal the declared libraries
  METALLIB_RUNTIME_ROW   the metal_quad_runtime_golden_gate artifact folder: both declared runtime files are in it
  METALLIB_ICBE_SOURCE   the iCBE.dylib it was made from: compiler_mask.repair plus ad-hoc codesign (on a temp copy)
                         gives exactly the row's iCBE.dylib"""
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


sys.path.insert(0, str(TOP/'src/cache/metallib/lib'))
import compiler_mask   # noqa: E402

PATCH_JSON = json.loads((PATCH/'patch.json').read_text())
FILES = {f['path']: f for f in PATCH_JSON['files']}
RUNTIME = [p for p, f in FILES.items() if f['origin']['row'] == 'metal_quad_runtime_golden_gate']
LIBRARIES = {p for p, f in FILES.items() if f['origin']['row'] == 'metallib_repairs_golden_gate'}
HELLO = [p for p, f in FILES.items() if f['origin']['row'] == 'hello_metallib_golden_gate']


def sha(data):
    return hashlib.sha256(data).hexdigest()


def listing(path):
    """A SHA256SUMS-style file: {path: sha256}."""
    return {line.split(None, 1)[1]: line.split(None, 1)[0] for line in path.read_text().splitlines() if line.strip()}


class Declaration(unittest.TestCase):
    def test_every_file_is_a_whole_file_from_a_patch_row(self):
        self.assertEqual(len(FILES), len(PATCH_JSON['files']))
        for f in FILES.values():
            self.assertNotIn('edits', f)
            self.assertEqual(f['origin']['kind'], 'hao')
            self.assertIn(f['origin']['row'], PATCH_JSON['inputs'])
            self.assertTrue(f['origin'].get('note'))

    def test_runtime_files_and_libraries_are_all_the_files(self):
        self.assertEqual(len(RUNTIME), 2)
        self.assertIn(compiler_mask.RELATIVE, RUNTIME)
        # hello's SetupAssistantSupportUI library (moved from golden-gate-hello): its fragment shaders still go to 3802
        self.assertEqual(HELLO, ['System/Library/PrivateFrameworks/SetupAssistantSupportUI.framework/Versions/A/'
                                 'Resources/default.metallib'])
        self.assertEqual(FILES[HELLO[0]]['install'], {'mode': '0644', 'owner': 'root:wheel', 'flags': ['restricted']})
        self.assertEqual(LIBRARIES | set(RUNTIME) | set(HELLO), set(FILES))


@unittest.skipUnless(os.environ.get('METALLIB_REPAIRS_ROW'), 'set METALLIB_REPAIRS_ROW')
class RealRepairs(unittest.TestCase):
    def test_shipped_libraries_are_declared(self):
        artifact = Path(os.environ['METALLIB_REPAIRS_ROW'])
        sources, outputs = listing(artifact/'SOURCES'), listing(artifact/'SHA256SUMS')
        shipped = {str(p.relative_to(artifact)) for p in (artifact/'System').rglob('*.metallib')}
        self.assertEqual(set(sources), set(outputs))
        self.assertEqual(set(sources), shipped)
        self.assertLessEqual(shipped, LIBRARIES)
        for rel, expected in outputs.items():
            self.assertEqual(sha((artifact/rel).read_bytes()), expected)
        if json.loads((artifact/'build.json').read_text())['system_build'] == '26B131':
            self.assertEqual(shipped, LIBRARIES)


@unittest.skipUnless(os.environ.get('METALLIB_RUNTIME_ROW'), 'set METALLIB_RUNTIME_ROW')
class RealRuntime(unittest.TestCase):
    def setUp(self):
        self.row = Path(os.environ['METALLIB_RUNTIME_ROW'])

    def test_declared_runtime_files_are_in_the_row(self):
        sums = listing(self.row/'SHA256SUMS')
        self.assertEqual(set(sums), set(RUNTIME))
        for rel, expected in sums.items():
            self.assertEqual(sha((self.row/rel).read_bytes()), expected)

    @unittest.skipUnless(os.environ.get('METALLIB_ICBE_SOURCE'), 'set METALLIB_ICBE_SOURCE')
    def test_icbe_is_compiler_mask_repair_plus_adhoc_signature(self):
        repaired, report = compiler_mask.repair(Path(os.environ['METALLIB_ICBE_SOURCE']).read_bytes())
        self.assertEqual([c['after'] for c in report['changes']], [4, 0])
        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp)/'iCBE.dylib'
            binary.write_bytes(repaired)
            subprocess.run(['codesign', '-f', '-s', '-', str(binary)], check=True, capture_output=True)
            self.assertEqual(binary.read_bytes(), (self.row/compiler_mask.RELATIVE).read_bytes())


if __name__ == '__main__':
    unittest.main()
