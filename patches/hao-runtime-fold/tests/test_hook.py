"""hao-runtime-fold: hao-runtime's install step, on the fold-in payload row."""
import json
from pathlib import Path
import unittest

PATCH = Path(__file__).resolve().parents[1]
BASE = PATCH.parent/'hao-runtime'


class Recipe(unittest.TestCase):
    def test_same_install_as_hao_runtime_on_its_own_row(self):
        mine = (PATCH/'src/kc-hook.sh').read_text().splitlines()[-1]
        base = (BASE/'src/kc-hook.sh').read_text().splitlines()[-1]
        self.assertEqual(mine, base.replace('hao_runtime', 'hao_runtime_fold')
                         .replace('"$H/embed_step.py"', '"$H/build/embed_step.py"'))   # make.sh stages hao-runtime's
        p = json.loads((PATCH/'patch.json').read_text())
        self.assertEqual(p['inputs'], ['hao_runtime_fold'])
        self.assertNotIn('whole', p['target_step'])
        self.assertEqual((p['variant'], p['replaces']), ('cache-fold', 'hao-runtime'))
        self.assertEqual({f['origin'].get('row') for f in p['files']} - {None}, {'hao_runtime_fold'})

    def test_only_in_the_fold_sets_in_hao_runtimes_place(self):
        sets = PATCH.parents[1]/'pipeline/sets'
        names = lambda p: [l.split()[0] for l in p.read_text().splitlines() if l.strip() and not l.startswith('#')]
        users = sorted(p.name for p in sets.glob('*.txt') if 'hao-runtime-fold' in names(p))
        self.assertEqual(users, ['alpha-v0.1.0-fold.txt', 'dev-beta-candidate-fold.txt', 'dev-bs-test-fold.txt'])
        for name in users:
            self.assertNotIn('hao-runtime', names(sets/name))


if __name__ == '__main__':
    unittest.main()
