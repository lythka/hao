"""The app's root helper runs livepatch.py and the release's Python only by the sha256 it was built with
(src/installer/hao-tui/work/root/recovery.go). A value left behind stops every USB installer at its Recovery."""
import hashlib
from pathlib import Path
import re
import unittest

TOP = Path(__file__).resolve().parents[3]
SOURCE = TOP / 'src/installer/hao-tui/work/root/recovery.go'


class Pins(unittest.TestCase):
    def test_the_helper_knows_this_livepatch_and_these_pythons(self):
        text = SOURCE.read_text()
        pin = re.search(r'livepatchSum = "([0-9a-f]{64})"', text).group(1)
        now = hashlib.sha256((TOP / 'tools/hao/src/livepatch.py').read_bytes()).hexdigest()
        self.assertEqual(pin, now, 'livepatch.py changed, and it runs as root: review it, then set livepatchSum in %s and '
                                   'build the app again' % SOURCE.relative_to(TOP))
        for row in ('python_arm64', 'python_x86_64'):
            line = (TOP / 'pipeline/inputs/common' / row).read_text().splitlines()[-1]
            self.assertIn(line.split()[0], text, row)


if __name__ == '__main__':
    unittest.main()
