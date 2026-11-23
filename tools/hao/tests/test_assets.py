"""hao assets (make, check) and build-image --assets / --export; fixtures only, the real rows' enumeration is
replaced, nothing reads the store."""
import contextlib
import io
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
            lock = {'path': path, 'row_sha256': lambda p: '0' * 64}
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
            lock = {'row_sha256': lambda p: hashlib.sha256(Path(p).read_bytes()).hexdigest(),
                    'path': lambda *a: (_ for _ in ()).throw(AssertionError('must not read this checkout'))}
            with mock.patch.object(ASSETS, 'rows', rows), mock.patch.object(ASSETS, '_lock', return_value=lock):
                self.assertEqual([], ASSETS.check('a.json', store))
                (store / 'artifacts/a/a.dylib').write_bytes(b'y')
                self.assertEqual(['a_file: artifacts/a/a.dylib is not %s' % good], ASSETS.check('a.json', store))


if __name__ == '__main__':
    unittest.main()
