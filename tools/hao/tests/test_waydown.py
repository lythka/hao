"""The one way down (src/waydown.py) and the single-laptop build (hao install --build-on-drive, create-installer
--build-on-drive): the finish manifest, ssdinstall's output as events, the disk gate and confirmation, the one finish,
the SSD's size. test_cli's FakeMac answers every disk tool; ssdinstall and the assembler are fakes that record their
command lines; nothing runs a disk tool.

    python3.14 -I -B -m unittest discover -s tools/hao/tests -k waydown
"""
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'src'))
sys.path.insert(0, str(HERE))
import console_ui as CON  # noqa: E402
import builder as BUILD  # noqa: E402
import space as SPACE  # noqa: E402
import stick as STICK  # noqa: E402
import waydown as WD  # noqa: E402
from test_cli import FakeMac, console, ns  # noqa: E402

RELAXED = dict(uid=0, csr=0x803, boot_args='-no_compat_check amfi_get_out_of_my_way=1')


def bundle_dir(root, finish=None, **keys):
    """A bundle folder with IMAGE (and FINISH.json, its sha256 in IMAGE), no frames: what the way down reads."""
    b = Path(root) / 'bundle'
    b.mkdir(parents=True)
    kv = dict(format='ssdstream1', name='T', size=110 * 10 ** 9, chunk_size=262144, min_target_size=110 * 10 ** 9,
              model='MacBookPro9,2')
    kv.update(keys)
    if finish is not None:
        data = finish if isinstance(finish, bytes) else WD.encode(finish)
        (b / WD.FINISH).write_bytes(data)
        kv['sha256.' + WD.FINISH] = hashlib.sha256(data).hexdigest()
    (b / 'IMAGE').write_text(''.join('%s=%s\n' % kv_ for kv_ in kv.items()))
    return b


SSDINSTALL_OK = ['STEP prepare', 'INFO image T', 'STEP write', 'PROGRESS write 1000 4000', 'PROGRESS write 4000 4000',
                 'STEP gpt', 'STEP flush', 'STEP verify', 'PROGRESS verify 524288 1048576',
                 'PROGRESS verify 1048576 1048576', 'INFO verify: 4 chunks re-read and hash-checked', 'STEP grow',
                 'STEP done', 'DONE seconds=3 frames=4']


class FakeSsdinstall:
    """subprocess.Popen for ssdinstall: records argv, prints LINES, exits RC."""

    def __init__(self, lines=SSDINSTALL_OK, rc=0):
        self.lines, self.rc, self.argv = lines, rc, []

    def __call__(self, argv, **kw):
        self.argv.append(list(argv))
        fake = self

        class P:
            stdout = io.StringIO(''.join(l + '\n' for l in fake.lines))
            def wait(self):
                return fake.rc
            def poll(self):
                return fake.rc
            def kill(self):
                pass
        return P()


class Manifest(unittest.TestCase):
    def test_round_trip_and_refusals(self):
        m = WD.manifest({'model': 'MacBookPro9,2', 'target': 'mbp92'}, {'schema': 1})
        self.assertEqual(WD.problems(m), [])
        self.assertEqual(json.loads(WD.encode(m)), m)
        self.assertEqual((m['startup'], m['bootstrap']), ('opencore', 'System/Library/CoreServices/boot.efi'))
        g = WD.manifest({'model': 'VMware7,1', 'target': 'generic'}, None, firmware=True)
        self.assertEqual((g['startup'], g['model']), ('firmware', None))
        for bad, why in ((dict(m, extra=1), 'unknown key extra'), (dict(m, startup='nvram'), 'startup'),
                         (dict(m, bootstrap='../x'), 'bootstrap'), (dict(m, schema=2), 'schema'),
                         ({k: v for k, v in m.items() if k != 'restart'}, 'missing key restart')):
            self.assertTrue(any(why in p for p in WD.problems(bad)), (bad, WD.problems(bad)))
            with self.assertRaises(ValueError):
                WD.encode(bad)

    def test_read_checks_the_hash_in_image(self):
        m = WD.manifest({'model': 'MacBookPro9,2', 'target': 'mbp92'}, None)
        with tempfile.TemporaryDirectory() as d:
            b = bundle_dir(d, m)
            self.assertEqual(WD.read(b), m)
            (b / WD.FINISH).write_bytes(WD.encode(dict(m, startup='firmware')))
            with self.assertRaises(CON.Stopped) as x:
                WD.read(b)
            self.assertEqual(x.exception.code, 4)
            (b / WD.FINISH).unlink()
            with self.assertRaises(CON.Stopped):           # IMAGE names one: missing is a changed image
                WD.read(b)
        with tempfile.TemporaryDirectory() as d:
            self.assertIsNone(WD.read(bundle_dir(d)))       # an older bundle without one: the default finish
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(CON.Stopped) as x:
                WD.read(bundle_dir(d, b'{"schema": 9}'))
            self.assertEqual(x.exception.code, 5)


class DeveloperTools(unittest.TestCase):
    def test_a_tool_path_from_the_environment_never_as_root(self):
        env = {'HAO_SSDINSTALL': '/tmp/x', 'HAO_FL': '/tmp/y'}
        self.assertEqual(WD.developer('HAO_SSDINSTALL', env, euid=501), '/tmp/x')
        self.assertIsNone(WD.developer('HAO_SSDINSTALL', env, euid=0))
        self.assertIsNone(WD.developer('HAO_FL', env, euid=0))


class Writer(unittest.TestCase):
    def test_progress_events(self):
        t = iter([0.0, 0.0, 2.0, 10.0, 10.0, 12.0])
        p = WD.Progress(262144, clock=lambda: next(t))
        self.assertEqual(p.parse('STEP write\n'), ('write.step', dict(step='write')))
        self.assertEqual(p.parse('PROGRESS write 0 4000000'), ('write.progress',
                         dict(phase='write', bytes=0, total=4000000, rate=None)))
        self.assertEqual(p.parse('PROGRESS write 2000000 4000000')[1]['rate'], 1000000)
        ev, f = p.parse('PROGRESS verify 524288 1048576')
        ev, f = p.parse('PROGRESS verify 1048576 1048576')
        self.assertEqual((f['chunks'], f['chunks_total']), (4, 4))
        p.parse('ERROR VERIFY FAILED: 1 chunks differ')
        self.assertEqual(p.error, 'VERIFY FAILED: 1 chunks differ')

    def test_write_runs_ssdinstall_and_stops_with_its_error(self):
        c, out = console('steps')
        fake = FakeSsdinstall()
        WD.write(c, '/x/ssdinstall', '/Volumes/HAO/b', 'disk0', fake, 262144)
        self.assertEqual(fake.argv, [['/x/ssdinstall', 'install', '/Volumes/HAO/b', '/dev/disk0', '--yes']])
        evs = [e for e in c.events if e['ev'] == 'write.progress']
        self.assertEqual(evs[-1]['chunks'], 4)
        self.assertIn('Checking everything that was written', out.getvalue())
        c, _ = console('quiet')
        with self.assertRaises(CON.Stopped) as x:
            WD.write(c, '/x/ssdinstall', '/b', 'disk0', FakeSsdinstall(['STEP write', 'ERROR agent: short write'], 1))
        self.assertEqual(x.exception.cause, 'agent: short write')


class WayDown(unittest.TestCase):
    def run_down(self, d, finish, disk='disk0', confirm='ERASE', profile=None, **keys):
        host = FakeMac(root_device='disk9s1', **RELAXED)
        host.data_mount = str(Path(d) / 'Data')
        b = bundle_dir(d, finish, **keys)
        c, out = console('files')
        fake = FakeSsdinstall()
        rc = WD.install_bundle(ns(disk=disk, confirm=confirm, no_restart=True), c, host, b, profile, sources=['/kit'],
                               tool='/x/ssdinstall', popen=fake)
        return rc, host, fake, c, out

    def test_writes_then_finishes(self):
        record = {'schema': 1, 'model': 'MacBookPro9,2', 'command': 'install', 'disk': None}
        m = WD.manifest({'model': 'MacBookPro9,2', 'target': 'mbp92'}, record)
        with tempfile.TemporaryDirectory() as d:
            rc, host, fake, c, out = self.run_down(d, m, profile={'model': 'MacBookPro9,2'})
            self.assertEqual(rc, 0)
            self.assertEqual(fake.argv[0][1:4], ['install', str(Path(d) / 'bundle'), '/dev/disk0'])
            written = json.loads((Path(d) / 'Data' / WD.RECORD).read_text())
            self.assertEqual((written['disk'], written['model']), ('disk0', 'MacBookPro9,2'))
            bless = [x for x in host.calls if x[0] == 'bless']
            self.assertEqual(bless, [['bless', '--mount', '/Volumes/EFI', '--file',
                                      '/Volumes/EFI/System/Library/CoreServices/boot.efi', '--setBoot']])
            evs = [e['ev'] for e in c.events]
            self.assertLess(evs.index('confirmed'), evs.index('command'))     # asked before ssdinstall started
            self.assertLess(evs.index('write.done'), evs.index('startup-disk'))
            self.assertIn('Installed macOS 27 on /dev/disk0', out.getvalue())

    def test_an_external_disk_is_written_with_external(self):
        m = WD.manifest({'model': 'MacBookPro9,2', 'target': 'mbp92'}, None)
        with tempfile.TemporaryDirectory() as d:
            rc, host, fake, c, out = self.run_down(d, m, disk='disk5')
            self.assertEqual(fake.argv[0][3:6], ['/dev/disk5', '--yes', '--external'])
            self.assertEqual(fake.argv[0][6], '--meta-out')            # IMAGE and FINISH.json for the finish
        with tempfile.TemporaryDirectory() as d:
            rc, host, fake, c, out = self.run_down(d, m)
            self.assertNotIn('--external', fake.argv[0])

    def test_firmware_startup_is_not_blessed(self):
        m = WD.manifest({'model': None, 'target': 'generic'}, None, firmware=True)
        with tempfile.TemporaryDirectory() as d:
            rc, host, *_ = self.run_down(d, m, model='')
            self.assertFalse([x for x in host.calls if x[0] == 'bless'])

    def test_refusals_before_anything_is_written(self):
        m = WD.manifest({'model': 'MacBookPro9,2', 'target': 'mbp92'}, None)
        for kw, what in ((dict(confirm='no'), 'not confirmed'),
                         (dict(profile={'model': 'MacBookPro10,1'}), 'is for a MacBookPro9,2'),
                         (dict(disk='disk4'), 'may not be erased'),                       # 32 GB: too small
                         (dict(min_target_size=600 * 10 ** 9), 'may not be erased')):      # too small for the image
            with tempfile.TemporaryDirectory() as d:
                host = FakeMac(root_device='disk9s1', **RELAXED)
                b = bundle_dir(d, m, **{k: v for k, v in kw.items() if k == 'min_target_size'})
                fake = FakeSsdinstall()
                c, _ = console('quiet')
                a = ns(disk=kw.get('disk', 'disk0'), confirm=kw.get('confirm', 'ERASE'))
                with self.assertRaises(CON.Stopped) as x:
                    WD.install_bundle(a, c, host, b, kw.get('profile'), tool='/x/ssdinstall', popen=fake)
                self.assertIn(what, x.exception.what)
                self.assertEqual(fake.argv, [])

    def test_disks_lists_every_disk_with_why_it_is_refused(self):
        # the installer's choose page shows each physical disk; one the image cannot go on is dimmed with this reason
        import plistlib

        class Host(FakeMac):
            def answer(self, argv):
                if argv[:3] == ['diskutil', 'list', '-plist'] and argv[4:] == ['physical']:
                    return plistlib.dumps({'WholeDisks': {'internal': ['disk0'], 'external': ['disk4', 'disk5']}[argv[3]]})
                if argv[:3] == ['diskutil', 'list', '-plist']:
                    return plistlib.dumps({'AllDisksAndPartitions': [{'Partitions': [
                        {'Content': 'EFI', 'VolumeName': 'EFI'}, {'Content': 'Apple_HFS', 'VolumeName': 'HAO'}]}]})
                return super().answer(argv)
        m = WD.manifest({'model': 'MacBookPro9,2'}, None)
        with tempfile.TemporaryDirectory() as d:
            b = bundle_dir(d, m)
            host = Host(root_device='disk9s1')
            host.df[str(b)] = 'disk5s2'                          # the image is on disk5
            rows = {r['disk']: r for r in WD.disks(host, str(b))}
        self.assertEqual(sorted(rows), ['disk0', 'disk4', 'disk5'])
        self.assertEqual((rows['disk0']['kind'], rows['disk0']['refused'], rows['disk0']['names']), ('internal', None, ['HAO']))
        self.assertIn('too small', rows['disk4']['refused'])                    # 32 GB for a 110 GB image
        self.assertEqual(rows['disk5']['refused'], 'this is the drive the installer is running from')
        # an image on a NetBoot server: no IMAGE here, its minimum size given
        rows = {r['disk']: r for r in WD.disks(Host(root_device='disk9s1'), 'http://10.0.2.2:8080/v1/images/a',
                                               need=600 * 10 ** 9)}
        self.assertIn('too small', rows['disk0']['refused'])
        self.assertEqual(rows['disk5']['kind'], 'external')

    def test_sources_lists_bundles(self):
        with tempfile.TemporaryDirectory() as d:
            bundle_dir(d, WD.manifest({'model': 'MacBookPro9,2'}, None))
            (Path(d) / 'not-a-bundle').mkdir()
            rows = WD.sources([d])
            self.assertEqual(len(rows), 1)
            self.assertEqual((rows[0]['model'], rows[0]['finish'], rows[0]['min_target_size']),
                             ('MacBookPro9,2', True, 110 * 10 ** 9))


class BuildOnDrive(unittest.TestCase):
    """hao install --build-on-drive: the assembly into the drive's image file, the bundle with the finish manifest,
    then the way down."""

    def fake_run(self, d):
        ran = []
        def run(cmd):
            cmd = [str(x) for x in cmd]
            ran.append(cmd)
            if cmd[0] == 'sh':                                  # golden-assemble.sh: the image on the drive
                Path(cmd[3]).mkdir(parents=True, exist_ok=True)
                (Path(cmd[3]) / 'target.img').write_bytes(b'image')
            elif 'bundle' in cmd:
                i = cmd.index('bundle')
                finish = Path(cmd[cmd.index('--finish') + 1]).read_bytes()
                out = bundle_dir(Path(cmd[i + 1]).parent, finish)
                self.assertEqual(out, Path(cmd[i + 1]))
            return 0
        return ran, run

    def test_builds_packages_and_installs(self):
        host = FakeMac(root_device='disk9s1', **RELAXED)
        with tempfile.TemporaryDirectory() as d:
            kit = Path(d) / 'kit'; kit.mkdir(); (kit / 'kit.json').write_text('{}')
            tool = Path(d) / 'ssdinstall'; tool.write_text('#!/bin/sh\n'); tool.chmod(0o755)
            host.data_mount = str(Path(d) / 'Data')
            ran, run = self.fake_run(d)
            fake = FakeSsdinstall()
            c, out = console('steps')
            a = ns(disk='disk0', dry_run=False, confirm='ERASE', kit=str(kit), build_on_drive=True)
            free = mock.Mock(free=500 * 10 ** 9)
            with mock.patch.dict(os.environ, {'HAO_SSDINSTALL': str(tool)}), \
                    mock.patch('shutil.disk_usage', return_value=free), \
                    mock.patch.object(WD, 'write', lambda c, t, b, disk, *r, **k: fake([t, 'install', str(b), disk])):
                self.assertEqual(BUILD.install(a, c, host, run=run), 0)
            assemble, bundle, check = ran
            self.assertNotIn('--disk', assemble)                # ImageTarget: LOCAL/target.img on the drive
            self.assertIn('--no-cryptex-cache', assemble)
            work = Path(assemble[3]).parent
            self.assertTrue(work.name.startswith('hao-install-') and work.parent == kit.resolve().parent)
            self.assertEqual(bundle[bundle.index('--image') + 1], str(work / 'local' / 'target.img'))
            self.assertIn('bundle-check', check)
            self.assertFalse((work / 'local' / 'target.img').exists())          # removed once the bundle checked
            m = json.loads((work / 'bundle' / WD.FINISH).read_text())
            self.assertEqual((m['model'], m['startup'], m['install_record']['command']),
                             ('MacBookPro9,2', 'opencore', 'install'))
            self.assertEqual(fake.argv, [[str(tool), 'install', str(work / 'bundle'), 'disk0']])
            record = json.loads((Path(d) / 'Data' / WD.RECORD).read_text())
            self.assertEqual(record['disk'], 'disk0')

    def test_stops_before_building_without_room_or_writer(self):
        host = FakeMac(root_device='disk9s1', **RELAXED)
        with tempfile.TemporaryDirectory() as d:
            kit = Path(d) / 'kit'; kit.mkdir(); (kit / 'kit.json').write_text('{}')
            tool = Path(d) / 'ssdinstall'; tool.write_text('#!/bin/sh\n'); tool.chmod(0o755)
            ran, run = self.fake_run(d)
            a = ns(disk='disk0', dry_run=False, confirm='ERASE', kit=str(kit), build_on_drive=True)
            with mock.patch.dict(os.environ, {'HAO_SSDINSTALL': str(tool)}), \
                    mock.patch('shutil.disk_usage', return_value=mock.Mock(free=100 * 10 ** 9)):
                with self.assertRaises(CON.Stopped) as x:
                    BUILD.install(a, console('quiet')[0], host, run=run)
            self.assertEqual(x.exception.code, 3)
            with mock.patch.dict(os.environ, {'HAO_SSDINSTALL': ''}), mock.patch.object(WD, 'TOOL_PLACES', ()):
                with self.assertRaises(CON.Stopped) as x:
                    BUILD.install(ns(**dict(vars(a), work=None)), console('quiet')[0], host, run=run)
            self.assertIn('no disk writer', x.exception.what)
            self.assertEqual(ran, [])


class DriveSize(unittest.TestCase):
    def test_minimum_is_computed_from_the_parts(self):
        p = SPACE.build_drive(image_bytes=110 * 10 ** 9)
        parts = dict((n, gb) for n, gb, _ in p['parts'])
        self.assertAlmostEqual(p['need'], sum(parts.values()) + p['margin'])
        self.assertEqual(parts['image'], 110.0)
        self.assertEqual(parts['image'], SPACE.install_disk()['minimum'])
        self.assertEqual((p['minimum'], p['size']), (200, 256))
        self.assertGreaterEqual(SPACE.build_drive(image_bytes=10 ** 9)['parts'][2][1], SPACE.install_disk()['minimum'])
        self.assertTrue(any('256 GB SSD' in line for line in SPACE.build_drive_lines(p)))
        stock = SPACE.build_drive(image_bytes=85_899_345_920, rebuild=False)    # Apple's shared cache: its own image
        self.assertEqual(dict((n, gb) for n, gb, _ in stock['parts'])['image'], 85.899345920)
        self.assertEqual((stock['minimum'], stock['size']), (170, 256))
        self.assertEqual(SPACE.build_drive(image_bytes=10 ** 9, rebuild=False)['parts'][2][1],
                         SPACE.install_disk(rebuild=False)['minimum'])


class Launcher(unittest.TestCase):
    def test_install_launcher_builds_on_the_drive_when_recorded(self):
        args = STICK.LAUNCHERS['install']['args']
        self.assertIn('--build-on-drive', args % dict(assembly='', unproven='', build='--build-on-drive '))
        self.assertNotIn('--build-on-drive', args % dict(assembly='', unproven='', build=''))


if __name__ == '__main__':
    unittest.main()


class WithImageQuestion(unittest.TestCase):
    """create-installer asks 'Also build macOS Golden Gate on this drive?' only for a drive big enough to build on."""

    def ask(self, size, answer, **kw):
        import installer as INST
        c, out = console('quiet', answer=answer)
        a = ns(**kw)
        saved = INST.ssdtools
        INST.ssdtools = lambda a: {'ssdinstall': Path('/x')}
        try:
            got = INST.ask_with_image(a, c, {'downloads': [], 'assets': []}, {'TotalSize': size})
        finally:
            INST.ssdtools = saved
        return got, a, [e for e in c.events if e['ev'] == 'question']

    def test_question(self):
        got, a, asked = self.ask(1000 * 10 ** 9, '2')
        self.assertEqual((got, a.build_on_drive), ({'ssdinstall': Path('/x')}, True))
        self.assertEqual(asked[0]['question'], 'Also build macOS Golden Gate on this drive?')
        got, a, asked = self.ask(1000 * 10 ** 9, '')                 # the default: the plain installer
        self.assertIsNone(got)
        self.assertFalse(getattr(a, 'build_on_drive', False))
        self.assertEqual(self.ask(128 * 10 ** 9, '2')[2], [])        # too small to build on: not asked
        self.assertEqual(self.ask(1000 * 10 ** 9, '2', confirm='disk5')[2], [])   # answers given ahead


class SystemFinish(unittest.TestCase):
    """What a build on an everyday macOS left to the target (install-buildmac): firmlinks and the boot snapshot."""
    UUID = '11111111-2222-3333-4444-555555555555'

    def test_schema(self):
        good = WD.system_of({'kinds': ['firmlinks', 'snapshot'], 'system_volume': self.UUID,
                             'firmlinks': [['/Applications', 'Applications'], ['/Users', 'Users']]})
        self.assertEqual(good, {'volume': self.UUID, 'snapshot': True,
                                'firmlinks': [['/Applications', 'Applications'], ['/Users', 'Users']]})
        m = WD.manifest({'model': 'MacBookPro9,2'}, None, system=good)
        self.assertEqual(WD.problems(m), [])
        self.assertNotIn('system', WD.manifest({'model': 'MacBookPro9,2'}, None))      # optional
        self.assertIsNone(WD.system_of(None))
        for bad, why in ((dict(good, snapshot=False), 'need the snapshot'),
                         (dict(good, firmlinks=[['Applications', 'Applications']]), 'firmlink'),
                         (dict(good, firmlinks=[['/a', '../b']]), 'firmlink'),
                         (dict(good, volume='disk1s1'), 'volume'), ({'volume': self.UUID}, 'system:')):
            self.assertTrue(any(why in p for p in WD.problems(dict(m, system=bad))), (bad, WD.problems(dict(m, system=bad))))

    def test_runs_firmlinks_then_snapshot(self):
        import plistlib
        calls = []

        class Host:
            def run(self, argv, check=True, timeout=120):
                argv = [str(x) for x in argv]
                calls.append(argv)
                out = plistlib.dumps({'DeviceIdentifier': 'disk3s1'}) if argv[:3] == ['diskutil', 'info', '-plist'] else b''
                return subprocess.CompletedProcess(argv, 0, out, b'')
        c, _ = console('files')
        sysm = {'volume': self.UUID, 'snapshot': True, 'firmlinks': [['/Applications', 'Applications']]}
        WD.finish_system(c, Host(), sysm, fl='/x/fl')
        mount = calls[1][-1]
        self.assertEqual(calls[1][:5], ['mount', '-t', 'apfs', '-o', 'nobrowse'])
        self.assertEqual(calls[2], ['/x/fl', 'set', mount + '/Applications', 'Applications'])
        self.assertEqual(calls[3], ['bless', '--folder', mount + '/System/Library/CoreServices', '--bootefi',
                                    '--create-snapshot'])
        self.assertEqual(calls[4], ['umount', mount])


class EfiSplit(unittest.TestCase):
    """The recovery recipes' EFI files (the kexts OpenCore adds) leave the BaseSystem overlay for one of their own."""

    def test_split(self):
        import installer as INST
        with tempfile.TemporaryDirectory() as d:
            out = Path(d)
            pack = out / 'recovery-mbp92'
            for rel in ('EFI/OC/Kexts/A.kext/Contents/Info.plist', 'usr/local/ssdtools/x'):
                (pack / 'files' / rel).parent.mkdir(parents=True, exist_ok=True)
                (pack / 'files' / rel).write_bytes(b'x')
            meta = dict(sha256=hashlib.sha256(b'x').hexdigest(), mode='0644', owner='root:wheel', flags=[])
            (pack / 'manifest.json').write_text(json.dumps(dict(format=1, pack='recovery-mbp92', phase='installer', files={
                'EFI/OC/Kexts/A.kext/Contents/Info.plist': meta, 'usr/local/ssdtools/x': meta})))
            overlays, esp, order = INST.split_efi(out)
            self.assertEqual(overlays, [str(pack)])
            self.assertEqual(list(json.loads((pack / 'manifest.json').read_text())['files']), ['usr/local/ssdtools/x'])
            self.assertEqual(list(json.loads((Path(esp) / 'manifest.json').read_text())['files']),
                             ['EFI/OC/Kexts/A.kext/Contents/Info.plist'])
            self.assertTrue((Path(esp) / 'files/EFI/OC/Kexts/A.kext/Contents/Info.plist').is_file())
            self.assertIn('com.apple.iokit.AppleBCM5701Ethernet', order)          # the recovery set's kexts.txt order
            self.assertLess(order.index('com.apple.iokit.IOAudioFamily'), order.index('com.apple.driver.AppleHDA'))
