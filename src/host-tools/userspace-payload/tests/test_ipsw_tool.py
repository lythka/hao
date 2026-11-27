import os
from pathlib import Path
import runpy
import subprocess
import tempfile
import unittest

MAKE = runpy.run_path(str(Path(__file__).resolve().parents[1] / 'userspace-payload'))
ipsw_tool = MAKE['ipsw_tool']
GOOD = 'Version: %s, BuildCommit: 0' % MAKE['IPSW_VERSION']


def program(path, text):
    path.write_text('#!/bin/sh\necho "%s"\ntouch "%s.ran"\n' % (text, path))
    path.chmod(0o755)
    return path


class IpswToolTest(unittest.TestCase):
    """The pinned ipsw tool is the only one run unless --ipsw-tool names another (SEC4 M8)."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.top = self.tmp / 'top'
        (self.top / 'pipeline/inputs/common').mkdir(parents=True)
        self.bin = self.tmp / 'bin'
        self.bin.mkdir()
        self.on_path = program(self.bin / 'ipsw', GOOD)       # prints the right version
        self.old_path = os.environ.get('PATH', '')
        os.environ['PATH'] = '%s:%s' % (self.bin, self.old_path)

    def tearDown(self):
        os.environ['PATH'] = self.old_path
        subprocess.run(['rm', '-rf', str(self.tmp)])

    def lock(self, code, out='', err=''):
        """A pipeline/lock.py that answers `path` with OUT and ERR and exits CODE."""
        (self.top / 'pipeline/lock.py').write_text(
            'import sys\nsys.stdout.write(%r)\nsys.stderr.write(%r)\nsys.exit(%d)\n' % (out, err, code))

    def test_failed_row_check_does_not_fall_back_to_path(self):
        self.lock(1, err='ipsw_tool: sha256 abc, expected def')
        with self.assertRaises(SystemExit) as raised:
            ipsw_tool(None, self.top, self.tmp / 'scratch')
        self.assertIn('sha256 abc, expected def', str(raised.exception))
        self.assertIn('never used by itself', str(raised.exception))
        self.assertFalse((self.bin / 'ipsw.ran').exists())

    def test_missing_row_does_not_fall_back_to_path(self):
        self.lock(1, err='store/inputs/ipsw-tool/ipsw.tar.gz is not there (ipsw_tool)')
        with self.assertRaisesRegex(SystemExit, 'is not there'):
            ipsw_tool(None, self.top, self.tmp / 'scratch')
        self.assertFalse((self.bin / 'ipsw.ran').exists())

    def test_row_program_runs(self):
        row = program(self.tmp / 'row-ipsw', GOOD)
        self.lock(0, out=str(row) + '\n')
        self.assertEqual(ipsw_tool(None, self.top, self.tmp / 'scratch'), (str(row), GOOD))
        self.assertFalse((self.bin / 'ipsw.ran').exists())

    def test_given_program_runs_and_version_is_checked(self):
        self.assertEqual(ipsw_tool(self.on_path, self.top, self.tmp / 'scratch'), (str(self.on_path), GOOD))
        old = program(self.tmp / 'old-ipsw', 'Version: 3.1.1, BuildCommit: 0')
        with self.assertRaisesRegex(SystemExit, 'Version: 3.1.1'):
            ipsw_tool(old, self.top, self.tmp / 'scratch')

    def test_given_program_that_does_not_run(self):
        with self.assertRaisesRegex(SystemExit, 'does not run'):
            ipsw_tool(self.tmp / 'absent', self.top, self.tmp / 'scratch')


if __name__ == '__main__':
    unittest.main()
