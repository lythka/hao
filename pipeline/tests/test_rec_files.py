"""pipeline/stages/rec-files.py: each recovery recipe is its declared files (no recipe runs a script), and its
declaration reads as the lines rec-files.py lists, moves first."""
import json
from pathlib import Path
import runpy
import unittest

TOP = Path(__file__).resolve().parents[2]
R = runpy.run_path(str(TOP / 'pipeline/stages/rec-files.py'))


def recovery_recipes():
    for pj in sorted((TOP / 'patches').glob('*/patch.json')):
        p = json.loads(pj.read_text())
        if p.get('stage') == 'recovery':
            yield pj.parent.name, p


class RecFiles(unittest.TestCase):
    def test_every_recovery_recipe_is_its_files(self):
        names = []
        for name, p in recovery_recipes():
            names.append(name)
            self.assertNotIn('target_step', p, name)
            self.assertFalse((TOP / 'patches' / name / 'apply.sh').exists(), name)
            rows = R['entries'](p)
            # EFI files (the Recovery's kexts, which OpenCore adds) are not BaseSystem files
            self.assertEqual(len(rows), len([f for f in p['files'] if 'edits' not in f and 'changes' not in f and 'layer' not in f
                                             and not f['path'].startswith('EFI/')]), name)
            for action, dest, src, mode in rows:
                if action in ('install', 'contents') and src.startswith('src/'):
                    self.assertTrue((TOP / 'patches' / name / src).is_file(), (name, src))
        self.assertIn('rec-language-list', names)
        lc = R['entries'](dict(recovery_recipes())['rec-language-list'])
        self.assertEqual(lc[0][0], 'move')          # Apple's binary moves first, then lcwrap takes its name

if __name__ == '__main__':
    unittest.main()
