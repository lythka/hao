"""runtime/ keeps its contract (contract.json, checked by the monorepo's tools/hao-contract/hao_contract.py:
no tracked file names a home folder or a private name; generated.lock against src/gen/*_gen.inc and
include/hao/gen_stamp.h).
    python3.14 -I -B tests/tools/test_contract.py"""
from pathlib import Path
import runpy
import unittest

TOP = Path(__file__).resolve().parents[2]
CHECKER = TOP.parent / 'tools/hao-contract/hao_contract.py'


class Contract(unittest.TestCase):
    def test_repository_keeps_its_contract(self):
        self.assertEqual(runpy.run_path(str(CHECKER))['check'](TOP), [])


if __name__ == '__main__':
    unittest.main()
