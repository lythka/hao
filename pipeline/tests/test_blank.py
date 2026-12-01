"""The blank image (docs/layout.md, Blank image): the OS layer alone, what every target starts from.

Each test pins one piece of the evidence that blank is the same on every machine:
  - its set is the OS layer (pack base) of order.txt and nothing else;
  - every image profile's OS-layer recipes are blank's (with that profile's variants): no target changes the OS layer;
  - the generic platform (pack generic) adds posts only, which run after the System snapshot with System read-only,
    so the generic image's System volume is blank's; its files go to the ESP and Data;
  - a target whose OCLP profile selects no patch set gets no hardware overlay and no platform pack: its System is
    blank's, and only its ESP differs.
python3.14 -I -B -m unittest discover -s pipeline/tests -k blank"""
import importlib.util
import json
from pathlib import Path
import runpy
import unittest

TOP = Path(__file__).resolve().parents[2]
P = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
PROFILES = TOP / 'pipeline' / 'profiles'
BLANK = PROFILES / 'blank.json'
spec = importlib.util.spec_from_file_location('golden_image', TOP / 'pipeline/stages/golden-image.py')
golden = importlib.util.module_from_spec(spec)
spec.loader.exec_module(golden)


def owners(packs):
    return {r: n for n, p in packs.items() for r in p.get('recipes', [])}


class Blank(unittest.TestCase):
    def setUp(self):
        self.packs = P['load_packs']()
        self.owner = owners(self.packs)

    def test_is_the_os_layer_of_the_build_order(self):
        got = P['generate'](str(BLANK))
        detected = [n for n, p in self.packs.items() if p.get('layer') == 'os' and not p.get('opt_in')]
        self.assertEqual(detected, ['base'])
        want = [n for n in P['order_names']() if self.owner.get(n) == 'base' and
                not json.loads((TOP / 'patches' / n / 'patch.json').read_text()).get('variant')]
        self.assertEqual(got, want)
        self.assertEqual(got, P['names'](str(TOP / 'pipeline/sets/blank.txt')))
        # listed in the release as experimental and unproven (as generic); install and create-installer refuse it
        self.assertIs(json.loads(BLANK.read_text()).get('release'), True)

    def test_every_image_profile_has_exactly_blanks_os_layer(self):
        blank = json.loads(BLANK.read_text())
        for prof in sorted(PROFILES.glob('*.json')):
            p = json.loads(prof.read_text())
            got = [n for n in P['generate'](str(prof)) if self.owner.get(n) == 'base']
            want = P['generate'](dict(blank, variants=p.get('variants', [])))
            self.assertEqual(got, want, '%s: its OS layer is not blank\'s' % prof.stem)

    def test_the_generic_platform_is_posts_only(self):
        # posts run after the snapshot with System read-only (golden-image.py LAYERS): they cannot change System
        steps = [s for s, _, _ in golden.LAYERS]
        self.assertLess(steps.index('snapshot'), steps.index('posts'))
        for name in self.packs['generic']['recipes']:
            patch = json.loads((TOP / 'patches' / name / 'patch.json').read_text())
            self.assertEqual(patch['stage'], 'post', name)
            for f in patch.get('files', []):
                self.assertFalse(f['path'].startswith('System/'), '%s writes %s on System' % (name, f['path']))
        generic = P['generate'](str(PROFILES / 'generic.json'))
        self.assertEqual([n for n in generic if self.owner[n] != 'generic'], P['generate'](str(BLANK)))

    def test_a_target_without_patch_sets_gets_no_platform_pack(self):
        for t in sorted((TOP / 'pipeline/targets').glob('*.json')):
            if P['oclp_patchsets'](t):
                continue
            found = P['detect_packs'](t, self.packs)
            self.assertEqual([n for n in found if self.packs[n].get('layer') != 'os'], [], t.stem)

    def test_the_assembly_builds_the_blank_set_without_an_overlay(self):
        a = json.loads((TOP / 'pipeline/assemblies/blank-26B131.json').read_text())
        g = json.loads((TOP / 'pipeline/assemblies/generic-26B131.json').read_text())
        self.assertEqual(a['patch_set'], 'blank')
        self.assertNotIn('hardware', a['inputs'])
        self.assertEqual({k: v for k, v in a.items() if k not in ('patch_set', 'repo')},
                         {k: v for k, v in g.items() if k not in ('patch_set', 'repo')})


if __name__ == '__main__':
    unittest.main()
