"""Where the installer finds hao and a Python (Reinstall.m findKitIn), in fixture folders: an attached installer
drive first, else the release the installer session fetched from the NetBoot server into /private/var/tmp/hao with
the Recovery's own Python (rec-python). Builds InstallAssistant for this Mac and runs only its --find-kit mode, which
prints the lookup as JSON and exits before any window. Skipped without clang.
python3.14 -I -B -m unittest discover -s patches/rec-reinstall/tests"""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[3]
SRC = TOP / 'installer/recovery/install-assistant/Reinstall.m'


def touch(path, executable=False):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text('#!/bin/sh\n')
    if executable:
        os.chmod(path, 0o755)


@unittest.skipUnless(shutil.which('clang') and shutil.which('codesign'), 'needs clang and codesign')
class KitLookup(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        cls.exe = Path(cls.tmp.name) / 'InstallAssistant'
        subprocess.run(['clang', '-O0', '-fobjc-arc', '-framework', 'AppKit', '-framework', 'IOKit', '-o', str(cls.exe),
                        str(SRC)], check=True, capture_output=True)
        subprocess.run(['codesign', '-s', '-', '-f', str(cls.exe)], check=True, capture_output=True)

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def lookup(self, root):
        r = subprocess.run([str(self.exe), '--find-kit', str(root)], capture_output=True, text=True, timeout=30)
        self.assertEqual(r.returncode, 0, r.stderr)
        return json.loads(r.stdout)

    def network(self, root, nested=''):
        top = root / 'private/var/tmp/hao/hao' / nested
        touch(top / 'tools/hao/hao')
        touch(top / 'tools/hao/src/waydown.py')
        touch(root / 'usr/local/hao/python/bin/python3.12', executable=True)
        return top

    def drive(self, root):
        d = root / 'Volumes/HAO'
        touch(d / 'hao/tools/hao/hao')
        touch(d / 'hao/tools/hao/src/waydown.py')
        touch(d / 'kit/py-x86_64/bin/python3.12', executable=True)
        return d

    def test_nothing_found(self):
        with tempfile.TemporaryDirectory() as t:
            self.assertEqual(self.lookup(t), {})

    def test_the_network_release_with_the_recovery_python(self):
        for nested in ('', 'hao-v0.0.1'):            # the tar's top folder, or the release folder inside it
            with tempfile.TemporaryDirectory() as t:
                root = Path(t)
                top = self.network(root, nested)
                k = self.lookup(root)
                self.assertEqual(k['from'], 'network')
                self.assertEqual(k['python'], str(root / 'usr/local/hao/python/bin/python3.12'))
                self.assertEqual(k['hao'], str(top / 'tools/hao/hao'))
                self.assertEqual(k['waydown'], str(top / 'tools/hao/src/waydown.py'))
                self.assertEqual(k['drive'], '')
                self.assertNotIn('server', k)
                (root / 'private/var/tmp/hao/server').write_text('http://10.0.2.2:8080\n')     # session.sh's record
                self.assertEqual(self.lookup(root)['server'], 'http://10.0.2.2:8080')     # HAO_SERVER, HAO_MIRROR

    def test_an_attached_drive_comes_first(self):
        with tempfile.TemporaryDirectory() as t:
            root = Path(t)
            self.network(root)
            d = self.drive(root)
            k = self.lookup(root)
            self.assertEqual((k['from'], k['drive']), ('drive', str(d)))
            self.assertEqual(k['python'], str(d / 'kit/py-x86_64/bin/python3.12'))

    def test_the_failure_page_saves_a_report(self):
        # no Terminal in the Recovery (rec-installer-startup): hao report is reached from the installer's failure page
        text = SRC.read_text()
        page = text[text.index('- (void)failed:'):text.index('- (void)quit:')]
        self.assertIn('@"Save Report" action:@selector(saveReport:)', page)
        self.assertIn('@[@"report", @"--output", out', page)
        self.assertIn('/private/var/log/hao-installer.log', text)          # the tasks' output: hao report reads it
        self.assertNotIn('fprintf(stderr', text)

    def test_no_python_no_kit(self):
        with tempfile.TemporaryDirectory() as t:
            root = Path(t)
            self.network(root)
            os.chmod(root / 'usr/local/hao/python/bin/python3.12', 0o644)    # not runnable
            self.assertEqual(self.lookup(root), {})


if __name__ == '__main__':
    unittest.main()
