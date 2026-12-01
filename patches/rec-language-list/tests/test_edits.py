"""Declaration check for rec-language-list: patch.json `files` says what pipeline/recovery puts on the Recovery's
BaseSystem (paths relative to its root): stages/rec-files.py turns it into the lines stages/recovery.sh installs
(the recipe runs no script of its own), and those lines are the operations the former apply.sh ran. edits/ specs
follow the edit-engine format. The recipe edits no bytes of a file (whole files and bundles are copied or built),
so there is no byte-equality test and no real-input variable.
python3.14 -I -B -m unittest discover -s patches/rec-language-list/tests"""
import json
from pathlib import Path
import runpy
import sys
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'src/host-tools/edit-engine/src'))
import spec as S   # noqa: E402

FILES = json.loads((PATCH / 'patch.json').read_text())['files']
PATHS = [f['path'] for f in FILES]
ENTRIES = runpy.run_path(str(TOP / 'pipeline/stages/rec-files.py'))['entries']


class Declaration(unittest.TestCase):
    def test_every_spec_follows_the_format(self):
        for f in FILES:
            if 'edits' in f:
                spec = S.load(PATCH / f['edits'])
                self.assertEqual(S.validate(spec), [])
                self.assertEqual(spec['path'], f['path'])
        declared = {f['edits'] for f in FILES if 'edits' in f}
        self.assertEqual({'edits/' + p.name for p in (PATCH / 'edits').glob('*.json')} if (PATCH / 'edits').is_dir() else set(), declared)

    def test_the_three_files_are_declared(self):
        base = 'System/Library/CoreServices/Language Chooser.app/Contents/MacOS/'
        self.assertEqual(PATHS, [base + 'Language Chooser', base + 'Language Chooser.real', base + 'lcfast.dylib'])
        origins = {f['path'].rsplit('/', 1)[1]: f['origin']['kind'] for f in FILES}
        self.assertEqual(origins, {'Language Chooser': 'hao', 'Language Chooser.real': 'tahoe', 'lcfast.dylib': 'hao'})

    def test_declaration_gives_what_apply_sh_did(self):
        # Apple's binary moves to .real first, then lcwrap takes its name and lcfast.dylib goes beside it (0755)
        base = 'System/Library/CoreServices/Language Chooser.app/Contents/MacOS/'
        self.assertEqual(ENTRIES(json.loads((PATCH / 'patch.json').read_text())), [
            ('move', base + 'Language Chooser.real', base + 'Language Chooser', ''),
            ('install', base + 'Language Chooser', 'inputs/rec_lcwrap', '0755'),
            ('install', base + 'lcfast.dylib', 'inputs/rec_lcfast', '0755'),
        ])

if __name__ == '__main__':
    unittest.main()
