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
SPEC = json.loads((PATCH / 'edits' / 'Utilities.plist.json').read_text())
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
        self.assertEqual(len(SPEC['expect']), 1)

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


if __name__ == '__main__':
    unittest.main()
