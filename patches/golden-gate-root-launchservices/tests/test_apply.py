"""patch.json "files" declares what the overlays install on the Data volume: auth.db and root's two LaunchService
stores, whole files from row root_launchservices_golden_gate, and the stores' folder (0744); the recipe has no script.
python3.14 -I -B -m unittest discover -s patches/golden-gate-root-launchservices/tests

Always: the declared entries are well formed, with their install modes and the folder; an artifact made by
tools/first-boot-seeds/rootls collect from a fixture Data volume holds exactly the declared sources; the recipe is for
26B131 only, and its precondition refuses a Data volume with an auth.db (golden-overlays.py check).
  ROOT_LAUNCHSERVICES_ARTIFACT   a real artifact folder: rootls check passes for 26B131 and its files are the declared
                                 sources."""
import datetime
import importlib.machinery
import importlib.util
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'pipeline'))
import patches   # noqa: E402

ROW, BUILD = 'root_launchservices_golden_gate', '26B131'
TOOL = TOP / 'tools/first-boot-seeds'
loader = importlib.machinery.SourceFileLoader('rootls', str(TOOL / 'rootls'))
spec = importlib.util.spec_from_loader('rootls', loader)
rl = importlib.util.module_from_spec(spec)
loader.exec_module(rl)
loader = importlib.machinery.SourceFileLoader('test_rootls', str(TOOL / 'tests/test_rootls.py'))
spec = importlib.util.spec_from_loader('test_rootls', loader)
fx = importlib.util.module_from_spec(spec)
loader.exec_module(fx)

PATCH_JSON = json.loads((PATCH / 'patch.json').read_text())
FILES = {f['path']: f for f in PATCH_JSON['files'] if not f['origin'].get('folder')}
FOLDERS = {f['path']: f for f in PATCH_JSON['files'] if f['origin'].get('folder')}
SCHEMA = int(rl.STORE_RX.match(Path(next(p for p in FILES if p.endswith('.csstore'))).name).group(2))
MODES = {'auth.db': 0o600, '.csstore': 0o644}


class Declaration(unittest.TestCase):
    def test_whole_files_from_the_row(self):
        self.assertEqual(PATCH_JSON['inputs'], [ROW])
        for path, f in FILES.items():
            self.assertNotIn('edits', f)
            self.assertEqual((f['origin']['kind'], f['origin']['row']), ('hao', ROW))
            self.assertFalse(path.startswith('/') or '..' in path.split('/'))
            self.assertEqual(Path(path).name, Path(f['source']).name)

    def test_one_schema_and_root_dir(self):
        stores = [p for p in FILES if p.endswith('.csstore')]
        self.assertEqual(len(stores), 2)
        for p in stores:
            self.assertEqual(str(Path(p).parent), rl.ROOT_LS)
            self.assertEqual(int(rl.STORE_RX.match(Path(p).name).group(2)), SCHEMA)
        self.assertIn(rl.AUTH_DB, FILES)


class Install(unittest.TestCase):
    """No script: the overlays install the declared files and folder; the build refuses a Data volume with an auth.db
    (a precondition), another build (requires os) and a changed file (the row's pinned content)."""

    def test_no_script(self):
        self.assertFalse((PATCH / 'apply.sh').exists())
        self.assertNotIn('target_step', PATCH_JSON)
        self.assertEqual(patches.file_problems(str(PATCH), PATCH_JSON), [])
        self.assertEqual(patches.precondition_problems(PATCH_JSON), [])

    def test_modes_and_folder(self):
        for path, f in FILES.items():
            if f['origin'].get('folder'):
                continue
            want = next(m for k, m in MODES.items() if path.endswith(k))
            self.assertEqual(f['install'], {'mode': '%04o' % want, 'owner': 'root:wheel'}, path)
        folder = FOLDERS[rl.ROOT_LS]
        self.assertEqual(folder['origin'], dict(folder['origin'], kind='hao', folder=True))
        self.assertEqual(folder['install'], {'mode': '0744', 'owner': 'root:wheel'})   # as lsd leaves it
        self.assertEqual(sorted(FOLDERS), [rl.ROOT_LS])

    def test_built_for_its_os_only(self):
        self.assertEqual(PATCH_JSON['requires']['os'], [BUILD])

    def test_refuses_existing_auth_db(self):
        self.assertEqual([(x['path'], x['present']) for x in PATCH_JSON['preconditions']], [(rl.AUTH_DB, False)])
        loader = importlib.machinery.SourceFileLoader('golden_overlays', str(TOP / 'pipeline/stages/golden-overlays.py'))
        spec = importlib.util.spec_from_loader('golden_overlays', loader)
        go = importlib.util.module_from_spec(spec)
        loader.exec_module(go)
        plan = {'steps': [{'name': PATCH.name, 'preconditions': [dict(x, volume='data')
                                                                 for x in PATCH_JSON['preconditions']]}]}
        with tempfile.TemporaryDirectory() as d:
            data = Path(d)
            roots = {'system': str(data), 'data': str(data)}
            self.assertEqual(go.check(plan, PATCH.name, roots), [rl.AUTH_DB])
            (data / rl.AUTH_DB).parent.mkdir(parents=True)
            (data / rl.AUTH_DB).write_bytes(b'other')
            with self.assertRaisesRegex(ValueError, 'auth.db is there'):
                go.check(plan, PATCH.name, roots)

    def test_an_artifact_holds_every_declared_source(self):
        f = fx.Fixture('setUp')
        f.setUp()
        self.addCleanup(f.tearDown)
        with tempfile.TemporaryDirectory() as d:
            a = rl.collect(f.data, BUILD, SCHEMA, Path(d) / 'artifacts', 'fixture', today=datetime.date(2026, 11, 12))
            self.assertEqual(sorted(x['source'] for x in FILES.values()),
                             sorted(str(p.relative_to(a)) for p in a.rglob('*') if p.is_file()
                                    and p.name not in ('build.json', 'SHA256SUMS')))


@unittest.skipUnless(os.environ.get('ROOT_LAUNCHSERVICES_ARTIFACT'), 'set ROOT_LAUNCHSERVICES_ARTIFACT')
class Real(unittest.TestCase):
    def test_artifact(self):
        a = Path(os.environ['ROOT_LAUNCHSERVICES_ARTIFACT'])
        self.assertEqual(rl.check(a, BUILD, SCHEMA)['schema'], SCHEMA)
        self.assertEqual(sorted(f['source'] for f in FILES.values()),
                         sorted(str(p.relative_to(a)) for p in a.rglob('*') if p.is_file()
                                and p.name not in ('build.json', 'SHA256SUMS')))


if __name__ == '__main__':
    unittest.main()
