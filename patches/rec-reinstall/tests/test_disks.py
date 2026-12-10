"""The choose page's disks (Reinstall.m diskRows): every physical disk waydown.py disks lists for the image, one it
refuses (too small, the drive holding the image, ...) kept and dimmed as Apple's installer dims a disk it cannot use;
without hao, ssdinstall's internal disks, refused when smaller than the image needs. Builds InstallAssistant for this
Mac and runs only its --disk-rows mode (no window). Skipped without clang.
python3.14 -I -B -m unittest discover -s patches/rec-reinstall/tests"""
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[3]
SRC = TOP / 'installer/recovery/install-assistant/Reinstall.m'
GB = 10 ** 9
# ssdinstall list-disks (internal disks it accepts): PATH SIZE MODEL NAMES; QEMU's 528 MB boot disk and its 128 GB disk
LISTED = [{'path': '/dev/disk0', 'f1': str(528 * 10 ** 6), 'f2': 'QEMU HARDDISK', 'f3': '-'},
          {'path': '/dev/disk1', 'f1': str(128 * GB), 'f2': 'QEMU HARDDISK', 'f3': '-'}]
JUDGED = [{'disk': 'disk0', 'size': 528 * 10 ** 6, 'kind': 'internal', 'names': ['EFI BOOT'], 'media': 'QEMU HARDDISK',
           'refused': 'too small: 0.5 GB available; 30.0 GB required'},
          {'disk': 'disk1', 'size': 128 * GB, 'kind': 'internal', 'names': [], 'media': 'QEMU HARDDISK', 'refused': None},
          {'disk': 'disk2', 'size': 64 * GB, 'kind': 'external', 'names': ['HAO'], 'media': 'QEMU USB HARDDRIVE',
           'refused': 'this is the drive the installer is running from'}]


@unittest.skipUnless(shutil.which('clang') and shutil.which('codesign'), 'needs clang and codesign')
class DiskRows(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        cls.d = Path(cls.tmp.name)
        cls.exe = cls.d / 'InstallAssistant'
        subprocess.run(['clang', '-O0', '-fobjc-arc', '-framework', 'AppKit', '-framework', 'IOKit', '-o', str(cls.exe),
                        str(SRC)], check=True, capture_output=True)
        subprocess.run(['codesign', '-s', '-', '-f', str(cls.exe)], check=True, capture_output=True)
        (cls.d / 'listed.json').write_text(json.dumps(LISTED))
        (cls.d / 'judged.json').write_text(json.dumps(JUDGED))

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def rows(self, judged, need):
        r = subprocess.run([str(self.exe), '--disk-rows', str(self.d / 'listed.json'), judged, str(need)],
                           capture_output=True, text=True, timeout=30)
        self.assertEqual(r.returncode, 0, r.stderr)
        return json.loads(r.stdout)

    def test_every_disk_waydown_lists_the_refused_ones_dimmed(self):
        rows = self.rows(str(self.d / 'judged.json'), 30 * GB)
        self.assertEqual([r['path'] for r in rows], ['/dev/disk0', '/dev/disk1', '/dev/disk2'])
        self.assertIn('too small', rows[0]['refused'])
        self.assertNotIn('refused', rows[1])                          # the one disk that can be chosen
        self.assertEqual((rows[2]['kind'], rows[2]['name']), ('external', 'HAO'))
        self.assertEqual(rows[1]['name'], 'QEMU HARDDISK')           # a blank disk: its model

    def test_without_hao_the_size_alone(self):
        rows = self.rows('-', 30 * GB)
        self.assertEqual([r['path'] for r in rows], ['/dev/disk0', '/dev/disk1'])
        self.assertIn('An additional', rows[0]['refused'])           # Apple's sentence for a disk too small
        self.assertNotIn('refused', rows[1])

    def test_the_choose_page_dims_and_skips_refused_disks(self):
        text = SRC.read_text()
        tile = text[text.index('- (NSButton *)tile:'):text.index('\n}\n', text.index('- (NSButton *)tile:'))]
        for want in ('t.enabled = NO;', 't.alphaValue = 0.4;', 't.toolTip = why;'):
            self.assertIn(want, tile)
        self.assertIn('return !d[@"refused"]; }];', text)          # only a disk it can use is preselected


if __name__ == '__main__':
    unittest.main()
