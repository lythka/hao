import contextlib
import gzip
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock
import uuid

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE / 'src'))
from dyld_rebuild import swiftmeta
from dyld_rebuild.producer import keep_swift_recipes, SWIFT_RECIPE, SWIFT_RUNTIME_RECIPE

UUID = '31da2287-48ef-3350-a12e-097b4380dc8f'


def run(argv):
    err = io.StringIO()
    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
        code = swiftmeta.main([str(a) for a in argv])
    return code, err.getvalue()


def write_json(path, value):
    path.write_text(json.dumps(value))
    return path


def family(folder, identity=UUID, names=('', '.01', '.map')):
    folder.mkdir(parents=True)
    for suffix in names:
        data = b'dyld_v1  x86_64\0' + bytes(72) + uuid.UUID(identity).bytes if suffix == '' else suffix.encode()
        (folder / (swiftmeta.BASE + suffix)).write_bytes(data)
    return {p.name: swiftmeta.sha256(p) for p in folder.iterdir()}


def generation_inputs(base):
    ref = lambda i: {'owned': i}
    catalog = dict(kind='swift-dependency-catalog', records=[dict(id=1, key=[ref(9)]), dict(id=2, key=['x']),
                                                             dict(id=3, key=[], pointers=[dict(ref=ref(1))])],
                   witnesses=[dict(id=4, key=[ref(2)])])
    layout = dict(records=[dict(id=9), dict(id=2)])
    return (write_json(base / 'expanded.json', catalog), write_json(base / 'allocation.json', layout),
            (base / 'replay.jsonl'))


class SwiftmetaTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def generate(self, name, *extra):
        expanded, allocation, replay = generation_inputs(self.base)
        if not replay.exists():
            replay.write_text('{"identity_failure": 0}\n{"ok": 1}\n')
        return run(['generate', '--output', self.base / name, '--expanded', expanded, '--allocation', allocation,
                    '--replay', replay, *extra])

    def test_generate_filters_gzips_and_records_a_manifest_that_check_replays(self):
        code, err = self.generate('gen')
        self.assertEqual(code, 0, err)
        out = self.base / 'gen'
        catalog = json.loads(gzip.decompress((out / 'swift-catalog.json.gz').read_bytes()))
        self.assertEqual([r['id'] for r in catalog['records']], [2])      # 9 failed; 1 and 3 refer to it
        self.assertEqual(catalog['witnesses'], [dict(id=4, key=[{'owned': 2}])])
        manifest = json.loads((out / swiftmeta.MANIFEST).read_text())
        self.assertEqual((manifest['stage'], manifest['operation'], manifest['deterministic']),
                         ('generate', 'swiftmeta', True))
        self.assertEqual(len(manifest['source_sha256']), 64)
        self.assertIn('date', manifest)
        self.assertEqual({r['role'] for r in manifest['inputs']}, {'expanded', 'allocation', 'replay'})
        self.assertTrue(all(len(r['sha256']) == 64 for r in manifest['inputs']))
        products = swiftmeta.products(manifest)
        self.assertEqual(set(products), {'swift-catalog.json.gz', 'filter/catalog.json', 'filter/dropped.json'})
        self.assertTrue(any(r['record'] for r in manifest['outputs'] if r['path'].startswith('logs/')))
        self.assertEqual([s['subcommand'] for s in manifest['steps']], ['swift-filter'])
        code, err = run(['check', out / swiftmeta.MANIFEST, '--output', self.base / 'again'])
        self.assertEqual(code, 0, err)
        self.assertEqual((self.base / 'again/swift-catalog.json.gz').read_bytes(),
                         (out / 'swift-catalog.json.gz').read_bytes())

    def test_generate_expected_hash_gate(self):
        code, err = self.generate('gen', '--expect-sha256', '0' * 64)
        self.assertEqual(code, 5)
        self.assertIn('expected ' + '0' * 64, err)
        self.assertEqual(json.loads((self.base / 'gen' / swiftmeta.MANIFEST).read_text())['verdict'], 'FAIL')

    def test_check_refuses_changed_input(self):
        self.assertEqual(self.generate('gen')[0], 0)
        (self.base / 'replay.jsonl').write_text('')
        code, err = run(['check', self.base / 'gen' / swiftmeta.MANIFEST, '--output', self.base / 'again'])
        self.assertEqual(code, 5)
        self.assertIn('input changed', err)
        self.assertFalse((self.base / 'again').exists())

    def test_missing_pieces_refuse_by_name_and_write_nothing(self):
        cases = [(['library', '--output', self.base / 'lib'], 'metadata library'),
                 (['generate', '--output', self.base / 'g', '--expanded', 'e', '--allocation', 'a', '--replay', 'r',
                   '--kinds', 'struct,class'], 'classes workstream'),
                 (['generate', '--output', self.base / 'g', '--expanded', 'e', '--allocation', 'a', '--replay', 'r',
                   '--kinds', 'tuple'], 'kinds workstream'),
                 (['use', '--output', self.base / 'u', '--family', self.base, '--dyld', 'd', '--census'],
                  'census subcommand')]
        for argv, words in cases:
            code, err = run(argv)
            self.assertEqual(code, 5, argv)
            self.assertIn(words, err)
        self.assertEqual(sorted(p.name for p in self.base.iterdir()), [])

    def capture(self, *records):
        files = []
        for kind, text in records:
            path = self.base / (kind + '.txt')
            path.write_text(text)
            files.append(f'{kind}={path}')
        code, err = run(['capture', '--output', self.base / 'cap', '--image-revision', 'f555a7e', '--cache-uuid',
                         UUID.upper(), '--process', 'ControlCenter', '--script', 'open-close', *files])
        self.assertEqual(code, 0, err)
        return self.base / 'cap'

    def test_capture_stores_tagged_records_and_is_not_replayable(self):
        out = self.capture(('trace', 'B\tx\n'), ('trace-stderr', ''))
        record = json.loads((out / 'capture.json').read_text())
        self.assertEqual(record['tags'], dict(image_revision='f555a7e', cache_uuid=UUID, process='ControlCenter',
                                              script='open-close'))
        self.assertEqual([r['file'] for r in record['records']], ['raw/trace-trace.txt', 'raw/trace-stderr-trace-stderr.txt'])
        manifest = json.loads((out / swiftmeta.MANIFEST).read_text())
        self.assertFalse(manifest['deterministic'])
        code, err = run(['check', out / swiftmeta.MANIFEST, '--output', self.base / 'again'])
        self.assertEqual(code, 5)
        self.assertIn('not deterministic', err)

    def test_normalize_trace_through_runtime_graph_summarize(self):
        out = self.capture(('trace', 'B\tcafe\nR\t1\t1\t1000\t0\t0\t2000\t0\t0\nE\t1\t1\n'), ('trace-stderr', ''))
        profile = write_json(self.base / 'profile.json', dict(cache_uuid='cafe'))
        code, err = run(['normalize', '--output', self.base / 'norm', '--capture', out, '--graph-profile', profile])
        self.assertEqual(code, 5)
        self.assertIn('census subcommand', err)
        code, err = run(['normalize', '--output', self.base / 'norm', '--capture', out, '--graph-profile', profile,
                         '--no-classify'])
        self.assertEqual(code, 0, err)
        graph = json.loads((self.base / 'norm/graph-0.json').read_text())
        self.assertTrue(graph['complete'])
        self.assertEqual(graph['requests'][0]['metadata'], 0x2000)
        manifest = json.loads((self.base / 'norm' / swiftmeta.MANIFEST).read_text())
        self.assertEqual(manifest['tags']['process'], 'ControlCenter')
        self.assertIn('classify', manifest['omitted'][0])
        code, err = run(['check', self.base / 'norm' / swiftmeta.MANIFEST, '--output', self.base / 'norm2'])
        self.assertEqual(code, 0, err)

    def test_normalize_refuses_records_it_cannot_normalize(self):
        out = self.capture(('swift-keys', 'k\n'))
        code, err = run(['normalize', '--output', self.base / 'norm', '--capture', out, '--no-classify'])
        self.assertEqual(code, 5)
        self.assertIn('hao-runtime', err)

    def fake_build(self, identity=UUID):
        calls = []

        def make(stage, label, *arguments, run=None):
            calls.append([str(a) for a in arguments])
            argv = calls[-1]
            output = Path(argv[argv.index('--output') + 1])
            catalog = Path(argv[argv.index('--swift-catalog') + 1])
            assert catalog.read_text() == '{"records": []}', catalog
            Path(argv[argv.index('--work') + 1], 'build').mkdir(parents=True)
            family(output, identity)
            (output / 'swift-runtime-recipe.json').write_text('{}')
            stage.steps.append(dict(label=label, subcommand='build', argv=argv, returncode=0, seconds=0))
        return calls, make

    def rebuild(self, expected, identity=UUID, *extra):
        spec = write_json(self.base / 'spec.json', expected)
        catalog = self.base / 'catalog.json.gz'
        catalog.write_bytes(gzip.compress(b'{"records": []}'))
        calls, make = self.fake_build(identity)
        with mock.patch.object(swiftmeta.Stage, 'make', make):
            result = run(['rebuild', '--output', self.base / 'rb', '--catalog', catalog, '--features',
                          'fold-in-26B131', '--system', 'S', '--os', 'O', '--app', 'A', '--data', 'D',
                          '--expect', spec, *extra])
        return result, calls

    def test_rebuild_checks_uuid_and_every_file_and_removes_work(self):
        expected = dict(cache_uuid=UUID, files=family(self.base / 'reference'))
        (code, err), calls = self.rebuild(expected)
        self.assertEqual(code, 0, err)
        self.assertIn('--features', calls[0])
        self.assertFalse((self.base / 'rb/work').exists())
        self.assertFalse((self.base / 'rb/work-catalog').exists())
        manifest = json.loads((self.base / 'rb' / swiftmeta.MANIFEST).read_text())
        self.assertEqual((manifest['verdict'], manifest['cache_uuid'], manifest['problems']), ('PASS', UUID, []))
        self.assertEqual(manifest['sidecars'], ['swift-runtime-recipe.json'])
        recipe = next(r for r in manifest['outputs'] if r['path'] == 'family/swift-runtime-recipe.json')
        self.assertTrue(recipe['record'])
        self.assertEqual({r['role'] for r in manifest['inputs']}, {'catalog', 'features', 'expect'})

    def test_rebuild_reports_each_difference(self):
        files = family(self.base / 'reference')
        files[swiftmeta.BASE + '.01'] = 'f' * 64
        files[swiftmeta.BASE + '.02'] = 'e' * 64
        (code, err), _ = self.rebuild(dict(cache_uuid=str(uuid.uuid4()), files=files))
        self.assertEqual(code, 5)
        manifest = json.loads((self.base / 'rb' / swiftmeta.MANIFEST).read_text())
        self.assertEqual(manifest['verdict'], 'FAIL')
        self.assertEqual(sorted(p['problem'] for p in manifest['problems']), ['file list', 'sha256', 'uuid'])

    def test_rebuild_needs_an_image_or_all_four_views(self):
        code, err = run(['rebuild', '--output', self.base / 'rb', '--catalog', 'c', '--features', 'f',
                         '--system', 'S'])
        self.assertEqual(code, 5)
        self.assertIn('all of --system', err)

    def test_use_requires_the_runtime_recipe_and_prepares_probes(self):
        folder = self.base / 'fam'
        family(folder)
        dyld = self.base / 'dyld'
        dyld.write_bytes(b'dyld')
        code, err = run(['use', '--output', self.base / 'use', '--family', folder, '--dyld', dyld])
        self.assertEqual(code, 5)
        self.assertIn('swift-runtime-recipe.json', err)
        (folder / 'swift-runtime-recipe.json').write_text('{}')
        calls = []

        def make(stage, label, *arguments, run=None):
            calls.append([str(a) for a in arguments])
        with mock.patch.object(swiftmeta.Stage, 'make', make):
            code, err = run(['use', '--output', self.base / 'use', '--family', folder, '--dyld', dyld])
        self.assertEqual(code, 0, err)
        self.assertEqual(calls[0][0], 'runtime-probes')
        self.assertEqual(calls[0][calls[0].index('--runtime-recipe') + 1], str(folder / 'swift-runtime-recipe.json'))
        manifest = json.loads((self.base / 'use' / swiftmeta.MANIFEST).read_text())
        self.assertIn('on the target', manifest['pending'])
        self.assertIn('runtime-recipe', {r['role'] for r in manifest['inputs']})

    def test_arguments_become_absolute_for_replay(self):
        self.assertEqual(swiftmeta.absolute_argument('out', '--output'), str(Path('out').resolve()))
        self.assertEqual(swiftmeta.absolute_argument('trace=a/b'), 'trace=' + str(Path('a/b').resolve()))
        self.assertEqual(swiftmeta.absolute_argument('fold-in-26B131', '--features'), 'fold-in-26B131')


class SidecarTests(unittest.TestCase):
    def test_recipes_are_kept_beside_the_family_without_changing_its_file_list(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            recipe = base / 'work/metadata/swift/recipe.json'
            (recipe.parent / 'runtime').mkdir(parents=True)
            recipe.write_text('{"blobs": []}\n')
            (recipe.parent / 'runtime/recipe.json').write_text('{"profile": {}}\n')
            outputs = []
            for name in ('one', 'two'):
                out = base / name
                files = family(out)
                kept = keep_swift_recipes(recipe, out)
                self.assertEqual(set(kept), {SWIFT_RECIPE, SWIFT_RUNTIME_RECIPE})
                self.assertEqual(gzip.decompress((out / SWIFT_RECIPE).read_bytes()), recipe.read_bytes())
                self.assertEqual((out / SWIFT_RUNTIME_RECIPE).read_text(), '{"profile": {}}\n')
                self.assertEqual({p.name for p in out.glob(swiftmeta.BASE + '*')}, set(files))
                outputs.append(kept)
            self.assertEqual(outputs[0], outputs[1])            # no name or time in the gzip header
            # The user-path check and the install recipe read only the family's own names.
            sys.path.insert(0, str(HERE.parents[2] / 'tools/hao/src'))
            import cachebuild
            spec = dict(cache_uuid=UUID, files=files)
            self.assertEqual(cachebuild.verify_family(base / 'one', spec), dict(sorted(files.items())))
            (recipe.parent / 'runtime/recipe.json').unlink()
            (base / 'three').mkdir()
            self.assertEqual(set(keep_swift_recipes(recipe, base / 'three')), {SWIFT_RECIPE})


if __name__ == '__main__':
    unittest.main()
