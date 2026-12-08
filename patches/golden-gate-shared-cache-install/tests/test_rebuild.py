import importlib.util
import json
from pathlib import Path
import plistlib
import subprocess
import sys
import tempfile
import types
import unittest
from unittest.mock import patch
import uuid

TOP = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(TOP/'tools/hao/src'))
sys.path.insert(0, str(TOP/'src/host-tools/edit-engine/src'))   # signing.py, which make.sh stages beside cachebuild
module = importlib.util.spec_from_file_location('install_cache_rebuild', Path(__file__).parents[1]/'src/rebuild.py')
R = importlib.util.module_from_spec(module); module.loader.exec_module(R)
C = R.cache


class Rebuild(unittest.TestCase):
    def setUp(self):
        t = tempfile.TemporaryDirectory(); self.addCleanup(t.cleanup); self.root = Path(t.name)
        self.system = self.root/'system'; self.system.mkdir()
        self.os = self.root/'os'; self.os.mkdir()
        self.work = self.root/'work'; self.work.mkdir()
        version = self.system/C.VERSION; version.parent.mkdir(parents=True)
        version.write_bytes(plistlib.dumps({'ProductBuildVersion':'TEST'}))
        self.source = self.os/'System/Library/dyld'/C.BASE; self.source.parent.mkdir(parents=True)
        self.source.write_bytes(self.header(1))
        self.inventory = dict(install_space_bytes=40_000_000_000,files=[dict(view='system',path='/'+C.VERSION,
                                  size=version.stat().st_size,sha256=C.sha256(version))])
        self.spec = dict(format=1,build='TEST',source_cache_uuid=str(uuid.UUID(int=1)),
                         cache_uuid=str(uuid.UUID(int=2)),files={C.BASE:__import__('hashlib').sha256(self.header(2)).hexdigest()},
                         rows=dict(builder='builder',catalog='catalog'),features='test',space_bytes=55_000_000_000)
        self.assets = {}
        for role in ('builder','catalog'):
            p=self.root/role;p.write_bytes(role.encode());self.assets[role]=(p,C.sha256(p))
        self.console=types.SimpleNamespace(item=lambda text:None)

    def header(self, n):
        return b'dyld_v1'.ljust(88,b'\0')+uuid.UUID(int=n).bytes

    def produce(self, *args, **kwargs):
        work=args[7];family=work/'family';family.mkdir()
        (family/C.BASE).write_bytes(self.header(2))
        for name in ('build.json','provider-provenance.json','retired-roots.txt'):
            (family/name).write_text('{}')
        for name in ('producer','build'): (work/name).mkdir()
        (work/'catalog.json').write_text('{}')
        return family

    def prepare(self, binding='target'):
        with patch.object(C.os,'geteuid',return_value=0), patch.object(C.shutil,'disk_usage',return_value=types.SimpleNamespace(free=100_000_000_000)):
            return R.prepare(self.spec,self.inventory,self.assets,(self.system,self.os,self.os,self.os),
                             self.work,binding,self.console)

    def test_valid_output_reused_and_target_binding_checked(self):
        with patch.object(C,'build',side_effect=self.produce) as build:
            family=self.prepare();self.assertTrue((family/C.BASE).exists())
            self.prepare();self.assertEqual(build.call_count,1)
            with self.assertRaisesRegex(R.Stopped,'another install'): self.prepare('other')
        self.assertFalse((self.work/'build').exists())
        (family/C.BASE).write_bytes(b'wrong')
        with self.assertRaises(R.Stopped):self.prepare()

    def test_metadata_tampering_refused_on_reuse(self):
        with patch.object(C,'build',side_effect=self.produce):family=self.prepare()
        (family/'retired-roots.txt').write_text('changed')
        with self.assertRaisesRegex(R.Stopped,'metadata changed'):self.prepare()

    def test_failed_build_restarts_scratch_and_never_installs(self):
        def interrupted(*args,**kw):
            (self.work/'build').mkdir();(self.work/'build/junk').write_text('partial')
            raise R.Stopped('interrupted')
        with patch.object(C,'build',side_effect=interrupted):
            with self.assertRaises(R.Stopped):self.prepare()
        self.assertFalse((self.work/'prepared.json').exists())
        with patch.object(C,'build',side_effect=self.produce):self.prepare()
        self.assertTrue((self.work/'prepared.json').is_file())

    def test_partial_scratch_is_reclaimed_before_space_check(self):
        (self.work/'build').mkdir(); (self.work/'build/large').write_text('incomplete')
        def usage(path):
            return types.SimpleNamespace(free=1 if (self.work/'build').exists() else 100_000_000_000)
        with patch.object(C.shutil,'disk_usage',side_effect=usage), patch.object(C,'build',side_effect=self.produce):
            R.prepare(self.spec,self.inventory,self.assets,(self.system,self.os,self.os,self.os),
                      self.work,'target',self.console,euid=0)

    def test_cleanup_after_verified_checkpoint_is_finished_on_reuse(self):
        with patch.object(C,'build',side_effect=self.produce):self.prepare()
        (self.work/'build').mkdir();(self.work/'build/large').write_text('left after checkpoint')
        with patch.object(C,'build') as build:
            self.prepare();build.assert_not_called()
        self.assertFalse((self.work/'build').exists())

    def test_installed_manifest_verifies_all_files_and_uses_grafted_paths(self):
        with patch.object(C,'build',side_effect=self.produce): family=self.prepare()
        manifest=R.installed_manifest(family,self.spec)
        import verify
        root=self.root/'booted';root.mkdir()
        for relative,meta in manifest['files'].items():
            path=root/relative;path.parent.mkdir(parents=True,exist_ok=True)
            path.write_bytes((family/Path(relative).name).read_bytes())
            path.chmod(int(meta['mode'],8))
        result=verify.verify(root,[('cache.json',manifest)])
        self.assertEqual(result['problems'],[]);self.assertEqual(result['ok'],1)
        (root/next(iter(manifest['files']))).write_bytes(b'corrupt')
        self.assertEqual(verify.verify(root,[('cache.json',manifest)])['problems'][0]['problem'],'content')

    def test_wrong_input_and_asset_stop_before_builder(self):
        with patch.object(C,'build') as build:
            self.assets['builder'][0].write_bytes(b'changed')
            with self.assertRaisesRegex(R.Stopped,'asset hash'):self.prepare()
            (self.system/C.VERSION).write_bytes(b'changed')
            with self.assertRaisesRegex(R.Stopped,'source differs'):self.prepare()
            build.assert_not_called()

    def test_a_source_signed_elsewhere_passes_by_code_identity_only(self):
        """A file with other bytes than the inventory's passes only when the inventory gives its code identity
        (signing.code_identity: the signature's layout aside) and the file has it."""
        row = self.inventory['files'][0]
        (self.system/C.VERSION).write_bytes(b'other bytes')
        with self.assertRaisesRegex(R.Stopped, 'source differs'):R.audit_sources(self.inventory,self.system,self.os)
        with patch.object(R.signing, 'code_identity', return_value='f'*64) as ident:
            row['code_identity'] = 'f'*64
            self.assertEqual(R.audit_sources(self.inventory,self.system,self.os), 1)
            row['code_identity'] = 'e'*64
            with self.assertRaisesRegex(R.Stopped, 'source differs'):R.audit_sources(self.inventory,self.system,self.os)
            ident.assert_called()

    def test_inventory_cannot_escape_or_be_empty(self):
        for path in ('/../outside','relative'):
            self.inventory['files'][0]['path']=path
            with self.assertRaises(R.Stopped):R.audit_sources(self.inventory,self.system,self.os)
        with self.assertRaises(R.Stopped):R.audit_sources(dict(files=[]),self.system,self.os)

    def test_offline_arm64_allowed_but_space_and_build_still_checked(self):
        C.preflight(self.spec,self.system,self.os,self.work,machine='arm64',euid=0,offline=True,free=100_000_000_000)
        with self.assertRaises(R.Stopped):C.preflight(self.spec,self.system,self.os,self.work,machine='arm64',euid=0)
        with self.assertRaises(R.Stopped):C.preflight(self.spec,self.system,self.os,self.work,machine='arm64',euid=0,offline=True,free=1)
        self.spec['build']='OTHER'
        with self.assertRaises(R.Stopped):C.preflight(self.spec,self.system,self.os,self.work,machine='x86_64',euid=0,offline=True)

    def test_install_keeps_volumes_mounted_and_detaches_source_images(self):
        from contextlib import contextmanager
        here=self.root/'hook'; config=here/'build/cache';config.mkdir(parents=True)
        (config/'config.json').write_text(json.dumps(self.spec))
        (config/'inputs.json').write_text(json.dumps(dict(self.inventory,format=1,build='TEST')))
        for role in ('builder','catalog'):
            (config/(role+'.pin')).write_text(self.assets[role][1]+' ignored-path\n')
        data=self.root/'data';data.mkdir();preboot=self.root/'preboot';preboot.mkdir()
        workspace=data/'private/var/db/hao/cache-install/G';workspace.mkdir(parents=True)
        (workspace/'prepared.json').write_text('{}')
        active=set();events=[]
        @contextmanager
        def volume(device, folder):
            active.add(device)
            try:yield data if device=='data' else preboot
            finally:active.remove(device)
        @contextmanager
        def image(path, folder):
            name=folder.name;active.add(name);folder.mkdir()
            if name=='installed-os':
                family=folder/'System/Library/dyld';family.mkdir(parents=True)
                (family/C.BASE).write_bytes(self.header(2))
            try:yield folder
            finally:active.remove(name)
        def install(system, family):
            self.assertIn('data',active);self.assertIn('preboot',active)
            self.assertNotIn('os',active);self.assertNotIn('app',active);events.append('fold')
        modules=dict(fold=types.SimpleNamespace(install=install),cryptex=types.SimpleNamespace(image_mount=image),
                     install=types.SimpleNamespace(volume_mount=volume))
        with patch.object(R,'HERE',here),patch.dict(sys.modules,modules),patch.dict(R.os.environ,dict(PBU='preboot',DATU='data',SYSU='system',GRP='G')),patch.object(R.os,'geteuid',return_value=0),patch.object(C.safety,'others_can_change',return_value=None),patch.object(R,'prepare',return_value=workspace/'family'),patch.object(R.shutil,'disk_usage',return_value=types.SimpleNamespace(free=100_000_000_000)):
            R.main([str(self.system),'install'])
        self.assertEqual(events,['fold']);self.assertEqual(active,set())
        self.assertTrue((data/'private/var/db/hao/manifests/shared-cache-family.json').is_file())
        self.assertFalse(workspace.exists())

    def test_staged_recipe_contains_offline_builder_and_pins(self):
        out=self.root/'stage/build'
        subprocess.run(['sh',str(Path(__file__).parents[1]/'make.sh'),str(out)],check=True)
        for name in ('cachebuild.py','console.py','safety.py','config.json','inputs.json',
                     'shared_cache_builder.pin','swift_metadata_catalog.pin'):
            self.assertTrue((out/'cache'/name).is_file())
        self.assertTrue((out/'fold/fold.py').is_file())
        for name in ('rebuild.py','family_store.py'):   # inputs.sh stages all of src/ beside build/
            (out.parent/name).write_bytes((Path(__file__).parents[1]/'src'/name).read_bytes())
        script=out.parent/'rebuild.py'
        command='import runpy; value=runpy.run_path('+repr(str(script))+'); print(value["cache"].__file__)'
        result=subprocess.run([sys.executable,'-I','-c',command],capture_output=True,text=True,check=True)
        self.assertEqual(Path(result.stdout.strip()),(out/'cache/cachebuild.py').resolve())


F = R.family_store


class FamilyStore(unittest.TestCase):
    """A builder build keeps its verified family (family_store.py) and the next one with the same key uses it only
    after the checks a built family gets; anything else builds."""
    setUp, header, produce = Rebuild.setUp, Rebuild.header, Rebuild.produce

    def digests(self):
        return {role: digest for role, (_, digest) in self.assets.items()}

    def store(self, folder):
        (folder/'in').mkdir(parents=True, exist_ok=True)
        return F.open_store(folder, self.spec, self.inventory, self.digests(), say=lambda text: None)

    def prepare_with(self, store, work=None):
        with patch.object(C.os,'geteuid',return_value=0), patch.object(C.shutil,'disk_usage',return_value=types.SimpleNamespace(free=100_000_000_000)):
            return R.prepare(self.spec,self.inventory,self.assets,(self.system,self.os,self.os,self.os),
                             work or self.work,'target',self.console,store=store)

    def built_entry(self):
        """A first build: nothing stored, so it builds and offers its family; that entry staged for the next build."""
        share = Path(tempfile.mkdtemp(dir=self.root))
        store = self.store(share)
        first = share/'work'; first.mkdir()
        with patch.object(C,'build',side_effect=self.produce) as build:
            self.prepare_with(store,first); self.assertEqual(build.call_count,1)
        self.assertEqual(json.loads((share/'result.json').read_text())['outcome'],'stored')
        entry = share/'out'/store.key
        F.check_entry(entry,self.spec,store.key)
        nxt = share/'next'; self.store(nxt)
        __import__('shutil').copytree(entry,nxt/'in'/store.key)
        work = share/'work2'; work.mkdir()
        return self.store(nxt), work

    def test_no_store_folder_means_build(self):
        self.assertIsNone(F.open_store(None,self.spec,self.inventory,self.digests()))
        self.assertIsNone(F.open_store(self.root/'absent',self.spec,self.inventory,self.digests()))

    def test_a_stored_family_is_reused_with_the_same_verification(self):
        store, work = self.built_entry()
        with patch.object(C,'build') as build:
            family=self.prepare_with(store,work); build.assert_not_called()
        self.assertEqual(json.loads((store.folder/'result.json').read_text())['outcome'],'hit')
        self.assertEqual((family/C.BASE).read_bytes(),self.header(2))
        self.assertTrue((work/'prepared.json').is_file())
        # the install phase (no store) reuses it through the existing checkpoint
        with patch.object(C,'build') as build:
            self.prepare_with(None,work); build.assert_not_called()

    def test_a_damaged_or_wrong_entry_is_discarded_and_built(self):
        store, work = self.built_entry()
        entry = store.folder/'in'/store.key
        (entry/C.BASE).write_bytes(self.header(3))                        # differs from its record
        with patch.object(C,'build',side_effect=self.produce) as build:
            self.prepare_with(store,work); self.assertEqual(build.call_count,1)
        self.assertEqual(json.loads((store.folder/'result.json').read_text())['outcome'],'stored')
        # consistent with its record, but not the spec's pinned cache: the build's own check refuses it
        store, work = self.built_entry()
        entry = store.folder/'in'/store.key
        (entry/C.BASE).write_bytes(self.header(3))
        record = json.loads((entry/'entry.json').read_text())
        record['files'][C.BASE] = dict(sha256=C.sha256(entry/C.BASE),size=(entry/C.BASE).stat().st_size)
        (entry/'entry.json').write_text(json.dumps(record))
        with patch.object(C,'build',side_effect=self.produce) as build:
            family=self.prepare_with(store,work); self.assertEqual(build.call_count,1)
        result = json.loads((store.folder/'result.json').read_text())
        self.assertEqual((family/C.BASE).read_bytes(),self.header(2))
        with self.assertRaises(F.Refused): F.check_entry(entry,self.spec,store.key)

    def test_the_source_audit_still_gates_a_stored_family(self):
        store, work = self.built_entry()
        (self.system/C.VERSION).write_bytes(b'changed')
        with patch.object(C,'build') as build, self.assertRaisesRegex(R.Stopped,'source differs'):
            self.prepare_with(store,work)
        build.assert_not_called()
        self.assertFalse((work/'family').exists())

    def test_the_key_follows_spec_inventory_and_pins(self):
        config=self.root/'config';config.mkdir()
        (config/'config.json').write_text(json.dumps(self.spec));(config/'inputs.json').write_text(json.dumps(self.inventory))
        for role in ('builder','catalog'):
            (config/(role+'.pin')).write_text('# row\n'+self.assets[role][1]+' store/x\n')
        key=F.config_key(config)
        self.assertEqual(key,F.key_of(self.spec,self.inventory,self.digests()))
        self.assertNotEqual(key,F.key_of(dict(self.spec,cache_uuid=str(uuid.UUID(int=9))),self.inventory,self.digests()))
        self.assertNotEqual(key,F.key_of(self.spec,dict(self.inventory,files=[]),self.digests()))
        self.assertNotEqual(key,F.key_of(self.spec,self.inventory,dict(self.digests(),builder='0'*64)))

    def test_seed_takes_only_a_pinned_producer_family_matching_the_spec(self):
        config=self.root/'config';config.mkdir()
        (config/'config.json').write_text(json.dumps(self.spec));(config/'inputs.json').write_text(json.dumps(self.inventory))
        for role in ('builder','catalog'):
            (config/(role+'.pin')).write_text(self.assets[role][1]+' store/x\n')
        family=self.root/'host-family';family.mkdir()
        (family/C.BASE).write_bytes(self.header(2))
        (family/'provider-provenance.json').write_text('{}');(family/'retired-roots.txt').write_text('')
        (family/'build.json').write_text(json.dumps(dict(build='TEST',git_commit='abc',git_dirty=None)))
        store=self.root/'store'
        with self.assertRaisesRegex(F.Refused,'checkout'): F.seed(family,store,config)
        with patch('sys.stderr'): key=F.seed(family,store,config,allow_checkout_record=True)
        self.assertEqual(F.check_entry(store/key,self.spec,key)['origin'],'seed-checkout')
        (family/'build.json').write_text(json.dumps(dict(build='TEST',git_commit=None,git_dirty=None)))
        (family/C.BASE).write_bytes(self.header(3))
        with self.assertRaisesRegex(F.Refused,'differs from the spec'): F.seed(family,store,config)
        (family/C.BASE).write_bytes(self.header(2))
        key=F.seed(family,store,config)
        self.assertEqual(F.check_entry(store/key,self.spec,key)['origin'],'seed')
        # a development family (never shippable): never seeded, and an entry holding one is no install input
        (family/'build.json').write_text(json.dumps(dict(build='TEST',git_commit=None,git_dirty=None,
                                                         development=dict(class_records='x'))))
        with self.assertRaisesRegex(F.Refused,'development'): F.seed(family,self.root/'store2',config)
        (store/key/'build.json').chmod(0o644)
        (store/key/'build.json').write_text((family/'build.json').read_text())
        with self.assertRaises(F.Refused): F.check_entry(store/key,self.spec,key)


class Declaration(unittest.TestCase):
    """patch.json and the README name what the install changes."""
    def setUp(self):
        self.recipe = json.loads((Path(__file__).parents[1]/'patch.json').read_text())

    def test_the_step_declares_every_provider_it_removes(self):
        lines = (TOP/'patches/golden-gate-shared-cache/src/providers.txt').read_text().splitlines()
        roots = {line.split()[1] for line in lines if line[:2] in ('R ', 'C ')}
        self.assertEqual(26, len(roots))
        self.assertLessEqual(roots, set(self.recipe['target_step']['writes']))

    def test_every_file_it_makes_is_declared(self):
        roots = [line.split()[1] for line in
                 (TOP/'patches/golden-gate-shared-cache/src/providers.txt').read_text().splitlines() if line[:2] in ('R ', 'C ')]
        self.assertEqual(set(self.recipe['target_step']['writes']) - set(roots), {f['path'] for f in self.recipe['files']})

    def test_the_readme_names_every_redirect(self):
        readme = (Path(__file__).parents[1]/'README.md').read_text()
        source = (TOP/'src/cache/shared-cache/src/dyld_rebuild/witness_runtime.py').read_text()
        for entry in ('swift_getMetatypeMetadata', 'swift_getObjCClassMetadata', 'swift_getExistentialTypeMetadata',
                      'swift_getTupleTypeMetadata', '_getWitnessTable', 'getLibPrespecializedMetadata'):
            self.assertIn(entry, readme)
        # a new family in witness_runtime.recipe() needs a README row
        self.assertEqual(7, source.count('families.append((') + source.count('families += [(') + source.count('families=[('))
