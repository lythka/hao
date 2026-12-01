"""pipeline/buildmac-split.json: every assembly step and every target step of the release set says where it runs when
a build Mac builds the image, and what it leaves to the target's finish is what golden-image.py can leave."""
import importlib.util
import json
from pathlib import Path
import unittest

TOP = Path(__file__).resolve().parents[2]
SPLIT = json.loads((TOP / 'pipeline/buildmac-split.json').read_text())
spec = importlib.util.spec_from_file_location('golden_image', TOP / 'pipeline/stages/golden-image.py')
golden = importlib.util.module_from_spec(spec)
spec.loader.exec_module(golden)
SIDES = {'build-mac', 'finish', 'finish-candidate', 'target'}


def release_sets():
    for profile in sorted((TOP / 'pipeline/profiles').glob('*.json')):
        if json.loads(profile.read_text()).get('release') and (TOP / 'pipeline/sets' / (profile.stem + '.txt')).is_file():
            text = (TOP / 'pipeline/sets' / (profile.stem + '.txt')).read_text()
            yield profile.stem, [l.split('#')[0].strip() for l in text.splitlines() if l.split('#')[0].strip()]


class Split(unittest.TestCase):
    def test_every_layer_has_a_row(self):
        self.assertEqual([name for name, _, _ in golden.LAYERS], list(SPLIT['steps']))

    def test_every_target_step_of_a_release_set_has_a_row(self):
        for name, recipes in release_sets():
            for recipe in recipes:
                patch = json.loads((TOP / 'patches' / recipe / 'patch.json').read_text())
                if patch.get('target_step'):
                    with self.subTest(profile=name, recipe=recipe):
                        self.assertIn(recipe, SPLIT['target_steps'])

    def test_rows_are_complete_and_the_finish_is_what_golden_image_defers(self):
        rows = {**SPLIT['steps'], **SPLIT['target_steps'], **SPLIT['after_build']}
        for name, row in rows.items():
            with self.subTest(step=name):
                self.assertIn(row['side'], SIDES)
                self.assertIn(row['evidence'], ('code', 'spike'))
                self.assertTrue(row['what'])
        deferred = {n for n, row in SPLIT['steps'].items() if 'deferred' in row}
        self.assertEqual({'golden-finalize', 'snapshot'}, deferred)
        for kind in golden.FINISH_KINDS:
            self.assertTrue(any(row.get('deferred', '').startswith(kind + ':') for row in SPLIT['steps'].values()), kind)


if __name__ == '__main__':
    unittest.main()
