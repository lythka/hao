"""The startup files are the installer_boot tar's members, installed root:wheel with the modes the session needs.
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


class Declaration(unittest.TestCase):
    def test_declaration_has_no_problems(self):
        self.assertEqual(patches.file_problems(str(PATCH), P), [])

    def test_modes(self):
        modes = {Path(f['path']).name: f['install']['mode'] for f in P['files']}
        self.assertEqual(modes, {'session.sh': '0755', 'start-terminal.sh': '0755', 'foreground': '0755',
                                 'Terminal.plist': '0644', 'org.hao.installer.plist': '0644'})
        self.assertTrue(all(f['install']['owner'] == 'root:wheel' for f in P['files']))

    def test_members_are_in_the_pinned_tar(self):
        r = subprocess.run([sys.executable, '-I', str(TOP / 'pipeline/lock.py'), 'path',
                            str(TOP / 'pipeline/inputs/common'), 'installer_boot'], capture_output=True, text=True)
        if r.returncode:
            self.skipTest('row installer_boot is not in this checkout\'s store')
        names = set(tarfile.open(r.stdout.strip()).getnames())
        for f in P['files']:
            self.assertIn(f['source'][1:], names)


if __name__ == '__main__':
    unittest.main()
