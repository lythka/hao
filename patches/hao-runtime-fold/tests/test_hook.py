"""hao-runtime-fold: hao-runtime's install step, on the fold-in payload row."""
import json
from pathlib import Path
import unittest

PATCH = Path(__file__).resolve().parents[1]
BASE = PATCH.parent/'hao-runtime'


class Recipe(unittest.TestCase):
    def test_the_rows_whole_installer(self):
        # its row's hao-install.py (cabc1d5) is one install() with no separate steps, so hao-runtime's embed_step.py
        # cannot leave the payload's files to the overlays: the step stays whole until the row is re-pinned
        mine = (PATCH/'src/kc-hook.sh').read_text().splitlines()[-1]
        self.assertEqual(mine, '"$OCLP_PYTHON" -I "$H/inputs/hao_runtime_fold/hao-install.py" "$1" '
                               '"$H/inputs/hao_runtime_fold"')
        p = json.loads((PATCH/'patch.json').read_text())
        self.assertEqual(p['inputs'], ['hao_runtime_fold'])
        self.assertIs(p['target_step']['whole'], True)

    def test_only_in_the_fold_sets_in_hao_runtimes_place(self):
        sets = PATCH.parents[1]/'pipeline/sets'
        names = lambda p: [l.split()[0] for l in p.read_text().splitlines() if l.strip() and not l.startswith('#')]
        users = sorted(p.name for p in sets.glob('*.txt') if 'hao-runtime-fold' in names(p))
        self.assertEqual(users, ['alpha-v0.1.0-fold.txt', 'dev-beta-candidate-fold.txt', 'dev-bs-test-fold.txt'])
        for name in users:
            self.assertNotIn('hao-runtime', names(sets/name))


if __name__ == '__main__':
    unittest.main()
