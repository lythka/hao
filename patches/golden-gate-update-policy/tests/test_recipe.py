"""The declared com.apple.SoftwareUpdate.plist: the keys softwareupdated reads for splats and macOS updates are off and
the Install Tonight queue is empty. The build's Data volume has no such file before this recipe, so the file is fixed.
python3.14 -I -B -m unittest discover -s patches/golden-gate-update-policy/tests"""
import json
import pathlib
import plistlib
import shutil
import subprocess
import tempfile
import unittest

PATCH = pathlib.Path(__file__).resolve().parents[1]
PJ = json.loads((PATCH / 'patch.json').read_text())
REL = 'Library/Preferences/com.apple.SoftwareUpdate.plist'
SRC = PATCH / 'src/com.apple.SoftwareUpdate.plist'


class Declaration(unittest.TestCase):
    def test_declares_the_file_from_its_folder_as_a_seed(self):
        self.assertNotIn('target_step', PJ)                 # no script: the overlays install the file
        self.assertFalse((PATCH / 'apply.sh').exists())
        [f] = PJ['files']
        self.assertEqual((f['path'], f['origin']['kind'], f['origin']['file']), (REL, 'hao', 'src/' + SRC.name))
        self.assertEqual(f['install'], {'mode': '0644', 'owner': 'root:wheel'})
        self.assertEqual(f['content'], 'seed')

    def test_splats_and_macos_updates_off_nothing_queued(self):
        self.assertEqual(plistlib.loads(SRC.read_bytes()),
                         {'SplatEnabled': False, 'AutomaticallyInstallMacOSUpdates': False})

    @unittest.skipUnless(shutil.which('plutil'), 'needs plutil (macOS)')
    def test_the_file_is_what_plutil_writes(self):
        with tempfile.TemporaryDirectory() as d:
            f = pathlib.Path(d) / 'p.plist'
            subprocess.run(['plutil', '-create', 'xml1', str(f)], check=True)
            for key in ('SplatEnabled', 'AutomaticallyInstallMacOSUpdates'):
                subprocess.run(['plutil', '-replace', key, '-bool', 'NO', str(f)], check=True)
            self.assertEqual(f.read_bytes(), SRC.read_bytes())

    def test_scope_and_pack(self):
        self.assertEqual(PJ['stage'], 'post')
        self.assertEqual(PJ['pack'], 'base')                  # every image of every Intel Mac, release profiles too
        self.assertEqual(PJ['requires']['os'], ['26B131'])     # the trace is of 26B131's softwareupdated


if __name__ == '__main__':
    unittest.main()
