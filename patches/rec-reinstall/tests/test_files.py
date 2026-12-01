"""patch.json "files" says what pipeline/recovery installs for this recipe: stages/rec-files.py turns the
declaration into the lines stages/recovery.sh installs (the recipe runs no script of its own), and those lines are
the operations the recipe's former apply.sh ran. These recipes edit no bytes, so there is no edit spec and no
byte-equality test.
python3.14 -I -B -m unittest discover -s patches/rec-reinstall/tests"""
import json
from pathlib import Path
import runpy
import sys
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'pipeline'))
import patches   # noqa: E402

P = json.loads((PATCH / 'patch.json').read_text())
FILES = P['files']
ENTRIES = runpy.run_path(str(TOP / 'pipeline/stages/rec-files.py'))['entries']
# what the former apply.sh did, as rec-files.py lines (action, destination, source, mode)
EXPECTED = [
    ('contents', 'Install macOS Tahoe.app/Contents/MacOS/InstallAssistant', 'inputs/rec_install_assistant', ''),
    ('install', 'usr/local/ssdtools/ssdinstall', 'inputs/ssdinstall', '0755'),
    ('install', 'usr/local/ssdtools/startup-internal', 'src/startup-internal', '0755'),
    ('install', 'usr/local/ssdtools/bin/ssdpush-agent', 'inputs/ssdpush_agent_x86_64', '0755'),
]


class Declaration(unittest.TestCase):
    def test_declaration_has_no_problems(self):
        self.assertEqual(patches.file_problems(str(PATCH), P), [])
        self.assertTrue(all('origin' in f for f in FILES))

    def test_declaration_gives_what_apply_sh_did(self):
        self.assertEqual(ENTRIES(P), EXPECTED)
        for f in FILES:
            if 'install' in f and 'mode' in f['install']:
                self.assertEqual(f['install'].get('owner'), 'root:wheel', f['path'])

    def test_every_source_is_in_the_recipe(self):
        make = (PATCH / 'make.sh').read_text() if (PATCH / 'make.sh').is_file() else ''
        for action, dest, src, mode in ENTRIES(P):
            if src.startswith('src/'):
                self.assertTrue((PATCH / src).is_file(), src)
            elif src.startswith('build/'):
                self.assertIn(src.split('/', 1)[1], make, src)


if __name__ == '__main__':
    unittest.main()
