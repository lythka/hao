"""Composed targets (docs/layout.md, Composed targets): a target, its OCLP profile, an image profile and an assembly
written into a folder of their own (hao's compose), read by patches.py, the ledger and golden-run as pipeline/targets
are. python3.14 -I -B -m unittest discover -s pipeline/tests -k composed"""
import contextlib
import io
import json
from pathlib import Path
import runpy
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
P = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
G = runpy.run_path(str(TOP / 'pipeline' / 'golden-run'))
L = runpy.run_path(str(TOP / 'pipeline' / 'ledger.py'))


def folder(root, name='macbookpro15-1', patchsets=(), board='Mac-937A206F2EE63C01', copy_of=None):
    """ROOT/{targets,oclp,profiles,assemblies}/... as compose.materialize writes them."""
    root = Path(root)
    for sub in ('targets', 'oclp', 'profiles', 'assemblies'):
        (root / sub).mkdir(parents=True, exist_ok=True)
    target = {'model': 'MacBookPro15,1', 'board_id': board, 'composed': {'by': 'test'},
              'facts': {'gpu': [], 'firmware': 'none', 'cpu': {'flags': ['sse4.2', 'popcnt', 'ssse3', 'sse4.1']}},
              'efi_build': {'settings': {}}, 'platform_data': {}}
    (root / 'targets' / (name + '.json')).write_text(json.dumps(target))
    profile = json.loads((TOP / 'src/host-tools/oclp-hardware/profiles' / (copy_of + '.json')).read_text()) \
        if copy_of else {'schema': 1, 'patchset_order': list(patchsets), 'patches': {}, 'entries': []}
    (root / 'oclp' / (name + '.json')).write_text(json.dumps(profile))
    (root / 'profiles' / (name + '.json')).write_text(json.dumps({'target': name, 'target_file': '../targets/%s.json'
                                                                  % name, 'recipes': []}))
    asm = json.loads((TOP / 'pipeline/assemblies/blank-26B131.json').read_text())
    asm.update(target=name, target_file='../targets/%s.json' % name, patch_set='../profiles/%s.json' % name)
    (root / 'assemblies' / (name + '-26B131.json')).write_text(json.dumps(asm))
    return root


class Composed(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = folder(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def test_its_oclp_profile_is_the_one_beside_it(self):
        t = self.root / 'targets' / 'macbookpro15-1.json'
        self.assertEqual(Path(P['oclp_profile'](t)), self.root / 'oclp' / 'macbookpro15-1.json')
        self.assertEqual(P['oclp_patchsets'](t), set())
        # a reviewed target keeps its own
        self.assertEqual(Path(P['oclp_profile'](TOP / 'pipeline/targets/mbp92.json')),
                         TOP / 'src/host-tools/oclp-hardware/profiles/mbp92.json')

    def test_a_target_without_patch_sets_generates_blank(self):
        prof = self.root / 'profiles' / 'macbookpro15-1.json'
        self.assertEqual(Path(P['set_path'](str(prof))), prof)
        self.assertEqual(P['generate'](str(prof)), P['generate'](str(TOP / 'pipeline/profiles/blank.json')))

    def test_the_9_2s_overlay_selects_the_9_2s_platform_packs_without_its_model_pack(self):
        root = folder(Path(self.tmp.name) / 'air', 'macbookair5-2', board='Mac-2E6FAB96566FE58C', copy_of='mbp92')
        t = root / 'targets' / 'macbookair5-2.json'
        packs = P['load_packs']()
        nine = P['detect_packs'](TOP / 'pipeline/targets/mbp92.json', packs)
        self.assertEqual(P['detect_packs'](t, packs), [n for n in nine if n != 'mbp92'])
        oclp, _ = L['layers'](str(t))
        self.assertEqual(oclp, L['layers'](str(TOP / 'pipeline/targets/mbp92.json'))[0])

    def test_golden_run_reads_the_assembly_relative_to_its_folder(self):
        path = self.root / 'assemblies' / 'macbookpro15-1-26B131.json'
        recipe = G['composed_paths'](json.loads(path.read_text()), path)
        self.assertEqual(Path(recipe['target_file']), (self.root / 'targets' / 'macbookpro15-1.json').resolve())
        self.assertEqual(G['target_path'](recipe), Path(recipe['target_file']))
        self.assertEqual(G['target_of'](recipe), ('MacBookPro15,1', {}))
        self.assertFalse(G['hardware_overlay'](recipe))       # no patch sets: no overlay, and no "hardware" input
        with contextlib.redirect_stderr(io.StringIO()):
            rows = P['plan'](P['set_path'](recipe['patch_set']), recipe['target_file'], '26B131/25G342', locks=None)
        self.assertIn('hao-opencore', [n for _, n, _ in rows])

    def test_a_reviewed_assembly_is_unchanged(self):
        path = TOP / 'pipeline/assemblies/mbp92-26B131.json'
        recipe = json.loads(path.read_text())
        self.assertEqual(G['composed_paths'](recipe, path), recipe)
        self.assertEqual(G['target_path'](recipe), TOP / 'pipeline/targets/mbp92.json')


if __name__ == '__main__':
    unittest.main()
