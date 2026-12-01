"""The Recovery's Python is the kit's pinned row, unpacked whole at usr/local/hao/python, root:wheel.
python3.14 -I -B -m unittest discover -s patches/rec-python/tests"""
import json
from pathlib import Path
import sys
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'pipeline'))
import patches   # noqa: E402

P = json.loads((PATCH / 'patch.json').read_text())


class Declaration(unittest.TestCase):
    def test_declaration(self):
        self.assertEqual(patches.file_problems(str(PATCH), P), [])
        f, fl = P['files']
        self.assertEqual((fl['path'], fl['origin']['row'], fl['install']['mode']), ('usr/local/hao/bin/fl', 'fl', '0755'))
        self.assertEqual((f['path'], f['origin']['row'], f['source'], f['install']['owner']),
                         ('usr/local/hao/python', 'python_x86_64', '!python', '0:0'))
        self.assertEqual(P['inputs'], ['python_x86_64', 'fl'])


if __name__ == '__main__':
    unittest.main()
