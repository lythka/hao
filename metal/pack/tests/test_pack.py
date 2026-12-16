"""pack.py on fixtures (no store, no Apple files): pins, build records, edits, the manifest and its check, and the
committed spec's shape. Run: python3.14 -I -B -m unittest discover -s metal/pack/tests"""
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('pack', HERE.parent / 'pack.py')
pack = importlib.util.module_from_spec(spec); spec.loader.exec_module(pack)
SPEC = json.loads((HERE.parent / 'gpu-hd4000-metal27.json').read_text())
SKL = json.loads((HERE.parent / 'gpu-skl-metal27.json').read_text())
HAVE_CLANG = sys.platform == 'darwin' and shutil.which('xcrun') is not None


def sha(data):
    return hashlib.sha256(data).hexdigest()


class Fixture(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.store = self.tmp / 'store'
        a = self.store / 'artifacts/a'
        (a / 'tree/sub').mkdir(parents=True)
        (a / 'tree/sub/f.txt').write_bytes(b'tree file')
        os.symlink('sub/f.txt', a / 'tree/link')
        (a / 'one.bin').write_bytes(b'one')
        self.m27 = self.tmp / 'm27'
        (self.m27 / 'root/usr/lib').mkdir(parents=True)
        (self.m27 / 'root/usr/lib/libX.dylib').write_bytes(b'shim')
        (self.m27 / 'build.json').write_text(json.dumps({'inputs': {'x86_64_cache_uuid': 'aa'}, 'files': ['usr/lib/libX.dylib']}))
        self.system = self.tmp / 'system'
        (self.system / 'System/Library/CoreServices').mkdir(parents=True)
        (self.system / 'System/Library/CoreServices/SystemVersion.plist').write_text(
            '<plist><dict><key>ProductBuildVersion</key>\n<string>27X1</string></dict></plist>')
        (self.system / 'System/lib.metallib').write_bytes(b'apple original')
        self.rep = self.tmp / 'rep'
        (self.rep / 'System').mkdir(parents=True)
        (self.rep / 'System/lib.metallib').write_bytes(b'repaired')
        (self.rep / 'SOURCES').write_text(f'{sha(b"apple original")}  System/lib.metallib\n')
        (self.rep / 'build.json').write_text(json.dumps({'system_build': '27X1'}))
        self.spec = {
            'format': 1, 'pack': 'p', 'builds': ['27X1'],
            'inputs': {'a': {'store': 'artifacts/a'},
                       'metal27': {'local': '--metal27', 'cache_uuid': {'27X1': 'aa'}},
                       'repairs': {'local': '--input repairs=DIR', 'replaces_system': True, 'required': False}},
            'files': [
                {'to': 'T', 'from': 'a:tree', 'tree': pack.tree_digest(a / 'tree')},
                {'to': 'usr/one.bin', 'from': 'a:one.bin', 'sha256': sha(b'one'), 'mode': '0755'},
                {'to': 'usr/lib/libX.dylib', 'from': 'metal27:root/usr/lib/libX.dylib', 'verify': 'build-record'},
                {'to': 'System/lib.metallib', 'from': 'repairs:System/lib.metallib', 'verify': 'build-record'},
                {'to': 'usr/opt.bin', 'from': 'a:one.bin', 'sha256': sha(b'one'), 'option': 'extra'},
            ]}
        self.specfile = self.tmp / 'spec.json'
        self.specfile.write_text(json.dumps(self.spec))

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def build(self, out='out', *extra, spec=None):
        if spec is not None:
            self.specfile.write_text(json.dumps(spec))
        return pack.main(['build', str(self.specfile), str(self.tmp / out), '--store', str(self.store), '--build', '27X1',
                          '--metal27', str(self.m27), *extra])

    def manifest(self, out='out'):
        return json.loads((self.tmp / out / 'p.manifest.json').read_text())


class Build(Fixture):
    def test_tree_files_links_and_manifest(self):
        self.assertEqual(self.build('out', '--system', str(self.system), '--input', f'repairs={self.rep}'), 0)
        tree = self.tmp / 'out/p'
        self.assertEqual(os.readlink(tree / 'T/link'), 'sub/f.txt')
        self.assertEqual((tree / 'System/lib.metallib').read_bytes(), b'repaired')
        self.assertEqual(oct((tree / 'usr/one.bin').stat().st_mode & 0o777), '0o755')
        self.assertFalse((tree / 'usr/opt.bin').exists())   # an option not asked for
        m = self.manifest()
        paths = {f['path']: f for f in m['files']}
        self.assertEqual(set(paths), {'T/link', 'T/sub/f.txt', 'usr/one.bin', 'usr/lib/libX.dylib', 'System/lib.metallib'})
        self.assertEqual(paths['T/link']['link'], 'sub/f.txt')
        self.assertEqual(paths['usr/one.bin']['source'], 'a:one.bin')
        self.assertEqual(pack.main(['check', str(self.tmp / 'out')]), 0)

    def test_option_and_omitted_optional_input(self):
        self.assertEqual(self.build('out', '--with', 'extra'), 0)
        self.assertTrue((self.tmp / 'out/p/usr/opt.bin').exists())
        self.assertEqual(self.manifest()['omitted'], [{'input': 'repairs', 'reason': 'no input for 27X1'}])

    def test_unknown_option_refused(self):
        self.assertEqual(self.build('out', '--with', 'extras'), 2)     # a misspelt option does not build the default
        self.assertFalse((self.tmp / 'out').exists())

    def test_pin_mismatch_refused_and_nothing_left(self):
        (self.store / 'artifacts/a/one.bin').write_bytes(b'two')
        self.assertEqual(self.build(), 2)
        self.assertFalse((self.tmp / 'out').exists())
        self.assertEqual([p for p in self.tmp.iterdir() if p.name.startswith('.pack-')], [])

    def test_tree_change_refused(self):
        (self.store / 'artifacts/a/tree/sub/new').write_bytes(b'x')
        self.assertEqual(self.build(), 2)

    def test_metal27_from_another_cache_refused(self):
        (self.m27 / 'build.json').write_text(json.dumps({'inputs': {'x86_64_cache_uuid': 'bb'}, 'files': []}))
        self.assertEqual(self.build(), 2)

    def test_every_local_cut_checked_by_its_cache_and_files(self):
        nat = self.tmp / 'nat'
        (nat / 'root/usr/lib').mkdir(parents=True)
        (nat / 'root/usr/lib/libN.dylib').write_bytes(b'native')
        spec = json.loads(json.dumps(self.spec))
        spec['inputs']['native'] = {'local': '--input native=DIR', 'cache_uuid': {'27X1': 'aa'}}
        spec['files'].append({'to': 'usr/lib/libN.dylib', 'from': 'native:root/usr/lib/libN.dylib', 'verify': 'build-record'})
        cases = (('aa', ['usr/lib/libN.dylib'], 0), ('bb', [], 2), ('aa', ['usr/lib/gone.dylib'], 2))
        for i, (uuid, files, want) in enumerate(cases):
            (nat / 'build.json').write_text(json.dumps({'inputs': {'x86_64_cache_uuid': uuid}, 'files': files}))
            with self.subTest(case=i):
                self.assertEqual(self.build(f'n{i}', '--input', f'native={nat}', spec=spec), want)

    def test_shim_without_the_donor_tables_refused(self):
        spec = json.loads(json.dumps(self.spec))
        spec['inputs']['metal27']['layout_donors'] = ['263.8']
        self.assertEqual(self.build('o1', spec=spec), 2)
        (self.m27 / 'build.json').write_text(json.dumps({'inputs': {'x86_64_cache_uuid': 'aa', 'layout_donors': ['306.3.5', '263.8']},
                                                         'files': ['usr/lib/libX.dylib']}))
        self.assertEqual(self.build('o2', spec=spec), 0)

    def test_repairs_need_the_system_they_replace(self):
        self.assertEqual(self.build('o1', '--input', f'repairs={self.rep}'), 2)          # no --system
        (self.system / 'System/lib.metallib').write_bytes(b'another build')
        self.assertEqual(self.build('o2', '--system', str(self.system), '--input', f'repairs={self.rep}'), 2)
        (self.system / 'System/lib.metallib').write_bytes(b'apple original')
        (self.rep / 'build.json').write_text(json.dumps({'system_build': '27X0'}))
        self.assertEqual(self.build('o3', '--system', str(self.system), '--input', f'repairs={self.rep}'), 2)

    def test_system_of_another_build_refused(self):
        (self.system / 'System/Library/CoreServices/SystemVersion.plist').write_text(
            '<plist><dict><key>ProductBuildVersion</key>\n<string>27X9</string></dict></plist>')
        self.assertEqual(self.build('out', '--system', str(self.system)), 2)

    def test_check_finds_changes(self):
        self.assertEqual(self.build(), 0)
        (self.tmp / 'out/p/usr/one.bin').write_bytes(b'changed')
        (self.tmp / 'out/p/extra').write_bytes(b'')
        self.assertEqual(pack.main(['check', str(self.tmp / 'out')]), 1)

    def test_bytes_edit_needs_one_match(self):
        s = dict(self.spec, files=self.spec['files'][:2] + [{'to': 'usr/one.bin', 'edit': 'bytes', 'find': b'o'.hex(), 'replace': b'0'.hex()},
                                                             {'to': 'usr/one.bin', 'edit': 'bytes', 'find': b'zz'.hex(), 'replace': b'yy'.hex()}])
        self.assertEqual(self.build(spec=s), 2)   # 'zz' is not there


@unittest.skipUnless(HAVE_CLANG, 'needs Xcode clang and codesign')
class WeakDylibs(Fixture):
    def test_weak_load_commands_and_signature(self):
        src = self.tmp / 'b.c'
        src.write_text('int f(void) { return 1; }\n')
        lib = self.store / 'artifacts/a/drv'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-bundle', '-Wl,-headerpad,0x400', str(src), '-o', str(lib)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', '-i', 'org.example.drv', str(lib)], check=True, capture_output=True)
        s = dict(self.spec, files=[{'to': 'drv', 'from': 'a:drv', 'sha256': sha(lib.read_bytes())},
                                   {'to': 'drv', 'edit': 'weak-dylibs', 'add': ['/usr/lib/libA.dylib', '/usr/lib/libB.dylib']}])
        self.assertEqual(self.build(spec=s), 0)
        out = self.tmp / 'out/p/drv'
        names = pack.dylib_names(out.read_bytes())
        self.assertEqual(names[-2:], [(pack.LC_LOAD_WEAK_DYLIB, '/usr/lib/libA.dylib'), (pack.LC_LOAD_WEAK_DYLIB, '/usr/lib/libB.dylib')])
        v = subprocess.run(['codesign', '--verify', '-v', str(out)], capture_output=True, text=True)
        self.assertEqual(v.returncode, 0, v.stderr)
        self.assertEqual(pack.signing_identifier(out), 'org.example.drv')
        # applied again, nothing is added twice
        data, added = pack.add_weak_dylibs(out.read_bytes(), ['/usr/lib/libA.dylib'])
        self.assertEqual(added, [])


def split(names):
    """A runtime.igil64.split with blocks NAMES (empty bodies)."""
    table = b''.join(n.encode() + b'\0' + struct.pack('<I', 0) for n in names)
    return struct.pack('<I', len(names)) + table


class Runtime(Fixture):
    """A pack with the compiler stand-in and OCLP's 3802 carries a runtime holding every helper the checkout
    generates; one without 3802 (27's own compiler only) needs none."""
    def with_runtime(self, names, with_3802=True):
        a = self.store / 'artifacts/a'
        (a / 'standin').write_bytes(b'standin')
        (a / 'runtime').write_bytes(split(names))
        spec = json.loads(json.dumps(self.spec))
        spec['files'] += [{'to': pack.STANDIN, 'from': 'a:standin', 'sha256': sha(b'standin')},
                          {'to': pack.RUNTIME, 'from': 'a:runtime', 'sha256': sha(split(names))}]
        if with_3802:
            spec['files'].append({'to': pack.COMPILER_3802, 'from': 'a:standin', 'sha256': sha(b'standin')})
        return spec

    def test_without_3802_no_runtime_is_needed(self):
        spec = self.with_runtime([], with_3802=False)
        spec['files'] = [e for e in spec['files'] if e['to'] != pack.RUNTIME]
        self.assertEqual(self.build('out', spec=spec), 0)
        self.assertNotIn('runtime', self.manifest())

    def test_runtime_with_every_helper(self):
        helpers = sorted(pack.generated_helpers())
        self.assertGreaterEqual(len(helpers), 1218)
        self.assertEqual(self.build('out', spec=self.with_runtime(['air_original_block'] + helpers)), 0)
        self.assertEqual(self.manifest()['runtime'], {'blocks': len(helpers) + 1, 'helpers': len(helpers)})

    def test_runtime_without_the_new_helpers_refused(self):
        helpers = sorted(pack.generated_helpers())
        self.assertEqual(self.build('out', spec=self.with_runtime(helpers[:40])), 2)
        self.assertFalse((self.tmp / 'out').exists())
        self.assertEqual([p for p in self.tmp.iterdir() if p.name.startswith('.pack-')], [])

    def test_runtime_read_like_the_standin(self):
        self.assertEqual(pack.runtime_blocks(split(['air_a', 'air_b_c'])), {'air_a', 'air_b_c'})
        with self.assertRaises(pack.Refused):
            pack.runtime_blocks(split(['air_a'])[:-2])


class Seeds(Fixture):
    """A reply seed goes in only when its key is the pack's: the build, the stand-ins' source stamp and template,
    and the compiler stack's digest measured on the pack's tree; otherwise it is left out with the reason."""
    STAMP, TEMPLATE = 'ab' * 32, b'\x00\x00\x00\x06add1\x00\x00'
    TO = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Resources/org.hao.metal27.replies'

    def seed(self, os_build='27X1', stamp=STAMP, template=TEMPLATE, stack=None, standin=None, metal=None,
             profile=None, key_format=3):
        a = self.store / 'artifacts/a'
        (a / 'standin').write_bytes(standin if standin is not None else b'code ' + self.STAMP.encode() + b'\0' + self.TEMPLATE)
        s = self.tmp / 'seed'
        (s / self.TO).mkdir(parents=True)
        (s / self.TO / 'entry').write_bytes(b'HAOREPL1')
        subprocess.run(['tar', '-cf', str(s / 'r.tar'), '-C', str(s), self.TO + '/entry'], check=True)
        empty = self.tmp / 'empty'
        empty.mkdir(exist_ok=True)
        digest = stack or pack.stack_identity(empty)['digest']   # the fixture holds none of the stack's files
        rs = pack.replyseed()
        key = {'format': key_format, 'os': os_build, 'translator': stamp, 'template_hex': template.hex(),
               'template_sha256': '11' * 32, 'switches': rs.SWITCHES, 'stack': digest,
               'apple': {'metal': metal, 'gpucompiler-32023-llvm': '22' * 16, 'gpucompiler-32023-impl': '33' * 16}}
        key['profile'] = profile or rs.profile_digest(dict(key, template_sha256=key['template_sha256']))
        (s / 'manifest.json').write_text(json.dumps({'key': key, 'stack': []}))
        spec = json.loads(json.dumps(self.spec))
        spec['inputs']['replies'] = {'local': '--input replies=DIR', 'required': False}
        spec['seeds'] = [{'input': 'replies', 'tar': 'r.tar', 'to': self.TO}]
        spec['files'] += [{'to': p, 'from': 'a:standin', 'sha256': sha((a / 'standin').read_bytes())} for p in pack.STANDINS]
        return spec

    def build_with(self, spec):
        return self.build('out', '--input', f'replies={self.tmp / "seed"}', spec=spec)

    def test_seed_with_the_packs_key_goes_in(self):
        self.assertEqual(self.build_with(self.seed()), 0)
        m = self.manifest()
        self.assertEqual([(s['input'], s['entries']) for s in m['seeds']], [('replies', 1)])
        self.assertTrue((self.tmp / 'out/p' / self.TO / 'entry').is_file())

    def omitted(self, spec):
        self.assertEqual(self.build_with(spec), 0)
        m = self.manifest()
        self.assertEqual(m['seeds'], [])
        self.assertFalse((self.tmp / 'out/p' / self.TO).exists())
        return [o['reason'] for o in m['omitted'] if o['input'] == 'replies']

    def test_seed_of_another_build_left_out(self):
        self.assertEqual(self.omitted(self.seed(os_build='27X0')), ['seed made for 27X0'])

    def test_seed_of_another_standin_left_out(self):
        reasons = self.omitted(self.seed(stamp='cd' * 32))
        self.assertEqual(len(reasons), 1)
        self.assertIn('another stand-in', reasons[0])

    def test_seed_with_another_template_left_out(self):
        reasons = self.omitted(self.seed(template=b'\x00\x00\x00\x06add2\x00\x00'))
        self.assertEqual(len(reasons), 1)
        self.assertIn('template', reasons[0])

    def test_seed_of_another_stack_left_out(self):
        reasons = self.omitted(self.seed(stack='00' * 32))
        self.assertEqual(len(reasons), 1)
        self.assertIn('compiler stack differs', reasons[0])

    def test_seed_for_another_metal27_left_out(self):
        """The key names the Metal the installed service loads: the pack's Metal27 (here none)."""
        reasons = self.omitted(self.seed(metal='0c' * 16))
        self.assertEqual(len(reasons), 1)
        self.assertIn('made for the Metal 0c0c', reasons[0])

    def test_seed_whose_profile_its_parts_do_not_give_left_out(self):
        self.assertIn('profile', self.omitted(self.seed(profile='44' * 32))[0])

    def test_seed_of_an_older_key_format_left_out(self):
        self.assertIn('key format 2', self.omitted(self.seed(key_format=2))[0])


class Provenance(Fixture):
    """check_provenance: a built input's files against its build record, and its declared sources (files of this
    checkout) against the record's digests or its commit; a mismatch refuses unless labelled a deliberate reuse."""
    SRC = 'metal/pack/README.md'

    def setUp(self):
        super().setUp()
        self.b = self.store / 'artifacts/b'
        self.b.mkdir(parents=True)
        (self.b / 'lib.dylib').write_bytes(b'built')
        self.here = sha((pack.REPO / self.SRC).read_bytes())

    def spec_with(self, record, **inp):
        (self.b / 'build.json').write_text(json.dumps(record))
        spec = json.loads(json.dumps(self.spec))
        spec['inputs']['b'] = dict({'store': 'artifacts/b', 'built': {'record': 'build.json', 'sources': [self.SRC]}}, **inp)
        spec['files'].append({'to': 'usr/lib/lib.dylib', 'from': 'b:lib.dylib', 'sha256': sha(b'built')})
        return spec

    def test_verified_by_digests(self):
        for path in (self.SRC, '/elsewhere/worktree/metal/pack/README.md', 'README.md'):   # three ways to name it
            with self.subTest(path):
                spec = self.spec_with({'outputs': {'lib.dylib': sha(b'built')}, 'sources': {path: self.here}})
                out = f'out-{len(path)}'
                self.assertEqual(self.build(out, spec=spec), 0)
                self.assertEqual(self.manifest(out)['provenance']['b'],
                                 {'record': 'build.json', 'commit': None, 'files': 1, 'sources': 1, 'sources_verified': 1,
                                  'status': 'verified'})

    def test_contents_differ_from_the_record_refused(self):
        spec = self.spec_with({'outputs': {'lib.dylib': sha(b'other')}, 'sources': {self.SRC: self.here}})
        self.assertEqual(self.build(spec=spec), 2)
        spec = self.spec_with({'outputs': {}, 'sources': {self.SRC: self.here}})     # not in the record at all
        self.assertEqual(self.build(spec=spec), 2)

    def test_source_changed_refused_unless_a_deliberate_reuse(self):
        rec = {'outputs': {'lib.dylib': sha(b'built')}, 'sources': {self.SRC: sha(b'older')}}
        self.assertEqual(self.build(spec=self.spec_with(rec)), 2)
        self.assertFalse((self.tmp / 'out').exists())
        self.assertEqual(self.build(spec=self.spec_with(rec, reuse='the known-good control')), 0)
        b = self.manifest()['provenance']['b']
        self.assertEqual((b['status'], b['reuse']), ('reused', 'the known-good control'))
        self.assertEqual(b['differs'], [f'source {self.SRC}: changed since the build'])

    def test_no_record_or_no_source_refused(self):
        spec = self.spec_with({})
        (self.b / 'build.json').unlink()
        self.assertEqual(self.build(spec=spec), 2)
        spec = self.spec_with({'outputs': {'lib.dylib': sha(b'built')}})               # no digest and no commit
        self.assertEqual(self.build(spec=spec), 2)

    def test_dirty_record_is_not_a_commit(self):
        spec = self.spec_with({'outputs': {'lib.dylib': sha(b'built')}, 'commit': 'HEAD', 'dirty': True})
        self.assertEqual(self.build(spec=spec), 2)

    @unittest.skipUnless(pack.git_unchanged('HEAD', [SRC]) is not None, 'no git checkout')
    def test_verified_by_commit(self):
        head = subprocess.run(['git', '-C', str(pack.REPO), 'rev-parse', 'HEAD'], capture_output=True, text=True).stdout.strip()
        if pack.git_unchanged(head, [self.SRC]):
            self.skipTest(f'{self.SRC} has changes in this checkout')
        spec = self.spec_with({'outputs': {'lib.dylib': sha(b'built')}, 'commit': head, 'dirty': False})
        self.assertEqual(self.build(spec=spec), 0)
        self.assertEqual(self.manifest()['provenance']['b']['sources_verified'], 1)

    def test_required_needs_every_input_declared(self):
        spec = self.spec_with({'outputs': {'lib.dylib': sha(b'built')}, 'sources': {self.SRC: self.here}})
        spec['provenance'] = 'required'
        self.assertEqual(self.build(spec=spec), 2)                 # 'a' and metal27 declare nothing
        spec['inputs']['a']['third_party'] = True
        spec['inputs']['metal27']['verified_by'] = 'check_metal27'
        self.assertEqual(self.build(spec=spec), 0)
        self.assertEqual(self.manifest()['provenance']['a'], {'status': 'third-party'})


class CommittedSpec(unittest.TestCase):
    def test_every_input_has_its_provenance(self):
        """Every input of the HD pack is third-party (pinned by sha256), checked elsewhere, or built with a record and
        declared sources; a reuse says why; argbuf and the framebuffer adapter are rebuilt from this checkout."""
        self.assertEqual(SPEC['provenance'], 'required')
        for name, inp in SPEC['inputs'].items():
            self.assertTrue(inp.get('third_party') or inp.get('verified_by') or inp.get('built', {}).get('sources'), name)
            if 'reuse' in inp:
                self.assertGreater(len(inp['reuse']), 40, name)
        self.assertEqual(sorted(n for n, i in SPEC['inputs'].items() if 'reuse' in i), ['compat', 'igil'])
        for rel in (s for i in SPEC['inputs'].values() for s in i.get('built', {}).get('sources', [])):
            self.assertTrue((pack.REPO / rel).exists(), rel)

    def test_every_entry_is_pinned_or_checked_by_its_build_record(self):
        for e in SPEC['files']:
            if 'edit' in e:
                continue
            self.assertTrue(e.get('tree') or e.get('sha256') or e.get('verify') == 'build-record', e['to'])
            self.assertIn(e['from'].split(':')[0], SPEC['inputs'])

    def test_builds_and_installer_entry(self):
        self.assertEqual(set(SPEC['builds']), {'26B131', '26C62'})
        self.assertEqual(set(SPEC['inputs']['metal27']['cache_uuid']), {'26B131', '26C62'})
        self.assertIn('gpu-hd4000', SPEC['installer']['conflicts'])
        self.assertIn('gpu-metal-native', SPEC['installer']['conflicts'])

    def test_replaces_oclp_metal_and_leaves_out_other_gpus(self):
        targets = [e['to'] for e in SPEC['files']]
        self.assertFalse([t for t in targets if 'MetalOld' in t or 'XPCServices/MTLCompilerService' in t or 'NVPTX' in t or 'nvptx' in t])
        self.assertIn('System/Library/Frameworks/Metal.framework/Versions/A/Metal', targets)
        # OCLP's 26.0 copies of 27's libraries are not shipped: the repaired 27 libraries are
        self.assertFalse([e for e in SPEC['files'] if e.get('from', '').startswith('oclp:26.0')])
        # nothing loads libhelloblur on this route (OCLP's wrapper did); it is not in the pack
        self.assertFalse([t for t in targets if 'helloblur' in t])

    def test_driver_weak_loads_are_in_the_pack(self):
        edit = next(e for e in SPEC['files'] if e.get('edit') == 'weak-dylibs')
        targets = {'/' + e['to'] for e in SPEC['files']}
        for d in edit['add']:
            self.assertIn(d, targets)


class SkylakeSpec(unittest.TestCase):
    """gpu-skl-metal27: OCLP's intel_skylake.py and monterey_opencl.py file set for macOS 26 and later (PatcherSupportPkg
    2.0.5), 27's Metal with the shim, OCLP's impostor replaced; no legacy compiler. The System's own MTLCompiler is left
    alone; option standin adds the stand-ins with 27's own MTLCompiler beside them (the native route)."""

    def test_every_entry_is_pinned_or_checked_by_its_build_record(self):
        for e in SKL['files']:
            self.assertTrue(e.get('tree') or e.get('sha256') or e.get('verify') == 'build-record', e['to'])
            self.assertIn(e['from'].split(':')[0], SKL['inputs'])
        self.assertEqual(set(SKL['builds']), {'26B131', '26C62'})
        for name in ('metal27', 'native'):
            self.assertEqual(SKL['inputs'][name]['cache_uuid'], SPEC['inputs']['metal27']['cache_uuid'])
        self.assertEqual(SKL['inputs']['metal27']['layout_donors'], ['263.8'])

    def test_oclps_skylake_file_set(self):
        src = {e['to']: e['from'] for e in SKL['files']}
        ext = 'System/Library/Extensions/'
        want = {'AppleIntelSKLGraphics.kext': '12.5-23.4', 'AppleIntelSKLGraphicsFramebuffer.kext': '12.5-23.4',
                'AppleIntelSKLGraphicsGLDriver.bundle': '12.5', 'AppleIntelSKLGraphicsMTLDriver.bundle': '12.5-25',
                'AppleIntelSKLGraphicsVADriver.bundle': '12.5', 'AppleIntelSKLGraphicsVAME.bundle': '12.5',
                'AppleIntelGraphicsShared.bundle': '12.5'}
        for name, payload in want.items():
            self.assertEqual(src[ext + name], f'psp:{payload}/{ext}{name}')
        for sub in ('Libraries', 'Resources'):
            rel = f'System/Library/Frameworks/OpenCL.framework/Versions/A/{sub}'
            self.assertEqual(src[rel], f'psp:12.5/{rel}')

    def test_impostor_replaced_after_the_driver_tree(self):
        order = [e['to'] for e in SKL['files']]
        imp = 'System/Library/Extensions/AppleIntelSKLGraphicsMTLDriver.bundle/Contents/MacOS/impostor.dylib'
        drv = 'System/Library/Extensions/AppleIntelSKLGraphicsMTLDriver.bundle'
        self.assertGreater(order.index(imp), order.index(drv))
        self.assertTrue(next(e for e in SKL['files'] if e['to'] == imp)['from'].startswith('native:'))

    def test_27s_own_compiler_untouched_unless_the_standin_option(self):
        targets = {e['to'] for e in SKL['files']}
        option = {e['to']: e.get('option') for e in SKL['files']}
        for v in (32023, 32024):
            for t in (f'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/{v}/Libraries/MTLCompilerOS.dylib',
                      f'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/{v}/MTLCompiler'):
                self.assertEqual(option[t], 'standin', t)
        self.assertEqual({t for t, o in option.items() if 'MTLCompiler.framework' in t and o != 'standin'}, set())
        self.assertEqual({o for o in option.values() if o}, {'standin'})
        self.assertFalse([t for t in targets if '/Versions/3802' in t or '/Versions/31001' in t or 'MetalOld' in t])
        self.assertIn('System/Library/Frameworks/Metal.framework/Versions/A/Metal', targets)
        self.assertNotIn(pack.RUNTIME, targets)

    def test_installer_entry(self):
        i = SKL['installer']
        self.assertEqual((i['id'], i['category'], i['default_enabled']), ('gpu-skl-metal27', 'hardware', False))
        self.assertEqual(set(i['conflicts']), {'gpu-hd4000', 'gpu-hd4000-metal27', 'gpu-metal-native'})


if __name__ == '__main__':
    unittest.main()
