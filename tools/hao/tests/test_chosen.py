"""chosen.py: what the hao app is told about the chosen Mac is what `hao create-installer` works out for itself."""
import io
import json
import contextlib
from pathlib import Path
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
import builder as BUILD  # noqa: E402
import chosen  # noqa: E402

TOP = Path(__file__).resolve().parents[3]
MBP, STOCK = 'mbp92-26B131-beta-v0.0.1', 'mbp92-26B131'


def release(**more):
    rows = ['kdk', 'installer']
    return dict(version='v9.9.9', release='v9.9.9', assembly=MBP, hao_patcher='c0ffee', proven_models=['MacBookPro9,2'],
                downloads=[dict(row=r, name=r) for r in rows + ['python_site_idna']], assets=[], made_on_mac=[],
                installer={'patch_set': 'recovery', 'inputs': ['python_site_idna']},
                profiles={'beta-v0.0.1': dict(assembly=MBP, target='mbp92', patch_set='beta-v0.0.1', rows=rows),
                          'golden-gate-26B131': dict(assembly=STOCK, target='mbp92', patch_set='golden-gate-26B131',
                                                     rows=['kdk'])}, **more)


class Chosen(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.dir)

    def ask(self, *argv, rel=None):
        path = self.dir / 'release.json'
        path.write_text(json.dumps(rel or release()))
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
            code = chosen.main(['chosen.py', str(path), *argv])
        text = out.getvalue()
        return code, json.loads(text.removeprefix('@hao '))

    def test_a_proven_mac(self):
        code, got = self.ask('model', 'MacBookPro9,2')
        self.assertEqual(code, 0)
        self.assertEqual(got['assembly'], str(TOP / 'pipeline/assemblies' / (MBP + '.json')))
        self.assertEqual(got['target'], str(TOP / 'pipeline/targets/mbp92.json'))
        self.assertTrue(Path(got['set']).is_file())
        self.assertEqual(got['record'], dict(model='MacBookPro9,2', target='mbp92', assembly=MBP, golden_build='26B131',
                                             donor_build='25G342', hao_commit='c0ffee', unproven=[], profile=None))
        # the release as this image sees it: its profile's rows and the installer Recovery's
        self.assertEqual([d['row'] for d in got['release']['downloads']], ['kdk', 'installer', 'python_site_idna'])
        self.assertNotIn('profiles', got['release'])

    def test_a_mac_nobody_tried_is_composed(self):
        kept = BUILD.COMPOSE.composed_root
        BUILD.COMPOSE.composed_root = lambda: self.dir / 'composed'
        self.addCleanup(setattr, BUILD.COMPOSE, 'composed_root', kept)
        code, got = self.ask('other', 'MacBookPro10,2')
        self.assertEqual(code, 0, got)
        self.assertEqual(got['record']['model'], 'MacBookPro10,2')
        self.assertTrue(got['record']['unproven'])
        self.assertTrue(Path(got['assembly']).is_file() and Path(got['target']).is_file())

    def test_refusals(self):
        for argv, rel, what in ((('other', 'iMac4,1'), None, 'is not supported'), (('other', 'Foo1,1'), None, 'no model data'),
                                (('generic', 'generic'), None, 'no image profile'),
                                (('model', 'MacBookPro9,2'), dict(release(), installer=None), 'cannot make a USB installer')):
            code, got = self.ask(*argv, rel=rel)
            self.assertEqual(code, 1, argv)
            self.assertEqual(got['ev'], 'stop')
            self.assertIn(what, got['what'])


if __name__ == '__main__':
    unittest.main()
