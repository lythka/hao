"""cacheloop (hao cache install|revert|status, make swiftmeta pack): the bundle, the target's checks, the cryptex and
manifest bookkeeping and revert, on fixture folders. fold.fold_cryptex (APFS images, sealing) is replaced by a stand-in
that writes os.dmg; everything else is the code the laptop runs. No APFS tool runs here.
python3.14 -I -B -m unittest discover -s tools/hao/tests -k cacheloop"""
import contextlib
import hashlib
import io
import json
import os
from pathlib import Path
import plistlib
import shutil
import subprocess
import sys
import tempfile
import types
import unittest
import unittest.mock
import uuid

HERE = Path(__file__).resolve().parents[1]
TOP = HERE.parents[1]
sys.path.insert(0, str(HERE / 'src'))
import cacheloop as L  # noqa: E402

fold, _ = L.modules()
REQUIRED, COMPANIONS = fold.reviewed()
UUID_IMAGE = uuid.UUID('262fa161-f25b-34f2-b18b-c7ed4369d620')
UUID_NEW = uuid.UUID('3bf5765f-88ea-38c1-8fcf-e1dad300fc7f')
GROUP = '0F0F0F0F-0000-4000-8000-000000000001'
OLD_NAMES = ['/usr/lib/libA.dylib', '/usr/lib/libGone.dylib']
NEW_NAMES = ['/usr/lib/libA.dylib', '/usr/lib/libNew.dylib']


def sha(data):
    return hashlib.sha256(data).hexdigest()


def cache_file(identity, tag):
    return b'dyld_v1  x86_64\0' + bytes(72) + identity.bytes + tag


def python312():
    return shutil.which('python3.12') or sys.executable


class Fixture(unittest.TestCase):
    """A family folder as a rebuild leaves it, its source inventory, and an unbooted dev image's volumes."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.system, self.data, self.preboot = self.root / 'system', self.root / 'data', self.root / 'preboot'
        self.roots = sorted(REQUIRED) + sorted(COMPANIONS)[:2]
        self.providers = {r: sha(b'provider ' + r.encode()) for r in self.roots}
        self.source = {L.BASE: sha(b'source main'), L.BASE + '.01': sha(b'source 01'), L.BASE + '.map': sha(b'map')}
        (self.root / 'source.json').write_text(json.dumps(self.source))
        self.family = self.make_family(self.root / 'family')
        self.make_target()

    def make_family(self, folder, providers=None, inputs=None, tag=b'one'):
        folder.mkdir()
        (folder / L.BASE).write_bytes(cache_file(UUID_NEW, tag))
        (folder / (L.BASE + '.01')).write_bytes(b'sub ' + tag)
        (folder / (L.BASE + '.map')).write_bytes(b'map ' + tag)
        (folder / 'swift-runtime-recipe.json').write_text('{}')
        (folder / 'retired-roots.txt').write_text(''.join(r + '\n' for r in self.roots))
        sources = {r: dict(install_path='/' + r, origin='system', path='/views/system/' + r, sha256=h)
                   for r, h in (providers or self.providers).items()}
        (folder / 'provider-provenance.json').write_text(json.dumps(dict(schema=1, provider_sources=sources)))
        rows = [dict(path='/views/os/System/Library/dyld/' + n, sha256=h, size=1)
                for n, h in (inputs or self.source).items()]
        (folder / 'build.json').write_text(json.dumps(dict(system='/views/system', build='TEST', inputs=rows,
                                                           revision=97, git_commit='abc', git_dirty=False)))
        return folder

    def make_target(self):
        s = self.system
        (s / 'System/Library/CoreServices').mkdir(parents=True)
        (s / 'System/Library/CoreServices/SystemVersion.plist').write_bytes(
            plistlib.dumps(dict(ProductBuildVersion='TEST')))
        (s / L.SYSTEM_RECORD).write_text(json.dumps(dict(input='as-built', providers=self.providers)))
        (s / 'usr/lib/hao').mkdir(parents=True)
        (s / L.INSTALL_JSON).write_text(json.dumps(dict(payload=dict(cache_uuid=str(UUID_IMAGE).upper()))))
        self.current = self.preboot / GROUP / 'cryptex1/current'
        self.current.mkdir(parents=True)
        (self.current / 'os.dmg').write_bytes(b'image os')
        (self.current / 'os.clone.dmg').write_bytes(b'image os')
        self.image_files = {L.BASE: sha(b'image main'), L.BASE + '.01': sha(b'image 01')}
        m = self.data / L.MANIFESTS
        m.mkdir(parents=True)
        self.manifests = {
            'dev-access.json': dict(format=1, recipe='dev-access', pack='dev',
                                    files={'private/var/root/.ssh/authorized_keys': dict(sha256='a' * 64)}, dirs={}),
            'golden-gate-shared-cache-install.json': dict(format=1, recipe='golden-gate-shared-cache-install',
                                                          pack='base', dirs={}, files=dict(
                {L.CRYPTEX_DYLD + n: dict(sha256=h, mode='0755', owner='0:0', flags=[])
                 for n, h in self.image_files.items()},
                **{L.SYSTEM_RECORD: dict(sha256='b' * 64)})),
            'golden-gate-hello.json': dict(format=1, recipe='golden-gate-hello', pack='base', dirs={},
                                           files={'usr/lib/libhelloblur.dylib': dict(sha256='c' * 64)})}
        for name, value in self.manifests.items():
            (m / name).write_text(json.dumps(value, indent=1))
        self.original = {p.name: p.read_bytes() for p in m.iterdir()}
        self.target = L.Target(self.system, self.data, self.preboot, GROUP)

    def bundle(self, family=None, name='bundle'):
        out = self.root / name
        with contextlib.redirect_stdout(io.StringIO()):
            L.pack(family or self.family, out, self.root / 'source.json')
        return out

    def ops(self, **extra):
        image_dyld = self.root / 'image-dyld'
        if not image_dyld.is_dir():
            image_dyld.mkdir()
            (image_dyld / L.BASE).write_bytes(cache_file(UUID_IMAGE, b'image'))
        self.calls, self.workspaces = [], []
        self.mount_root = self.root / 'recovery-tmp'
        self.mount_root.mkdir(exist_ok=True)

        def fold_cryptex(current, artifact, art, workspace, record, check_input):
            self.calls.append(('fold', Path(current), Path(artifact)))
            self.workspaces.append(Path(workspace))
            record['input'] = check_input(image_dyld)
            record.update(removed=[L.BASE], installed=list(art['files']))
            (Path(current) / 'os.dmg').write_bytes(b'new os ' + Path(artifact).parent.name.encode())
            (Path(current) / 'os.clone.dmg').write_bytes((Path(current) / 'os.dmg').read_bytes())
            return list(NEW_NAMES)

        @contextlib.contextmanager
        def image_mount(image, folder):
            dyld = Path(folder) / L.DYLD
            dyld.mkdir(parents=True)
            for n in self.last_family_files:
                shutil.copyfile(self.last_bundle / 'family' / n, dyld / n)
            yield Path(folder)

        def run(command):
            self.calls.append(tuple(command))
            assert command[:2] == ['/bin/cp', '-c'], command
            shutil.copyfile(command[2], command[3])

        fake = types.SimpleNamespace(**{k: getattr(fold, k) for k in dir(fold) if not k.startswith('__')})
        fake.fold_cryptex = fold_cryptex
        ops = dict(fold=fake, image=dict(allocate_cryptex_images=lambda current: {}), run=run,
                   mount_root=str(self.mount_root),
                   image_mount=image_mount, free=10 ** 12, names=list(NEW_NAMES), names_of=lambda d: list(OLD_NAMES))
        ops.update(extra)
        return ops

    def install(self, bundle, **kwargs):
        record = L.load_bundle(bundle)
        self.last_bundle = bundle
        self.last_family_files = [n for n in record['files'] if n.startswith(L.BASE)]
        ops = kwargs.pop('ops', None) or self.ops()
        with contextlib.redirect_stdout(io.StringIO()) as out:
            result = L.install(self.target, bundle, record, ops=ops, **kwargs)
        self.output = out.getvalue()
        return result


class Pack(Fixture):
    def test_the_bundle_holds_the_family_the_code_and_the_record(self):
        out = self.bundle()
        record = json.loads((out / L.BUNDLE_RECORD).read_text())
        self.assertEqual(sorted(record['files']), sorted(p.name for p in self.family.iterdir()))
        for name, digest in record['files'].items():
            self.assertEqual(digest, L.sha256(out / 'family' / name))
        self.assertEqual(record['cache_uuid'], str(UUID_NEW).upper())
        self.assertEqual(record['family_digest'], L.family_digest(record['files']))
        self.assertEqual(record['source_inputs'], self.source)
        self.assertEqual(record['build'], 'TEST')
        for rel in ('tools/hao/src/cacheloop.py', 'patches/golden-gate-shared-cache/src/fold.py',
                    'patches/golden-gate-shared-cache/src/providers.txt', 'patches/golden-gate-userspace/src/cryptex.py',
                    'patches/golden-gate-userspace/src/install.py', 'pipeline/stages/golden-image.py'):
            self.assertTrue((out / 'code' / rel).is_file(), rel)
        self.assertFalse(list((out / 'code').rglob('__pycache__')) + list((out / 'code').rglob('tests')))
        self.assertTrue(os.access(out / 'cache-loop', os.X_OK))
        self.assertIn('code/tools/hao/src/cacheloop.py" "$op" --bundle "$D"', (out / 'cache-loop').read_text())
        L.load_bundle(out)

    def test_the_family_digest_is_its_sha256sums(self):
        files = {L.BASE: 'a' * 64, L.BASE + '.01': 'b' * 64, 'build.json': 'c' * 64}
        sums = 'a' * 64 + '  ' + L.BASE + '\n' + 'b' * 64 + '  ' + L.BASE + '.01\n'
        self.assertEqual(L.family_digest(files), sha(sums.encode()))

    def test_a_family_from_another_source_cache_is_refused_on_the_host(self):
        other = self.make_family(self.root / 'other', inputs=dict(self.source, **{L.BASE: 'f' * 64}))
        with self.assertRaises(L.Refused) as caught:
            self.bundle(other, 'other-bundle')
        self.assertEqual(caught.exception.code, 4)
        self.assertFalse((self.root / 'other-bundle').exists())

    def test_the_source_inventory_formats(self):
        inventory = dict(format=1, files=[dict(view='os', path='/System/Library/dyld/' + n, sha256=h)
                                          for n, h in self.source.items()]
                         + [dict(view='os', path='/System/DriverKit/System/Library/dyld/' + L.BASE, sha256='d' * 64),
                            dict(view='system', path='/usr/lib/dyld', sha256='e' * 64)])
        (self.root / 'inventory.json').write_text(json.dumps(inventory))
        self.assertEqual(L.source_inputs(self.root / 'inventory.json'), self.source)
        self.assertEqual(L.source_inputs(self.family / 'build.json'), self.source)
        pinned = L.source_inputs(None, '26B131')         # the pinned inventory of the shipped install-time cache
        self.assertIn(L.BASE, pinned)

    def test_a_changed_file_after_the_copy_is_refused(self):
        out = self.bundle()
        (out / 'family' / (L.BASE + '.01')).write_bytes(b'damaged')
        with self.assertRaises(L.Refused) as caught:
            L.load_bundle(out)
        self.assertEqual(caught.exception.code, 4)

    def test_the_bundle_code_imports_with_the_recoverys_python(self):
        out = self.bundle()
        probe = ('import sys; sys.path.insert(0, sys.argv[1]); import cacheloop as L; fold, image = L.modules(); '
                 'import cryptex, install, cache_pages; print(fold.__file__); print(callable(fold.fold_cryptex), '
                 'callable(image["allocate_cryptex_images"]), callable(install.volume_mount))')
        result = subprocess.run([python312(), '-I', '-B', '-c', probe, str(out / 'code/tools/hao/src')],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        where, flags = result.stdout.splitlines()
        self.assertTrue(where.startswith(str((out / 'code').resolve())), where)
        self.assertEqual(flags, 'True True True')

    def test_the_launcher_runs_the_bundles_x86_64_python(self):
        tar = next(TOP.glob('store/artifacts/python-x86_64-3.12.14-*/cpython-3.12.14+*-x86_64-apple-darwin-install_only'
                            '.tar.gz'), None)
        if tar is None or os.geteuid() == 0:
            self.skipTest('the python_x86_64 row is not in this store')
        out = self.root / 'bundle'
        with contextlib.redirect_stdout(io.StringIO()):
            L.pack(self.family, out, self.root / 'source.json', python=tar)
        exe = out / 'python/bin/python3.12'
        weaken = __import__('runpy').run_path(str(TOP / 'pipeline/stages/weaken-dylibs.py'))
        self.assertEqual(weaken['weaken'](exe), [])        # libedit, libncurses, libpanel already weak
        self.assertEqual(subprocess.run(['codesign', '-v', str(exe)], capture_output=True).returncode, 0)
        record = json.loads((out / L.BUNDLE_RECORD).read_text())
        self.assertEqual(record['python']['interpreter'], L.sha256(exe))
        self.assertFalse((out / 'python.tar.gz').exists())
        result = subprocess.run([str(out / 'cache-loop'), 'status'], capture_output=True, text=True, timeout=120)
        self.assertEqual(result.returncode, 5, result.stderr)          # not root: refused before anything is read
        self.assertIn('run it as root', result.stderr)
        probe = subprocess.run([str(out / 'python/bin/python3'), '-I', '-c', 'import json, ssl, hashlib'],
                               capture_output=True, text=True, timeout=120)
        self.assertEqual(probe.returncode, 0, probe.stderr)

    def test_the_runtime_binding(self):
        self.assertEqual(L.runtime_binding(OLD_NAMES[:1], NEW_NAMES)['decision'], 'none')
        b = L.runtime_binding(OLD_NAMES, NEW_NAMES)
        self.assertEqual((b['decision'], b['dropped'], b['added']), ('fold-payload', ['/usr/lib/libGone.dylib'],
                                                                     ['/usr/lib/libNew.dylib']))


class Discover(unittest.TestCase):
    def runner(self, internal=True):
        listing = dict(Containers=[dict(ContainerReference='disk3', PhysicalStores=[dict(DeviceIdentifier='disk0s2')],
                                        Volumes=[dict(DeviceIdentifier='disk3s1', Name='macOS', Roles=['System']),
                                                 dict(DeviceIdentifier='disk3s5', Name='macOS - Data', Roles=['Data']),
                                                 dict(DeviceIdentifier='disk3s2', Name='Preboot', Roles=['Preboot']),
                                                 dict(DeviceIdentifier='disk3s3', Name='Recovery', Roles=['Recovery'])]),
                                   dict(ContainerReference='disk5', PhysicalStores=[dict(DeviceIdentifier='disk4s1')],
                                        Volumes=[dict(DeviceIdentifier='disk5s1', Name='Base', Roles=[])])])
        info = {'disk0s2': dict(Internal=internal), 'disk4s1': dict(Internal=False),
                'disk3s1': dict(APFSVolumeGroupID=GROUP), 'disk3s5': dict(APFSVolumeGroupID=GROUP)}

        def run(command):
            if command[1:3] == ['apfs', 'list']:
                return plistlib.dumps(listing)
            return plistlib.dumps(info[command[-1]])
        return run

    def test_the_one_volume_group_on_the_internal_disk(self):
        found = L.discover(run=self.runner())
        self.assertEqual((found['system'], found['data'], found['preboot'], found['group']),
                         ('disk3s1', 'disk3s5', 'disk3s2', GROUP))
        self.assertEqual(L.discover('disk0', run=self.runner(internal=False))['system'], 'disk3s1')

    def test_no_internal_install_is_refused(self):
        with self.assertRaises(L.Refused):
            L.discover(run=self.runner(internal=False))
        with self.assertRaises(L.Refused):
            L.discover('disk9', run=self.runner())


class Install(Fixture):
    def test_install_keeps_the_image_folds_records_and_rewrites_the_manifests(self):
        bundle = self.bundle()
        out = self.install(bundle)
        self.assertEqual(self.calls[0], ('/bin/cp', '-c', str(self.current / 'os.dmg'),
                                         str(self.preboot / GROUP / L.KEPT / '.os.dmg.new')))
        self.assertEqual((self.preboot / GROUP / L.KEPT / 'os.dmg').read_bytes(), b'image os')
        self.assertEqual(self.calls[1], ('fold', self.current, bundle / 'family'))
        self.assertEqual((self.current / 'os.dmg').read_bytes(), b'new os bundle')
        # hdiutil refuses mountpoints on the internal Data volume in the Recovery: the fold mounts under its tmp
        self.assertEqual(self.workspaces[0].parent, self.mount_root)
        self.assertFalse(self.workspaces[0].exists())        # tidied
        self.assertEqual(L.MOUNT_ROOT, '/private/tmp')
        m = json.loads((self.data / L.MANIFESTS / 'golden-gate-shared-cache-install.json').read_text())
        record = L.load_bundle(bundle)
        want = {L.CRYPTEX_DYLD + n: record['files'][n] for n in record['files'] if n.startswith(L.BASE)}
        self.assertEqual({p: e['sha256'] for p, e in m['files'].items() if p.startswith(L.CRYPTEX_DYLD)}, want)
        self.assertEqual(m['files'][L.SYSTEM_RECORD], dict(sha256='b' * 64))
        for name in ('dev-access.json', 'golden-gate-hello.json'):
            self.assertEqual((self.data / L.MANIFESTS / name).read_bytes(), self.original[name])
        kept = self.data / L.STATE / 'image-manifests'
        self.assertEqual({p.name: p.read_bytes() for p in kept.iterdir()}, self.original)
        current = json.loads((self.data / L.STATE / 'current.json').read_text())
        self.assertEqual(current, out)
        self.assertEqual(out['ledger'], dict(path=L.LEDGER_PATH, sha256=record['family_digest'],
                                             source='cache-loop install bundle'))
        self.assertEqual(out['installed_digest'], L.family_digest({p[len(L.CRYPTEX_DYLD):]: h for p, h in want.items()}))
        self.assertEqual(out['image_cache_uuid'], str(UUID_IMAGE).upper())
        self.assertEqual(out['image_family_digest'], L.family_digest(self.image_files))
        self.assertEqual(out['runtime']['decision'], 'fold-payload')
        self.assertEqual(out['runtime']['dropped'], ['/usr/lib/libGone.dylib'])
        self.assertTrue(out['hao_install']['refuses'])
        self.assertEqual(out['fold']['input'], 'as-built')
        self.assertIn('hao-install.py', self.output)
        self.assertIn('fold runtime payload', self.output)
        state = L.load_state(self.target)
        self.assertEqual((state['phase'], state['current_cache_uuid']), ('loop', record['cache_uuid']))

    def test_the_ledger_names_the_installed_bytes_after_a_resign(self):
        bundle = self.bundle()

        @contextlib.contextmanager
        def resigned(image, folder):
            dyld = Path(folder) / L.DYLD
            dyld.mkdir(parents=True)
            for n in self.last_family_files:
                data = (bundle / 'family' / n).read_bytes()
                (dyld / n).write_bytes(data + b' 4k' if n.endswith('.01') else data)
            yield Path(folder)
        out = self.install(bundle, ops=self.ops(image_mount=resigned))
        record = L.load_bundle(bundle)
        self.assertNotEqual(out['ledger']['sha256'], record['family_digest'])
        self.assertEqual(out['ledger']['sha256'], L.family_digest(out['installed']))
        m = json.loads((self.data / L.MANIFESTS / 'shared-cache-family.json').read_text()) if \
            (self.data / L.MANIFESTS / 'shared-cache-family.json').exists() else \
            json.loads((self.data / L.MANIFESTS / 'golden-gate-shared-cache-install.json').read_text())
        self.assertEqual(m['files'][L.CRYPTEX_DYLD + L.BASE + '.01']['sha256'], out['installed'][L.BASE + '.01'])

    def test_a_second_install_keeps_the_first_kept_image(self):
        self.install(self.bundle())
        second = self.make_family(self.root / 'family2', tag=b'two')
        out = self.install(self.bundle(second, 'bundle2'))
        self.assertEqual((self.preboot / GROUP / L.KEPT / 'os.dmg').read_bytes(), b'image os')
        self.assertEqual((self.current / 'os.dmg').read_bytes(), b'new os bundle2')
        self.assertEqual(out['previous_cache_uuid'], str(UUID_NEW).upper())
        self.assertEqual({p.name: p.read_bytes() for p in (self.data / L.STATE / 'image-manifests').iterdir()},
                         self.original)
        self.assertEqual(len(L.load_state(self.target)['installs']), 2)
        self.assertEqual(out['runtime']['dropped'], ['/usr/lib/libGone.dylib'])    # against the image's names
        third = self.install(self.bundle(self.make_family(self.root / 'family3', tag=b'3'), 'bundle3'), dry_run=True)
        self.assertEqual(third['runtime']['decision'], 'fold-payload')

    def test_revert_restores_the_image_cryptex_and_manifests(self):
        self.install(self.bundle())
        self.install(self.bundle(self.make_family(self.root / 'family2', tag=b'two'), 'bundle2'))
        ops = self.ops()
        with contextlib.redirect_stdout(io.StringIO()):
            out = L.revert(self.target, ops=ops)
        self.assertEqual((self.current / 'os.dmg').read_bytes(), b'image os')
        self.assertEqual((self.current / 'os.clone.dmg').read_bytes(), b'image os')
        self.assertEqual({p.name: p.read_bytes() for p in (self.data / L.MANIFESTS).iterdir()}, self.original)
        self.assertFalse((self.preboot / GROUP / L.KEPT / 'os.dmg').exists())
        self.assertEqual(out['ledger']['sha256'], L.family_digest(self.image_files))
        self.assertEqual(out['cache_uuid'], str(UUID_IMAGE).upper())
        self.assertEqual(L.load_state(self.target), {})
        with self.assertRaises(L.Refused):
            L.revert(self.target, ops=ops)

    def test_a_dry_run_writes_nothing(self):
        out = self.install(self.bundle(), dry_run=True)
        self.assertTrue(out['dry_run'])
        self.assertFalse((self.data / L.STATE).exists() or (self.preboot / GROUP / L.KEPT).exists())
        self.assertEqual((self.current / 'os.dmg').read_bytes(), b'image os')

    def refused(self, code=5, **kwargs):
        before = (self.current / 'os.dmg').read_bytes()
        with self.assertRaises((L.Refused, SystemExit)) as caught:
            self.install(kwargs.pop('bundle', None) or self.bundle(), **kwargs)
        if isinstance(caught.exception, L.Refused):
            self.assertEqual(caught.exception.code, code)
        self.assertEqual((self.current / 'os.dmg').read_bytes(), before)
        self.assertFalse((self.preboot / GROUP / L.KEPT).exists())
        return caught.exception

    def test_an_image_without_the_dev_pack_is_refused(self):
        (self.data / L.MANIFESTS / 'dev-access.json').unlink()
        self.assertIn('dev', str(self.refused()))

    def test_an_image_without_a_folded_cache_is_refused(self):
        (self.system / L.SYSTEM_RECORD).unlink()
        self.refused()

    def test_changed_provider_bytes_are_refused_unless_allowed(self):
        changed = dict(self.providers, **{self.roots[0]: 'e' * 64})
        bundle = self.bundle(self.make_family(self.root / 'family2', providers=changed), 'bundle2')
        self.refused(4, bundle=bundle)
        out = self.install(bundle, allow_provider_change=True)
        self.assertEqual(out['providers_changed'], [self.roots[0]])
        self.assertIn('re-keying', self.output)

    def test_a_family_from_another_source_than_the_first_install_is_refused(self):
        self.install(self.bundle())
        state = L.load_state(self.target)
        state['source_inputs'] = dict(state['source_inputs'], **{L.BASE: '0' * 64})
        L.save_state(self.target, state)
        with self.assertRaises(L.Refused) as caught:
            self.install(self.bundle(self.make_family(self.root / 'family2', tag=b'two'), 'bundle2'))
        self.assertEqual(caught.exception.code, 4)

    def test_another_macos_build_is_refused(self):
        (self.system / 'System/Library/CoreServices/SystemVersion.plist').write_bytes(
            plistlib.dumps(dict(ProductBuildVersion='OTHER')))
        self.refused()

    def test_too_little_space_is_refused(self):
        self.refused(3, ops=self.ops(free=10 ** 9))

    def test_a_family_image_still_on_system_is_refused(self):
        path = self.system / 'usr/lib/libNew.dylib'
        path.write_bytes(b'on disk')
        self.refused()

    def test_an_interrupted_install_must_be_reverted_first(self):
        self.install(self.bundle())
        L.save_state(self.target, dict(L.load_state(self.target), phase='installing'))
        with self.assertRaises(L.Refused):
            self.install(self.bundle(self.make_family(self.root / 'family2', tag=b'two'), 'bundle2'))

    def test_the_image_family_is_hashed_once_when_no_manifest_lists_it(self):
        path = self.data / L.MANIFESTS / 'golden-gate-shared-cache-install.json'
        value = json.loads(path.read_text())
        value['files'] = {p: e for p, e in value['files'].items() if not p.startswith(L.CRYPTEX_DYLD)}
        path.write_text(json.dumps(value))
        out = self.install(self.bundle())
        dyld = self.root / 'image-dyld'
        self.assertEqual(out['image_family_digest'], L.family_digest({L.BASE: L.sha256(dyld / L.BASE)}))


class LiveLoop(Fixture):
    """Prepare while running, apply for the next boot, confirm after it (cacheloop stage/apply/confirm)."""

    def stage(self, bundle, **kwargs):
        record = L.load_bundle(bundle)
        self.last_bundle = bundle
        self.last_family_files = [n for n in record['files'] if n.startswith(L.BASE)]
        with contextlib.redirect_stdout(io.StringIO()):
            return L.stage(self.target, bundle, record, ops=kwargs.pop('ops', None) or self.ops(), **kwargs)

    def quiet(self, fn, *args, **kwargs):
        with contextlib.redirect_stdout(io.StringIO()):
            return fn(*args, **kwargs)

    def staging(self):
        return self.current.parent / L.STAGED

    def manifests_now(self):
        return {p.name: p.read_bytes() for p in (self.data / L.MANIFESTS).iterdir()}

    def test_stage_prepares_beside_the_live_cryptex_and_changes_nothing_live(self):
        bundle = self.bundle()
        out = self.stage(bundle)
        self.assertEqual((self.current / 'os.dmg').read_bytes(), b'image os')       # live untouched
        self.assertEqual((self.staging() / 'os.dmg').read_bytes(), b'new os bundle')
        self.assertIn(('fold', self.staging(), bundle / 'family'), self.calls)
        self.assertIn(('/bin/cp', '-c', str(self.current / 'os.dmg'), str(self.staging() / 'os.dmg')), self.calls)
        self.assertEqual(self.manifests_now(), self.original)                     # manifests untouched
        self.assertEqual(L.load_state(self.target)['phase'], 'staged')
        self.assertEqual(out['cache_uuid'], L.load_bundle(bundle)['cache_uuid'])

    def test_apply_puts_the_staged_images_in_place_and_keeps_the_previous(self):
        bundle = self.bundle()
        self.stage(bundle)
        out = self.quiet(L.apply, self.target, ops=self.ops())
        for name in L.IMAGES:
            self.assertEqual((self.current / name).read_bytes(), b'new os bundle')
            self.assertEqual((self.current.parent / L.PREVIOUS / name).read_bytes(), b'image os')
        self.assertFalse(self.staging().exists())
        m = json.loads((self.data / L.MANIFESTS / 'golden-gate-shared-cache-install.json').read_text())
        record = L.load_bundle(bundle)
        want = {L.CRYPTEX_DYLD + n: record['files'][n] for n in record['files'] if n.startswith(L.BASE)}
        self.assertEqual({p: e['sha256'] for p, e in m['files'].items() if p.startswith(L.CRYPTEX_DYLD)}, want)
        state = L.load_state(self.target)
        self.assertEqual((state['phase'], state['expected_cache_uuid']), ('pending-confirm', record['cache_uuid']))
        self.assertEqual(out['action'], 'apply')

    def test_apply_refuses_without_a_stage_or_after_the_staged_image_changed(self):
        with self.assertRaises(L.Refused):
            self.quiet(L.apply, self.target, ops=self.ops())
        self.stage(self.bundle())
        (self.staging() / 'os.dmg').write_bytes(b'something else')
        with self.assertRaisesRegex(L.Refused, 'changed after stage'):
            self.quiet(L.apply, self.target, ops=self.ops())
        self.assertEqual((self.current / 'os.dmg').read_bytes(), b'image os')

    def test_confirm_keeps_the_applied_family_on_the_expected_boot(self):
        bundle = self.bundle()
        self.stage(bundle)
        self.quiet(L.apply, self.target, ops=self.ops())
        out = self.quiet(L.confirm, self.target, booted=L.load_bundle(bundle)['cache_uuid'].lower())
        self.assertEqual(out['decision'], 'kept')
        self.assertEqual(L.load_state(self.target)['phase'], 'loop')
        self.assertFalse((self.current.parent / L.PREVIOUS).exists())
        self.assertEqual((self.current / 'os.dmg').read_bytes(), b'new os bundle')

    def test_confirm_puts_the_previous_back_on_another_boot(self):
        self.stage(self.bundle())
        self.quiet(L.apply, self.target, ops=self.ops())
        out = self.quiet(L.confirm, self.target, booted='00000000-0000-0000-0000-000000000000')
        self.assertEqual(out['decision'], 'reverted')
        for name in L.IMAGES:
            self.assertEqual((self.current / name).read_bytes(), b'image os')
        self.assertEqual(self.manifests_now(), self.original)
        state = L.load_state(self.target)
        self.assertEqual(state['phase'], 'loop')
        self.assertIn('reverted', state)

    def test_apply_leaves_a_one_shot_confirm_daemon_that_confirm_removes(self):
        bundle = self.bundle()
        self.stage(bundle)
        out = self.quiet(L.apply, self.target, ops=dict(self.ops(), python='/py', code='/code/cacheloop.py'))
        daemon = self.data / L.CONFIRM_PLIST
        value = plistlib.loads(daemon.read_bytes())
        self.assertEqual(value['ProgramArguments'], ['/py', '/code/cacheloop.py', 'confirm', '--live',
                                                     '--restart-on-revert'])
        self.assertTrue(value['RunAtLoad'])
        self.assertEqual(out['confirm_daemon'], str(daemon))
        self.quiet(L.confirm, self.target, booted=L.load_bundle(bundle)['cache_uuid'])
        self.assertFalse(daemon.exists())

    def test_progress_names_each_phase_and_status_shows_the_current_one(self):
        bundle = self.bundle()
        self.stage(bundle)
        phases = [p['phase'].split(':')[0] for p in L.load_state(self.target)['progress']]
        self.assertEqual(phases, ['stage', 'stage', 'stage', 'stage', 'staged'])
        self.quiet(L.apply, self.target, ops=self.ops())
        out = self.quiet(L.status, self.target)
        self.assertTrue(out['now']['phase'].startswith('applied'))
        self.assertEqual(out['now']['expected_cache_uuid'], L.load_bundle(bundle)['cache_uuid'])

    def test_no_new_stage_while_a_boot_is_unconfirmed(self):
        bundle = self.bundle()
        self.stage(bundle)
        self.quiet(L.apply, self.target, ops=self.ops())
        with self.assertRaisesRegex(L.Refused, 'pending-confirm'):
            self.stage(bundle)

    def test_the_live_target_is_the_booted_volume_group(self):
        t = L.live_target(lambda: dict(APFSVolumeGroupID='GROUP-1'))
        self.assertEqual((t.system, t.preboot, t.group), (Path('/'), Path('/System/Volumes/Preboot'), 'GROUP-1'))
        self.assertEqual(t.current, Path('/System/Volumes/Preboot/GROUP-1/cryptex1/current'))
        with self.assertRaises(L.Refused):
            L.live_target(lambda: {})


def region_file(identity, body=b'region'):
    return b'HAOREGF\0' + (1).to_bytes(4, 'little') + (32).to_bytes(4, 'little') + identity.bytes + body


class Region(Fixture):
    """cacheloop region --live: a region file into Data/Library/Apple/usr/lib/hao/aot, the folder a runtime reads
    first (sandboxed processes included), for the booted or the applied cache."""

    def setUp(self):
        super().setUp()
        anchor = self.data / L.REGION_ANCHOR
        anchor.mkdir(parents=True, exist_ok=True)
        anchor.chmod(0o755)
        st = anchor.stat()
        self.owner = (st.st_uid, st.st_gid)
        self.folder = self.data / L.REGION_DIR
        (self.system / L.RUNTIME_LIB).write_bytes(b'runtime ' + L.RUNTIME_LIVE_MARK + b' rest')
        self.file = self.root / 'new.region'
        self.file.write_bytes(region_file(UUID_NEW, b'apps v2'))

    def region(self, *args, **kwargs):
        with contextlib.redirect_stdout(io.StringIO()):
            return L.region(self.target, *args, owner=self.owner, **kwargs)

    def test_install_keeps_the_previous_and_revert_puts_it_back(self):
        name = UUID_NEW.hex + '.region'
        self.folder.mkdir(parents=True, mode=0o755)
        (self.folder / name).write_bytes(region_file(UUID_NEW, b'apps v1'))
        out = self.region(self.file, booted=str(UUID_NEW))
        self.assertEqual((self.folder / name).read_bytes(), region_file(UUID_NEW, b'apps v2'))
        self.assertEqual(oct((self.folder / name).stat().st_mode & 0o777), oct(0o644))
        self.assertEqual(out['previous'], sha(region_file(UUID_NEW, b'apps v1')))
        self.assertEqual(L.load_state(self.target)['regions'][name]['sha256'], sha(region_file(UUID_NEW, b'apps v2')))
        self.region(None, booted=str(UUID_NEW), revert=True)
        self.assertEqual((self.folder / name).read_bytes(), region_file(UUID_NEW, b'apps v1'))
        self.assertEqual([p.name for p in self.folder.iterdir() if p.suffix == '.region' or p.name.startswith('.')],
                         [name])                                         # no temporary file left

    def test_a_first_install_reverts_to_none(self):
        name = UUID_NEW.hex + '.region'
        self.region(self.file, booted=str(UUID_NEW))
        self.region(None, booted=str(UUID_NEW), revert=True)
        self.assertFalse((self.folder / name).exists())

    def test_another_caches_file_or_no_region_is_refused(self):
        with self.assertRaisesRegex(L.Refused, 'is for cache'):
            self.region(self.file, booted=str(UUID_IMAGE))
        self.file.write_bytes(b'HAOSWMD\0' + bytes(40))
        with self.assertRaisesRegex(L.Refused, 'not a guest-record region'):
            self.region(self.file, booted=str(UUID_NEW))
        self.assertEqual([p for p in self.folder.iterdir() if p.suffix == '.region'], [])

    def test_the_live_folder_is_made_owner_only(self):
        self.region(self.file, booted=str(UUID_NEW))
        folder = self.data / L.REGION_ANCHOR
        for part in Path(L.REGION_DIR).relative_to(L.REGION_ANCHOR).parts:
            folder = folder / part
            self.assertEqual(oct(folder.stat().st_mode & 0o777), oct(0o755))
        self.assertEqual(folder, self.folder)

    def test_a_runtime_that_does_not_read_the_live_folder_is_refused(self):
        (self.system / L.RUNTIME_LIB).write_bytes(b'an older runtime: /private/var/db/hao only')
        with self.assertRaisesRegex(L.Refused, 'does not read /Library/Apple/usr/lib/hao/aot'):
            self.region(self.file, booted=str(UUID_NEW))
        self.assertFalse(self.folder.exists())

    def test_the_record_names_every_copy_and_the_one_read(self):
        name = UUID_NEW.hex + '.region'
        older = self.system / 'usr/lib/hao/aot'
        older.mkdir(parents=True)
        (older / name).write_bytes(region_file(UUID_NEW, b'image copy'))
        data = self.data / 'private/var/db/hao'
        data.mkdir(parents=True, exist_ok=True)
        (data / name).write_bytes(region_file(UUID_NEW, b'earlier live copy'))
        out = self.region(self.file, booted=str(UUID_NEW))
        self.assertEqual(out['read'], '/' + L.REGION_DIR)
        self.assertEqual([c['folder'] for c in out['copies']],
                         ['/Library/Apple/usr/lib/hao/aot', '/private/var/db/hao', '/usr/lib/hao/aot'])
        self.assertEqual([c['sha256'] for c in out['copies']],
                         [sha(region_file(UUID_NEW, b'apps v2')), sha(region_file(UUID_NEW, b'earlier live copy')),
                          sha(region_file(UUID_NEW, b'image copy'))])
        out = self.region(None, booted=str(UUID_NEW), revert=True)     # none was there before: the Data copy is read
        self.assertEqual(out['read'], '/private/var/db/hao')

    def test_a_folder_others_can_write_is_refused(self):
        self.folder.mkdir(parents=True)
        self.folder.chmod(0o775)
        with self.assertRaisesRegex(L.Refused, 'root:wheel folder'):
            self.region(self.file, booted=str(UUID_NEW))
        self.folder.chmod(0o755)
        with self.assertRaisesRegex(L.Refused, 'root:wheel folder'):
            with contextlib.redirect_stdout(io.StringIO()):
                L.region(self.target, self.file, booted=str(UUID_NEW), owner=(0, 0))

    def test_for_the_applied_family(self):
        with self.assertRaisesRegex(L.Refused, 'no applied family'):
            self.region(self.file, 'applied')
        bundle = self.bundle()
        record = L.load_bundle(bundle)
        self.last_bundle, self.last_family_files = bundle, [n for n in record['files'] if n.startswith(L.BASE)]
        with contextlib.redirect_stdout(io.StringIO()):
            L.stage(self.target, bundle, record, ops=self.ops())
            L.apply(self.target, ops=self.ops(), bundle=bundle)
        out = self.region(self.file, 'applied')
        self.assertEqual(out['cache_uuid'], str(UUID_NEW).upper())


class Recode(Fixture):
    """recode: a bundle's family as it is, with this checkout's code."""

    def test_the_family_is_kept_and_the_code_is_this_checkouts(self):
        bundle = self.bundle()
        (bundle / 'code/tools/hao/src/cacheloop.py').write_text('# an older copy\n')
        with contextlib.redirect_stdout(io.StringIO()):
            record = L.recode(bundle, self.root / 'recoded')
        out = self.root / 'recoded'
        self.assertEqual(L.load_bundle(out)['family_digest'], L.load_bundle(bundle)['family_digest'])
        self.assertEqual((out / 'code/tools/hao/src/cacheloop.py').read_bytes(), Path(L.__file__).read_bytes())
        self.assertEqual(record['recoded']['source'], str(bundle))
        self.assertEqual((out / 'cache-loop').read_text(), L.LAUNCHER)
        with self.assertRaises(L.Refused):
            with contextlib.redirect_stdout(io.StringIO()):
                L.recode(bundle, out)


class BundleOnEveryOperation(Fixture):
    """MD-10: the launcher passes --bundle to every operation; apply and confirm check it."""

    def test_the_launcher_and_the_parser(self):
        self.assertIn('"$op" --bundle "$D" "$@"', L.LAUNCHER)
        for op in (['apply', '--live'], ['confirm', '--live'], ['region', '--live', 'F'], ['status', '--live'],
                   ['stage', '--live'], ['install'], ['revert']):
            a = L.parser().parse_args(op + ['--bundle', '/b'])
            self.assertEqual(a.bundle, Path('/b'))

    def test_apply_and_confirm_refuse_another_bundle(self):
        bundle = self.bundle()
        other = self.bundle(self.make_family(self.root / 'family2', tag=b'two'), name='bundle2')
        record = L.load_bundle(bundle)
        self.last_bundle, self.last_family_files = bundle, [n for n in record['files'] if n.startswith(L.BASE)]
        with contextlib.redirect_stdout(io.StringIO()):
            L.stage(self.target, bundle, record, ops=self.ops())
            with self.assertRaisesRegex(L.Refused, 'not this bundle'):
                L.apply(self.target, ops=self.ops(), bundle=other)
            L.apply(self.target, ops=self.ops(), bundle=bundle)
        state = L.load_state(self.target)
        state['expected_cache_uuid'] = str(UUID_IMAGE).upper()
        L.save_state(self.target, state)
        with self.assertRaisesRegex(L.Refused, 'not this bundle'):
            L.confirm(self.target, booted=str(UUID_IMAGE), bundle=bundle)


class FakeRemote:
    """The target's shell for cacheloop.live: canned `cache-loop status --live` states, a stage job that has ended."""

    def __init__(self, states, up=True):
        self.states, self.scripts, self.copies, self.up_ = list(states), [], [], up

    def sh(self, script, timeout=300, check=True):
        self.scripts.append(script)
        out = ''
        if 'status --live' in script:
            out = json.dumps(dict(state=self.states.pop(0) if len(self.states) > 1 else self.states[0]))
        elif 'state = running' in script:
            out = '0\n'
        return subprocess.CompletedProcess(script, 0 if 'state = running' not in script else 1, out, '')

    def up(self, test='true'):
        return self.up_

    def wait(self, test, what, limit, every=20):
        return 0

    def copy(self, source, target, exclude=()):
        self.copies.append((str(source), target, tuple(exclude)))

    def sleep(self, seconds):
        pass


class Live(Fixture):
    """cacheloop live: the host side of the live loop, against a fake target."""

    def live(self, remote, steps, **kwargs):
        with contextlib.redirect_stdout(io.StringIO()):
            return L.live(self.bundle_path, None, steps, remote=remote, poll=0, **kwargs)

    def setUp(self):
        super().setUp()
        self.bundle_path = self.bundle()
        self.record = L.load_bundle(self.bundle_path)
        self.region = self.root / 'r.region'
        self.region.write_bytes(region_file(UUID_NEW))

    def test_the_whole_loop(self):
        digest, cache = self.record['family_digest'], self.record['cache_uuid']
        remote = FakeRemote([dict(phase='staged', staged=digest),
                             dict(phase='pending-confirm', expected_cache_uuid=cache),
                             dict(phase='loop', current_cache_uuid=cache, progress=[dict(phase='confirmed: x')])])
        out = self.live(remote, L.LIVE_STEPS, region_file=self.region, record_path=self.root / 'live.json')
        self.assertEqual(list(out['steps']), ['push', 'stage', 'apply', 'restart', 'confirm', 'region'])
        self.assertEqual(remote.copies[0][2], ())                                  # with the family
        self.assertTrue(any('launchctl bootstrap system' in s for s in remote.scripts))
        self.assertTrue(any('region --live --for booted' in s for s in remote.scripts))
        self.assertEqual(json.loads((self.root / 'live.json').read_text())['steps']['confirm']['booted'], cache)

    def test_a_stage_of_another_family_stops_before_apply(self):
        remote = FakeRemote([dict(phase='staged', staged='0' * 64)])
        with self.assertRaisesRegex(L.Refused, 'did not stage this bundle'):
            self.live(remote, ['push', 'stage', 'apply'])
        self.assertFalse(any(' apply --live' in s for s in remote.scripts))

    def test_a_reverted_confirm_stops(self):
        remote = FakeRemote([dict(phase='loop', current_cache_uuid=str(UUID_IMAGE).upper(),
                                  progress=[dict(phase='reverted: booted x')])])
        with self.assertRaisesRegex(L.Refused, 'did not keep the family'):
            self.live(remote, ['confirm'])

    def test_region_only_copies_no_family_and_checks_the_file(self):
        remote = FakeRemote([{}])
        self.live(remote, ['push', 'region'], region_file=self.region)
        self.assertEqual(remote.copies[0][2], ('family/',))
        bad = self.root / 'other.region'
        bad.write_bytes(region_file(UUID_IMAGE))
        with self.assertRaisesRegex(L.Refused, 'is for cache'):
            self.live(remote, ['push', 'region'], region_file=bad, region_for='applied')


class Restart(unittest.TestCase):
    """A restart lands in the image or in the NetBoot Recovery; either way the run goes on (laptop, 2026-12-07: a
    plain reboot came back from the internal disk with NetBoot still the firmware default)."""

    class Shell:
        def __init__(self, answers):
            self.answers, self.scripts = list(answers), []

        def sh(self, script, timeout=300, check=True):
            self.scripts.append(script)
            return subprocess.CompletedProcess(script, 0, '{ sec = 100 }\n' if 'kern.boottime' in script else '', '')

        def up(self, test='true'):
            self.scripts.append(test)
            return self.answers.pop(0) if self.answers else False

        def sleep(self, seconds):
            pass

    def test_back_in_the_image_without_the_recovery(self):
        image, recovery = self.Shell([False, True]), self.Shell([False])
        facts = L.restart_target(image, recovery, dict(boot=60), every=0)
        self.assertEqual(facts['path'], ['image'])
        self.assertFalse(any('bless' in s for s in recovery.scripts))
        self.assertIn('{ sec = 100 }', [s for s in image.scripts if 'STATE' in s or 'state.json' in s][0])

    def test_in_the_recovery_it_blesses_one_boot_then_waits_for_the_image(self):
        image, recovery = self.Shell([False, False, True]), self.Shell([True])
        facts = L.restart_target(image, recovery, dict(boot=60), every=0)
        self.assertEqual(facts['path'], ['recovery', 'image'])
        self.assertTrue(any('bless --mount' in s and '--nextonly' in s for s in recovery.scripts))

    def test_no_answer_names_the_recovery_shell(self):
        image = self.Shell([])
        with self.assertRaisesRegex(L.Refused, 'recovery-ssh'):
            L.restart_target(image, None, dict(boot=-1), every=0)


class Tidy(unittest.TestCase):
    def test_a_folder_with_a_mount_below_is_left(self):
        with tempfile.TemporaryDirectory() as d:
            work = Path(d) / 'work'
            (work / 'mounted/inside').mkdir(parents=True)
            real = os.path.ismount
            with unittest.mock.patch('os.path.ismount', lambda p: p.endswith('/mounted') or real(p)), \
                    contextlib.redirect_stdout(io.StringIO()) as out:
                L.tidy(work)
            self.assertTrue((work / 'mounted/inside').is_dir())
            self.assertIn('still mounted', out.getvalue())
            L.tidy(work)
            self.assertFalse(work.exists())


class Command(unittest.TestCase):
    def test_a_release_has_only_cache_build(self):
        with tempfile.TemporaryDirectory() as d:
            release = Path(d) / 'hao'
            shutil.copytree(HERE, release / 'tools/hao', ignore=shutil.ignore_patterns('tests', '__pycache__'))
            result = subprocess.run([sys.executable, '-I', '-B', str(release / 'tools/hao/hao'), 'cache', 'install',
                                     '--family', d], capture_output=True, text=True)
            self.assertEqual(result.returncode, 2)
            self.assertIn("invalid choice: 'install'", result.stderr)

    def test_in_a_checkout_install_needs_a_bundle(self):
        if not (TOP / '.git').exists():
            self.skipTest('not a checkout (a copy of the code, as the Recovery spike runs it)')
        result = subprocess.run([sys.executable, '-I', '-B', str(HERE / 'hao'), 'cache', 'install'],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn('--family', result.stderr)

    def test_the_ledger_key_is_the_one_swaps_py_records(self):
        import runpy
        self.assertEqual(L.LEDGER_PATH, runpy.run_path(str(TOP / 'pipeline/swaps.py'))['LEDGER_CACHE'])

    def test_the_fold_code_is_the_image_builds(self):
        text = (TOP / 'patches/golden-gate-shared-cache/src/fold.py').read_text()
        body = text[text.index('def install('):text.index('def fold_cryptex(')]
        self.assertIn('fold_cryptex(preboot/group/\'cryptex1/current\'', body)
        self.assertIn("fold.fold_cryptex(target.current, family, art, workspace, fold_record, check_input)",
                      (HERE / 'src/cacheloop.py').read_text())


if __name__ == '__main__':
    unittest.main()
