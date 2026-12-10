"""patch.json "files" says what the installer's Recovery gets from this recipe: stages/rec-files.py turns the
declaration into the lines it lists (the recipe runs no script of its own). The one edit, the
installer button in Utilities.plist, is an edit spec (tests/test_edit.py).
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
# what the recipe installs, as rec-files.py lines (action, destination, source, mode); the edit is the edit engine's
ART = 'inputs/golden_gate_installer_art!Resources/'
RES = 'Install macOS Tahoe.app/Contents/Resources/'
LANGS = ['ar', 'bg', 'ca', 'cs', 'da', 'de', 'el', 'en', 'en_AU', 'en_GB', 'es', 'es_419', 'fi', 'fr', 'fr_CA', 'he', 'hi',
         'hr', 'hu', 'id', 'it', 'ja', 'kk', 'ko', 'lt', 'ms', 'nl', 'no', 'pl', 'pt', 'pt_PT', 'ro', 'ru', 'sk', 'sl', 'sv',
         'th', 'tr', 'uk', 'vi', 'zh_CN', 'zh_HK', 'zh_TW']   # the licences both Tahoe's and Golden Gate's installer have
EXPECTED = [
    ('contents', 'Install macOS Tahoe.app/Contents/MacOS/InstallAssistant', 'inputs/rec_install_assistant', ''),
    ('contents', RES + 'Assets.car', ART + 'Assets.car', ''),
    ('contents', RES + 'InstallAssistant.icns', ART + 'InstallAssistant.icns', ''),
] + [('contents', RES + l + '.lproj/License.rtf', ART + l + '.lproj/License.rtf', '') for l in LANGS] + [
    ('install', 'usr/local/ssdtools/ssdinstall', 'inputs/ssdinstall', '0755'),
    ('install', 'usr/local/ssdtools/startup-internal', 'src/startup-internal', '0755'),
    ('install', 'usr/local/ssdtools/bin/ssdpush-agent', 'inputs/ssdpush_agent_x86_64', '0755'),
]


class Declaration(unittest.TestCase):
    def test_declaration_has_no_problems(self):
        self.assertEqual(patches.file_problems(str(PATCH), P), [])
        self.assertTrue(all('origin' in f or 'changes' in f or 'edits' in f for f in FILES))

    def test_declaration_gives_the_installed_files(self):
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
