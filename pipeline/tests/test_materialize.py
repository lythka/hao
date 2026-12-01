"""pipeline/materialize.py: each declared file made once into pack overlays that hao patch applies.
python3.14 -I -B -m unittest discover -s pipeline/tests -k materialize"""
import hashlib
import io
import json
import os
from pathlib import Path
import runpy
import sys
import tarfile
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
M = runpy.run_path(str(TOP / 'pipeline' / 'materialize.py'))
L = runpy.run_path(str(TOP / 'pipeline' / 'ledger.py'))
sys.path.insert(0, str(TOP / 'tools' / 'hao' / 'src'))
import livepatch   # noqa: E402

METAL = 'System/Library/Frameworks/Metal.framework/Versions/A/Metal'
OCLP = [('System/Library/Frameworks/Metal.framework', 'Merge System Volume', 'Metal 3802 Common')]


def literal(eid, at, find, replace, kind='oclp', sign=None):
    return {'format': 1, 'path': METAL, 'origin': {'kind': kind},
            'edits': [{'id': eid, 'kind': 'literal', 'at': at, 'find': find, 'replace': replace, 'reason': 'x'}],
            'sign': sign}


class EditEngineSigning(unittest.TestCase):
    def test_the_edit_engines_signing_even_where_another_signing_module_is_loaded(self):
        """hao (tools/hao/src/signing.py, release signatures) runs this module in its own process."""
        import types
        saved = sys.modules.get('signing')
        sys.modules['signing'] = types.ModuleType('signing')
        try:
            m = runpy.run_path(str(TOP / 'pipeline' / 'materialize.py'))
        finally:
            if saved is None:
                sys.modules.pop('signing', None)
            else:
                sys.modules['signing'] = saved
        self.assertEqual(Path(m['SIGNING'].__file__), TOP / 'src/host-tools/edit-engine/src/signing.py')
        self.assertTrue(hasattr(m['SIGNING'], 'compare'))


class RowCopies(unittest.TestCase):
    """The rows the materialiser reads are checked copies in a private folder of the run, as the build's are."""

    def setUp(self):
        self.t = tempfile.TemporaryDirectory(); self.d = Path(self.t.name)
        self.lock = self.d / 'lock'; self.lock.mkdir()
        self.private = Path(M['LOCK']['private_dir'](str(self.d)))
        self.file = self.d / 'store' / 'spec.bin'; self.file.parent.mkdir(); self.file.write_bytes(b'row bytes')
        (self.lock / 'spec').write_text('%s %s\n' % (hashlib.sha256(b'row bytes').hexdigest(), self.file))
        donor = self.d / 'store' / 'donors'; (donor / 'payload' / 'native').mkdir(parents=True)
        (donor / 'payload' / 'native' / 'x').write_bytes(b'x')
        (self.lock / 'tahoe_native_donors').write_text('%s %s\n' % (M['LOCK']['row_sha256'](str(donor)), donor))
        (self.lock / 'missing').write_text('%s %s\n' % ('0' * 64, self.d / 'store' / 'not-there'))
        self.rows = M['CheckedRows']({n: self.lock for n in ('spec', 'tahoe_native_donors', 'missing')}, self.private)

    def tearDown(self):
        self.t.cleanup()

    def test_a_row_is_read_from_its_checked_copy(self):
        src = M['Sources'](self.rows)
        self.assertEqual(list(self.private.iterdir()), [], 'nothing is copied before it is read')
        self.assertEqual(src.row_file('spec', 'x'), b'row bytes')
        copy = Path(self.rows['spec'])
        self.assertTrue(copy.is_relative_to(self.private))
        self.file.write_bytes(b'other')                  # the store changes after the copy was checked
        self.assertEqual(src.row_file('spec', 'x'), b'row bytes')
        self.assertIs(self.rows['spec'], self.rows['spec'], 'one copy per run')

    def test_a_row_that_does_not_check_stops_and_a_missing_one_is_not_resolved(self):
        self.file.write_bytes(b'other')
        with self.assertRaises(SystemExit):
            M['Sources'](self.rows).row_file('spec', 'x')
        with self.assertRaises(M['Unresolved']):
            M['Sources'](self.rows).row_file('missing', 'x')

    def test_a_tree_the_rows_hash_leaves_out_may_be_absent(self):
        """hao_runtime's usr/lib/hao/aot: made on the user's Mac after the first boot, so a row made on the Mac has
        none; any other missing tree is still unresolved."""
        runtime = self.d / 'store' / 'runtime'; (runtime / 'root' / 'usr/lib/hao').mkdir(parents=True)
        (runtime / 'root' / 'usr/lib/hao' / 'libhao.dylib').write_bytes(b'hao')
        (self.lock / 'hao_runtime').write_text('# hash: without root/usr/lib/hao/aot  # made later\n%s %s\n' % (
            M['LOCK']['row_sha256'](str(runtime)), runtime))
        rows = M['CheckedRows']({'hao_runtime': self.lock}, self.private)
        src = M['Sources'](rows)
        self.assertEqual(src.row_tree('hao_runtime', 'usr/lib/hao/aot'), {})
        self.assertEqual(src.row_tree_links('hao_runtime', 'usr/lib/hao/aot'), {})
        with self.assertRaises(M['Unresolved']):
            src.row_tree('hao_runtime', 'usr/lib/hao/if')

    def test_donor_roots_come_from_checked_copies(self):
        src = M['Sources'].from_repo(self.rows)
        self.assertEqual(len(src.tahoe_roots), 1)
        self.assertTrue(Path(src.tahoe_roots[0]).is_relative_to(self.private))
        self.assertEqual(sorted(p.name for p in self.private.iterdir()), ['tahoe_native_donors'],
                         'only the rows it reads are copied')


class Materialize(unittest.TestCase):
    def setUp(self):
        self.d = Path(tempfile.mkdtemp())
        self.root = self.d / 'patches'; self.root.mkdir()
        self.order = []
        # OCLP payload with Metal at its support-package path; a Golden Gate system root
        oclp = self.d / 'oclp' / 'payload' / '13.2.1-25' / 'System/Library/Frameworks/Metal.framework/Versions/A'
        oclp.mkdir(parents=True)
        (oclp / 'Metal').write_bytes(b'\x01\x02\x03\x04oclp-metal')
        system = self.d / 'system' / 'usr/lib'; system.mkdir(parents=True)
        (system / 'libz.dylib').write_bytes(b'golden gate libz')
        # rows: a file, a folder laid out differently from the install path, a folder with a tar
        rows = self.d / 'rows'; (rows / 'framework' / 'runtime').mkdir(parents=True)
        (rows / 'one.dylib').write_bytes(b'\xcf\xfa\xed\xfe one')
        (rows / 'framework' / 'runtime' / 'Lib.dylib').write_bytes(b'lib in a folder')
        (rows / 'caches').mkdir()
        with tarfile.open(rows / 'caches' / 'data.tar', 'w') as t:
            data = b'cache bytes'
            info = tarfile.TarInfo('private/var/c/store.index'); info.size = len(data)
            t.addfile(info, io.BytesIO(data))
        self.sources = M['Sources'](
            rows={'one': str(rows / 'one.dylib'), 'framework': str(rows / 'framework'), 'caches': str(rows / 'caches')},
            oclp_payload=str(self.d / 'oclp' / 'payload'),
            oclp_map=[('System/Library/Frameworks/Metal.framework', 'Merge System Volume',
                       '13.2.1-25/System/Library/Frameworks/Metal.framework')],
            system=str(self.d / 'system'))

    def recipe(self, name, files, specs=None):
        d = self.root / name; d.mkdir()
        (d / 'patch.json').write_text(json.dumps({'revision': 1, 'stage': 'oclp-hook', 'applies': 'any', 'files': files}))
        for fname, spec in (specs or {}).items():
            (d / 'edits').mkdir(exist_ok=True)
            (d / 'edits' / fname).write_text(json.dumps(spec))
        self.order.append(name)

    def run_all(self, packs=None, platform_data=None):
        s = self.d / 'set.txt'; s.write_text('\n'.join(self.order) + '\n')
        t = self.d / 'mbp92.json'; t.write_text(json.dumps({'model': 'MacBookPro9,2'}))
        led = L['build'](s, t, '25G342', root=self.root, layer_data=(OCLP, []))
        packs = packs or {}
        out = self.d / 'out'
        report = M['materialize'](led, self.root, self.sources, out, self.d / 'store',
                                  lambda r: packs.get(r, 'base'), lambda p: 'live-capable', repo=self.d,
                                  platform_data=platform_data)
        return {r['path']: r for r in report}, out

    def test_a_tree_keeps_its_links(self):
        # a framework from a folder row (rec-wifi's IO80211): its Versions/Current and top-level links go to "links"
        fw = self.d / 'rows' / 'fwrow' / 'X.framework'
        (fw / 'Versions/A').mkdir(parents=True)
        (fw / 'Versions/A/X').write_bytes(b'\xcf\xfa\xed\xfe x')
        (fw / 'Versions/Current').symlink_to('A')
        (fw / 'X').symlink_to('Versions/Current/X')
        self.sources.rows['fwrow'] = str(self.d / 'rows' / 'fwrow')
        self.recipe('fw', [{'path': 'System/Library/PrivateFrameworks/X.framework', 'tree': True,
                            'origin': {'kind': 'oclp', 'row': 'fwrow'}, 'source': 'X.framework'}])
        report, out = self.run_all()
        m = json.loads((out / 'base/manifest.json').read_text())
        self.assertIn('System/Library/PrivateFrameworks/X.framework/Versions/A/X', m['files'])
        self.assertEqual(m['links']['System/Library/PrivateFrameworks/X.framework/Versions/Current']['target'], 'A')
        self.assertEqual(m['links']['System/Library/PrivateFrameworks/X.framework/X']['target'], 'Versions/Current/X')

    def test_a_moved_file_keeps_its_bytes_from_the_base_root(self):
        # a recovery recipe moving the Recovery's own file aside (rec-language-list): the volume's bytes, new path
        base = self.d / 'base' / 'Apps/X.app/Contents/MacOS'; base.mkdir(parents=True)
        (base / 'X').write_bytes(b'the Recovery\'s own X')
        self.recipe('mover', [
            {'path': 'Apps/X.app/Contents/MacOS/X', 'origin': {'kind': 'hao', 'row': 'one'},
             'install': {'mode': '0755', 'owner': 'root:wheel'}},
            {'path': 'Apps/X.app/Contents/MacOS/X.real',
             'origin': {'kind': 'tahoe', 'moved_from': 'Apps/X.app/Contents/MacOS/X'}}])
        report, _ = self.run_all()
        self.assertEqual(report['Apps/X.app/Contents/MacOS/X.real']['outcome'], 'unresolved')   # no base root given
        self.sources.base_root = str(self.d / 'base')
        import shutil
        shutil.rmtree(self.d / 'out'); shutil.rmtree(self.d / 'store', ignore_errors=True)
        report, out = self.run_all()
        self.assertEqual(report['Apps/X.app/Contents/MacOS/X.real']['outcome'], 'made')
        self.assertEqual((out / 'base/files/Apps/X.app/Contents/MacOS/X.real').read_bytes(), b'the Recovery\'s own X')
        self.assertEqual((out / 'base/files/Apps/X.app/Contents/MacOS/X').read_bytes(), b'\xcf\xfa\xed\xfe one')

    def test_an_edit_reads_its_file_from_the_base_root(self):
        # a recovery recipe's edit spec (rec-reinstall's Utilities.plist): the input is the Recovery's own file
        (self.d / 'base' / METAL).parent.mkdir(parents=True)
        (self.d / 'base' / METAL).write_bytes(b'\x07\x01base')
        self.recipe('editor', [{'path': METAL, 'edits': 'edits/e.json'}], {'e.json': literal('own', '0x1', '01', 'AA')})
        self.sources.base_root = str(self.d / 'base')
        report, out = self.run_all()
        self.assertEqual(report[METAL]['outcome'], 'made')
        self.assertEqual((out / 'base/files' / METAL).read_bytes(), b'\x07\xaabase')

    def test_sources_edits_chain_and_manifest(self):
        self.recipe('hello', [{'path': METAL, 'edits': 'edits/m.json'}], {'m.json': literal('one', '0x0', '01', 'AA')})
        self.recipe('more', [{'path': METAL, 'edits': 'edits/m.json'}], {'m.json': literal('two', '0x1', '02', 'BB')})
        self.recipe('libs', [
            {'path': 'usr/lib/one.dylib', 'origin': {'kind': 'hao', 'row': 'one'}},
            {'path': 'usr/lib/rt/Lib.dylib', 'origin': {'kind': 'hao', 'row': 'framework'},
             'source': 'runtime/Lib.dylib', 'install': {'mode': '0755', 'owner': 'root:wheel', 'flags': ['restricted']}},
            {'path': 'private/var/c/store.index', 'origin': {'kind': 'hao', 'row': 'caches'},
             'source': 'data.tar!private/var/c/store.index'},
            {'path': 'usr/lib/generated', 'origin': {'kind': 'hao'}},
            {'path': 'usr/lib/missing.dylib', 'origin': {'kind': 'hao', 'row': 'framework'}}])
        report, out = self.run_all()
        self.assertEqual((out / 'base/files' / METAL).read_bytes(), b'\xaa\xbb\x03\x04oclp-metal')   # chain, in order
        self.assertEqual((out / 'base/files/usr/lib/rt/Lib.dylib').read_bytes(), b'lib in a folder')
        self.assertEqual((out / 'base/files/private/var/c/store.index').read_bytes(), b'cache bytes')
        self.assertEqual(report['usr/lib/generated']['outcome'], 'deferred')
        self.assertEqual(report['usr/lib/missing.dylib']['outcome'], 'unresolved')
        self.assertIn('declare "source"', report['usr/lib/missing.dylib']['reason'])
        files = json.loads((out / 'base/manifest.json').read_text())['files']
        self.assertEqual(files['usr/lib/rt/Lib.dylib']['flags'], ['restricted'])
        self.assertEqual(files['usr/lib/one.dylib']['mode'], '0755')          # a Mach-O without install attributes
        self.assertEqual(files['private/var/c/store.index']['mode'], '0644')

    def test_a_file_of_the_recipe_folder_is_installed_as_it_is(self):
        self.recipe('daemon', [{'path': 'Library/LaunchDaemons/local.x.plist',
                                'origin': {'kind': 'hao', 'file': 'src/local.x.plist'},
                                'install': {'mode': '0644', 'owner': 'root:wheel'}}])
        (self.root / 'daemon/src').mkdir(); (self.root / 'daemon/src/local.x.plist').write_bytes(b'<plist/>')
        report, out = self.run_all()
        self.assertEqual(report['Library/LaunchDaemons/local.x.plist']['outcome'], 'made')
        self.assertEqual((out / 'base/files/Library/LaunchDaemons/local.x.plist').read_bytes(), b'<plist/>')
        self.assertEqual(json.loads((out / 'base/manifest.json').read_text())['files'][
            'Library/LaunchDaemons/local.x.plist']['mode'], '0644')

    def test_a_declared_folder_is_made_with_its_mode(self):
        self.recipe('ssh', [{'path': 'private/var/root/.testssh', 'origin': {'kind': 'hao', 'folder': True},
                             'install': {'mode': '0700', 'owner': 'root:wheel'}}])
        report, out = self.run_all()
        self.assertEqual(report['private/var/root/.testssh']['outcome'], 'made')
        self.assertEqual(report['private/var/root/.testssh']['dirs'], ['private/var/root/.testssh'])
        self.assertEqual(json.loads((out / 'base/manifest.json').read_text())['dirs']['private/var/root/.testssh'],
                         {'mode': '0700', 'owner': 'root:wheel'})

    def test_system_base_external_ops_and_efi(self):
        self.recipe('sys', [{'path': 'usr/lib/libz.dylib', 'edits': 'edits/z.json'}],
                    {'z.json': {'format': 1, 'path': 'usr/lib/libz.dylib', 'origin': {'kind': 'apple'},
                                'edits': [{'id': 'z', 'kind': 'literal', 'at': 0, 'find': '67', 'replace': '47',
                                           'reason': 'x'}]}})
        self.recipe('kc', [{'path': 'System/Library/KernelCollections/BootKernelExtensions.kc', 'edits': 'edits/k.json'}],
                    {'k.json': {'format': 1, 'path': 'System/Library/KernelCollections/BootKernelExtensions.kc',
                                'origin': {'kind': 'hao'}, 'edits': [{'id': 'link', 'kind': 'op', 'op': 'kc.link',
                                                                      'args': {}, 'reason': 'x'}]}})
        (self.d / 'system/usr/lib/libold.dylib').write_bytes(b'old library')
        self.recipe('whole', [{'path': 'usr/lib/libold.dylib', 'origin': {'kind': 'hao', 'row': 'one'}},
                              {'path': 'usr/lib/one.dylib', 'origin': {'kind': 'hao', 'row': 'one'}}])
        report, out = self.run_all()
        self.assertEqual((out / 'base/files/usr/lib/libz.dylib').read_bytes(), b'Golden gate libz')
        self.assertIn('kc.link', report['System/Library/KernelCollections/BootKernelExtensions.kc']['reason'])
        # what an image build installing the overlays checks it finds first (pipeline/overlays.py)
        sha = lambda b: hashlib.sha256(b).hexdigest()
        z = report['usr/lib/libz.dylib']
        self.assertEqual((z['writers'], z['paths'], z['recipe']), (['sys'], ['usr/lib/libz.dylib'], 'sys'))
        self.assertEqual(z['base'], {'path': 'usr/lib/libz.dylib', 'sha256': sha(b'golden gate libz'), 'edited': True})
        self.assertEqual(report['usr/lib/libold.dylib']['base'],
                         {'path': 'usr/lib/libold.dylib', 'sha256': sha(b'old library'), 'edited': False})
        self.assertNotIn('base', report['usr/lib/one.dylib'])                 # a new file

    def test_store_reuse_and_hao_patch_applies_the_overlay(self):
        self.recipe('hello', [{'path': METAL, 'edits': 'edits/m.json'}], {'m.json': literal('one', '0x0', '01', 'AA')})
        self.run_all()
        results = list((self.d / 'store' / 'results').glob('*.json'))
        self.run_all()
        self.assertEqual(list((self.d / 'store' / 'results').glob('*.json')), results)   # reused, nothing new
        target = self.d / 'target'
        (target / 'System/Library/Frameworks/Metal.framework/Versions/A').mkdir(parents=True)
        (target / METAL).write_bytes(b'\x01\x02\x03\x04oclp-metal')
        overlay = livepatch.load_overlay(self.d / 'out' / 'base')
        rec = livepatch.apply([overlay], target, self.d / 'state')
        self.assertEqual((target / METAL).read_bytes(), b'\xaa\x02\x03\x04oclp-metal')
        self.assertEqual([f['path'] for f in rec['files']], [METAL])

    def test_a_tree_is_its_own_folder_never_the_whole_row(self):
        kext = self.d / 'rows' / 'payload' / 'HaoExec.kext' / 'Contents'; kext.mkdir(parents=True)
        (kext / 'Info.plist').write_bytes(b'plist')
        (self.d / 'rows' / 'payload' / 'big.aot').write_bytes(b'not part of the kext')
        self.sources.rows['payload'] = str(self.d / 'rows' / 'payload')
        self.recipe('oc', [{'path': 'EFI/OC/Kexts/HaoExec.kext', 'origin': {'kind': 'hao', 'row': 'payload'}, 'tree': True},
                           {'path': 'EFI/OC/Kexts/Missing.kext', 'origin': {'kind': 'hao', 'row': 'payload'}, 'tree': True}])
        report, out = self.run_all()
        made = sorted(str(p.relative_to(out / 'base/files')) for p in (out / 'base/files').rglob('*') if p.is_file())
        self.assertEqual(made, ['EFI/OC/Kexts/HaoExec.kext/Contents/Info.plist'])
        self.assertEqual(report['EFI/OC/Kexts/Missing.kext']['outcome'], 'unresolved')

    def test_tar_members_keep_their_mode_owner_and_folders(self):
        # as `tar -xp --numeric-owner`: the member's mode and numeric owner, and every folder of the tar (above it
        # or empty: C/fe and C/fe/31001 hold no file, `tar -x` makes them all the same)
        with tarfile.open(self.d / 'rows' / 'caches' / 'setup.tar', 'w') as t:
            for name, mode, uid, mtime in (('private', 0o755, 0, 0), ('private/var/zz', 0o711, 0, 0),
                                           ('private/var/zz/C', 0o700, 248, 1600000000),
                                           ('private/var/zz/C/fe', 0o755, 248, 1600000100),
                                           ('./private/var/zz/C/fe/31001/', 0o750, 248, 1600000200)):
                info = tarfile.TarInfo(name); info.type = tarfile.DIRTYPE; info.mode = mode; info.uid = info.gid = uid
                info.mtime = mtime
                t.addfile(info)
            data = b'index'
            info = tarfile.TarInfo('private/var/zz/C/store.index'); info.size = len(data)
            info.mode, info.uid, info.gid, info.mtime = 0o600, 248, 248, 1700000000
            t.addfile(info, io.BytesIO(data))
        self.recipe('caches', [
            {'path': 'private/var/zz/C/store.index', 'origin': {'kind': 'hao', 'row': 'caches'},
             'source': 'setup.tar!private/var/zz/C/store.index'},
            {'path': 'private/var/c/store.index', 'origin': {'kind': 'hao', 'row': 'caches'},
             'source': 'data.tar!private/var/c/store.index', 'install': {'mode': '0640', 'owner': 'root:admin'}}])
        report, out = self.run_all()
        m = json.loads((out / 'base/manifest.json').read_text())
        self.assertEqual({k: m['files']['private/var/zz/C/store.index'][k] for k in ('mode', 'owner', 'flags')},
                         {'mode': '0600', 'owner': '248:248', 'flags': []})
        self.assertEqual(m['dirs'], {'private': {'mode': '0755', 'owner': '0:0', 'mtime': 0},
                                     'private/var/zz': {'mode': '0711', 'owner': '0:0', 'mtime': 0},
                                     'private/var/zz/C': {'mode': '0700', 'owner': '248:248', 'mtime': 1600000000},
                                     'private/var/zz/C/fe': {'mode': '0755', 'owner': '248:248', 'mtime': 1600000100},
                                     'private/var/zz/C/fe/31001': {'mode': '0750', 'owner': '248:248',
                                                                   'mtime': 1600000200}})
        self.assertEqual(report['private/var/zz/C/store.index']['dirs'], sorted(m['dirs']))   # the recipe makes them
        self.assertNotIn('dirs', report['private/var/c/store.index'])        # data.tar has no folder entries
        self.assertEqual(m['files']['private/var/zz/C/store.index']['mtime'], 1700000000)   # tar -x keeps it
        self.assertNotIn('mtime', m['files']['private/var/c/store.index'])           # installed with `install`
        self.assertEqual(m['files']['private/var/c/store.index']['mode'], '0640')       # a declaration wins
        self.assertEqual(m['files']['private/var/c/store.index']['owner'], 'root:admin')
        # hao patch puts them in place with those attributes (owners recorded: the test does not run as root)
        calls = []
        attrs = livepatch.Attributes(self.d / 'target', privileged=True,
                                     chown=lambda p, u, g: calls.append((str(p.relative_to(self.d / 'target')), u, g)),
                                     chflags=lambda p, bits: None)
        (self.d / 'target').mkdir()
        livepatch.apply([livepatch.load_overlay(out / 'base')], self.d / 'target', self.d / 'state', attributes=attrs)
        self.assertIn(('private/var/zz/C/store.index', 248, 248), calls)
        self.assertIn(('private/var/zz/C', 248, 248), calls)
        self.assertEqual(oct((self.d / 'target/private/var/zz/C').stat().st_mode & 0o777), '0o700')
        empty = self.d / 'target/private/var/zz/C/fe/31001'                   # no file in it, created all the same
        self.assertEqual(sorted(empty.iterdir()), [])
        self.assertEqual(oct(empty.stat().st_mode & 0o777), '0o750')
        self.assertIn(('private/var/zz/C/fe/31001', 248, 248), calls)
        self.assertEqual((empty.stat().st_mtime, empty.parent.stat().st_mtime, empty.parent.parent.stat().st_mtime),
                         (1600000200, 1600000100, 1600000000))               # as tar -x leaves them, files and all

    def test_a_stamp_inside_its_own_tree_is_deferred_after_the_kernel_collection(self):
        kext = self.d / 'rows' / 'payload' / 'HaoExec.kext' / 'Contents'
        (kext / 'MacOS').mkdir(parents=True)
        (kext / 'Info.plist').write_bytes(b'plist')
        (kext / 'MacOS' / 'HaoExec').write_bytes(b'\xcf\xfa\xed\xfe unstamped')
        self.sources.rows['payload'] = str(self.d / 'rows' / 'payload')
        kc = 'System/Library/KernelCollections/BootKernelExtensions.kc'
        exe = 'EFI/OC/Kexts/HaoExec.kext/Contents/MacOS/HaoExec'
        self.recipe('kernel', [{'path': kc, 'edits': 'edits/k.json'}],
                    {'k.json': {'format': 1, 'path': kc, 'origin': {'kind': 'hao'},
                                'edits': [{'id': 'link', 'kind': 'op', 'op': 'kc.link', 'args': {}, 'reason': 'x'}]}})
        self.recipe('oc', [{'path': 'EFI/OC/Kexts/HaoExec.kext', 'origin': {'kind': 'hao', 'row': 'payload'}, 'tree': True},
                           {'path': exe, 'edits': 'edits/s.json'}],
                    {'s.json': {'format': 1, 'path': exe, 'origin': {'kind': 'hao', 'row': 'payload'},
                                'edits': [{'id': 'stamp', 'kind': 'op', 'op': 'hao.stamp', 'reason': 'x',
                                           'args': {'kernel_collection': kc}}]}})
        self.recipe('ids', [{'path': 'usr/lib/hao/native-identities', 'origin': {'kind': 'hao'}, 'after': ['overlays']}])
        report, out = self.run_all()
        made = sorted(str(p.relative_to(out / 'base/files')) for p in (out / 'base/files').rglob('*') if p.is_file())
        self.assertEqual(made, ['EFI/OC/Kexts/HaoExec.kext/Contents/Info.plist'])        # never the unstamped copy
        self.assertEqual(report['EFI/OC/Kexts/HaoExec.kext']['declared_separately'], [exe])
        self.assertEqual((report[exe]['outcome'], report[exe]['after']), ('deferred', [kc]))
        self.assertIn('hao.stamp', report[exe]['reason'])
        order = [d['path'] for d in json.loads((out / 'deferred.json').read_text())]
        self.assertLess(order.index(kc), order.index(exe))
        self.assertEqual(order[-1], 'usr/lib/hao/native-identities')                    # after everything else
        self.assertEqual(json.loads((out / 'deferred.json').read_text())[order.index('usr/lib/hao/native-identities')]
                         ['after'], ['overlays'])

    def test_a_signature_takes_another_files_entitlements(self):
        import plistlib, shutil, subprocess
        if sys.platform != 'darwin' or not shutil.which('codesign'):
            self.skipTest('needs macOS codesign')
        sys.path.insert(0, str(TOP / 'src/host-tools/edit-engine/src'))
        import signing
        ents = self.d / 'ents.plist'; ents.write_bytes(plistlib.dumps({'com.apple.private.example': True}))
        path = 'usr/libexec/server'
        golden = self.d / 'system' / path; golden.parent.mkdir(parents=True)
        shutil.copyfile('/usr/bin/true', golden)
        subprocess.run(['codesign', '-f', '-s', '-', '-i', 'com.example.server', '--entitlements', str(ents), str(golden)],
                       check=True, capture_output=True)
        tahoe = self.d / 'tahoe'; (tahoe / 'usr/libexec').mkdir(parents=True)
        shutil.copyfile('/usr/bin/true', tahoe / path)
        self.sources.tahoe_roots = [str(tahoe)]
        start = signing.slices((tahoe / path).read_bytes())[0][1]
        byte = (tahoe / path).read_bytes()[start + 8]
        spec = {'format': 1, 'path': path, 'origin': {'kind': 'tahoe'},
                'edits': [{'id': 'x', 'kind': 'literal', 'at': start + 8, 'find': '%02X' % byte,
                           'replace': '%02X' % byte, 'mask': '00', 'reason': 'x'}],
                'sign': {'mode': 'adhoc', 'identifier': 'com.example.server',
                         'entitlements_from': {'kind': 'apple', 'path': path}}}
        self.recipe('serve', [{'path': path, 'input': {'kind': 'tahoe', 'path': path}, 'edits': 'edits/s.json'}],
                    {'s.json': spec})
        report, out = self.run_all()
        self.assertEqual(report[path]['outcome'], 'made', report[path])
        made = (out / 'base/files' / path).read_bytes()
        reference = self.d / 'reference'                # what the hook does: codesign with the golden file's entitlements
        shutil.copyfile(tahoe / path, reference)
        xml = self.d / 'golden.plist'
        xml.write_bytes(subprocess.run(['codesign', '-d', '--entitlements', '-', '--xml', str(golden)],
                                       check=True, capture_output=True).stdout)
        subprocess.run(['codesign', '-f', '-s', '-', '-i', 'com.example.server', '--entitlements', str(xml),
                        str(reference)], check=True, capture_output=True)
        self.assertEqual(signing.compare(reference.read_bytes(), made)['problems'], [])
        unsigned = self.d / 'plain'; shutil.copyfile(tahoe / path, unsigned)
        subprocess.run(['codesign', '-f', '-s', '-', '-i', 'com.example.server', str(unsigned)], check=True,
                       capture_output=True)
        self.assertTrue(signing.compare(reference.read_bytes(), unsigned.read_bytes())['problems'])   # the old gap

    def test_a_whole_file_after_edits_replaces_them_unsigned_again(self):
        # golden-gate-hello edits OCLP's wrapper and signs it; a later recipe installing a whole Metal (the
        # metal27 trial) replaces it: its bytes as the row has them, not re-signed with the edit's signing spec
        self.recipe('hello', [{'path': METAL, 'edits': 'edits/m.json'}],
                    {'m.json': literal('x', 4, '6F', '4F', sign={'mode': 'adhoc', 'identifier': 'Metal'})})
        self.recipe('metal27', [{'path': METAL, 'origin': {'kind': 'hao', 'row': 'one'}}])
        report, out = self.run_all(packs={'hello': 'metal-3802', 'metal27': 'metal27-trial'})
        self.assertEqual((out / 'metal27-trial/files' / METAL).read_bytes(), b'\xcf\xfa\xed\xfe one')
        self.assertEqual(report[METAL]['writers'], ['hello', 'metal27'])
        self.assertFalse(report[METAL]['base']['edited'])     # what it replaces: OCLP's wrapper as installed
        self.assertFalse((out / 'metal-3802').exists())

    def test_seed_files_carry_content_and_reason_into_the_manifest(self):
        why = 'Metal appends to its shader cache on first GPU use'
        self.recipe('caches', [
            {'path': 'private/var/c/store.index', 'origin': {'kind': 'hao', 'row': 'caches'},
             'source': 'data.tar!private/var/c/store.index', 'content': 'seed', 'reason': why},
            {'path': 'usr/lib/one.dylib', 'origin': {'kind': 'hao', 'row': 'one'}}])
        report, out = self.run_all()
        files = json.loads((out / 'base/manifest.json').read_text())['files']
        self.assertEqual((files['private/var/c/store.index']['content'], files['private/var/c/store.index']['reason']),
                         ('seed', why))
        self.assertEqual(files['private/var/c/store.index']['sha256'], hashlib.sha256(b'cache bytes').hexdigest())
        self.assertNotIn('content', files['usr/lib/one.dylib']); self.assertNotIn('reason', files['usr/lib/one.dylib'])

    def test_last_writer_decides_the_pack(self):
        self.recipe('a', [{'path': 'usr/lib/one.dylib', 'origin': {'kind': 'hao', 'row': 'one'}}])
        report, out = self.run_all(packs={'a': 'metal-3802'})
        self.assertTrue((out / 'metal-3802/files/usr/lib/one.dylib').is_file())
        self.assertEqual(json.loads((out / 'metal-3802/manifest.json').read_text())['phase'], 'live-capable')

    def gated(self):
        """A path with an edit for every target and one for targets with platform_data model_gates; a path with only
        the conditional edit."""
        gate = dict(literal('gate', '0x1', '02', 'BB'), when_target='model_gates')
        self.recipe('every', [{'path': METAL, 'edits': 'edits/m.json'}], {'m.json': literal('one', '0x0', '01', 'AA')})
        self.recipe('gates', [{'path': METAL, 'edits': 'edits/m.json'},
                              {'path': 'usr/lib/libz.dylib', 'edits': 'edits/z.json'}],
                    {'m.json': gate, 'z.json': {'format': 1, 'path': 'usr/lib/libz.dylib', 'origin': {'kind': 'apple'},
                                                'when_target': 'model_gates',
                                                'edits': [{'id': 'z', 'kind': 'literal', 'at': 0, 'find': '67',
                                                           'replace': '47', 'reason': 'x'}]}})

    def test_when_target_applies_on_a_target_with_the_key(self):
        self.gated()
        report, out = self.run_all(platform_data={'model_gates': {'renamed': 'NacBookPro9,2'}})
        self.assertEqual((out / 'base/files' / METAL).read_bytes(), b'\xaa\xbb\x03\x04oclp-metal')
        self.assertEqual((out / 'base/files/usr/lib/libz.dylib').read_bytes(), b'Golden gate libz')
        self.assertNotIn('skipped_writers', report[METAL])

    def test_when_target_is_skipped_on_a_target_without_it(self):
        self.gated()
        report, out = self.run_all(platform_data={})
        self.assertEqual((out / 'base/files' / METAL).read_bytes(), b'\xaa\x02\x03\x04oclp-metal')   # only "every"
        self.assertEqual(report[METAL]['outcome'], 'made')
        self.assertEqual(report[METAL]['skipped_writers'],
                         [{'recipe': 'gates', 'spec': 'edits/m.json',
                           'reason': 'the target has no platform_data model_gates'}])
        self.assertEqual(report['usr/lib/libz.dylib']['outcome'], 'skipped')
        self.assertIn('no platform_data model_gates', report['usr/lib/libz.dylib']['reason'])
        self.assertFalse((out / 'base/files/usr/lib/libz.dylib').exists())

    def test_when_target_needs_a_known_target(self):
        self.gated()
        (self.d / 'out').mkdir()                  # nothing is made, so materialize makes no pack folder
        report, _ = self.run_all()
        self.assertEqual(report[METAL]['outcome'], 'unresolved')
        self.assertIn('no target was given', report[METAL]['reason'])

    def test_specs_without_when_target_are_the_same_on_any_target(self):
        self.recipe('hello', [{'path': METAL, 'edits': 'edits/m.json'}], {'m.json': literal('one', '0x0', '01', 'AA')})
        made = [self.run_all(platform_data=pd)[1] / 'base/files' / METAL for pd in (None, {}, {'model_gates': 1})]
        self.assertEqual({m.read_bytes() for m in made}, {b'\xaa\x02\x03\x04oclp-metal'})


def odc(entries):
    """A ditto-style cpio (odc headers) of ENTRIES [(name, mode, uid, gid, mtime, body)], then its trailer."""
    out = b''
    for n, (name, mode, uid, gid, mtime, body) in enumerate(entries + [('TRAILER!!!', 0, 0, 0, 0, b'')]):
        raw = name.encode() + b'\0'
        out += b'070707' + b''.join(b'%06o' % v for v in (0, n, mode, uid, gid, 1, 0)) + b'%011o' % mtime + \
            b'%06o' % len(raw) + b'%011o' % len(body) + raw + body
    return out


def apple_double(xattrs, finder=bytes(32)):
    """An AppleDouble file whose Finder info entry carries FINDER and XATTRS ({name: bytes}) in its ATTR block."""
    import struct
    names = [(k.encode() + b'\0', v) for k, v in xattrs.items()]
    head = 26 + 12
    attr = head + 32 + 2                                    # ATTR follows 32 bytes of Finder info and 2 of padding
    entries, q = b'', attr + 36
    for nm, _ in names:
        q = (q + 3) & ~3
        q += 11 + len(nm)
    values_at, values = q, b''
    q = attr + 36
    for nm, v in names:
        pad = ((q + 3) & ~3) - q
        entries += b'\0' * pad + struct.pack('>IIHB', values_at + len(values), len(v), 0, len(nm)) + nm
        q += pad + 11 + len(nm)
        values += v
    block = b'ATTR' + struct.pack('>IIIIIIIHH', 0, values_at + len(values), values_at, len(values), 0, 0, 0, 0,
                                  len(names)) + entries
    body = finder + b'\0\0' + block + b'\0' * (values_at - attr - len(block)) + values
    return struct.pack('>II16sH', 0x00051607, 0x00020000, b'Mac OS X        ', 1) + \
        struct.pack('>III', 9, head, len(body)) + body


class Unpacked(unittest.TestCase):
    """"unpack": true: what an archive of the row unpacks (tar -xp --numeric-owner, a .tar.gz, ditto -x of a ditto
    cpio), with each member's mode, owner, mtime, flags, extended attributes and links, and what the script changed
    after (install owner / flags / mode_clear / drop_xattrs, exclude)."""

    def setUp(self):
        self.t = tempfile.TemporaryDirectory(); self.d = Path(self.t.name)
        rows = self.d / 'rows'; rows.mkdir()
        with tarfile.open(rows / 'assets.tar', 'w', format=tarfile.PAX_FORMAT) as t:
            def add(name, kind, mode, uid, pax=None, data=b'', link=''):
                info = tarfile.TarInfo(name); info.type = kind; info.mode = mode; info.uid = uid; info.gid = 0
                info.mtime = 1700000000; info.linkname = link; info.size = len(data); info.pax_headers = pax or {}
                t.addfile(info, io.BytesIO(data) if data else None)
            add('System/Library/AssetsV2', tarfile.DIRTYPE, 0o755, 0,
                {'LIBARCHIVE.xattr.com.apple.rootless': 'TW9iaWxlQXNzZXQ', 'SCHILY.xattr.com.apple.rootless': 'MobileAsset'})
            add('System/Library/AssetsV2/a', tarfile.DIRTYPE, 0o755, 242)
            add('System/Library/AssetsV2/a/x.plist', tarfile.REGTYPE, 0o644, 242, {'SCHILY.fflags': 'compressed'}, b'x')
            add('System/Library/AssetsV2/a/q', tarfile.REGTYPE, 0o644, 242,
                {'SCHILY.xattr.com.apple.quarantine': 'q;1'}, b'q')
            add('System/Library/AssetsV2/a/latest', tarfile.SYMTYPE, 0o755, 0, link='/System/Library/AssetsV2/a/q')
        with tarfile.open(rows / 'python.tar.gz', 'w:gz') as t:
            for name, mode, data in (('python/bin/python3.12', 0o775, b'py'), ('python/lib/os.py', 0o664, b'os')):
                info = tarfile.TarInfo(name); info.mode = mode; info.size = len(data); info.mtime = 1
                t.addfile(info, io.BytesIO(data))
            info = tarfile.TarInfo('python/bin/python3'); info.type = tarfile.SYMTYPE; info.linkname = 'python3.12'
            info.mode = 0o775; t.addfile(info)
        T = 'Library/User Template/Non_localized/Library/'
        (rows / 'template').mkdir()
        (rows / 'template' / 'user-template.cpio').write_bytes(odc([
            ('.', 0o40755, 501, 20, 5, b''),
            ('./' + T + 'Containers', 0o40755, 501, 20, 10, b''),
            ('./' + T + '._Containers', 0o100644, 501, 20, 10, apple_double({'com.apple.provenance': b'\1\2'})),
            ('./' + T + 'Containers/com.apple.x', 0o40700, 501, 20, 11, b''),
            ('./' + T + 'Containers/._com.apple.x', 0o100600, 501, 20, 11,
             apple_double({'com.apple.containermanager.identity': b'id', 'com.apple.provenance': b'\1'},
                          bytes(8) + b'\x04' + bytes(23))),
            ('./' + T + 'Containers/com.apple.x/m.plist', 0o100600, 501, 20, 12, b'plist'),
            ('./' + T + 'Containers/com.apple.mail', 0o40700, 501, 20, 13, b''),
            ('./' + T + 'Containers/com.apple.mail/m.plist', 0o100600, 501, 20, 13, b'mail'),
        ]))
        self.sources = M['Sources']({'assets': str(rows), 'python': str(rows / 'python.tar.gz'),
                                     'template': str(rows / 'template')})

    def tearDown(self):
        self.t.cleanup()

    def test_tar_members_with_xattrs_flags_and_links(self):
        files, meta, dirs, links = self.sources.archive_tree('assets', 'System/Library/AssetsV2',
                                                             'assets.tar!System/Library/AssetsV2',
                                                             {'flags': ['restricted']})
        self.assertEqual(files, {'System/Library/AssetsV2/a/x.plist': b'x', 'System/Library/AssetsV2/a/q': b'q'})
        self.assertEqual(dirs['System/Library/AssetsV2'],
                         {'mode': '0755', 'owner': '0:0', 'mtime': 1700000000, 'flags': ['restricted'], 'set': True,
                          'xattrs': {'com.apple.rootless': b'MobileAsset'.hex()}})   # bsdtar's base64, unpadded
        self.assertEqual(dirs['System/Library/AssetsV2/a']['owner'], '242:0')
        self.assertEqual(meta['System/Library/AssetsV2/a/x.plist']['flags'], ['compressed', 'restricted'])
        self.assertEqual(meta['System/Library/AssetsV2/a/q']['xattrs'], {'com.apple.quarantine': b'q;1'.hex()})
        self.assertEqual(links, {'System/Library/AssetsV2/a/latest': {
            'mode': '0755', 'owner': '0:0', 'mtime': 1700000000, 'target': '/System/Library/AssetsV2/a/q'}})

    def test_a_tar_gz_row_with_its_modes_cleared_and_owner_given(self):
        files, meta, dirs, links = self.sources.archive_tree('python', 'usr/local/lib/hao/python', '!python',
                                                             {'owner': 'root:wheel', 'mode_clear': '0022'})
        self.assertEqual(sorted(files), ['usr/local/lib/hao/python/bin/python3.12', 'usr/local/lib/hao/python/lib/os.py'])
        self.assertEqual(meta['usr/local/lib/hao/python/bin/python3.12']['mode'], '0755')     # chmod -R go-w
        self.assertEqual(meta['usr/local/lib/hao/python/lib/os.py']['mode'], '0644')
        self.assertEqual(links['usr/local/lib/hao/python/bin/python3']['mode'], '0755')
        self.assertEqual({m['owner'] for m in list(meta.values()) + list(links.values())}, {'root:wheel'})
        self.assertEqual(dirs, {})                       # no folder entries: made 0755 root:wheel above the files

    def test_an_edit_of_a_member_of_the_recipes_own_unpacked_archive(self):
        # rec-python: the interpreter of the CPython archive it unpacks, edited (its curses libraries made weak)
        root = self.d / 'patches'; (root / 'py' / 'edits').mkdir(parents=True)
        exe = 'usr/local/hao/python/bin/python3.12'
        (root / 'py' / 'patch.json').write_text(json.dumps({'stage': 'recovery', 'applies': 'any', 'files': [
            {'path': 'usr/local/hao/python', 'tree': True, 'unpack': True, 'origin': {'kind': 'hao', 'row': 'python'},
             'source': '!python', 'install': {'owner': '0:0'}},
            {'path': exe, 'edits': 'edits/python3.12.json', 'install': {'mode': '0755', 'owner': '0:0'}}]}))
        (root / 'py' / 'edits' / 'python3.12.json').write_text(json.dumps({
            'format': 1, 'path': exe, 'origin': {'kind': 'hao', 'row': 'python'}, 'sign': None,
            'edits': [{'id': 'weak', 'kind': 'literal', 'at': '0x0', 'find': '70 79', 'replace': '50 59', 'reason': 'x'}]}))
        s = self.d / 'set.txt'; s.write_text('py\n')
        t = self.d / 'mbp92.json'; t.write_text(json.dumps({'model': 'MacBookPro9,2'}))
        led = L['build'](s, t, '25G342', root=root, layer_data=(OCLP, []))
        self.assertEqual((led[exe]['own_tree']['unpack'], led[exe]['chain'], led[exe]['problems']), (True, None, []))
        out = self.d / 'out'
        report = {r['path']: r for r in M['materialize'](led, root, self.sources, out, self.d / 'store',
                                                          lambda r: 'recovery', lambda p: 'installer', repo=self.d)}
        self.assertEqual(report['usr/local/hao/python']['declared_separately'], [exe])
        self.assertEqual(report[exe]['outcome'], 'made')
        self.assertEqual((out / 'recovery/files' / exe).read_bytes(), b'PY')
        m = json.loads((out / 'recovery/manifest.json').read_text())
        self.assertEqual((m['files'][exe]['mode'], m['files'][exe]['owner']), ('0755', '0:0'))
        self.assertIn('usr/local/hao/python/lib/os.py', m['files'])

    def test_a_ditto_cpio_gives_its_appledouble_attributes(self):
        T = 'Library/User Template/Non_localized/Library/'
        files, meta, dirs, links = self.sources.archive_tree(
            'template', T + 'Containers', 'user-template.cpio!' + T + 'Containers',
            {'owner': 'root:wheel', 'drop_xattrs': ['com.apple.provenance']}, ['com.apple.mail'])
        self.assertEqual(files, {T + 'Containers/com.apple.x/m.plist': b'plist'})     # Mail's left out, no ._ files
        self.assertEqual(sorted(dirs), [T + 'Containers', T + 'Containers/com.apple.x'])
        self.assertNotIn('xattrs', dirs[T + 'Containers'])                          # only provenance: dropped
        self.assertEqual(dirs[T + 'Containers/com.apple.x']['xattrs'], {
            'com.apple.FinderInfo': (bytes(8) + b'\x04' + bytes(23)).hex(),
            'com.apple.containermanager.identity': b'id'.hex()})
        self.assertEqual((dirs[T + 'Containers/com.apple.x']['mode'], dirs[T + 'Containers/com.apple.x']['owner'],
                          dirs[T + 'Containers/com.apple.x']['mtime']), ('0700', 'root:wheel', 11))
        self.assertEqual(meta[T + 'Containers/com.apple.x/m.plist']['mode'], '0600')
        self.assertEqual(links, {})

    def test_materialised_and_installed(self):
        root = self.d / 'patches'; (root / 'assets').mkdir(parents=True)
        (root / 'assets' / 'patch.json').write_text(json.dumps({'stage': 'post', 'applies': 'any', 'files': [
            {'path': 'System/Library/AssetsV2', 'tree': True, 'unpack': True,
             'origin': {'kind': 'hao', 'row': 'assets'}, 'source': 'assets.tar!System/Library/AssetsV2',
             'install': {'flags': ['restricted']}}]}))
        s = self.d / 'set.txt'; s.write_text('assets\n')
        t = self.d / 'mbp92.json'; t.write_text(json.dumps({'model': 'MacBookPro9,2'}))
        led = L['build'](s, t, '25G342', root=root, layer_data=(OCLP, []))
        out = self.d / 'out'
        report = {r['path']: r for r in M['materialize'](led, root, self.sources, out, self.d / 'store',
                                                          lambda r: 'base', lambda p: 'installer', repo=self.d)}
        r = report['System/Library/AssetsV2']
        self.assertEqual((r['outcome'], r['archive'], r['links']), ('made', True, ['System/Library/AssetsV2/a/latest']))
        m = json.loads((out / 'base/manifest.json').read_text())
        self.assertEqual(m['links']['System/Library/AssetsV2/a/latest']['target'], '/System/Library/AssetsV2/a/q')
        self.assertTrue(m['dirs']['System/Library/AssetsV2']['set'])
        # hao patch: files, folders and the link, owners and flags recorded (not root), xattrs where macOS sets them
        calls = []
        target = self.d / 'target'; (target / 'System/Library/AssetsV2').mkdir(parents=True)
        attrs = livepatch.Attributes(target, privileged=True, chown=lambda p, u, g: calls.append(('own', p.name, u)),
                                     chflags=lambda p, bits: calls.append(('flags', p.name, bits)))
        compressed = []
        real = livepatch.compress
        livepatch.compress = lambda p: compressed.append(Path(p).name) or []
        try:
            livepatch.apply([livepatch.load_overlay(out / 'base')], target, self.d / 'state', attributes=attrs,
                            mode='offline')
        finally:
            livepatch.compress = real
        self.assertEqual(os.readlink(target / 'System/Library/AssetsV2/a/latest'), '/System/Library/AssetsV2/a/q')
        self.assertEqual((target / 'System/Library/AssetsV2/a/x.plist').read_bytes(), b'x')
        self.assertEqual(len(compressed), 1)                        # x.plist was archived compressed: stored so
        self.assertIn(('flags', 'x.plist', 0x80000), calls)         # restricted; the compressed bit is never set
        self.assertIn(('own', 'a', 242), calls)
        if sys.platform == 'darwin':
            import subprocess
            q = subprocess.run(['xattr', '-p', 'com.apple.quarantine', str(target / 'System/Library/AssetsV2/a/q')],
                               capture_output=True, text=True)
            self.assertEqual(q.stdout.strip(), 'q;1')
        record = livepatch.revert(target, self.d / 'state', attributes=attrs)
        self.assertEqual(record['state'], 'reverted')
        self.assertFalse((target / 'System/Library/AssetsV2/a/latest').is_symlink())


class ShippedTarget(unittest.TestCase):
    def test_run_reads_the_targets_platform_data(self):
        spec = runpy.run_path(str(TOP / 'src/host-tools/edit-engine/src/spec.py'))
        for t in (TOP / 'pipeline/targets').glob('*.json'):
            data = spec['load_platform_data'](target=str(t))
            self.assertEqual(data, json.loads(t.read_text()).get('platform_data', {}), t.name)


if __name__ == '__main__':
    unittest.main()
