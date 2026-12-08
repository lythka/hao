"""The cache-rebuild layer with a stand-in builder (fixture.py): the messages of the contract, the rebuild's phases in
order, the same family as without the layer, stopping, wrong requests. No Apple file and no real rebuild."""
import ast
import hashlib
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

HERE = Path(__file__).resolve().parent
LAYER = HERE.parent / 'cache-rebuild'
REPO = HERE.parents[3]
sys.path.insert(0, str(HERE))
import fixture

# runs/cache-timings-20261207/family-2.phases.json: the 28 names of the measured run. "producer" is the whole of the
# builder's run, with the phases from runtime-toolchain to clean-up inside it, so it is no phase of the plan.
MEASURED = ('audit-views unpack-producer unpack-catalog producer runtime-toolchain read-cache prepare emit metadata '
            'patch-tables tables bootstrap package assemble swift-conformance program-inputs loader-serializer '
            'cached-loaders headers cached-finalize final-program-inputs final-cached-loaders programs '
            'program-finalize sidecars write-family clean-up verify').split()


def run(request, *, close_at=None, env=None, raw=None):
    """Runs the layer; returns (messages, exit code, its standard output, seconds from the close to the end)."""
    line = raw if raw is not None else (json.dumps(request) + '\n').encode()
    with tempfile.TemporaryFile() as errors:
        p = subprocess.Popen(['/bin/sh', '-c', 'exec "$0" -I -B "$1" 3>&1 1>&2', sys.executable, str(LAYER)],
                             stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=errors, start_new_session=True,
                             env=dict(os.environ, **(env or {})))
        p.stdin.write(line)
        p.stdin.flush()
        lines, closed = [], None
        for got in p.stdout:
            lines.append(json.loads(got))
            if close_at is not None and closed is None and lines[-1].get('at') == close_at:
                p.stdin.close()
                closed = time.monotonic()
        p.wait(timeout=60)
        took = time.monotonic() - closed if closed else 0
        if closed is None:
            p.stdin.close()
        p.stdout.close()
        errors.seek(0)
        return lines, p.returncode, errors.read().decode(), took


class Layer(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='cache-layer-'))
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.request = fixture.make(self.tmp / 'fixture')
        self.out = self.tmp / 'out'
        self.out.mkdir()
        self.request['out'] = str(self.out)

    def test_the_plan_is_the_measured_run(self):
        layer = runpy.run_path(str(LAYER), run_name='layer')
        plan = layer['plan'](True)
        self.assertEqual([p['id'] for p in plan], [n for n in MEASURED if n != 'producer'])
        self.assertTrue(all(p['weight'] > 0 for p in plan))
        self.assertAlmostEqual(sum(p['weight'] for p in plan), 431.937, places=2)
        self.assertEqual([p['id'] for p in plan if 'unit' in p], ['verify'])
        self.assertEqual([p['id'] for p in layer['plan'](False)], [p['id'] for p in plan][1:])

    def test_the_phases_in_order_and_the_same_family_as_without_the_layer(self):
        msgs, code, out, _ = run(self.request)
        self.assertEqual(code, 0, out)
        self.assertEqual(msgs[0], dict(hao=1, worker='cache-rebuild', build='1'))
        planned = [p['id'] for p in msgs[1]['plan']]
        self.assertEqual(planned, [n for n in MEASURED if n not in ('producer', 'audit-views')])
        began = [m['at'] for m in msgs if 'at' in m and m.get('done', 0) == 0 and 'total' not in m]
        self.assertEqual(began, planned)
        result = msgs[-1]['result']
        self.assertEqual(result['counts'], dict(files=4))
        for f in result['files']:
            data = (self.out / f['path']).read_bytes()
            self.assertEqual((len(data), hashlib.sha256(data).hexdigest()), (f['size'], f['sha256']))
        log = (self.out / 'build.log').read_text()
        self.assertIn('emit\ntables\nbootstrap\npackage\nassemble\n', log)
        self.assertNotIn('@hao', log + out)
        self.assertIn('program-finalize', out)             # the builder's lines reach the app's log
        self.assertFalse((self.out / 'build').exists())

        # the same builder run the way `hao cache build` runs it, with no layer
        sys.path.insert(0, str(REPO / 'tools/hao/src'))
        import cachebuild
        plain = self.tmp / 'plain'
        plain.mkdir()

        class Quiet:
            def item(self, *a):
                pass
        r = self.request
        family = cachebuild.build(dict(features=r['features'], source_cache_uuid=r['source_cache_uuid']),
                                  Path(r['builder']), Path(r['catalog']), Path(r['system']), Path(r['os']), Path(r['app']),
                                  Path(r['data']), plain, Quiet(), run=subprocess.run, verify=False)
        self.assertEqual(sorted(p.name for p in family.iterdir()), sorted(Path(f['path']).name for f in result['files']))
        for f in result['files']:
            self.assertEqual((family / Path(f['path']).name).read_bytes(), (self.out / f['path']).read_bytes())
        self.assertEqual((plain / 'build.log').read_text().replace(str(plain), str(self.out)), log)

    def test_the_views_are_checked_first_when_an_inventory_is_given(self):
        inventory = self.tmp / 'inventory.json'
        text = b'fixture 1\n'
        inventory.write_text(json.dumps(dict(format=1, files=[dict(view='system', path='/System/version', size=len(text),
                                                                     sha256=hashlib.sha256(text).hexdigest())])))
        msgs, code, out, _ = run(dict(self.request, inventory=str(inventory)))
        self.assertEqual((code, msgs[1]['plan'][0]['id'], msgs[2]), (0, 'audit-views', dict(at='audit-views')), out)
        shutil.rmtree(self.out)
        self.out.mkdir()
        (self.tmp / 'fixture/system/System/version').write_text('fixture 2\n')
        msgs, code, _, _ = run(dict(self.request, inventory=str(inventory)))
        self.assertEqual((code, msgs[-1]['stop']['code']), (1, 'views-differ'))
        self.assertIn('differs /System/version', msgs[-1]['stop']['facts']['problems'])
        self.assertEqual(list(self.out.iterdir()), [])

    def test_stopped_before_the_builder_starts(self):
        msgs, code, out, took = run(self.request, close_at='unpack-producer')
        self.assertEqual((msgs[-1], code), (dict(stop=dict(code='stopped', facts={})), 1), out)
        self.assertLess(took, 8)
        self.assertEqual(list(self.out.iterdir()), [])

    def test_stopping_ends_the_builder_and_leaves_nothing(self):
        go = self.tmp / 'go'
        msgs, code, out, took = run(self.request, close_at='read-cache', env=dict(FIXTURE_WAIT=str(go)))
        self.assertEqual((msgs[-1], code), (dict(stop=dict(code='stopped', facts={})), 1), out)
        self.assertLess(took, 8)
        self.assertEqual(list(self.out.iterdir()), [])
        left = subprocess.run(['pgrep', '-f', str(self.out)], capture_output=True, text=True).stdout
        self.assertEqual(left, '', 'the builder is still there')

    def test_a_builder_whose_phases_come_in_another_order_is_a_fault(self):
        other = dict(fixture.FILES)
        name = 'src/cache/shared-cache/src/dyld_rebuild/producer.py'
        other[name] = other[name].replace('prepare_metadata(); prepare_patch()', 'prepare_patch(); prepare_metadata()')
        self.assertNotEqual(other[name], fixture.FILES[name])
        saved, fixture.FILES = fixture.FILES, other
        try:
            request = fixture.make(self.tmp / 'other')
        finally:
            fixture.FILES = saved
        msgs, code, out, _ = run(dict(request, out=str(self.out)))
        self.assertEqual((code, msgs[-1]['stop']), (1, dict(code='fault', facts=dict(
            what='the phase patch-tables is not the next one of the plan'))), out)
        self.assertEqual([p.name for p in self.out.iterdir()], ['build.log'])

    def test_a_builder_that_fails(self):
        other = dict(fixture.FILES)
        name = 'src/cache/shared-cache/src/dyld_rebuild/swift_conformance.py'
        other[name] = "def regenerate(*a): raise SystemExit('no room for the conformance table')\n"
        saved, fixture.FILES = fixture.FILES, other
        try:
            request = fixture.make(self.tmp / 'other')
        finally:
            fixture.FILES = saved
        msgs, code, _, _ = run(dict(request, out=str(self.out)))
        stop = msgs[-1]['stop']
        self.assertEqual((code, stop['code'], stop['facts']['line']), (1, 'rebuild-failed', 'no room for the conformance table'))
        self.assertEqual([p.name for p in self.out.iterdir()], ['build.log'])

    def test_wrong_requests(self):
        for raw, field, problem in (
                (b'no json\n', '', 'not-json'), (b'[]\n', '', 'not-an-object'),
                (json.dumps(dict(self.request, more=1)).encode() + b'\n', 'more', 'unknown'),
                (json.dumps({k: v for k, v in self.request.items() if k != 'catalog'}).encode() + b'\n', 'catalog', 'missing'),
                (json.dumps(dict(self.request, features=7)).encode() + b'\n', 'features', 'not-text'),
                (json.dumps(dict(self.request, guest_catalogs=[1])).encode() + b'\n', 'guest_catalogs', 'not-a-list-of-text'),
                (json.dumps(dict(self.request, out='relative')).encode() + b'\n', 'out', 'not-a-folder')):
            msgs, code, _, _ = run(None, raw=raw)
            self.assertEqual((code, msgs[-1]), (1, dict(stop=dict(code='bad-request', facts=dict(field=field, problem=problem)))))
            self.assertEqual(list(self.out.iterdir()), [])
        os.chmod(self.out, 0o555)
        try:
            msgs, code, _, _ = run(self.request)
        finally:
            os.chmod(self.out, 0o755)
        self.assertEqual((code, msgs[-1]['stop']['code'], msgs[-1]['stop']['facts']['path']), (1, 'cannot-write', str(self.out / 'producer')))

    def test_every_marked_place_is_in_the_builders_source(self):
        """inside.py wraps names of the pinned builder's modules; each must be there (the row's archive holds this
        source: package-user-inputs)."""
        source = REPO / 'src/cache/shared-cache/src/dyld_rebuild'

        def names(module):
            tree = ast.parse((source / (module + '.py')).read_text())
            found = set()
            for node in tree.body:
                if isinstance(node, (ast.FunctionDef, ast.ClassDef)):
                    found.add(node.name)
                elif isinstance(node, (ast.Import, ast.ImportFrom)):
                    found.update((a.asname or a.name).split('.')[0] for a in node.names)
            return found
        wrapped = ast.parse((HERE.parent / 'inside.py').read_text())
        marks = set()
        for node in ast.walk(wrapped):
            if isinstance(node, ast.Assign):
                for t in node.targets:
                    if isinstance(t, ast.Attribute) and isinstance(t.value, ast.Name) and t.value.id not in ('self', 'sys'):
                        marks.add((t.value.id, t.attr))
        self.assertEqual(len(marks), 14, sorted(marks))
        for module, name in sorted(marks):
            self.assertIn(name, names(module), '%s.%s' % (module, name))
        make = (REPO / 'src/cache/shared-cache/make').read_text()
        self.assertIn('from dyld_rebuild.witness_runtime import prepare as prepare_runtime', make)
        self.assertIn('disk_guard.remove_intermediates(args.work)', make)
        producer = (source / 'producer.py').read_text()
        self.assertIn('from .swift_conformance import regenerate', producer)
        self.assertEqual(producer.count("subprocess.run(['cp', '-c'"), 1)
        self.assertEqual(producer.count('CandidateFamily('), 2)


if __name__ == '__main__':
    unittest.main()
