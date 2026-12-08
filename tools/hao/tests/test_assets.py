"""hao assets (make, check) and build-image --assets / --export; fixtures only, the real rows' enumeration is
replaced, nothing reads the store."""
import contextlib
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'src'))
import assets as ASSETS   # noqa: E402
import builder as BUILD   # noqa: E402
import console_ui as CON     # noqa: E402


def fake_rows(*_):
    return [('a_file', Path('/lock'), 'f' * 64, 'store/artifacts/a/a.dylib'),
            ('a_folder', Path('/lock'), '-', 'store/artifacts/b'),
            ('tracked', Path('/lock'), 'e' * 64, 'patches/x/src/tool.py'),
            ('unnamed', None, None, None)]


class Assets(unittest.TestCase):
    def store(self, root):
        s = root / 'store'
        (s / 'artifacts/a').mkdir(parents=True); (s / 'artifacts/a/a.dylib').write_bytes(b'x')
        (s / 'artifacts/b').mkdir(); (s / 'artifacts/b/inside').write_text('y')
        for tool in ASSETS.TOOLS:
            (s / tool).mkdir(parents=True); (s / tool / 'marker').write_text(tool)
        return s

    def test_in_store(self):
        self.assertEqual(Path('artifacts/a'), ASSETS.in_store('store/artifacts/a'))
        self.assertIsNone(ASSETS.in_store('patches/x/src/tool.py'))
        self.assertIsNone(ASSETS.in_store('store'))

    def test_make_clones_rows_and_tools_below_store(self):
        with tempfile.TemporaryDirectory() as d, mock.patch.object(ASSETS, 'rows', fake_rows):
            root = Path(d); store = self.store(root); dest = root / 'assets'
            made = ASSETS.make(dest, 'assembly.json', store)
            self.assertEqual(b'x', (dest / 'artifacts/a/a.dylib').read_bytes())
            self.assertEqual('y', (dest / 'artifacts/b/inside').read_text())
            for tool in ASSETS.TOOLS:
                self.assertTrue((dest / tool / 'marker').is_file(), tool)
            self.assertEqual({'a_file', 'a_folder', 'builder'}, {w for w, _ in made})
            with self.assertRaises(ValueError):
                ASSETS.make(dest, 'assembly.json', store)   # not empty

    def test_check_names_missing_rows_tools_and_wrong_hashes(self):
        with tempfile.TemporaryDirectory() as d, mock.patch.object(ASSETS, 'rows', fake_rows):
            store = self.store(Path(d))
            (store / 'artifacts/b/inside').unlink(); (store / 'artifacts/b').rmdir()
            (store / 'vm/base/marker').unlink(); (store / 'vm/base').rmdir()

            def path(folder, name):
                raise SystemExit('%s: wrong sha256' % name)
            lock = {'path': path, 'row_hash': lambda folder, name, p: '0' * 64}
            with mock.patch.object(ASSETS, '_lock', return_value=lock):
                problems = ASSETS.check('assembly.json', store)
            self.assertIn('a_folder: missing (artifacts/b)', problems)
            self.assertIn('builder: missing vm/base', problems)
            self.assertIn('unnamed: no input row names it', problems)
            self.assertIn('a_file: artifacts/a/a.dylib is not %s' % ('f' * 64), problems)
            self.assertIn('tracked: tracked: wrong sha256', problems)   # a checkout file: lock.py where it is


def console():
    out = io.StringIO()
    return CON.Console('steps', out=out, ask=lambda q: ''), out


class BuildImageAssets(unittest.TestCase):
    def test_links_a_fresh_clones_store_and_checks_it(self):
        with tempfile.TemporaryDirectory() as d:
            top = Path(d) / 'clone'; top.mkdir(); folder = Path(d) / 'assets'; folder.mkdir()
            c, _ = console()
            a = mock.Mock(assets=str(folder))
            with mock.patch.object(BUILD, 'TOP', top), mock.patch.object(BUILD.ASSETS, 'check', return_value=[]):
                BUILD.use_assets(a, c, 'assembly.json')
            self.assertTrue((top / 'store').is_symlink())
            self.assertEqual(folder.resolve(), (top / 'store').resolve())

    def test_refuses_another_store_and_missing_inputs(self):
        with tempfile.TemporaryDirectory() as d:
            top = Path(d) / 'clone'; top.mkdir(); folder = Path(d) / 'assets'; folder.mkdir()
            other = Path(d) / 'other'; other.mkdir(); (top / 'store').symlink_to(other)
            c, _ = console()
            with mock.patch.object(BUILD, 'TOP', top), self.assertRaises(CON.Stopped) as x:
                BUILD.use_assets(mock.Mock(assets=str(folder)), c, 'assembly.json')
            self.assertIn('already has a store', x.exception.what)
            (top / 'store').unlink()
            with mock.patch.object(BUILD, 'TOP', top), \
                    mock.patch.object(BUILD.ASSETS, 'check', return_value=['kdk: missing (inputs/kdk)']), \
                    self.assertRaises(CON.Stopped) as x:
                BUILD.use_assets(mock.Mock(assets=str(folder)), c, 'assembly.json')
            self.assertIn('1 inputs are missing', x.exception.what)

    def test_export_runs_ssdimg_export(self):
        c, _ = console()
        ran = []
        BUILD.export_image(mock.Mock(export='/tmp/x.img'), c, Path('/repo'), run=lambda cmd: ran.append(cmd) or 0)
        self.assertEqual(['-C', '/repo', 'export', str(Path('/tmp/x.img').resolve())], ran[0][1:])
        self.assertTrue(ran[0][0].endswith('tools/bin/ssdimg'))


class FakeHost:
    def __init__(self, uid=0, csr=0x803, args='amfi_get_out_of_my_way=1'):
        self.uid, self.csr, self.args = uid, csr, args

    def euid(self):
        return self.uid

    def csr_config(self):
        return self.csr

    def run(self, argv, check=True, timeout=120):
        import subprocess
        return subprocess.CompletedProcess(argv, 0, ('boot-args\t%s\n' % self.args).encode(), b'')


class BuildImageHere(unittest.TestCase):
    def test_stages_assembles_into_an_image_file_and_collects(self):
        with tempfile.TemporaryDirectory() as d:
            out = Path(d) / 'Desktop' / 'macOS.img'
            ran = []

            def run(cmd):
                cmd = [str(x) for x in cmd]; ran.append(cmd)
                if '--stage-kit' in cmd:
                    (Path(cmd[cmd.index('--work') + 1]) / 'share').mkdir(parents=True)
                if cmd[0] == 'sh':
                    local = Path(cmd[3]); local.mkdir(parents=True); (local / 'target.img').write_bytes(b'img')
                if cmd[0] == 'mv':
                    os.replace(cmd[1], cmd[2])
                return 0
            c, out_text = console()
            a = mock.Mock(out=str(out), work=d + '/work')
            path = os.environ.get('PATH')
            try:
                self.assertEqual(0, BUILD.build_image_here(a, c, FakeHost(), Path('a.json'), {}, run=run))
            finally:
                os.environ['PATH'] = path
            stage, assemble, collect, move = ran
            self.assertIn('--stage-kit', stage)
            self.assertEqual(['sh'], assemble[:1]); self.assertEqual(4, len(assemble))   # image target: no --disk
            self.assertIn('--collect-kit', collect)
            self.assertEqual(b'img', out.read_bytes())
            self.assertIn('image built', out_text.getvalue())

    def test_refuses_an_everyday_mac_and_an_existing_file(self):
        with tempfile.TemporaryDirectory() as d:
            ran = []
            for host, why in ((FakeHost(uid=501), 'root'), (FakeHost(csr=0), 'filesystem protection'),
                              (FakeHost(args='-v'), 'AMFI')):
                c, _ = console()
                with self.assertRaises(CON.Stopped) as x:
                    BUILD.build_image_here(mock.Mock(out=d + '/new.img', work=None), c, host, Path('a.json'), {},
                                           run=ran.append)
                self.assertIn(why, x.exception.what)
            (Path(d) / 'old.img').write_bytes(b'')
            with self.assertRaises(CON.Stopped):
                BUILD.build_image_here(mock.Mock(out=d + '/old.img', work=None), console()[0], FakeHost(),
                                       Path('a.json'), {}, run=ran.append)
            self.assertEqual([], ran)


class BuildImageBundle(unittest.TestCase):
    def test_root_only_leaves_the_finish_to_the_target_and_bundles_the_image(self):
        with tempfile.TemporaryDirectory() as d:
            out = Path(d) / 'images' / 'macOS-27-MacBookPro9.2'
            ran, envs = [], []

            def run(cmd, env=None):
                cmd = [str(x) for x in cmd]; ran.append(cmd); envs.append(env)
                if '--stage-kit' in cmd:
                    (Path(cmd[cmd.index('--work') + 1]) / 'share').mkdir(parents=True)
                if cmd[0] == 'sh':
                    local = Path(cmd[3]); (local / 'work').mkdir(parents=True); (local / 'target.img').write_bytes(b'img')
                    (local / 'work/build.json').write_text(json.dumps(dict(finish=dict(   # golden-image.py's record
                        kinds=['firmlinks', 'snapshot'], system_volume='0A1B2C3D-0000-4000-8000-00000000000B',
                        firmlinks=[['/Users', 'Users']]))))
                if cmd[0] == 'rm':
                    os.unlink(cmd[-1])
                return 0
            c, out_text = console()
            # an everyday macOS: SIP and AMFI on, root through sudo
            a = mock.Mock(out=str(out), work=d + '/work', bundle=True, model='MacBookPro9,2')
            path = os.environ.get('PATH')
            try:
                self.assertEqual(0, BUILD.build_image_here(a, c, FakeHost(csr=0, args='-v'), Path('a.json'), {}, run=run))
            finally:
                os.environ['PATH'] = path
            stage, assemble, collect, bundle, remove = ran
            self.assertEqual(['--finish', 'firmlinks,snapshot'], assemble[4:])
            self.assertEqual(4 + 2, len(assemble))                        # still the image target: no --disk
            local = Path(assemble[3])
            self.assertEqual([BUILD.sys.executable, '-I', '-B', '-c', BUILD.SSDIMG[0], BUILD.SSDIMG[1], 'bundle',
                              str(out.resolve()), '--image', str(local / 'target.img'), '--finish',
                              str(local / 'finish.json'), '--name', out.name, '--model', 'MacBookPro9,2'], bundle)
            # the one finish manifest (waydown.py): read back as the target reads it
            m = json.loads((local / 'finish.json').read_text())
            self.assertEqual([], BUILD.WD.problems(m))
            self.assertEqual('MacBookPro9,2', m['model'])
            self.assertEqual(dict(volume='0A1B2C3D-0000-4000-8000-00000000000B', firmlinks=[['/Users', 'Users']],
                                  snapshot=True), m['system'])
            self.assertEqual(['rm', '-f', str(local / 'target.img')], remove)
            self.assertIn('image bundle made', out_text.getvalue())

    def test_refuses_without_root_or_with_a_name_the_server_cannot_offer(self):
        with tempfile.TemporaryDirectory() as d:
            ran = []
            for out, host, why in ((d + '/ok', FakeHost(uid=501), 'root'), (d + '/has space', FakeHost(), 'letters')):
                with self.assertRaises(CON.Stopped) as x:
                    BUILD.build_image_here(mock.Mock(out=out, work=None, bundle=True), console()[0], host,
                                           Path('a.json'), {}, run=ran.append)
                self.assertIn(why, x.exception.what)
            self.assertEqual([], ran)


class FakeAuthorization:
    """admin.Authorization without sudo: what was asked and checked."""
    def __init__(self, given=True):
        self.asked, self.checked, self.given = [], 0, given

    def authorize(self, prompt):
        self.asked.append(prompt)
        if not self.given:
            raise CON.Stopped('Administrator authorization was not given.')

    def check(self):
        self.checked += 1


class BuildImageAsUser(unittest.TestCase):
    """create-installer's privilege model: hao runs as the user (`curl | sh`), asks the password once (admin.py) and
    runs its root step, the assembly, through sudo -n."""
    def build(self, d, authorization, host):
        out = Path(d) / 'images' / 'macOS27-26B131-mbp92'
        ran = []

        def run(cmd, env=None):
            cmd = [str(x) for x in cmd]; ran.append(cmd)
            if '--stage-kit' in cmd:
                (Path(cmd[cmd.index('--work') + 1]) / 'share').mkdir(parents=True)
            if 'golden-assemble.sh' in ' '.join(cmd):
                local = Path(cmd[cmd.index('sh') + 3]); (local / 'work').mkdir(parents=True)
                (local / 'target.img').write_bytes(b'img')
            if cmd[0] == 'rm':
                os.unlink(cmd[-1])
            return 0
        c, _ = console()
        if authorization is not None:
            c.authorization = authorization
        a = mock.Mock(out=str(out), work=d + '/work', bundle=True, model='MacBookPro9,2', deliver='none')
        path = os.environ.get('PATH')
        try:
            BUILD.build_image_here(a, c, host, Path('a.json'), {}, run=run)
        finally:
            os.environ['PATH'] = path
        return ran

    def test_the_assembly_runs_through_sudo_on_the_password_asked_once(self):
        with tempfile.TemporaryDirectory() as d:
            auth = FakeAuthorization()
            ran = self.build(d, auth, FakeHost(uid=501, csr=0, args='-v'))      # an everyday macOS, as the user
            stage, assemble, chown, collect, bundle, remove = ran
            self.assertEqual(['sudo', '-n', 'sh'], assemble[:3])
            self.assertTrue(assemble[3].endswith('golden-assemble.sh'))
            self.assertEqual(['--finish', 'firmlinks,snapshot'], assemble[-2:])  # SIP on: the target finishes
            local = Path(assemble[5])
            self.assertEqual(['sudo', '-n', '/usr/sbin/chown', '%d:%d' % (os.getuid(), os.getgid()), str(local),
                              str(local / 'target.img')], chown)
            for step in (stage, collect, bundle, remove):                       # everything else as the user
                self.assertNotEqual('sudo', step[0])
            self.assertEqual([BUILD.ADMIN_PROMPT], sorted(set(auth.asked)))
            self.assertEqual(1, auth.checked)

    def test_as_root_nothing_is_asked_and_without_authorization_a_user_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            auth = FakeAuthorization()
            ran = self.build(d + '/root', auth, FakeHost(csr=0, args='-v'))
            self.assertEqual('sh', ran[1][0])
            self.assertEqual([], auth.asked)
            self.assertFalse(any('chown' in ' '.join(cmd) for cmd in ran))
        with tempfile.TemporaryDirectory() as d, self.assertRaises(CON.Stopped) as x:
            self.build(d, None, FakeHost(uid=501, csr=0, args='-v'))
        self.assertIn('not running as root', x.exception.what)

    def test_a_password_not_given_stops_before_anything_is_assembled(self):
        with tempfile.TemporaryDirectory() as d, self.assertRaises(CON.Stopped) as x:
            self.build(d, FakeAuthorization(given=False), FakeHost(uid=501, csr=0, args='-v'))
        self.assertIn('authorization', x.exception.what)

    def test_the_user_path_asks_first_and_the_command_holds_an_authorization(self):
        c, _ = console()
        auth = FakeAuthorization()
        c.authorization = auth
        BUILD.ask_admin(c, FakeHost(uid=501))
        self.assertEqual([BUILD.ADMIN_PROMPT], auth.asked)
        BUILD.ask_admin(c, FakeHost())                                         # root: nothing to ask
        self.assertEqual(1, len(auth.asked))
        seen = []
        with mock.patch.object(BUILD, '_build_image', lambda a, c, *x: seen.append(c.authorization) or 0):
            self.assertEqual(0, BUILD.build_image(mock.Mock(), c))
        import admin
        self.assertIsInstance(seen[0], admin.Authorization)


class BuildImageAsks(unittest.TestCase):
    def ask(self, answers, **kw):
        import io
        c, out = console()
        replies = iter(answers)
        c.ask = lambda prompt: next(replies)
        a = mock.Mock(target=None, model=None, profile=None, to=None, **kw)
        return BUILD.ask_image(a, c, FakeHost(), volumes=[('Ext  (Samsung T7)', Path('/Volumes/Ext'))]), out

    def test_patch_set_first_then_where_the_bundle_goes(self):
        a, out = self.ask(['1', '2'])
        self.assertEqual(('MacBookPro9,2', 'mbp92'), (a.model, a.target_name))
        self.assertEqual(Path('/Volumes/Ext').resolve(), a.to)
        text = out.getvalue()
        self.assertLess(text.index('Which patch set?'), text.index('Where should the image go?'))
        a, _ = self.ask(['2', ''])
        self.assertEqual(('generic', 'generic'), (a.profile, a.target_name))
        self.assertEqual(BUILD.HOME_IMAGES.resolve(), a.to)

    def test_the_installers_drive_is_offered_on_the_installer(self):
        with mock.patch.dict(os.environ, HAO_STICK='/Volumes/HAO'):
            a, out = self.ask(['1', '3'])
        self.assertEqual(Path('/Volumes/HAO').resolve(), a.to)
        self.assertIn("the installer's own drive", out.getvalue())

    def test_given_answers_ask_nothing_and_name_the_bundle_for_the_server(self):
        c, out = console()
        c.ask = lambda prompt: self.fail('asked ' + prompt)
        a = BUILD.ask_image(mock.Mock(target='mbp92', model=None, profile=None, to='/Volumes/HAO'), c, FakeHost())
        self.assertEqual(Path('/Volumes/HAO').resolve(), a.to)
        name = BUILD.bundle_name('mbp92', '26B131')
        self.assertRegex(name, BUILD.BUNDLE_NAME)
        self.assertEqual({'mbp92'}, BUILD.NETBOOT_TARGETS)          # generic never gets NetBoot

    def test_a_given_name_names_the_bundle_by_the_servers_rule(self):
        self.assertIsNone(BUILD.given_bundle_name(mock.Mock(image_name=None)))
        self.assertIsNone(BUILD.given_bundle_name(mock.Mock()))                 # not given (a Mock attribute)
        for name in ('dev-MacBookPro9.2-26B131', 'standard-MacBookPro9.2-26B131.new', 'a,b+c_d'):
            self.assertEqual(name, BUILD.given_bundle_name(mock.Mock(image_name=name)))
        for name in ('', '-x', 'has space', 'a/b', 'x' * 101):
            with self.assertRaises(BUILD.Stopped) as x:
                BUILD.given_bundle_name(mock.Mock(image_name=name))
            self.assertEqual(2, x.exception.code)

    def test_the_installers_recovery_leaves_nothing_to_the_finish(self):
        with tempfile.TemporaryDirectory() as d:
            ran = []

            def run(cmd, env=None):
                cmd = [str(x) for x in cmd]; ran.append(cmd)
                if '--stage-kit' in cmd:
                    (Path(cmd[cmd.index('--work') + 1]) / 'share').mkdir(parents=True)
                if cmd[0] == 'sh':
                    local = Path(cmd[3]); (local / 'work').mkdir(parents=True); (local / 'target.img').write_bytes(b'i')
                return 0
            path = os.environ.get('PATH')
            try:
                a = mock.Mock(out=d + '/b', work=d + '/work', bundle=True, model='MacBookPro9,2', target_name='mbp92')
                BUILD.build_image_here(a, console()[0], FakeHost(), Path('a.json'), {}, run=run)   # SIP and AMFI relaxed
            finally:
                os.environ['PATH'] = path
            assemble = next(x for x in ran if x[0] == 'sh')
            self.assertNotIn('--finish', assemble)
            self.assertIn('--finish', next(x for x in ran if 'bundle' in x))   # the manifest, without a "system"
            self.assertNotIn('system', json.loads((Path(assemble[3]) / 'finish.json').read_text()))


class NetbootDelivery(unittest.TestCase):
    def test_the_9_2_bundle_is_served_by_create_installer_netboot(self):
        with tempfile.TemporaryDirectory() as d:
            ran = []
            c, out = console()
            a = mock.Mock(target_name='mbp92', deliver='netboot', model='MacBookPro9,2')
            local = Path(d) / 'local'; (local / 'work').mkdir(parents=True); (local / 'target.img').write_bytes(b'i')
            BUILD.bundle_image(a, c, local, Path(d) / 'macOS27-26B131-mbp92', run=lambda cmd, env=None: ran.append(
                [str(x) for x in cmd]) or 0)
            self.assertEqual(['create-installer', '--netboot', '--bundle', str(Path(d) / 'macOS27-26B131-mbp92')],
                             ran[-1][3:])
            self.assertTrue(ran[-1][2].endswith('tools/hao/hao'))

    def test_generic_and_the_installer_never_serve(self):
        c, _ = console()
        self.assertFalse(BUILD.deliver_netboot(mock.Mock(target_name='generic', deliver=None), c))
        with self.assertRaises(CON.Stopped):
            BUILD.deliver_netboot(mock.Mock(target_name='generic', deliver='netboot'), c)
        with mock.patch.dict(os.environ, HAO_STICK='/Volumes/HAO'):
            self.assertFalse(BUILD.deliver_netboot(mock.Mock(target_name='mbp92', deliver=None), c))
        self.assertFalse(BUILD.deliver_netboot(mock.Mock(target_name='mbp92', deliver='none'), c))


class InputsFromAServer(unittest.TestCase):
    def test_an_indexed_folder_is_fetched_checked_and_kept(self):
        with tempfile.TemporaryDirectory() as d:
            src, dest = Path(d) / 'served', Path(d) / 'Ext' / 'hao-inputs'
            (src / 'kdk/KDK.kdk').mkdir(parents=True)
            (src / 'kdk/KDK.kdk/kernel').write_bytes(b'k' * 3000)
            (src / 'inputs/a b.dmg').parent.mkdir()
            (src / 'inputs/a b.dmg').write_bytes(b'dmg')
            (src / 'inputs/latest').symlink_to('a b.dmg')
            listing = ASSETS.index(src)
            self.assertEqual(['inputs/a b.dmg', 'kdk/KDK.kdk/kernel'], [f['path'] for f in listing['files']])
            url = (src.as_uri())
            self.assertEqual(2, ASSETS.fetch(url, dest))
            self.assertEqual(b'k' * 3000, (dest / 'kdk/KDK.kdk/kernel').read_bytes())
            self.assertEqual('a b.dmg', os.readlink(dest / 'inputs/latest'))
            seen = []
            ASSETS.fetch(url, dest, on_file=seen.append)              # again: everything already there is kept
            self.assertEqual([], seen)
            (src / 'inputs/a b.dmg').write_bytes(b'other')             # the served file is not the indexed one
            (dest / 'inputs/a b.dmg').unlink()
            with self.assertRaises(ValueError):
                ASSETS.fetch(url, dest)
            self.assertFalse((dest / 'inputs/a b.dmg').exists())

    def test_an_index_cannot_write_outside_the_folder(self):
        with tempfile.TemporaryDirectory() as d:
            src = Path(d) / 'served'; src.mkdir()
            (src / ASSETS.INDEX).write_text(json.dumps(dict(format=1, files=[dict(path='../x', size=0, sha256='0')])))
            with self.assertRaises(ValueError):
                ASSETS.fetch(src.as_uri(), Path(d) / 'dest')

    def test_build_image_takes_a_folder_or_a_server(self):
        c, _ = console()
        a = mock.Mock(inputs_from='/Volumes/Ext/assets', to=Path('/Volumes/Ext'))
        BUILD.inputs_from(a, c, fetch=lambda *x: self.fail('a folder is not fetched'))
        self.assertEqual('/Volumes/Ext/assets', a.assets)
        got = []
        a = mock.Mock(inputs_from='http://10.0.0.1:8080/assets', to=Path('/Volumes/Ext'))
        BUILD.inputs_from(a, c, fetch=lambda src, dest: got.append((src, dest)) or 5)
        self.assertEqual([('http://10.0.0.1:8080/assets', Path('/Volumes/Ext/hao-inputs'))], got)
        self.assertEqual('/Volumes/Ext/hao-inputs', a.assets)
        with self.assertRaises(CON.Stopped):
            BUILD.inputs_from(mock.Mock(inputs_from='http://x/a', to=Path('/t')), c,
                              fetch=lambda *x: (_ for _ in ()).throw(OSError('refused')))


class InputsFromTheRelease(unittest.TestCase):
    """build-image from a release download (no checkout, no --inputs-from): create-installer's own steps."""
    RELEASE = dict(release='v0.0.0-test', assembly='mbp92-x',
                   downloads=[dict(row='kdk', name='KDK.dmg', url='https://example.invalid/KDK.dmg', size=3,
                                   sha256='a' * 64)],
                   assets=[dict(row='fl', file='fl', url='https://example.invalid/hao.tar', size=2, sha256='b' * 64)],
                   made_on_mac=[dict(row='darwin27_kernel', producer='src/kernel/foundation/kernel-foundation kernel'),
                                dict(row='tahoe_kmutil', from_row='tahoe_donors')])

    def acquire(self, fetched):
        class Failed(Exception):
            pass
        rows = [dict(name='KDK.dmg', size=3, kind='download'), dict(name='fl', size=2, kind='asset')]
        return {'load': lambda path, **kw: rows, 'fetch': lambda rows, cache, on_event: fetched.append((rows, cache)),
                'final_path': lambda cache, r: Path(cache) / r['name'], 'AcquireError': Failed}

    def run_inputs(self, d, to, dry_run=False):
        import installer as INST
        top = Path(d) / 'kit'; (top / 'tools/hao').mkdir(parents=True)
        release = top / 'tools/hao/release.json'; release.write_text(json.dumps(self.RELEASE))
        os.chmod(d, 0o755)
        a = mock.Mock(to=to, dry_run=dry_run, cache=None, work=str(to / 'hao-build-1'), image_profile=None)
        out = io.StringIO()
        c = CON.Console('files', out=out, ask=lambda q: '')
        fetched, ran = [], []
        with mock.patch.object(INST, 'TOP', top):
            path, rel = BUILD.user_release(mock.Mock(inputs_from=None, assets=None, release=str(release)))
            BUILD.release_inputs(a, c, path, rel, self.acquire(fetched),
                                 run=lambda cmd, env=None: ran.append([str(x) for x in cmd]) or 0)
        return fetched, ran, out.getvalue()

    def test_a_release_download_fetches_then_makes_the_rest_on_this_mac(self):
        with tempfile.TemporaryDirectory() as d:
            to = Path(d) / 'Ext'
            fetched, ran, text = self.run_inputs(d, to)
            self.assertEqual(to / 'hao-downloads', fetched[0][1])           # a drive keeps the downloads
            self.assertEqual(['place', 'make-on-mac', 'place'], [Path(cmd[2]).name for cmd in ran])
            make = ran[1]
            self.assertEqual(str(to / 'hao-build-1' / 'userspace'), make[make.index('--userspace-on') + 1])
            self.assertIn('2 made on this Mac', text)

    def test_this_macs_disk_keeps_the_userspace_in_the_store_and_a_dry_run_fetches_nothing(self):
        with tempfile.TemporaryDirectory() as d, mock.patch.object(BUILD, 'HOME_IMAGES', Path(d) / 'hao-images'):
            fetched, ran, _ = self.run_inputs(d, Path(d) / 'hao-images')
            self.assertEqual(BUILD.BUILDS.parent, fetched[0][1])
            self.assertNotIn('--userspace-on', ran[1])
            fetched, ran, text = self.run_inputs(d + '/again', Path(d) / 'hao-images', dry_run=True)
            self.assertEqual(([], []), (fetched, ran))
            self.assertIn('darwin27_kernel', text)
            self.assertIn('from tahoe_donors', text)

    def test_a_checkout_or_named_inputs_take_nothing_from_a_release(self):
        self.assertEqual((None, None), BUILD.user_release(mock.Mock(inputs_from=None, assets=None, release=None)))
        self.assertEqual((None, None), BUILD.user_release(mock.Mock(inputs_from='http://x/a', assets=None,
                                                                    release='release.json')))
        self.assertEqual((None, None), BUILD.user_release(mock.Mock(inputs_from=None, assets='/Volumes/A',
                                                                    release='release.json')))


class OclpSource(unittest.TestCase):
    def test_oclp_source_is_the_pinned_row_and_here_needs_no_vm(self):
        # a Mac without git builds from the oclp_source row (its hash checked like every row), not an unpinned archive
        self.assertIn('oclp_source', ASSETS.FIXED)
        self.assertFalse(hasattr(ASSETS, 'oclp_archive'))
        with tempfile.TemporaryDirectory() as d:
            store = Path(d)
            (store / 'oclp-source').mkdir()                  # the old unpinned archive is not looked at
            (store / 'oclp-source/abc123.tar').write_bytes(b'')
            asm = store / 'a.json'; asm.write_text('{"oclp": "abc123"}')
            with mock.patch.object(ASSETS, 'rows', lambda *_: []):
                self.assertEqual([], ASSETS.check(asm, store, here=True))
                self.assertEqual(len(ASSETS.TOOLS), len(ASSETS.check(asm, store)))   # the VM build wants the VM


class GitLess(unittest.TestCase):
    def test_rows_need_no_git_when_the_assets_folder_holds_oclps_repository(self):
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / 'oclp').mkdir()
            asm = sorted((ASSETS.TOP / 'pipeline/assemblies').glob('*.json'))[0]
            with mock.patch.object(ASSETS, 'oclp_psp', side_effect=FileNotFoundError('git')):
                names = [r[0] for r in ASSETS.rows(asm, d)]
            self.assertIn('oclp_source', names)
            self.assertFalse(any(n.startswith('psp_') for n in names))


class CheckAFolder(unittest.TestCase):
    def test_rows_are_checked_inside_the_named_folder_not_this_checkouts_store(self):
        # a fresh clone has no store/: check must hash the rows where the assets folder holds them
        import hashlib
        with tempfile.TemporaryDirectory() as d:
            store = Path(d) / 'assets'
            (store / 'artifacts/a').mkdir(parents=True); (store / 'artifacts/a/a.dylib').write_bytes(b'x')
            for tool in ASSETS.TOOLS:
                (store / tool).mkdir(parents=True)
            good = hashlib.sha256(b'x').hexdigest()

            def rows(*_):
                return [('a_file', Path('/lock'), good, 'store/artifacts/a/a.dylib')]
            lock = {'row_hash': lambda folder, name, p: hashlib.sha256(Path(p).read_bytes()).hexdigest(),
                    'path': lambda *a: (_ for _ in ()).throw(AssertionError('must not read this checkout'))}
            with mock.patch.object(ASSETS, 'rows', rows), mock.patch.object(ASSETS, '_lock', return_value=lock):
                self.assertEqual([], ASSETS.check('a.json', store))
                (store / 'artifacts/a/a.dylib').write_bytes(b'y')
                self.assertEqual(['a_file: artifacts/a/a.dylib is not %s' % good], ASSETS.check('a.json', store))

    def test_a_rows_hash_scope_is_lock_pys(self):
        # `# hash: without build.json` (the producer's record): lock.py leaves it out of the folder's sha256, and so
        # does check; a different build.json is not a different row
        with tempfile.TemporaryDirectory() as d:
            store, locks = Path(d) / 'assets', Path(d) / 'inputs'
            row = store / 'artifacts/carrier'; row.mkdir(parents=True); locks.mkdir()
            (row / 'payload').write_bytes(b'p'); (row / 'build.json').write_text('{"commit": "a"}')
            for tool in ASSETS.TOOLS:
                (store / tool).mkdir(parents=True)
            lock = ASSETS._lock()
            sha = lock['content_sha256'](str(row), None, ['build.json'])
            (locks / 'carrier').write_text('# hash: without build.json\n%s store/artifacts/carrier\n' % sha)

            def rows(*_):
                return [('carrier', locks, sha, 'store/artifacts/carrier')]
            with mock.patch.object(ASSETS, 'rows', rows):
                (row / 'build.json').write_text('{"commit": "b"}')
                self.assertEqual([], ASSETS.check('a.json', store))
                (row / 'payload').write_bytes(b'q')
                self.assertEqual(['carrier: artifacts/carrier is not %s' % sha], ASSETS.check('a.json', store))


if __name__ == '__main__':
    unittest.main()
