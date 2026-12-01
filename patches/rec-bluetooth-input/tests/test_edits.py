"""Declaration check for rec-bluetooth-input: patch.json `files` says what pipeline/recovery puts on the Recovery's
BaseSystem (paths relative to its root): stages/rec-files.py turns it into the lines stages/recovery.sh installs
(the recipe runs no script of its own), and those lines are the operations the former apply.sh ran. edits/ specs
follow the edit-engine format. The recipe edits no bytes of a file (whole files and bundles are copied or built),
so there is no byte-equality test and no real-input variable.
python3.14 -I -B -m unittest discover -s patches/rec-bluetooth-input/tests"""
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

    def test_kernel_collection_spec_lists_kexts_txt(self):
        spec = S.load(PATCH / 'edits/kc.json')
        ids = (PATCH / 'kexts.txt').read_text().split()
        self.assertEqual(spec['edits'][0]['op'], 'kc.link')
        self.assertEqual(spec['edits'][0]['args']['bundles'], ids)
        self.assertEqual(spec['path'], 'System/Library/KernelCollections/BaseSystemKernelExtensions.kc')

    def test_declaration_gives_what_apply_sh_did(self):
        # the former apply.sh's operations, as rec-files.py lines (action, destination, source, mode)
        self.assertEqual(ENTRIES(json.loads((PATCH / 'patch.json').read_text())), [
            ('system', 'System/Library/Extensions/AppleHIDKeyboard.kext', '', ''),
            ('system', 'System/Library/Extensions/AppleHIDMouse.kext', '', ''),
            ('system', 'System/Library/Extensions/IOBluetoothHIDDriver.kext', '', ''),
            ('system', 'System/Library/Extensions/AppleBluetoothMultitouch.kext', '', ''),
            ('install', 'usr/local/ssdtools/btpower', 'inputs/rec_btpower', '0755'),
            ('install', 'System/Library/LaunchDaemons/local.btpower.plist', 'src/local.btpower.plist', '0644'),
        ])


if __name__ == '__main__':
    unittest.main()
