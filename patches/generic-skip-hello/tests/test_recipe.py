"""generic-skip-hello: the daemon the recipe declares and its declaration.
python3.14 -I -B -m unittest discover -s patches/generic-skip-hello/tests"""
import json
import pathlib
import plistlib
import shutil
import subprocess
import unittest

PATCH = pathlib.Path(__file__).resolve().parents[1]
SRC = 'src/local.hao.skip-hello.plist'
REL = 'Library/LaunchDaemons/local.hao.skip-hello.plist'


class Daemon(unittest.TestCase):
    def setUp(self):
        self.job = plistlib.loads((PATCH / SRC).read_bytes())

    def test_marks_hello_skipped_at_every_boot(self):
        # Language Chooser's +[LCAUtilities shouldSkipHello] is fileExistsAtPath:@"/tmp/.skipHello"; /tmp is
        # emptied at boot, so the job runs at every load
        self.assertEqual(self.job['Label'], 'local.hao.skip-hello')
        self.assertEqual(self.job['ProgramArguments'], ['/usr/bin/touch', '/private/tmp/.skipHello'])
        self.assertIs(self.job['RunAtLoad'], True)
        self.assertNotIn('KeepAlive', self.job)

    @unittest.skipUnless(shutil.which('plutil'), 'needs plutil (macOS)')
    def test_the_daemon_lints(self):
        subprocess.run(['plutil', '-lint', str(PATCH / SRC)], check=True, capture_output=True)


class Declaration(unittest.TestCase):
    def test_declares_the_daemon_from_its_folder_root_644_in_the_generic_pack(self):
        pj = json.loads((PATCH / 'patch.json').read_text())
        self.assertEqual((pj['pack'], pj['stage']), ('generic', 'post'))
        self.assertNotIn('target_step', pj)                  # no script: the overlays install the file
        self.assertEqual(pj['files'], [{'path': REL, 'origin': dict(pj['files'][0]['origin'], kind='hao', file=SRC),
                                        'install': {'mode': '0644', 'owner': 'root:wheel'}}])


if __name__ == '__main__':
    unittest.main()
