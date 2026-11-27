"""golden-gate-unsupported-daemons: the declared disabled.plist disables exactly the labels of src/disabled-daemons.txt.
python3.14 -I -B -m unittest discover -s patches/golden-gate-unsupported-daemons/tests"""
import json
import pathlib
import plistlib
import shutil
import subprocess
import tempfile
import unittest

PATCH = pathlib.Path(__file__).resolve().parents[1]
PJ = json.loads((PATCH / 'patch.json').read_text())
REL = 'private/var/db/com.apple.xpc.launchd/disabled.plist'


def labels():
    rows = [l.split() for l in (PATCH / 'src/disabled-daemons.txt').read_text().splitlines() if l.strip() and not l.startswith('#')]
    return [r[0] for r in rows], rows


class Declaration(unittest.TestCase):
    def test_declares_the_override_file_root_644_as_a_seed(self):
        self.assertNotIn('target_step', PJ)                 # no script: the overlays install the file
        self.assertFalse((PATCH / 'apply.sh').exists())
        [f] = PJ['files']
        self.assertEqual((f['path'], f['origin']['kind'], f['origin']['file']), (REL, 'hao', 'src/disabled.plist'))
        self.assertEqual(f['install'], {'mode': '0644', 'owner': 'root:wheel'})
        self.assertEqual(f['content'], 'seed')              # launchd and the user change it after install

    def test_every_label_disabled_and_nothing_else(self):
        names, _ = labels()
        self.assertIn('com.apple.modelmanagerd', names)
        self.assertEqual(plistlib.loads((PATCH / 'src/disabled.plist').read_bytes()), {n: True for n in names})

    def test_every_label_has_a_reason(self):
        _, rows = labels()
        for row in rows:
            self.assertTrue(row[0].startswith('com.apple.'), row)
            self.assertGreaterEqual(len(row), 6, 'a label needs its S18 reason: %s' % row[0])

    @unittest.skipUnless(shutil.which('plutil'), 'needs plutil (macOS)')
    def test_the_file_is_what_plutil_writes(self):
        """The bytes plutil -create and -replace give for the labels, from no file (the build's Data has none)."""
        with tempfile.TemporaryDirectory() as d:
            f = pathlib.Path(d) / 'disabled.plist'
            subprocess.run(['plutil', '-create', 'xml1', str(f)], check=True)
            for label in labels()[0]:
                subprocess.run(['plutil', '-replace', label.replace('.', '\\.'), '-bool', 'YES', str(f)], check=True)
            self.assertEqual(f.read_bytes(), (PATCH / 'src/disabled.plist').read_bytes())


if __name__ == '__main__':
    unittest.main()
