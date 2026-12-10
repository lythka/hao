"""edits/Utilities.plist.json on a fixture button list shaped as 25G342's (no Apple file): the installer button gets
its title, description and --name; nothing else changes.
python3.14 -I -B -m unittest discover -s patches/rec-reinstall/tests"""
import json
from pathlib import Path
import plistlib
import runpy
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
SPEC = json.loads((PATCH / 'changes' / 'Utilities.plist.json').read_text())
S = runpy.run_path(str(TOP / 'src/host-tools/edit-engine/src/spec.py'))
BUTTONS = [{'TitleKey': 'Restore from Time Machine', 'Path': '/tm'},
           {'Arguments': ['-RunInOSIEnv'], 'BundlePath': '/Install macOS Tahoe.app', 'IsInstallAssistant': True,
            'Path': '/Install macOS Tahoe.app/Contents/MacOS/InstallAssistant'},
           {'TitleKey': 'Disk Utility', 'Path': '/du'}]


def set_key(data, key, value):
    for k in key[:-1]:
        data = data[k]
    data[key[-1]] = value


class Edit(unittest.TestCase):
    def test_spec_is_valid(self):
        self.assertEqual(S['validate'](SPEC), [])
        self.assertEqual((SPEC['format'], SPEC['kind']), (2, 'doc'))

    def test_only_the_installer_button_changes(self):
        data = {'Buttons': json.loads(json.dumps(BUTTONS)), 'Menu': []}
        for e in SPEC['edits']:
            self.assertEqual(e['op'], 'plist.set')
            self.assertEqual(e['args']['key'][:2], ['Buttons', 1])     # the IsInstallAssistant button
            set_key(data, e['args']['key'], e['args']['value'])
        b = data['Buttons'][1]
        self.assertEqual(b['TitleKey'], 'Install macOS Golden Gate')
        self.assertEqual(b['Arguments'], ['-RunInOSIEnv', '--name', 'macOS Golden Gate'])
        self.assertEqual(b['Path'], BUTTONS[1]['Path'])
        self.assertEqual([data['Buttons'][0], data['Buttons'][2]], [BUTTONS[0], BUTTONS[2]])
        plistlib.dumps(data)


class Names(unittest.TestCase):
    """edits/Info.plist.json and edits/InfoPlist.strings/LANG.json: the installer bundle's names (menu bar, Dock, About)
    say Golden Gate in every language Tahoe's bundle has, by plist.set through the patch engine."""

    def test_every_name_says_golden_gate(self):
        P = json.loads((PATCH / 'patch.json').read_text())
        declared = {f['path']: f['changes'] for f in P['files'] if 'changes' in f}
        specs = sorted(p for p in (PATCH / 'changes').glob('*.json')
                       if p.name not in ('Info.plist.json', 'Utilities.plist.json'))
        self.assertEqual(len(specs), 40)
        for f in [PATCH / 'changes' / 'Info.plist.json'] + specs:
            spec = json.loads(f.read_text())
            self.assertEqual(S['validate'](spec), [], f.name)
            self.assertEqual(declared[spec['path']], str(f.relative_to(PATCH)))
            self.assertEqual((spec['format'], spec['kind']), (2, 'doc'))
            for e in spec['edits']:
                self.assertEqual(e['op'], 'plist.set')
                self.assertIn('Golden Gate', e['args']['value'])
                self.assertNotIn('Tahoe', e['args']['value'])
        en = json.loads((PATCH / 'changes' / 'en.json').read_text())
        self.assertEqual({e['args']['key'][0]: e['args']['value'] for e in en['edits']}['CFBundleName'],
                         'Install macOS Golden Gate')          # the menu bar's name
        info = json.loads((PATCH / 'changes' / 'Info.plist.json').read_text())
        self.assertEqual(info['edits'][0]['args'], {'key': ['CFBundleDisplayName'], 'value': 'Install macOS Golden Gate'})


if __name__ == '__main__':
    unittest.main()
