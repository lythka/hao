"""The startup files are the installer_boot tar's members, installed root:wheel with the modes the session needs: the
session and its launch agent, nothing that opens a window.
python3.14 -I -B -m unittest discover -s patches/rec-installer-startup/tests"""
import json
from pathlib import Path
import subprocess
import sys
import tarfile
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'pipeline'))
import patches   # noqa: E402

P = json.loads((PATCH / 'patch.json').read_text())
RECOVERY = [f for f in P['files'] if 'layer' not in f]     # the others go on the installer's EFI partition (stick.py)


class Declaration(unittest.TestCase):
    def test_declaration_has_no_problems(self):
        self.assertEqual(patches.file_problems(str(PATCH), P), [])

    def test_modes(self):
        modes = {Path(f['path']).name: f['install']['mode'] for f in RECOVERY}
        self.assertEqual(modes, {'session.sh': '0755', 'org.hao.installer.plist': '0644'})   # no Terminal, no window
        self.assertTrue(all(f['install']['owner'] == 'root:wheel' for f in RECOVERY))

    def test_members_are_in_the_pinned_tar(self):
        r = subprocess.run([sys.executable, '-I', str(TOP / 'pipeline/lock.py'), 'path',
                            str(TOP / 'pipeline/inputs/common'), 'installer_boot'], capture_output=True, text=True)
        if r.returncode:
            self.skipTest('row installer_boot is not in this checkout\'s store')
        names = set(tarfile.open(r.stdout.strip()).getnames())
        for f in RECOVERY:
            self.assertIn(f['source'][1:], names)
        self.assertLessEqual({'HaoLoading.efi', 'hao.icns'}, names)

    def test_the_partitions_files_are_the_ones_the_installer_writes(self):
        stick = (TOP / 'tools/hao/src/stick.py').read_text()
        self.assertEqual({f['path'] for f in P['files'] if 'layer' in f},
                         {'EFI/OC/Drivers/HaoLoading.efi', '<ESP>/.VolumeIcon.icns'})
        for text in ("oc / 'Drivers/HaoLoading.efi'", "esp / '.VolumeIcon.icns'"):
            self.assertIn(text, stick)


if __name__ == '__main__':
    unittest.main()
