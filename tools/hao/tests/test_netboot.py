"""hao create-installer --netboot (src/netboot.py) with fakes: the bundle check, the plan, the SRV layout, the server's command line and
the words the user reads. No root, no disk image, no network."""
import argparse
import contextlib
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'src'))
import console_ui as CON      # noqa: E402
from console import Stopped   # noqa: E402
import netboot as NB           # noqa: E402

TOP = HERE.parents[2]


class Host:
    def euid(self):
        return 0

    def run(self, argv, check=True, timeout=120):
        return subprocess.CompletedProcess(argv, 0, b'', b'')


def args(bundle, **kw):
    a = argparse.Namespace(bundle=[str(bundle)], model=None, profile=None, assembly=None, dry_run=False, lan=False,
                           allow_mac=None, work=None, basesystem=None, opencore=None, unproven=False, disk=None,
                           image=None, folder=None, netboot=True)
    vars(a).update(kw)
    return a


class NetbootTest(unittest.TestCase):
    def setUp(self):
        self.d = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(shutil.rmtree, self.d, True)
        self.bundle = self.d / 'macos27-26B131'
        self.bundle.mkdir()
        (self.bundle / 'IMAGE').write_text('format=ssdstream1\nname=macOS 27\nmodel=MacBookPro9,2\nmacos_build=26B131\n')
        (self.bundle / 'stream.000').write_bytes(b'x' * 100)
        self.c = CON.Console(out=io.StringIO(), err=io.StringIO(), level='quiet')

    def out(self):
        return self.c.out.getvalue()

    def test_bundle_check(self):
        ident, folder, kv = NB.read_bundle(self.bundle)
        self.assertEqual((ident, folder, kv['model']), ('macos27-26B131', self.bundle.resolve(), 'MacBookPro9,2'))
        odd = self.d / 'my image'
        shutil.copytree(self.bundle, odd)
        self.assertEqual(NB.read_bundle(odd)[0], 'macos27')          # a name the server would not offer
        with self.assertRaises(Stopped):
            NB.read_bundle(self.d)
        (self.bundle / 'IMAGE').write_text('format=other\n')
        with self.assertRaises(Stopped):
            NB.read_bundle(self.bundle)

    def test_other_models_and_generic_refused(self):
        for kw in (dict(model='MacBookPro10,1'), dict(profile='generic')):
            with self.assertRaises(Stopped) as x:
                NB.command(args(self.bundle, **kw), self.c, Host())
            self.assertEqual(x.exception.code, 5)
        (self.bundle / 'IMAGE').write_text('format=ssdstream1\nmodel=generic\n')
        with self.assertRaises(Stopped) as x:
            NB.command(args(self.bundle), self.c, Host())
        self.assertIn('none of the images is for MacBookPro9,2', x.exception.what)
        self.assertIn('not offered: macos27-26B131 is for generic', self.out())

    def test_no_drive(self):
        for kw in (dict(disk='disk4'), dict(image='x.img')):
            a = args(self.bundle)
            vars(a).update(kw)
            with self.assertRaises(Stopped) as x:
                NB.command(a, self.c, Host())
            self.assertEqual(x.exception.code, 2)

    def test_a_folder_of_images(self):
        """--bundle names an image or a folder of them; ids stay unique."""
        other = self.d / 'more' / 'macos27-26B131'
        shutil.copytree(self.bundle, other)
        found, skipped = NB.bundles([self.bundle, other.parent], 'MacBookPro9,2')
        self.assertEqual([i for i, _, _ in found], ['macos27-26B131', 'macos27-26B131-2'])
        self.assertEqual(skipped, [])

    def test_words(self):
        cable, lan = NB.instructions('MacBookPro9,2'), NB.instructions('MacBookPro9,2', lan=True)
        self.assertIn('Ethernet cable from this Mac to the MacBook Pro', cable[0])
        self.assertIn('same router', lan[0])
        self.assertIn('hold the N key', cable[1])
        self.assertTrue(any('type yes' in l for l in cable))
        for l in cable + lan:                   # no developer wording on the user's screen
            for word in ('BSDP', 'TFTP', 'iPXE', 'bundle', 'sudo', 'netrec'):
                self.assertNotIn(word, l)

    def test_server_command_line(self):
        argv = NB.server_argv('/py', '/w/srv', '/w/srv/images', '/w/server.log', lan=True, allow_mac=['aa:bb'])
        self.assertEqual(argv[:4], ['sudo', '-n', '/py', '-I'])
        self.assertEqual(argv[4], str(TOP / 'src/installer/netboot/netboot-server.py'))
        for flag in ('--once', '--plain', '--lan'):
            self.assertIn(flag, argv)
        self.assertEqual(argv[argv.index('--allow-mac') + 1], 'aa:bb')
        self.assertNotIn('--lan', NB.server_argv('/py', 's', 'i', 'l'))

    def test_serves_one_install(self):
        """The SRV tree the server reads (booter, Recovery, the bundle by link), the user's steps, then the server in
        the foreground; the Recovery image is removed afterwards and the log kept."""
        base, esp, booter = (self.d / n for n in ('BaseSystem.dmg', 'esp.tar', 'booter.efi'))
        for p in (base, esp, booter):
            p.write_bytes(p.name.encode())
        made, ran = {}, []

        @contextlib.contextmanager
        def recovery(c, host, source, asm=None):
            self.assertEqual(source, base)
            self.assertEqual(asm['target'], 'mbp92')          # the recovery set is planned for the MacBook Pro
            yield source, None, ('esp-overlay', ['kext'])

        def write_netrec(host, out, bs, oc, work=None, kexts=None):
            out.mkdir(parents=True)
            (out / 'netrec.img').write_bytes(b'img')
            made.update(out=out, bs=bs, oc=oc, kexts=kexts)
            return dict(size=3, md5='x', basesystem_sha256='y', mb=1, boot_args='')

        def run(argv):
            srv = Path(argv[argv.index('--srv') + 1])
            ran.append((argv, sorted(str(p.relative_to(srv)) for p in srv.rglob('*'))))
            self.assertEqual(os.readlink(srv / 'images' / 'macos27-26B131'), str(self.bundle.resolve()))
            Path(argv[argv.index('--log') + 1]).write_text('INSTALL 1234 on 192.168.213.2: verified, 900 s\n')
            return 0
        patches = [(NB, 'inputs', lambda a: (base, esp, booter)), (NB.INST, 'installer_recovery', recovery),
                   (NB.STICK, 'write_netrec', write_netrec)]
        for mod, name, fn in patches:
            old = getattr(mod, name)
            setattr(mod, name, fn)
            self.addCleanup(setattr, mod, name, old)
        work = self.d / 'work'
        self.assertEqual(NB.command(args(self.bundle, work=str(work)), self.c, Host(), run=run), 0)
        argv, tree = ran[0]
        self.assertIn('tftp/snponly.efi', tree)
        self.assertIn('http/MacBookPro9,2/netrec.img', tree)
        self.assertEqual(made['out'], work / 'srv' / 'http' / 'MacBookPro9,2')
        self.assertEqual((made['bs'], made['oc']), (base, esp))
        self.assertEqual(made['kexts'], ('esp-overlay', ['kext']))       # NetBoot's EFI loads the Recovery's kexts
        self.assertFalse((work / 'srv').exists())
        self.assertTrue((work / 'server.log').is_file())
        text = self.out()
        self.assertIn('hold the N key', text)
        self.assertIn('macOS 27 is installed on the MacBook Pro', text)

    def test_installer_only_files(self):
        """No --bundle: hao (as the USB installer's HAO has it), the release beside it, and the download cache as a
        sha256 mirror, after the downloads ran."""
        rel = self.d / 'rel'
        rel.mkdir()
        (rel / 'release.json').write_text('{}')
        (rel / 'SHA256SUMS').write_text('x')
        (self.d / 'cache' / 'sha256').mkdir(parents=True)
        srv = self.d / 'srv'
        srv.mkdir()
        ran = []
        a = args(self.bundle, release=str(rel / 'release.json'), cache=str(self.d / 'cache'))
        a.bundle = None
        self.assertTrue(NB.prepare_files(a, self.c, srv, run_download=lambda: ran.append(1)))
        self.assertEqual(ran, [1])
        import tarfile
        with tarfile.open(srv / 'files' / 'hao.tar') as tar:
            names = tar.getnames()
        self.assertIn('hao/tools/hao/hao', names)
        self.assertIn('hao/tools/hao/src/netboot.py', names)
        self.assertFalse(any(n.startswith('hao/store/') for n in names))
        self.assertEqual(sorted(p.name for p in (srv / 'files').iterdir()),
                         ['SHA256SUMS', 'hao.tar', 'mirror', 'release.json'])
        self.assertEqual(os.readlink(srv / 'files' / 'mirror' / 'sha256'), str(self.d / 'cache' / 'sha256'))
        srv2 = self.d / 'srv2'
        srv2.mkdir()
        a.release = str(self.d / 'none.json')
        self.assertFalse(NB.prepare_files(a, self.c, srv2, run_download=lambda: self.fail('downloaded')))
        self.assertIn('from the internet', self.out())
        argv = NB.server_argv('/py', 's', 'i', 'l', files='s/files')
        self.assertNotIn('--once', argv)
        self.assertEqual(argv[argv.index('--files') + 1], 's/files')
        self.assertTrue(any('builds macOS 27' in l for l in NB.instructions('MacBookPro9,2', images=False)))

    def test_dry_run_prepares_nothing(self):
        files = [self.d / n for n in ('b', 'e', 'o')]
        old = NB.inputs
        NB.inputs = lambda a: files
        self.addCleanup(setattr, NB, 'inputs', old)
        self.assertEqual(NB.command(args(self.bundle, dry_run=True), self.c, Host(),
                                    run=lambda argv: self.fail('served')), 0)
        self.assertIn('dry run', self.out())


class FreshFolder(unittest.TestCase):
    """create-installer --netboot from a fresh release download: the Recovery's files are made first, by
    create-installer's own steps, instead of stopping on a missing BaseSystem."""

    def run_it(self, have, dry_run=False):
        from unittest import mock
        calls, made = [], {'done': have}

        def inputs_of(a):
            if not made['done']:
                raise Stopped('a file the installer needs is missing or damaged')
            return ('BaseSystem.dmg', 'esp.tar', 'snponly.efi')

        def download(c, release_path, cache, acquire, dry_run, **kw):
            calls.append(('download', dry_run))

        def make_rows(a, c, release_path, cache, userspace_on, **kw):
            calls.append(('make', userspace_on))
            made['done'] = True
        a = argparse.Namespace(release='release.json', cache=None, assembly='mbp92-26B131-beta-v0.0.1',
                               dry_run=dry_run, model='MacBookPro9,2')
        c = mock.Mock()
        with mock.patch.object(NB.INST, 'load_release', lambda p: {'version': 'v0'}), \
                mock.patch.object(NB.INST, 'profile_release', lambda a, p, r, cache: (p, r)), \
                mock.patch.object(NB.runpy, 'run_path', lambda p: {}):
            got = NB.make_inputs(a, c, inputs_of=inputs_of, download=download, make_rows=make_rows)
        return got, calls

    def test_a_folder_that_has_them_makes_nothing(self):
        self.assertEqual(self.run_it(True), (('BaseSystem.dmg', 'esp.tar', 'snponly.efi'), []))

    def test_a_fresh_folder_downloads_and_makes_them_first(self):
        got, calls = self.run_it(False)
        self.assertEqual(got[0], 'BaseSystem.dmg')
        self.assertEqual(calls, [('download', False), ('make', None)])

    def test_a_dry_run_shows_the_downloads_and_makes_nothing(self):
        got, calls = self.run_it(False, dry_run=True)
        self.assertIsNone(got)
        self.assertEqual(calls, [('download', True)])


if __name__ == '__main__':
    unittest.main()
