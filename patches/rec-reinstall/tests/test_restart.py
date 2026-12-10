"""The restart page (Reinstall.m finished:/tick:) as Apple's: the artwork, the heading and one plain line, "Your
computer will restart automatically in N seconds." (Apple's string, its first line). What ssdinstall says about the
startup disk (its efi-boot-device value) goes to the installer's log, never onto the page. Builds InstallAssistant for
this Mac and runs only its --restart-line mode (no window). Skipped without clang.
python3.14 -I -B -m unittest discover -s patches/rec-reinstall/tests"""
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[3]
SRC = TOP / 'installer/recovery/install-assistant/Reinstall.m'


@unittest.skipUnless(shutil.which('clang') and shutil.which('codesign'), 'needs clang and codesign')
class Restart(unittest.TestCase):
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

    def line(self, n):
        return subprocess.run([str(self.exe), '--restart-line', str(n)], capture_output=True, text=True,
                              timeout=30, check=True).stdout

    def test_one_plain_line(self):
        self.assertEqual(self.line(10), 'Your computer will restart automatically in 10 seconds.\n')
        self.assertEqual(self.line(1), 'Your computer will restart automatically in 1 second.\n')

    def test_the_startup_note_is_logged_not_shown(self):
        text = SRC.read_text()
        page = text[text.index('    self.countdown = RESTART_SECONDS;'):text.index('- (void)tick:')]
        self.assertIn('[self iconView:ART], [self heading], self.status]', page)
        self.assertIn('logLine([@"startup: " stringByAppendingString:self.startupNote])', page)
        self.assertNotIn('note:self.startupNote', text)


if __name__ == '__main__':
    unittest.main()
