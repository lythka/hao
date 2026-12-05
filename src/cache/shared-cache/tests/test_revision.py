from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))


class RecordTests(unittest.TestCase):
    def test_build_record_revision_is_the_readme_revision(self):
        from dyld_rebuild.swift_metadata import revision
        text = (Path(__file__).resolve().parents[1]/'README.md').read_text()
        newest = text.split('## Revisions', 1)[1].split('- r', 1)[1].split(' ', 1)[0]
        self.assertEqual(revision(), int(newest))


if __name__ == '__main__':
    unittest.main()
