import gzip
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import plistlib
import struct
import sys
import tarfile
import tempfile
import types
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
import cachebuild_ui as C
from console import Stopped


class CacheBuild(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.system = self.root / 'system'
        self.os = self.root / 'os'
        self.spec = dict(format=1, build='TEST', source_cache_uuid=str(uuid.UUID(int=1)),
                         cache_uuid=str(uuid.UUID(int=2)), features='test', space_bytes=55_000_000_000,
                         rows={'builder':'builder', 'catalog':'catalog'}, files={C.BASE:'0'*64})
        version = self.system / C.VERSION
        version.parent.mkdir(parents=True)
        version.write_bytes(plistlib.dumps({'ProductBuildVersion':'TEST'}))
        self.cache(self.os / 'System/Library/dyld' / C.BASE, 1)

    def cache(self, path, identity):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(b'dyld_v1'.ljust(88,b'\0') + uuid.UUID(int=identity).bytes)
        return path

    def preflight(self, **kw):
        C.preflight(self.spec, self.system, self.os, self.root, **dict(
            {'machine':'x86_64','euid':0,'free':100_000_000_000}, **kw))

    def test_refusals(self):
        for kw, code in [({'machine':'arm64'},5), ({'euid':501},5), ({'free':1},3)]:
            with self.subTest(kw=kw), self.assertRaises(Stopped) as cm:
                self.preflight(**kw)
            self.assertEqual(cm.exception.code, code)
        (self.system/C.VERSION).write_bytes(plistlib.dumps({'ProductBuildVersion':'OTHER'}))
        with self.assertRaises(Stopped) as cm:
            self.preflight()
        self.assertEqual(cm.exception.code,5)

    def test_missing_source_cache_is_a_refusal(self):
        (self.os/'System/Library/dyld'/C.BASE).unlink()
        with self.assertRaises(Stopped) as cm:
            self.preflight()
        self.assertEqual(cm.exception.code,4)

    def test_source_cache_mismatch(self):
        self.cache(self.os/'System/Library/dyld'/C.BASE, 9)
        with self.assertRaises(Stopped) as cm:
            self.preflight()
        self.assertEqual(cm.exception.code,4)

    def test_exact_output_set_uuid_and_hash(self):
        family = self.root/'family'
        path = self.cache(family/C.BASE, 2)
        self.spec['files'][C.BASE] = C.sha256(path)
        self.assertEqual(C.verify_family(family,self.spec),self.spec['files'])
        sidecar = family/(C.BASE+'.unexpected'); sidecar.write_text('extra')
        with self.assertRaises(Stopped): C.verify_family(family,self.spec)
        sidecar.unlink()
        path.write_bytes(path.read_bytes()+b'changed')
        with self.assertRaises(Stopped): C.verify_family(family,self.spec)
        self.cache(path, 3)
        self.spec['files'][C.BASE] = C.sha256(path)
        with self.assertRaises(Stopped): C.verify_family(family,self.spec)

    def test_archive_rejects_traversal_and_links(self):
        for index,name in enumerate(('../escape','/absolute','link')):
            archive=self.root/('bad%d.tar.gz'%index)
            with tarfile.open(archive,'w:gz') as tar:
                info=tarfile.TarInfo(name)
                if name=='link': info.type=tarfile.SYMTYPE; info.linkname='/etc'
                tar.addfile(info,io.BytesIO())
            with self.assertRaises(Stopped): C.extract(archive,self.root/('out%d'%index))
        self.assertFalse((self.root/'escape').exists())

    def test_config_rejects_unpinned_or_unsafe_output(self):
        C.configuration({'cache_rebuild':self.spec})
        for name in ('../outside',C.BASE+'/file',C.BASE+'.'):
            self.spec['files']={C.BASE:'0'*64,name:'0'*64}
            with self.assertRaises(Stopped): C.configuration({'cache_rebuild':self.spec})

    def test_dry_run_does_not_fetch_or_create_workspace(self):
        release=self.root/'release.json'
        release.write_text(json.dumps({'cache_rebuild':self.spec}))
        work=self.root/'never-created'
        args=types.SimpleNamespace(work=work,dry_run=True,assets_from=None)
        console=types.SimpleNamespace(item=lambda *a,**k:None)
        fake={'load':lambda *a,**k:[{'row':n,'size':100} for n in ('builder','catalog')],
              'fetch':lambda *a,**k:self.fail('dry run fetched inputs')}
        with patch.object(C,'preflight'),patch.object(C.runpy,'run_path',return_value=fake):
            self.assertEqual(C.command(args,console,release),0)
        self.assertFalse(work.exists())

    def test_failed_producer_cannot_write_verified_result(self):
        workspace=self.root/'work'; workspace.mkdir()
        catalog=self.root/'catalog.bin'          # a binary catalog's header (CATALOG-FORMAT.md)
        catalog.write_bytes(struct.pack('<8sIIIIQQ16s32s',b'HAOSWCAT',1,88,1,0,0,0,
                                        uuid.UUID(self.spec['source_cache_uuid']).bytes,bytes(32)))
        console=types.SimpleNamespace(item=lambda *a,**k:None)
        with patch.object(C,'extract'):
            with self.assertRaises(Stopped):
                C.build(self.spec,self.root/'builder',catalog,self.system,self.os,self.os,self.os,
                        workspace,console,run=lambda *a,**k:types.SimpleNamespace(returncode=1))
        self.assertFalse((workspace/'result.json').exists())

    def test_guest_catalog_rows(self):
        ok=dict(self.spec, rows={'builder':'b','catalog':'c','guest_controlcenter':'g1','guest_menubaragent':'g2'})
        self.assertEqual(C.guest_roles(C.configuration({'cache_rebuild':ok})),['guest_controlcenter','guest_menubaragent'])
        for rows in ({'builder':'b','catalog':'c','guest':'g'}, {'builder':'b','catalog':'c','Guest_x':'g'},
                     {'builder':'b','catalog':'c','guest_x':'c'}, {'builder':'b','guest_x':'g'}):
            with self.assertRaises(Stopped):
                C.configuration({'cache_rebuild':dict(self.spec, rows=rows)})

    def test_guest_catalogs_reach_the_producer_in_order(self):
        workspace=self.root/'work'; workspace.mkdir()
        catalog=self.root/'catalog.bin'          # a binary catalog's header (CATALOG-FORMAT.md)
        catalog.write_bytes(struct.pack('<8sIIIIQQ16s32s',b'HAOSWCAT',1,88,1,0,0,0,
                                        uuid.UUID(self.spec['source_cache_uuid']).bytes,bytes(32)))
        seen=[]
        def run(command,**k): seen.append(command); return types.SimpleNamespace(returncode=1)
        console=types.SimpleNamespace(item=lambda *a,**k:None)
        with patch.object(C,'extract'), patch.object(C,'builder_entry',return_value=self.root/'make'), self.assertRaises(Stopped):
            C.build(self.spec,self.root/'builder',catalog,self.system,self.os,self.os,self.os,workspace,console,
                    run=run,guest_catalogs=[self.root/'a.json',self.root/'b.json'])
        flags=[seen[0][i+1] for i,a in enumerate(seen[0]) if a=='--swift-guest-catalog']
        self.assertEqual(flags,[str(self.root/'a.json'),str(self.root/'b.json')])


if __name__=='__main__': unittest.main()


class HostBuild(unittest.TestCase):
    """cachebuild.host_build (hao cache build --views; coverage-run's rebuild): the views audited against the source
    inventory, the checkout's pinned rows, and what happens to a family the spec does not pin."""

    def setUp(self):
        import cachebuild as H
        self.H = H
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        r = self.repo = Path(self.tmp.name) / 'repo'
        (r / 'pipeline/cache-rebuild').mkdir(parents=True)
        (r / 'pipeline/inputs/common').mkdir(parents=True)
        (r / 'store').mkdir()
        for name in ('builder.tar.gz', 'catalog.json.gz'):
            (r / 'store' / name).write_bytes(name.encode())
            (r / 'pipeline/inputs/common' / name.split('.')[0]).write_text(
                '# row\n%s store/%s\n' % (hashlib.sha256(name.encode()).hexdigest(), name))
        self.views = [Path(self.tmp.name) / v for v in ('system', 'os', 'app', 'data')]
        for v in self.views:
            v.mkdir()
        (self.views[0] / 'lib.dylib').write_bytes(b'lib')
        (r / 'pipeline/cache-rebuild/T-inputs.json').write_text(json.dumps(dict(format=1, build='T', files=[
            dict(view='system', path='/lib.dylib', sha256=hashlib.sha256(b'lib').hexdigest(), size=3)])))
        self.made = uuid.UUID('4e5f74ce-6ea7-34a2-bbbc-a6e97fe78550')
        self.write_spec(self.made, b'family one')

    def write_spec(self, identity, tag):
        main = b'dyld_v1  x86_64\0' + bytes(72) + identity.bytes + tag
        spec = dict(format=1, build='T', source_cache_uuid='262fa161-f25b-34f2-b18b-c7ed4369d620',
                    cache_uuid=str(identity), features='f', space_bytes=55_000_000_000,
                    rows=dict(builder='builder', catalog='catalog'),
                    files={'dyld_shared_cache_x86_64': hashlib.sha256(main).hexdigest()})
        (self.repo / 'pipeline/cache-rebuild/T.json').write_text(json.dumps(spec, indent=2) + '\n')

    def fake_build(self, tag=b'family one'):
        def build(spec, builder, catalog, system, os_root, app, data, workspace, console, **kw):
            self.assertEqual((Path(builder).name, Path(catalog).name, kw['verify']), ('builder.tar.gz', 'catalog.json.gz', False))
            family = workspace / 'family'
            family.mkdir()
            (family / 'dyld_shared_cache_x86_64').write_bytes(b'dyld_v1  x86_64\0' + bytes(72) + self.made.bytes + tag)
            return family
        return patch.object(self.H, 'build', build)

    def host(self, work='w', **kw):
        console = types.SimpleNamespace(item=lambda text: None)
        return self.H.host_build(self.views, Path(self.tmp.name) / work, console, build_name='T', repo=self.repo, **kw)

    def test_the_builder_reads_only_the_binary_catalog(self):
        """cachebuild.build takes the release's binary catalog (CATALOG-FORMAT.md) and refuses the JSON form, another
        version or another source cache before it runs the producer."""
        import gzip, struct, subprocess
        spec = json.loads((self.repo / 'pipeline/cache-rebuild/T.json').read_text())
        def header(version=1, source=spec['source_cache_uuid']):
            return struct.pack('<8sIIIIQQ16s32s', b'HAOSWCAT', version, 88, 1, 0, 0, 0, uuid.UUID(source).bytes, bytes(32))
        cases = {'json': gzip.compress(b'{"kind": "swift-dependency-catalog"}'), 'version': header(2),
                 'cache': header(source='00000000-0000-0000-0000-000000000001')}
        ran = []
        run = lambda command, **kw: ran.append(command) or subprocess.CompletedProcess(command, 0)
        with patch.object(self.H, 'extract'), patch.object(self.H, 'builder_entry', return_value=Path('/entry')):
            for name, data in cases.items():
                with self.subTest(case=name):
                    catalog = Path(self.tmp.name) / ('c-' + name)
                    catalog.write_bytes(data)
                    work = Path(self.tmp.name) / ('w-' + name); work.mkdir()
                    with self.assertRaises(Stopped):
                        self.H.build(spec, 'b', catalog, *self.views, work, types.SimpleNamespace(item=print),
                                     run=run, verify=False)
            self.assertEqual(ran, [])
            catalog = Path(self.tmp.name) / 'c-good'; catalog.write_bytes(header())
            work = Path(self.tmp.name) / 'w-good'; work.mkdir()
            self.H.build(spec, 'b', catalog, *self.views, work, types.SimpleNamespace(item=lambda t: None),
                         run=run, verify=False)
        command = ran[0]
        self.assertEqual(Path(command[command.index('--swift-catalog') + 1]).read_bytes(), header())

    def test_a_development_family_is_only_kept(self):
        """host_build development=True: explicit development builder and catalog, kept only (no spec written, no
        pin), and keep() never seeds it; build() pairs a development builder only with a development build."""
        with self.assertRaises(Stopped):
            self.host('d1', development=True, new='keep')                  # no explicit builder and catalog
        with self.assertRaises(Stopped):
            self.host('d2', development=True, builder='b', catalog='c', new='pin')
        seen = {}
        def build(spec, builder, catalog, *rest, **kw):
            seen.update(kw)
            family = rest[-2] / 'family'
            family.mkdir()
            (family / 'dyld_shared_cache_x86_64').write_bytes(b'dyld_v1  x86_64\0' + bytes(72) + self.made.bytes + b'x')
            (family / 'build.json').write_text(json.dumps(dict(development=dict(class_records='x'))))
            return family
        with patch.object(self.H, 'build', build):
            record = self.host('d3', development=True, builder=self.repo / 'store/builder.tar.gz',
                               catalog=self.repo / 'store/catalog.json.gz', new='keep')
        self.assertEqual((record['state'], record['development'], seen['development']), ('development', True, True))
        self.assertFalse((Path(self.tmp.name) / 'd3/T.json').exists())
        console = types.SimpleNamespace(item=lambda text: None)
        with self.assertRaisesRegex(Stopped, 'family store'):
            self.H.keep(record, Path(self.tmp.name) / 'd3', console, seed=Path(self.tmp.name) / 'store')
        with self.assertRaisesRegex(Stopped, 'family store'):
            self.H.keep(dict(record, development=None), Path(self.tmp.name) / 'd3', console,
                        seed=Path(self.tmp.name) / 'store')                  # its build.json says so too

    def test_a_development_builder_builds_only_a_development_family(self):
        import subprocess
        spec = json.loads((self.repo / 'pipeline/cache-rebuild/T.json').read_text())
        def extract(builder, source, marker):
            source.mkdir(parents=True)
            if marker:
                (source / 'DEVELOPMENT.json').write_text('{}')
        run = lambda command, **kw: subprocess.CompletedProcess(command, 0)
        for marker, development in ((True, False), (False, True)):
            with self.subTest(marker=marker, development=development):
                work = Path(self.tmp.name) / f'b-{marker}-{development}'; work.mkdir()
                with patch.object(self.H, 'extract', lambda b, s: extract(b, s, marker)), \
                     self.assertRaisesRegex(Stopped, 'development builder'):
                    self.H.build(spec, 'b', 'c', *self.views, work, types.SimpleNamespace(item=print), run=run,
                                 verify=False, development=development)

    def test_the_pinned_family_is_verified(self):
        with self.fake_build():
            record = self.host()
        self.assertEqual((record['state'], record['cache_uuid']), ('verified', str(self.made)))
        self.assertEqual(record['inventory']['files'], 1)
        self.assertEqual(json.loads((Path(self.tmp.name) / 'w/T.json').read_text())['files'],
                         json.loads((self.repo / 'pipeline/cache-rebuild/T.json').read_text())['files'])

    def test_another_family_stops_is_kept_or_pinned(self):
        with self.fake_build(b'family two'):
            with self.assertRaisesRegex(Stopped, 'not the one'):
                self.host('a')
            self.assertEqual(self.host('b', new='keep')['state'], 'candidate')
            spec_before = (self.repo / 'pipeline/cache-rebuild/T.json').read_text()
            self.assertEqual(self.host('c', new='pin')['state'], 'pinned')
        spec = (self.repo / 'pipeline/cache-rebuild/T.json').read_text()
        self.assertNotEqual(spec, spec_before)
        self.assertEqual(spec, (Path(self.tmp.name) / 'c/T.json').read_text())

    def test_views_and_rows_are_checked_first(self):
        (self.views[0] / 'lib.dylib').write_bytes(b'other')
        with self.fake_build(), self.assertRaisesRegex(Stopped, 'differ from the source inventory'):
            self.host()
        (self.views[0] / 'lib.dylib').write_bytes(b'lib')
        (self.repo / 'store/catalog.json.gz').write_bytes(b'changed')
        with self.fake_build(), self.assertRaisesRegex(Stopped, 'row catalog'):
            self.host('x')
