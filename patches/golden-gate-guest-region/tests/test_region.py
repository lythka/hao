"""The region file is declared under the cache UUID of the family the image builds, from the row made for it.
python3.14 -I -B -m unittest discover -s patches/golden-gate-guest-region/tests"""
import json
from pathlib import Path
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]


class Region(unittest.TestCase):
    def test_the_file_is_named_by_the_pinned_family(self):
        (entry,) = json.loads((PATCH / 'patch.json').read_text())['files']
        family = json.loads((TOP / 'pipeline/cache-rebuild/26B131.json').read_text())['cache_uuid'].replace('-', '').lower()
        self.assertEqual(entry['path'], 'usr/lib/hao/aot/%s.region' % family)
        row = (TOP / 'pipeline/inputs/common' / entry['origin']['row']).read_text().splitlines()[-1]
        self.assertEqual(Path(row.split()[1]).name, family + '.region')


if __name__ == '__main__':
    unittest.main()
