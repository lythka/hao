"""The app's root helper prepares the Recovery in Go via work/overlay and never unpacks or starts Python or
livepatch.py as root (src/installer/hao-tui/work/root/recovery.go)."""
from pathlib import Path
import re
import unittest

TOP = Path(__file__).resolve().parents[3]
ROOT_DIR = TOP / 'src/installer/hao-tui/work/root'
SOURCE = ROOT_DIR / 'recovery.go'


class RootHelperRecovery(unittest.TestCase):
    def test_the_helper_applies_recovery_overlays_without_python(self):
        text = SOURCE.read_text()
        self.assertIn('overlay.ApplyOverlays(', text)
        self.assertFalse((ROOT_DIR / 'install.py').exists(), 'work/root/install.py must not return')
        for go in sorted(ROOT_DIR.glob('*.go')):
            if go.name.endswith('_test.go'):
                continue
            body = go.read_text()
            self.assertNotRegex(body, r'\b(livepatchSum|pythonSums|pythonFile|livepatchFile)\b', str(go))
            self.assertNotRegex(body, r'python3(\.12)?|livepatch\.py', str(go))


if __name__ == '__main__':
    unittest.main()
