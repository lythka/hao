"""patches.py step_reads_problems: a target step's reads and a recipe's preconditions are provided before its turn in
every generated set (pipeline/step-reads.json for the layers before the recipes)."""
import json
import runpy
import shutil
import tempfile
import unittest
from pathlib import Path

TOP = Path(__file__).resolve().parents[2]
P = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
SHIM = 'usr/lib/libHaoMetalShim.dylib'
BLUR = 'usr/lib/libhelloblur.dylib'
RECORD = 'System/Library/CoreServices/golden-gate-shared-cache.json'


class RealTree(unittest.TestCase):
    def test_every_generated_set_is_clean(self):
        self.assertEqual(P['step_reads_problems'](), [])


class Fixture(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp())
        self.allow = {'format': 1}
        # the night of 2026-11-30, small: hello installed libhelloblur until metal27 replaced it in the sets; the
        # post step still read it
        self.patch('hello', files=[{'path': BLUR}])
        self.patch('metal27', files=[{'path': SHIM}])
        self.patch('live-text', stage='post', reads=[BLUR])

    def tearDown(self):
        shutil.rmtree(self.root)

    def patch(self, name, stage='oclp-hook', files=(), reads=None, writes=(), pack='base', **extra):
        p = dict({'stage': stage, 'pack': pack, 'files': list(files)}, **extra)
        if reads is not None or writes:
            p['target_step'] = {'script': 'x', 'reads': list(reads or []), 'writes': list(writes), 'why': 'w'}
        d = self.root / name
        d.mkdir(exist_ok=True)
        (d / 'patch.json').write_text(json.dumps(p))

    def problems(self, **sets):
        return P['step_reads_problems'](sets, root=str(self.root), allow=self.allow)

    def test_a_read_another_recipe_stopped_providing_is_refused(self):
        self.assertEqual(self.problems(old=['hello', 'live-text']), [])
        bad = self.problems(old=['hello', 'live-text'], new=['metal27', 'live-text'])
        self.assertEqual(len(bad), 1)
        self.assertIn('live-text: target_step reads %s, but nothing before it' % BLUR, bad[0])
        self.assertIn('(sets: new)', bad[0])
        self.patch('live-text', stage='post', reads=[SHIM])          # 9bbabae3: it reads Metal's shim
        self.assertEqual(self.problems(new=['metal27', 'live-text']), [])

    def test_posts_run_after_every_hook_and_a_later_hook_does_not_provide(self):
        self.assertEqual(self.problems(s=['live-text', 'hello']), [])          # post after the hook layer
        self.patch('reader', reads=[BLUR])
        self.assertIn('reader: target_step reads', self.problems(s=['reader', 'hello'])[0])
        self.assertEqual(self.problems(s=['hello', 'reader']), [])

    def test_own_files_trees_parents_and_writes_provide(self):
        self.patch('tree', files=[{'path': 'usr/local/lib/hao/python', 'tree': True}])
        self.patch('kc', writes=['System/Library/KernelCollections/Boot.kc'])
        self.patch('self', files=[{'path': 'usr/lib/hao/x'}],
                   reads=['usr/lib/hao/x', 'usr/local/lib/hao/python/bin/python3', 'usr/local',
                          'System/Library/KernelCollections/Boot.kc'])
        self.assertEqual(self.problems(s=['tree', 'kc', 'self']), [])
        self.patch('self', reads=['usr/lib/hao/y'], writes=['usr/lib/hao/y'])    # its own write is not there yet
        self.assertEqual(len(self.problems(s=['self'])), 1)

    def test_a_retired_path_needs_an_accepts_entry(self):
        self.patch('fold', writes=['System/Volumes/Preboot/cache', RECORD, SHIM])
        self.patch('live-text', stage='post', reads=[SHIM, RECORD])
        self.allow['retires'] = [{'recipe': 'fold', 'keeps': ['System/Volumes/Preboot/', RECORD], 'why': 'w'}]
        bad = self.problems(s=['metal27', 'fold', 'live-text'])
        self.assertEqual(len(bad), 1)
        self.assertIn('reads %s, but fold removes it before' % SHIM, bad[0])
        self.allow['accepts'] = [{'recipe': 'live-text', 'path': SHIM, 'why': 'takes it from the fold record'}]
        self.assertEqual(self.problems(s=['metal27', 'fold', 'live-text']), [])
        # the record is there only with the fold: absent in the stock set, accepted by name
        self.assertIn('reads %s' % RECORD, self.problems(s=['metal27', 'fold', 'live-text'],
                                                          stock=['metal27', 'live-text'])[0])
        self.allow['accepts'].append({'recipe': 'live-text', 'path': RECORD, 'why': 'optional'})
        self.assertEqual(self.problems(s=['metal27', 'fold', 'live-text'], stock=['metal27', 'live-text']), [])

    def test_before_recipes_by_pack_and_unused_entries(self):
        oclp = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/MTLCompiler'
        self.patch('metal27', files=[{'path': SHIM}], pack='metal-3802',
                   preconditions=[{'path': oclp, 'present': True, 'why': 'w'}])
        self.assertIn('precondition wants present %s' % oclp, self.problems(s=['metal27'])[0])
        self.allow['before_recipes'] = [{'path': oclp, 'layer': 'hardware', 'pack': 'metal-3802', 'why': 'OCLP'}]
        self.assertEqual(self.problems(s=['metal27']), [])
        bad = self.problems(s=['hello'])
        self.assertEqual(bad, ['step-reads.json before_recipes %s: no read or precondition in any set needs it' % oclp])
        self.allow = {'format': 1, 'accepts': [{'recipe': 'live-text', 'path': BLUR, 'why': 'w'}]}
        self.assertEqual(self.problems(s=['hello', 'live-text']), [
            'step-reads.json accepts live-text %s: in every set something provides it (or live-text no longer reads '
            'it)' % BLUR])

    def test_a_precondition_wanting_a_declared_path_absent(self):
        self.patch('tmpl', preconditions=[{'path': BLUR, 'present': False, 'why': 'w'}])
        self.assertEqual(self.problems(s=['tmpl', 'hello']), [])
        self.assertIn('precondition wants absent %s, but hello declares it before' % BLUR,
                      self.problems(s=['hello', 'tmpl'])[0])

    def test_the_allow_file_shape(self):
        self.allow = {'format': 1, 'accepts': [{'recipe': 'x', 'path': BLUR}]}
        self.assertIn('accepts: each is', self.problems(s=['hello'])[0])
        self.allow = {'format': 1, 'before_recipes': [{'path': BLUR, 'layer': 'somewhere', 'why': 'w'}]}
        self.assertIn('before_recipes: each is', self.problems(s=['hello'])[0])
        self.allow = {'format': 2}
        self.assertIn('"format": 1', self.problems(s=['hello'])[0])


if __name__ == '__main__':
    unittest.main()
