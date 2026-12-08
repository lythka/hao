"""golden-run --from-overlays: the host plan (pipeline/overlays.py), the guest install step
(pipeline/stages/golden-overlays.py) and the tree comparison, on fixtures only (no VM, no disks, no root).
python3.14 -I -B -m unittest discover -s pipeline/tests -k overlays"""
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import runpy
import shutil
import sys
import tarfile
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
O = runpy.run_path(str(TOP / 'pipeline' / 'overlays.py'))
M = runpy.run_path(str(TOP / 'pipeline' / 'materialize.py'))
L = runpy.run_path(str(TOP / 'pipeline' / 'ledger.py'))
_spec = importlib.util.spec_from_file_location('golden_overlays', TOP / 'pipeline/stages/golden-overlays.py')
G = importlib.util.module_from_spec(_spec); _spec.loader.exec_module(G)
LIVEPATCH = G.load_livepatch(TOP / 'tools/hao/src/livepatch.py')
sha = lambda b: hashlib.sha256(b).hexdigest()


def writer(recipe, action='origin', **kw):
    return dict(recipe=recipe, action=action, **kw)


def entry(path, *writers):
    return {'path': path, 'base': {'kind': 'apple'}, 'writers': list(writers)}


def made(path, recipe, writers=None, paths=None, base=None, pack='base'):
    r = {'path': path, 'outcome': 'made', 'pack': pack, 'recipe': recipe, 'writers': writers or [recipe],
         'paths': paths or [path]}
    if base:
        r['base'] = base
    return r


def manifest(*paths, pack='base'):
    return {pack: {'format': 1, 'pack': pack, 'phase': 'installer', 'files': {
        p: {'sha256': sha(p.encode()), 'mode': '0644', 'owner': 'root:wheel', 'flags': []} for p in paths}}}


class Schedule(unittest.TestCase):
    rows = [('oclp-hook', 'kernel'), ('oclp-hook', 'userspace'), ('oclp-hook', 'fix'), ('oclp-hook', 'later'),
            ('oclp-hook', 'identities'), ('post', 'caches')]

    def plan(self, ledger, report, manifests, **kw):
        return O['schedule'](self.rows, ledger, report, manifests, links=['Library', 'private'], **kw)

    def test_modes_follow_what_was_made(self):
        ledger = {'kc': entry('kc', writer('kernel')), 'lib/a': entry('lib/a', writer('fix')),
                  'lib/b': entry('lib/b', writer('later')), 'list': entry('list', writer('identities', after=['overlays'])),
                  'Library/C/x': entry('Library/C/x', writer('caches'))}
        report = [{'path': 'kc', 'outcome': 'deferred', 'recipe': 'kernel', 'reason': 'kc.link', 'after': []},
                  made('lib/a', 'fix'), {'path': 'lib/b', 'outcome': 'unresolved', 'reason': 'no source'},
                  {'path': 'list', 'outcome': 'deferred', 'recipe': 'identities', 'reason': 'generated',
                   'after': ['overlays']}, made('Library/C/x', 'caches')]
        plan = self.plan(ledger, report, manifest('lib/a', 'Library/C/x'))
        modes = {s['name']: (s['mode'], s['reason']) for s in plan['steps']}
        self.assertEqual(modes['kernel'][0], 'hook'); self.assertIn('deferred', modes['kernel'][1])
        self.assertEqual(modes['userspace'], ('hook', 'declares no files'))
        self.assertEqual(modes['fix'][0], 'overlay')
        self.assertEqual(modes['later'][0], 'hook'); self.assertIn('unresolved', modes['later'][1])
        self.assertEqual(modes['caches'][0], 'overlay')
        steps = {s['name']: s for s in plan['steps']}
        self.assertEqual([(f['path'], f['volume']) for f in steps['caches']['files']], [('Library/C/x', 'data')])
        self.assertEqual([f['path'] for f in steps['fix']['files']], ['lib/a'])
        self.assertEqual(plan['counts'], {'overlay': 2, 'hook': 4, 'files': 2})
        self.assertEqual([d['runs_in'] for d in plan['deferred']], ['kernel', 'identities'])
        forced = self.plan(ledger, report, manifest('lib/a', 'Library/C/x'), force_hook={'fix'})
        self.assertEqual(forced['steps'][2]['mode'], 'hook')

    def test_a_recipe_without_a_hook_must_install_from_the_overlays(self):
        """A recipe that has no target step (its hook was deleted) has nothing to fall back on: a plan that would put
        it on its hook (anything not made, a writer left out, --hook) is refused."""
        ledger = {'lib/a': entry('lib/a', writer('fix')), 'lib/b': entry('lib/b', writer('later'))}
        report = [made('lib/a', 'fix'), {'path': 'lib/b', 'outcome': 'unresolved', 'reason': 'no source'}]
        plan = self.plan(ledger, report, manifest('lib/a'), no_hook={'fix'})
        self.assertEqual(plan['steps'][2]['mode'], 'overlay')
        with self.assertRaisesRegex(O['PlanError'], r'no hook to fall back on: later \(lib/b is unresolved'):
            self.plan(ledger, report, manifest('lib/a'), no_hook={'fix', 'later'})
        with self.assertRaisesRegex(O['PlanError'], r'fix \(kept on its hook'):
            self.plan(ledger, report, manifest('lib/a'), no_hook={'fix'}, force_hook={'fix'})

    def test_a_recipe_whose_files_a_layer_installs_has_nothing_to_do(self):
        plan = self.plan({}, [], {}, no_hook={'fix'}, layered={'fix'}, split={'kernel', 'userspace'})
        step = next(s for s in plan['steps'] if s['name'] == 'fix')
        self.assertEqual((step['mode'], step['files'], step.get('step')), ('overlay', [], None))
        with self.assertRaisesRegex(O['PlanError'], 'declares no files'):
            self.plan({}, [], {}, no_hook={'fix'})

    def test_a_split_step_runs_after_its_overlay_files(self):
        """A recipe whose target step makes only its deferred paths installs its other files from the overlays and
        then runs the step; a no-hook recipe may leave a path to another recipe's step."""
        ledger = {'lib/a': entry('lib/a', writer('fix')), 'gen': entry('gen', writer('fix')),
                  'cache': entry('cache', writer('later', 'edits'), writer('identities'))}
        report = [made('lib/a', 'fix'), {'path': 'gen', 'outcome': 'deferred', 'recipe': 'fix', 'reason': 'g',
                                         'after': []},
                  {'path': 'cache', 'outcome': 'deferred', 'recipe': 'identities', 'reason': 'c', 'after': []}]
        plan = self.plan(ledger, report, manifest('lib/a'), split={'fix', 'identities'}, no_hook={'later'})
        steps = {s['name']: s for s in plan['steps']}
        self.assertEqual((steps['fix']['mode'], steps['fix'].get('step')), ('overlay', True))
        self.assertEqual([f['path'] for f in steps['fix']['files']], ['lib/a'])
        self.assertEqual(steps['later']['mode'], 'overlay')
        self.assertEqual((steps['identities']['mode'], steps['identities'].get('step')), ('overlay', True))
        # a later hook writer of a deferred path does not demote them: neither installs that path from the overlays
        ledger['cache']['writers'].append(writer('whole'))
        rows = self.rows + [('oclp-hook', 'whole')]
        plan = O['schedule'](rows, ledger, report, manifest('lib/a'), links=['Library', 'private'],
                             split={'fix', 'identities'}, no_hook={'later'})
        self.assertEqual({s['name']: s['mode'] for s in plan['steps']}['later'], 'overlay')
        report[0] = {'path': 'lib/a', 'outcome': 'unresolved', 'reason': 'no source'}
        with self.assertRaisesRegex(O['PlanError'], 'no hook to fall back on: fix'):
            self.plan(ledger, report, manifest(), split={'fix', 'identities'}, no_hook={'later'})

    def test_a_split_step_makes_a_deferred_path_a_later_no_hook_recipe_edits(self):
        """Apple's shared cache (no fold): golden-gate-userspace's step builds the cryptex cache, and
        golden-gate-model-gates-mbp92 (no step) declares the last edit of one subcache, which that build applies.
        Neither falls back to a hook; the stock-cache dev set planned 'no hook to fall back on' before."""
        ledger = {'lib/a': entry('lib/a', writer('fix')),
                  'cache.01': entry('cache.01', writer('identities', 'edits'), writer('later', 'edits'))}
        report = [made('lib/a', 'fix'),
                  {'path': 'cache.01', 'outcome': 'deferred', 'recipe': 'later', 'reason': 'cryptex', 'after': []}]
        plan = self.plan(ledger, report, manifest('lib/a'), split={'fix', 'identities'}, no_hook={'later'})
        modes = {s['name']: s['mode'] for s in plan['steps']}
        self.assertEqual((modes['identities'], modes['later']), ('overlay', 'overlay'))

    def test_an_overlay_writer_never_precedes_a_hook_writer(self):
        # fix edits lib/a first, then later (on its hook: it also writes a deferred file) edits it again: the overlay
        # only has the final file, so fix must run its hook too. userspace (hook) before fix (overlay) is fine.
        ledger = {'lib/a': entry('lib/a', writer('fix', 'edits'), writer('later', 'edits')),
                  'gen': entry('gen', writer('later')),
                  'plist': entry('plist', writer('userspace', 'edits'), writer('identities', 'edits')),
                  'cx': entry('cx', writer('userspace'))}
        report = [made('lib/a', 'later', ['fix', 'later']), {'path': 'gen', 'outcome': 'deferred', 'recipe': 'later',
                                                              'reason': 'generated', 'after': []},
                  made('plist', 'identities', ['userspace', 'identities'],
                       base={'path': 'plist', 'sha256': 'b' * 64, 'edited': True}),
                  {'path': 'cx', 'outcome': 'deferred', 'recipe': 'userspace', 'reason': 'cryptex', 'after': []}]
        plan = self.plan(ledger, report, manifest('lib/a', 'plist'))
        steps = {s['name']: s for s in plan['steps']}
        self.assertEqual(steps['fix']['mode'], 'hook'); self.assertIn('later edits it after', steps['fix']['reason'])
        self.assertEqual(steps['identities']['mode'], 'overlay')
        # installed at its last writer's turn, without the base check: userspace's hook changed it first
        self.assertEqual([f['path'] for f in steps['identities']['files']], ['plist'])
        self.assertNotIn('base', steps['identities']['files'][0])

    def test_base_check_only_when_every_writer_is_an_overlay(self):
        ledger = {'lib/a': entry('lib/a', writer('fix', 'edits'), writer('later', 'edits'))}
        base = {'path': 'lib/a', 'sha256': 'a' * 64, 'edited': True}
        plan = self.plan(ledger, [made('lib/a', 'later', ['fix', 'later'], base=base)], manifest('lib/a'))
        steps = {s['name']: s for s in plan['steps']}
        self.assertEqual(steps['fix']['files'], [])
        self.assertEqual(steps['later']['files'][0]['base'], base)

    def test_refusals(self):
        # a writer the build leaves out (a skipped optional recipe), a post writing System
        ledger = {'lib/a': entry('lib/a', writer('fix', 'edits'), writer('skipped', 'edits')),
                  'usr/lib/x': entry('usr/lib/x', writer('caches'))}
        plan = self.plan(ledger, [made('lib/a', 'skipped', ['fix', 'skipped']), made('usr/lib/x', 'caches')],
                         manifest('lib/a', 'usr/lib/x'))
        steps = {s['name']: s for s in plan['steps']}
        self.assertIn('skipped, which this build leaves out', steps['fix']['reason'])
        self.assertIn('read-only after the snapshot', steps['caches']['reason'])
        # native-identities (after overlays) with an overlay System file installed after it
        rows = [('oclp-hook', 'identities'), ('oclp-hook', 'fix')]
        ledger = {'list': entry('list', writer('identities')), 'lib/a': entry('lib/a', writer('fix'))}
        report = [{'path': 'list', 'outcome': 'deferred', 'recipe': 'identities', 'reason': 'g', 'after': ['overlays']},
                  made('lib/a', 'fix')]
        with self.assertRaisesRegex(O['PlanError'], 'waits for every overlay file'):
            O['schedule'](rows, ledger, report, manifest('lib/a'))
        report[0]['after'] = ['lib/a']
        with self.assertRaisesRegex(O['PlanError'], 'waits for lib/a'):
            O['schedule'](rows, ledger, report, manifest('lib/a'))

    def test_a_pinned_file_with_other_bytes_stays_on_its_hook(self):
        """The shared-cache rebuild requires its sources byte for byte: an overlay file with other bytes (signed on
        the host) keeps its recipe on the hook; one with the pinned bytes installs from the overlay."""
        ledger = {'lib/a': entry('lib/a', writer('fix')), 'lib/b': entry('lib/b', writer('later'))}
        report = [made('lib/a', 'fix'), made('lib/b', 'later')]
        plan = self.plan(ledger, report, manifest('lib/a', 'lib/b'),
                         pinned={'lib/a': 'f' * 64, 'lib/b': sha(b'lib/b')})
        steps = {s['name']: s for s in plan['steps']}
        self.assertEqual((steps['fix']['mode'], steps['later']['mode']), ('hook', 'overlay'))
        self.assertIn('lib/a is pinned by sha256', steps['fix']['reason'])
        with tempfile.TemporaryDirectory() as d:
            inv = Path(d, 'inputs.json')
            inv.write_text(json.dumps({'files': [{'view': 'system', 'path': '/lib/a', 'sha256': 'f' * 64},
                                                 {'view': 'os', 'path': '/lib/c', 'sha256': 'e' * 64}]}))
            self.assertEqual(O['pinned_inventory'](inv), {'lib/a': 'f' * 64})
            self.assertEqual(O['pinned_inventory'](Path(d, 'none.json')), {})

    def test_volumes(self):
        v = O['volume_of']
        self.assertEqual(v('Library/Caches/x', 'oclp-hook', ['Library']), 'system')     # as its hook writes $S/...
        self.assertEqual(v('Library/Caches/x', 'post', ['Library']), 'data')
        self.assertEqual(v('EFI/OC/config.plist', 'post', ['Library']), 'esp')
        self.assertIsNone(v('EFI/OC/config.plist', 'oclp-hook', ['Library']))
        self.assertIsNone(v('System/Volumes/Preboot/Cryptexes/OS', 'post', ['Library']))
        self.assertEqual(v('usr/lib/x', 'post', ['Library']), 'system')


class FromOverlays(unittest.TestCase):
    """Materialise a fixture set, plan, stage, install the overlay recipes into a fixture image as the guest does,
    run the hooks of the rest as stand-ins, and compare the result with the tree the hooks alone make."""

    def setUp(self):
        self.d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, self.d)
        self.patches = self.d / 'patches'; self.patches.mkdir()
        system = self.d / 'golden' / 'usr/lib'; system.mkdir(parents=True)
        (system / 'libz.dylib').write_bytes(b'golden gate libz')
        (self.d / 'golden/usr/share').mkdir()
        (self.d / 'golden/usr/share/firmlinks').write_text('/Library\tLibrary\n/private\tprivate\n')
        rows = self.d / 'rows'; rows.mkdir()
        (rows / 'one.dylib').write_bytes(b'\xcf\xfa\xed\xfe one')
        with tarfile.open(rows / 'data.tar', 'w') as t:
            for name, mode, uid in (('Library', 0o755, 0), ('Library/Caches', 0o755, 0), ('Library/Caches/m', 0o700, 248),
                                    ('Library/Caches/n', 0o755, 248), ('Library/Caches/n/fe', 0o755, 248)):
                info = tarfile.TarInfo(name); info.type = tarfile.DIRTYPE; info.mode = mode; info.uid = info.gid = uid
                info.mtime = 1600000000                     # n and n/fe hold nothing: tar -x makes them anyway
                t.addfile(info)
            info = tarfile.TarInfo('Library/Caches/m/cache'); info.size = 5
            info.mode, info.uid, info.gid, info.mtime = 0o600, 248, 248, 1700000000
            t.addfile(info, io.BytesIO(b'cache'))
        self.sources = M['Sources'](rows={'one': str(rows / 'one.dylib'), 'caches': str(rows)},
                                    system=str(self.d / 'golden'))
        self.order = []

    def recipe(self, name, stage, files, specs=None):
        d = self.patches / name; d.mkdir()
        (d / 'patch.json').write_text(json.dumps({'revision': 1, 'stage': stage, 'applies': 'any', 'files': files}))
        for fname, spec in (specs or {}).items():
            (d / 'edits').mkdir(exist_ok=True)
            (d / 'edits' / fname).write_text(json.dumps(spec))
        self.order.append((stage, name))

    def build(self):
        self.recipe('zfix', 'oclp-hook', [{'path': 'usr/lib/libz.dylib', 'edits': 'edits/z.json',
                                           'install': {'mode': '0755', 'owner': 'root:wheel', 'flags': ['restricted']}},
                                          {'path': 'usr/lib/one.dylib', 'origin': {'kind': 'hao', 'row': 'one'}}],
                    {'z.json': {'format': 1, 'path': 'usr/lib/libz.dylib', 'origin': {'kind': 'apple'},
                                'edits': [{'id': 'z', 'kind': 'literal', 'at': 0, 'find': '67', 'replace': '47',
                                           'reason': 'x'}]}})
        self.recipe('gen', 'oclp-hook', [{'path': 'usr/lib/generated', 'origin': {'kind': 'hao'}}])
        self.recipe('caches', 'post', [{'path': 'Library/Caches/m/cache', 'origin': {'kind': 'hao', 'row': 'caches'},
                                        'source': 'data.tar!Library/Caches/m/cache'}])
        s = self.d / 'set.txt'; s.write_text('\n'.join(n for _, n in self.order) + '\n')
        t = self.d / 'mbp92.json'; t.write_text(json.dumps({'model': 'MacBookPro9,2'}))
        ledger = L['build'](s, t, '25G342', root=self.patches, layer_data=([], []))
        out = self.d / 'overlays'
        report = M['materialize'](ledger, self.patches, self.sources, out, self.d / 'store', lambda r: 'base',
                                  lambda p: 'installer', repo=self.d)
        plan = O['schedule'](self.order, ledger, report, O['load_manifests'](out),
                             links=O['firmlinks'](self.d / 'golden'))
        files = self.d / 'share/overlay-files'
        O['stage_files'](plan, out, files)
        planfile = self.d / 'share/overlay-plan.json'; planfile.write_text(json.dumps(plan))
        return plan, files

    def image(self, name):
        """A fixture image after the base layers: System with Golden Gate's libz and firmlinks, an empty Data."""
        root = self.d / name
        (root / 'system/usr').mkdir(parents=True)
        shutil.copytree(self.d / 'golden/usr', root / 'system/usr', dirs_exist_ok=True)
        (root / 'data').mkdir()
        return {'system': str(root / 'system'), 'data': str(root / 'data')}

    def attributes(self, roots, calls):
        return LIVEPATCH.Attributes(roots['data'], privileged=True,
                                    chown=lambda p, u, g: calls.append(('chown', Path(p).name, u, g)),
                                    chflags=lambda p, bits: calls.append(('chflags', Path(p).name, bits)))

    def test_install_matches_the_hooks(self):
        plan, files = self.build()
        modes = {s['name']: s['mode'] for s in plan['steps']}
        self.assertEqual(modes, {'zfix': 'overlay', 'gen': 'hook', 'caches': 'overlay'})
        # what the hooks would leave (stand-ins for zfix's install + tar -xp of the caches)
        hooks = self.image('hooks')
        Path(hooks['system'], 'usr/lib/libz.dylib').write_bytes(b'Golden gate libz')
        Path(hooks['system'], 'usr/lib/one.dylib').write_bytes(b'\xcf\xfa\xed\xfe one')
        os.chmod(Path(hooks['system'], 'usr/lib/libz.dylib'), 0o755)
        os.chmod(Path(hooks['system'], 'usr/lib/one.dylib'), 0o755)
        Path(hooks['data'], 'Library/Caches/m').mkdir(parents=True)
        Path(hooks['data'], 'Library/Caches/m/cache').write_bytes(b'cache')
        os.chmod(Path(hooks['data'], 'Library/Caches/m/cache'), 0o600)
        os.chmod(Path(hooks['data'], 'Library/Caches/m'), 0o700)
        os.utime(Path(hooks['data'], 'Library/Caches/m/cache'), (1700000000, 1700000000))
        Path(hooks['data'], 'Library/Caches/n/fe').mkdir(parents=True)
        # the overlay build, as golden-image.py runs it: zfix and caches from the overlays, gen on its "hook"
        roots = self.image('overlay')
        calls = []
        for step in plan['steps']:
            if step['mode'] == 'overlay':
                rec = G.install(json.loads((self.d / 'share/overlay-plan.json').read_text()), files, step['name'],
                                roots, LIVEPATCH, attributes=self.attributes(roots, calls))
                self.assertEqual(rec['warnings'], [])
        self.assertIn(('chflags', 'libz.dylib', 0x80000), calls)                   # restricted, as the hook's chflags
        self.assertIn(('chown', 'cache', 248, 248), calls)                          # the tar member's numeric owner
        self.assertIn(('chown', 'm', 248, 248), calls)                              # and its folder's, from "dirs"
        self.assertEqual(os.stat(Path(roots['data'], 'Library/Caches/m/cache')).st_mtime, 1700000000)
        self.assertEqual(oct(os.stat(Path(roots['data'], 'Library/Caches/m')).st_mode & 0o777), '0o700')
        self.assertIn(('chown', 'fe', 248, 248), calls)                             # an empty tar folder, made too
        self.assertEqual(os.stat(Path(roots['data'], 'Library/Caches/n/fe')).st_mtime, 1600000000)
        self.assertEqual(os.stat(Path(roots['data'], 'Library/Caches/m')).st_mtime, 1600000000)  # after its file
        caches = next(s for s in plan['steps'] if s['name'] == 'caches')
        self.assertEqual(sorted(caches['dirs']), ['Library', 'Library/Caches', 'Library/Caches/m', 'Library/Caches/n',
                                                  'Library/Caches/n/fe'])
        self.assertEqual({a['volume'] for a in caches['dirs'].values()}, {'data'})
        # owners and flags were recorded, not set (no root): compare content, modes, links and mtimes
        a = {v: O['tree'](hooks[v]) for v in hooks}
        b = {v: O['tree'](roots[v]) for v in roots}
        for v in a:
            for t in (a[v], b[v]):
                for e in t['entries'].values():
                    e.update(uid=0, gid=0, flags=[])
            r = O['compare'](a[v], b[v], hooks[v], roots[v], O['load_manifests'](self.d / 'overlays'))
            self.assertEqual(r['real'], 0, (v, r['differences']))

    def test_refuses_a_different_base_and_a_bad_staged_file(self):
        plan, files = self.build()
        roots = self.image('wrong')
        Path(roots['system'], 'usr/lib/libz.dylib').write_bytes(b'another libz')
        with self.assertRaisesRegex(ValueError, 'the overlay was made from [0-9a-f]+ .an edit of that file: refusing'):
            G.install(plan, files, 'zfix', roots, LIVEPATCH, attributes=self.attributes(roots, []))
        roots = self.image('bad')
        Path(files, 'usr/lib/one.dylib').unlink()
        Path(files, 'usr/lib/one.dylib').write_bytes(b'tampered')
        with self.assertRaisesRegex(ValueError, 'staged file does not match'):
            G.install(plan, files, 'zfix', roots, LIVEPATCH, attributes=self.attributes(roots, []))
        with self.assertRaisesRegex(ValueError, 'not installed from the overlays'):
            G.install(plan, files, 'gen', roots, LIVEPATCH)
        # a whole-file replacement over another file than the one the materialiser replaced is refused too, as the
        # hooks refused to replace an unexpected file
        step = next(s for s in plan['steps'] if s['name'] == 'zfix')
        one = next(x for x in step['files'] if x['path'] == 'usr/lib/one.dylib')
        one['base'] = {'path': 'usr/lib/one.dylib', 'sha256': '0' * 64, 'edited': False}
        Path(files, 'usr/lib/one.dylib').unlink()
        Path(files, 'usr/lib/one.dylib').write_bytes(Path(self.d / 'rows/one').read_bytes()
                                                    if Path(self.d / 'rows/one').is_file() else b'')
        one['sha256'] = G.sha256_file(Path(files, 'usr/lib/one.dylib'))
        roots = self.image('replaced')
        Path(roots['system'], 'usr/lib/one.dylib').write_bytes(b'some other one')
        with self.assertRaisesRegex(ValueError, 'replaces that file whole, and only that file: refusing'):
            G.install(plan, files, 'zfix', roots, LIVEPATCH, attributes=self.attributes(roots, []))
        # a Data path the image's own firmlinks do not cover
        Path(roots['system'], 'usr/share/firmlinks').write_text('/private\tprivate\n')
        with self.assertRaisesRegex(ValueError, 'no firmlink of this image covers it'):
            G.install(plan, files, 'caches', roots, LIVEPATCH, attributes=self.attributes(roots, []))


class UnpackedInstall(unittest.TestCase):
    """An "unpack" recipe (pipeline/materialize.py archive_tree) planned and installed as the guest does: its files
    with their own attributes, its links, and each folder entry of the archive given its attributes even when the
    folder is already there (tar -xp), mtimes last."""

    def test_folders_links_and_attributes(self):
        d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, d)
        rows = d / 'rows'; rows.mkdir()
        with tarfile.open(rows / 'assets.tar', 'w', format=tarfile.PAX_FORMAT) as t:
            for name, kind, uid, data, link in (('Library/A', tarfile.DIRTYPE, 0, b'', ''),
                                                ('Library/A/b', tarfile.DIRTYPE, 242, b'', ''),
                                                ('Library/A/b/f', tarfile.REGTYPE, 242, b'f', ''),
                                                ('Library/A/b/l', tarfile.SYMTYPE, 0, b'', '/Library/A/b/f')):
                info = tarfile.TarInfo(name); info.type = kind; info.uid = uid; info.mode = 0o755
                info.mtime = 1600000000; info.size = len(data); info.linkname = link
                t.addfile(info, io.BytesIO(data) if data else None)
        patches = d / 'patches'; (patches / 'assets').mkdir(parents=True)
        (patches / 'assets/patch.json').write_text(json.dumps({'stage': 'post', 'applies': 'any', 'files': [
            {'path': 'Library/A', 'tree': True, 'unpack': True, 'origin': {'kind': 'hao', 'row': 'assets'},
             'source': 'assets.tar!Library/A', 'install': {'flags': ['restricted']}}]}))
        (d / 'golden/usr/share').mkdir(parents=True)
        (d / 'golden/usr/share/firmlinks').write_text('/Library\tLibrary\n')
        s = d / 'set.txt'; s.write_text('assets\n')
        t = d / 'mbp92.json'; t.write_text(json.dumps({'model': 'MacBookPro9,2'}))
        ledger = L['build'](s, t, '25G342', root=patches, layer_data=([], []))
        out = d / 'overlays'
        report = M['materialize'](ledger, patches, M['Sources'](rows={'assets': str(rows)}), out, d / 'store',
                                  lambda r: 'base', lambda p: 'installer', repo=d)
        plan = O['schedule']([('post', 'assets')], ledger, report, O['load_manifests'](out),
                             links=O['firmlinks'](d / 'golden'), no_hook={'assets'})
        step = plan['steps'][0]
        self.assertEqual(step['mode'], 'overlay')
        self.assertEqual(step['folders'], ['Library/A', 'Library/A/b'])
        self.assertEqual([(x['path'], x['target'], x['volume']) for x in step['links']],
                         [('Library/A/b/l', '/Library/A/b/f', 'data')])
        files = d / 'share/files'
        O['stage_files'](plan, out, files)
        roots = {'system': str(d / 'golden'), 'data': str(d / 'data')}
        (d / 'data/Library/A').mkdir(parents=True)                # already there, as AssetsV2 is on Data
        calls = []
        attrs = LIVEPATCH.Attributes(d / 'data', privileged=True,
                                     chown=lambda p, u, g: calls.append(('chown', Path(p).name, u)),
                                     chflags=lambda p, bits: calls.append(('chflags', Path(p).name, bits)))
        record = G.install(plan, files, 'assets', roots, LIVEPATCH, attrs)
        self.assertEqual(os.readlink(d / 'data/Library/A/b/l'), '/Library/A/b/f')
        self.assertEqual(record['links'][0]['target'], '/Library/A/b/f')
        self.assertIn(('chflags', 'A', 0x80000), calls)            # the existing folder: restricted, as chflags -R
        self.assertIn(('chown', 'b', 242), calls)
        self.assertIn(('chflags', 'f', 0x80000), calls)
        self.assertNotIn(('chflags', 'l', 0x80000), calls)         # chflags -R leaves a link alone
        self.assertEqual(os.stat(d / 'data/Library/A').st_mtime, 1600000000)   # tar -x dates the folder last
        self.assertEqual(os.lstat(d / 'data/Library/A/b/l').st_mtime, 1600000000)


class Preconditions(unittest.TestCase):
    def test_a_declared_precondition_refuses_the_recipe_turn(self):
        d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, d)
        (d / 'data/private/var/db').mkdir(parents=True)
        plan = {'steps': [{'name': 'r', 'mode': 'overlay', 'files': [], 'dirs': {}, 'preconditions': [
            {'path': 'private/var/db/auth.db', 'present': False, 'why': 'not a fresh image', 'volume': 'data'}]}]}
        roots = {'system': str(d / 'system'), 'data': str(d / 'data')}
        self.assertEqual(G.check(plan, 'r', roots), ['private/var/db/auth.db'])
        (d / 'data/private/var/db/auth.db').write_bytes(b'x')
        with self.assertRaisesRegex(ValueError, 'auth.db is there: not a fresh image'):
            G.check(plan, 'r', roots)


class Pinned(unittest.TestCase):
    def test_a_host_signed_file_passes_by_code_identity_only(self):
        """pinned_inventory leaves out an inventory entry whose code_identity the overlay file has (signed with another
        layout, same code and signature identity); a different identity, or none named, stays pinned."""
        d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, d)
        made = d / 'base/files/usr/lib/a'; made.parent.mkdir(parents=True); made.write_bytes(b'signed on the host')
        manifests = {'base': {'files': {'usr/lib/a': {'sha256': 'c' * 64}}}}
        inv = d / 'inputs.json'
        sys.path.insert(0, str(TOP / 'src/host-tools/edit-engine/src')); import signing
        from unittest import mock
        with mock.patch.object(signing, 'code_identity', return_value='9' * 64):
            for ident, want in (('9' * 64, {}), ('8' * 64, {'usr/lib/a': 'a' * 64}), (None, {'usr/lib/a': 'a' * 64})):
                row = {'view': 'system', 'path': '/usr/lib/a', 'sha256': 'a' * 64}
                if ident:
                    row['code_identity'] = ident
                inv.write_text(json.dumps({'files': [row, {'view': 'os', 'path': '/x', 'sha256': 'b' * 64}]}))
                self.assertEqual(O['pinned_inventory'](inv, manifests, d), want)
        self.assertEqual(O['pinned_inventory'](d / 'none.json'), {})


class Compare(unittest.TestCase):
    def setUp(self):
        self.d = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, self.d)

    def tree(self, name, files):
        root = self.d / name
        for p, data in files.items():
            (root / p).parent.mkdir(parents=True, exist_ok=True)
            if isinstance(data, tuple):
                os.symlink(data[1], root / p)
            else:
                (root / p).write_bytes(data)
        return root, O['tree'](root)

    def test_kinds(self):
        ident, rec = 'usr/lib/hao/native-identities', 'System/Library/CoreServices/golden-gate-native-identities.json'
        tmp = lambda o: '/private/var/tmp/native-identities.' + o + 'Q1/fs'       # kc-hook.sh's mktemp, per build
        record = lambda o, w: json.dumps({'rows': [{'path': 'p', 'observed': o, 'reference': 'ref1',
                                                    'source': tmp(o) + '/p'}],
                                          'sources': [tmp(o)], 'list_sha256': o,
                                          'skipped': {'q': tmp(o) + ': ' + w}}).encode()
        a_root, a = self.tree('hook', {'same': b'x', 'content': b'a', 'noisy': b'1', 'gone': b'g', ident:
                                       b'# list\naaaa  ref1  x86_64  usr/lib/hao/originals/p\n', 'link': ('l', 'x'),
                                       rec: record('aaaa', 'why'), 'rec2.json': record('aaaa', 'why')})
        b_root, b = self.tree('ovl', {'same': b'x', 'content': b'b', 'noisy': b'2', 'new': b'n', ident:
                                      b'# list\nbbbb  ref1  x86_64  usr/lib/hao/originals/p\n', 'link': ('l', 'y'),
                                      rec: record('bbbb', 'why'), 'rec2.json': record('bbbb', 'why')})
        noise = {'differences': [{'path': 'noisy', 'kind': 'content', 'detail': ''}]}
        r = O['compare'](a, b, a_root, b_root, noise=noise)
        kinds = {d['path']: d['kind'] for d in r['differences']}
        self.assertEqual(kinds, {'content': 'content', 'noisy': 'noise', 'gone': 'only-hook', 'new': 'only-overlay',
                                 ident: 'derived', rec: 'derived', 'link': 'attrs', 'rec2.json': 'content'})
        self.assertEqual(r['real'], 5)
        self.assertEqual(r['counts']['equal'], 7)          # same + the folders usr, usr/lib, usr/lib/hao, System...                                   # same + usr, usr/lib, usr/lib/hao

    def test_signature_padding_is_not_a_difference(self):
        """Same code, another CDHash (another page size here; the builder VM's padding in an image) is signature-only;
        another signing identifier is a real difference. Signs copies of /usr/bin/true's x86_64 slice."""
        import subprocess
        if not shutil.which('codesign') or not shutil.which('lipo'):
            self.skipTest('needs codesign and lipo')
        def signed(name, *args):
            out = self.d / name
            subprocess.run(['lipo', '/usr/bin/true', '-thin', 'x86_64', '-output', str(out)], check=True,
                           capture_output=True)
            subprocess.run(['codesign', '-f', '-s', '-', *args, str(out)], check=True, capture_output=True)
            return out.read_bytes()
        hook = signed('one', '-i', 'com.example.a')
        a_root, a = self.tree('h', {'bin': hook, 'other': hook})
        b_root, b = self.tree('o', {'bin': signed('two', '-i', 'com.example.a', '--pagesize', '16384'),
                                    'other': signed('three', '-i', 'com.example.b')})
        r = O['compare'](a, b, a_root, b_root)
        kinds = {d['path']: d['kind'] for d in r['differences']}
        self.assertEqual(kinds, {'bin': 'signature-only', 'other': 'content'})
        self.assertEqual(r['real'], 1)
    def test_volume_group_folders_compare_by_role(self):
        """Preboot's volume-group folder is named by each build's own group UUID: compared as GROUP."""
        a_root, a = self.tree('h', {'3F26046E-47C7-41AC-8B3D-D90F51C4A087/boot/f': b'1'})
        b_root, b = self.tree('o', {'11111111-2222-3333-4444-555555555555/boot/f': b'2'})
        r = O['compare'](a, b, a_root, b_root)
        self.assertEqual([(d['path'], d['kind']) for d in r['differences']], [('GROUP/boot/f', 'content')])
        self.assertEqual(r['counts']['equal'], 2)

    def test_owners_from_a_second_listing(self):
        """An ordinary user lists a volume twice: with owners (attributes, no bytes) and without (every byte); the
        merged tree has the first's uid and gid, and None where the first could not reach."""
        root, _ = self.tree('v', {'a/f': b'1', 'b/g': b'2'})
        owners = O['tree'](root, hashes=False)
        self.assertNotIn('sha256', owners['entries']['a/f'])
        del owners['entries']['b/g']                       # as if b were a folder only its owner can list
        owners['entries']['a/f'].update(uid=0, gid=0)
        merged = O['with_owners'](O['tree'](root), owners)
        self.assertEqual((merged['entries']['a/f']['uid'], merged['entries']['a/f']['gid']), (0, 0))
        self.assertEqual((merged['entries']['b/g']['uid'], merged['entries']['b/g']['gid']), (None, None))
        self.assertEqual(merged['entries']['b/g']['sha256'], hashlib.sha256(b'2').hexdigest())
        self.assertEqual(merged['owners_unknown'], 1)


if __name__ == '__main__':
    unittest.main()
