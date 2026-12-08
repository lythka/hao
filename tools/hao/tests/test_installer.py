"""hao create-installer (the user's one command) and hao report, with fakes only: no real disk, no network.

The fake Mac answers diskutil from a table of disks (an internal SSD, the running system's container, a 64 GB stick,
a 16 GB stick, an external SSD); a fake acquire records what would be downloaded. Answers to the questions come from
a list, as a user would type them.
"""
import argparse
import datetime
import hashlib
import io
import json
import os
from pathlib import Path
import plistlib
import subprocess
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
TOOL = HERE.parent
sys.path.insert(0, str(TOOL / 'src'))
sys.path.insert(0, str(HERE))
import console_ui as CON      # noqa: E402
import detect as DETECT    # noqa: E402
import installer as INST   # noqa: E402
import report as REP       # noqa: E402
from test_cli import FakeMac as LaptopMac, GenericTree   # noqa: E402

GB = 10 ** 9
DISKS = {
    'disk0': dict(WholeDisk=True, DeviceTreePath='IODeviceTree:/disk0', Internal=True, VirtualOrPhysical='Physical', BusProtocol='SATA', TotalSize=500 * GB,
                  MediaName='APPLE SSD SM512E'),
    'disk1': dict(WholeDisk=True, Internal=True, VirtualOrPhysical='Virtual', TotalSize=499 * GB),
    'disk3': dict(WholeDisk=True, Internal=False, VirtualOrPhysical='Virtual', TotalSize=100 * GB,
                  MediaName='Disk Image'),
    'disk4': dict(WholeDisk=True, DeviceTreePath='IODeviceTree:/disk4', Internal=False, VirtualOrPhysical='Physical', BusProtocol='USB', Removable=True,
                  TotalSize=62 * GB, MediaName='SanDisk Ultra'),
    'disk6': dict(WholeDisk=True, DeviceTreePath='IODeviceTree:/disk6', Internal=False, VirtualOrPhysical='Physical', BusProtocol='USB', Removable=True,
                  TotalSize=16 * GB, MediaName='Small Stick'),
}
SERIAL, UUID = 'C02XK1ABDV33', '1A2B3C4D-1111-2222-3333-444455556666'
NAME = 'alice'
HOME = os.path.join('/', 'Users', NAME)          # built, so this file names no home folder


class FakeMac(LaptopMac):
    def __init__(self, listed=('disk0', 'disk1', 'disk3', 'disk4', 'disk6'), disks=None, **kw):
        kw.setdefault('root_device', 'disk1s5s1')
        super().__init__(**kw)
        self.listed, self.disks = list(listed), dict(DISKS if disks is None else disks)

    def answer(self, argv):
        if argv == ['diskutil', 'list', '-plist', 'external', 'physical']:
            return plistlib.dumps({'WholeDisks': self.listed, 'AllDisks': self.listed})
        if argv[:3] == ['diskutil', 'info', '-plist'] and argv[3] != '/':
            info = self.disks.get(argv[3])
            return None if info is None else plistlib.dumps(dict(info, DeviceIdentifier=argv[3]))
        if argv[0] == 'ioreg' and 'IODeviceTree' in argv and 'efi' in argv:
            vendor = getattr(self, 'firmware', 'Apple')
            return plistlib.dumps([{'firmware-vendor': (vendor + '\0').encode('utf-16-le')}] if vendor else [])
        if argv[0] == 'ioreg' and 'IOPlatformExpertDevice' in argv:
            return plistlib.dumps([{'board-id': self.board, 'model': self.model.encode() + b'\0',
                                    'IOPlatformSerialNumber': SERIAL, 'IOPlatformUUID': UUID}])
        if argv == ['sw_vers']:
            return b'ProductName:\t\tmacOS\nProductVersion:\t\t27.2.1\nBuildVersion:\t\t26B131\n'
        if argv == ['scutil', '--get', 'ComputerName']:
            return b"Alice's MacBook Pro"
        if argv == ['scutil', '--get', 'LocalHostName']:
            return b'Alices-MacBook-Pro'
        if argv == ['hostname']:
            return b'Alices-MacBook-Pro.local'
        if argv == ['id', '-F', NAME]:
            return b'Alice Example'
        if argv == ['uname', '-v']:
            return b'Darwin Kernel Version 27.2.0'
        if argv[:2] == ['hdiutil', 'detach'] or argv[:2] == ['diskutil', 'eject']:
            return b''
        if argv == ['diskutil', 'list', '-plist', 'internal', 'physical']:
            internal = [d for d in self.disks if self.disks[d].get('Internal') and
                        self.disks[d].get('VirtualOrPhysical') == 'Physical']
            return plistlib.dumps({'WholeDisks': internal})
        return super().answer(argv)


def ns(**kw):
    base = dict(model=None, profile=None, assembly=None, dry_run=True, disk=None, confirm=None, quiet=False,
                show=False, show_edits=False, log=None, minimum_bytes=None, release=None, cache=None, kit=None,
                work=None, basesystem=None, image=None, image_size=None, opencore=None)
    base.update(kw)
    return argparse.Namespace(**base)


def console(answers, level='steps'):
    """A console whose questions get ANSWERS in turn; running out of answers is EOF (no keyboard)."""
    out = io.StringIO()
    answers = list(answers)
    asked = []

    def ask(prompt):
        asked.append(prompt)
        if not answers:
            raise EOFError
        return answers.pop(0)
    c = CON.Console(level, out=out, ask=ask)
    return c, out, asked


class FakeAcquire:
    """tools/acquire's load/final_path/fetch over a release.json; fetch records the rows instead of downloading."""

    def __init__(self, fail=None):
        self.fetched, self.fail = [], fail
        real = __import__('runpy').run_path(str(INST.ACQUIRE))
        self.api = {'load': real['load'], 'final_path': real['final_path'], 'intact': real['intact'],
                    'AcquireError': real['AcquireError'], 'fetch': self.fetch}
        self.Error = real['AcquireError']

    def fetch(self, rows, cache, on_event=None):
        if self.fail:
            raise self.Error(self.fail)
        for r in rows:
            self.fetched.append(r['name'])
            on_event({'ev': 'progress', 'name': r['name'], 'done': r['size'], 'size': r['size']})
            on_event({'ev': 'ok', 'name': r['name'], 'sha256': r['sha256']})


class ReleaseView(unittest.TestCase):
    def test_every_profile_gets_the_installers_rows(self):
        release = {'profiles': {'generic': {'rows': ['a'], 'assembly': 'g'}, 'mbp92': {'rows': ['a', 'r'], 'assembly': 'm'}},
                   'installer': {'inputs': ['r']},
                   'downloads': [{'row': 'a'}], 'assets': [{'row': 'r'}, {'row': 'x'}], 'made_on_mac': []}
        view = INST.release_view(release, 'generic')
        self.assertEqual([x['row'] for x in view['assets']], ['r'])
        self.assertEqual([x['row'] for x in view['downloads']], ['a'])


class RecoveryPacks(unittest.TestCase):
    """The installer's Recovery takes the packs its target's detect rules select: the MacBookPro9,2 its drivers,
    the generic image only the common recipes (an Ivy Bridge driver's requirement would stop it)."""

    def test_each_target_gets_the_packs_it_detects(self):
        targets = INST.TOP / 'pipeline' / 'targets'
        self.assertEqual(INST.recovery_packs(targets / 'mbp92.json'), 'recovery,recovery-mbp92')
        self.assertEqual(INST.recovery_packs(targets / 'generic.json'), 'recovery')

    def test_the_set_keeps_its_order_and_only_those_packs(self):
        with tempfile.TemporaryDirectory() as d:
            names = INST.recovery_set('recovery', Path(d) / 'set.txt').read_text().split()
            full = INST.recovery_set('recovery,recovery-mbp92', Path(d) / 'all.txt').read_text().split()
        self.assertNotIn('rec-display-ethernet', names)
        self.assertIn('rec-reinstall', names)
        self.assertEqual(names, [n for n in full if n in names])
        self.assertIn('rec-display-ethernet', full)

    @unittest.skipUnless((INST.TOP / 'src/host-tools/tahoe-donors/recipes').is_dir(),
                         'no donor recipes: a staged copy of tools/hao without src/')
    def test_the_generic_recovery_set_meets_every_requirement(self):
        ledger = __import__('runpy').run_path(str(INST.TOP / 'pipeline' / 'ledger.py'))
        with tempfile.TemporaryDirectory() as d:
            s = INST.recovery_set('recovery', Path(d) / 'set.txt')
            ledger['build'](str(s), str(INST.TOP / 'pipeline/targets/generic.json'), '25G342')   # no ValueError


class ExpandedKdk(unittest.TestCase):
    """KDK_EXPANDED: the Kernel Debug Kit the hao app expanded is read in place of expanding it (a Recovery has no
    pkgutil), only when it is this kit, this user's alone, and nothing but what is used."""

    def setUp(self):
        import recovery
        self.REC = recovery
        self.t = tempfile.TemporaryDirectory()
        self.d = Path(os.path.realpath(self.t.name))
        self.dmg = self.d / 'Kernel_Debug_Kit_1.0_build_1A1.dmg'
        self.dmg.write_bytes(b'not read')
        self.kit = self.d / 'kdk'
        (self.kit / 'System/Library/Extensions/Real.kext').mkdir(parents=True)
        (self.kit / 'System/Library/Extensions/Real.kext/Info.plist').write_text('real')
        (self.kit / 'System/Library/CoreServices').mkdir()
        self.version(ProductVersion='1.0', ProductBuildVersion='1A1')
        self.saved = (recovery.lock_path, recovery.subprocess.run, os.environ.get('KDK_EXPANDED'))
        recovery.lock_path = lambda *a: self.dmg
        self.ran = []

        def run(argv, **kw):
            self.ran.append([str(a) for a in argv][:2])
            return self.saved[1](argv, **kw)
        recovery.subprocess.run = run

    def tearDown(self):
        self.REC.lock_path, self.REC.subprocess.run = self.saved[:2]
        os.environ.pop('KDK_EXPANDED', None)
        if self.saved[2] is not None:
            os.environ['KDK_EXPANDED'] = self.saved[2]
        self.t.cleanup()

    def version(self, **v):
        (self.kit / 'System/Library/CoreServices/SystemVersion.plist').write_bytes(plistlib.dumps(v))

    def expand(self, folder=None):
        os.environ['KDK_EXPANDED'] = str(folder or self.kit)
        return self.REC.expand_kdk({'donor_build': '25G342'}, self.d / 'work' / 'kdk')

    def test_the_folder_is_used_and_nothing_is_expanded(self):
        self.assertEqual(self.expand(), self.kit)
        self.assertEqual([a[0] for a in self.ran if a[0] != sys.executable], [], 'no hdiutil, no pkgutil')
        self.assertFalse((self.d / 'work').exists())

    def refused(self, why, folder=None):
        with self.assertRaises(self.REC.Stopped) as x:
            self.expand(folder)
        self.assertEqual(x.exception.what, 'the Kernel Debug Kit could not be read')
        self.assertIn(why, x.exception.cause)
        self.assertEqual([a[0] for a in self.ran if a[0] != sys.executable], [], 'nothing else is tried')

    def test_another_kit_is_refused(self):
        self.version(ProductVersion='1.0', ProductBuildVersion='1A2')
        self.refused('is the kit of 1.0 (1A2), not of 1.0 (1A1)')

    def test_a_folder_others_can_write_is_refused(self):
        for rel in ('', 'System/Library/Extensions/Real.kext', 'System/Library/Extensions/Real.kext/Info.plist'):
            with self.subTest(rel=rel):
                p = self.kit / rel
                mode = p.stat().st_mode & 0o777
                p.chmod(mode | 0o002)
                try:
                    self.refused('which others can write')
                finally:
                    p.chmod(mode)

    def test_a_link_or_more_than_what_is_used_is_refused(self):
        link = self.d / 'link'
        link.symlink_to(self.kit)
        self.refused('is not a folder given by its whole path', link)
        self.refused('is not a folder given by its whole path', 'kdk')
        (self.kit / 'System/Library/Kernels').mkdir()
        self.refused('is not System/Library/Extensions and System/Library/CoreServices/SystemVersion.plist alone')


class FakeWriter:
    """Stands in for the kit staging, the input lookup and stick.write: records the call, writes nothing."""

    def __init__(self, fail=None):
        self.calls, self.attached, self.fail = [], [], fail

    def __enter__(self):
        self.tmp = tempfile.TemporaryDirectory()
        d = Path(self.tmp.name)
        self.saved = (INST.prepare_kit, INST.stick_inputs, INST.STICK.write, INST.STICK.attach_image,
                      INST.STICK.prepare, INST.opencore_input, INST.installer_recovery)
        INST.installer_recovery = lambda c, host, source, **kw: __import__('contextlib').nullcontext((source, d / 'startup.tar', None))
        INST.prepare_kit = lambda a, c, path: d / 'kit'
        INST.stick_inputs = lambda a, asm: (d / 'BaseSystem.dmg', d / 'esp.tar')
        INST.opencore_input = lambda a, asm: d / 'esp.tar'
        self.prepared = []
        INST.STICK.prepare = lambda host, disk, *a, **k: self.prepared.append(disk) or {
            INST.STICK.KIT_NAME: ('%ss3' % disk, str(d / 'HAO'))}
        INST.STICK.attach_image = lambda host, image, size: self.attached.append((image, size)) or 'disk9'

        def write(host, disk, *args, **kw):
            self.calls.append(((disk,) + args, kw))
            if self.fail:
                raise INST.STICK.StickError(self.fail)
            return dict(basesystem_sha256='ab' * 32, kit_bytes=10 * GB)
        INST.STICK.write = write
        return self

    def __exit__(self, *exc):
        (INST.prepare_kit, INST.stick_inputs, INST.STICK.write, INST.STICK.attach_image, INST.STICK.prepare,
         INST.opencore_input, INST.installer_recovery) = self.saved
        self.tmp.cleanup()


class Release:
    def __enter__(self):
        self.tmp = tempfile.TemporaryDirectory()
        d = Path(self.tmp.name)
        self.path, self.cache = d / 'release.json', d / 'cache'
        rows = []
        for name, data in (('UniversalMac_27.2.1_26B131_Restore.ipsw', b'apple'), ('shims.tar', b'ours')):
            rows.append({'name': name, 'url': 'http://127.0.0.1:9/' + name, 'size': len(data),
                         'sha256': hashlib.sha256(data).hexdigest()})
        self.path.write_text(json.dumps({'release': '27.2.1-26B131.0', 'hao_patcher': 'abc123',
                                         'assembly': 'mbp92-26B131', 'proven_models': ['MacBookPro9,2'],
                                         'installer': {'patch_set': 'recovery', 'build': '25G342',
                                                       'recipes': {'rec-python': '0' * 64}, 'inputs': []},
                                         'downloads': rows}))
        return self

    def __exit__(self, *exc):
        self.tmp.cleanup()


class NoInstallerTest(unittest.TestCase):
    def test_a_release_without_its_installer_recovery_stops_before_anything(self):
        # 12-03: a generic release cut without "installer" stopped 8 minutes in, after the password
        with Release() as r:
            rel = json.loads(r.path.read_text())
            del rel['installer']
            r.path.write_text(json.dumps(rel))
            c = CON.Console('steps', out=io.StringIO(), colour=False)
            with self.assertRaises(INST.Stopped) as x:
                INST._create_installer(ns(release=str(r.path), cache=str(r.cache)), c, FakeMac())
        self.assertIn('cannot make a USB installer', x.exception.what)
        self.assertEqual(x.exception.untouched, 'nothing was downloaded or written')


class TwoProfiles(Release):
    """A release cut for two image profiles: the 9,2 image (first, the top level) and the generic one; one shared
    download, one asset each of their own."""

    def __enter__(self):
        super().__enter__()
        rel = json.loads(self.path.read_text())
        def entry(row, name, data):
            return {'row': row, 'name': name, 'url': 'http://127.0.0.1:9/' + name, 'size': len(data),
                    'sha256': hashlib.sha256(data).hexdigest()}
        rel['downloads'] = [entry('ipsw_27_2_1', 'UniversalMac_27.2.1_26B131_Restore.ipsw', b'apple')]
        rel['assets'] = [dict(entry('esp_mbp92', 'esp_mbp92.tar', b'nine'), file='esp_mbp92.tar', format='tar'),
                         dict(entry('esp_generic', 'esp_generic.tar', b'generic!'), file='esp_generic.tar',
                              format='tar')]
        for x in rel['assets']:
            del x['name']
        rel['harvested'] = []
        rel['target'], rel['patch_set'] = 'mbp92', 'golden-gate-26B131'
        rel['profiles'] = {
            'golden-gate-26B131': {'assembly': 'mbp92-26B131', 'target': 'mbp92', 'patch_set': 'golden-gate-26B131',
                                   'proven_models': ['MacBookPro9,2'], 'rows': ['esp_mbp92', 'ipsw_27_2_1'],
                                   'harvested': []},
            'generic': {'assembly': 'generic-26B131', 'target': 'generic', 'patch_set': 'generic',
                        'proven_models': [], 'rows': ['esp_generic', 'ipsw_27_2_1'], 'harvested': ['caches']}}
        self.path.write_text(json.dumps(rel))
        self.tree = GenericTree().__enter__()
        return self

    def __exit__(self, *exc):
        self.tree.__exit__(*exc)
        super().__exit__(*exc)


class AsCheckout(unittest.TestCase):
    """The questions as a checkout asks them (the profile-file choice is a developer's): the same in a release copy of
    these tests, which has no .git (tools/recovery-spikes runs them so)."""
    def setUp(self):
        from unittest import mock
        import frontdoor as FD
        patcher = mock.patch.object(FD, 'checkout', return_value=True)
        patcher.start()
        self.addCleanup(patcher.stop)


class GenericImageTest(AsCheckout):
    """create-installer and the generic image: offered when the release carries it, made only when chosen."""

    def test_offered_last_and_chosen(self):
        host = FakeMac()
        with TwoProfiles() as r:
            c, out, asked = console(['4', '1'])          # the generic image, the first stick
            a = ns(release=str(r.path), cache=str(r.cache))
            self.assertEqual(INST.create_installer(a, c, host), 0)
        text = out.getvalue()
        self.assertIn('1  MacBook Pro (13-inch, Mid 2012)   MacBookPro9,2', text)
        self.assertIn('4  A virtual machine or a non-Apple PC (not a Mac): the generic image: software graphics', text)
        self.assertEqual((a.image_profile, a.assembly), ('generic', 'generic-26B131'))
        self.assertEqual(a.release_view['profile'], 'generic')
        self.assertIn('2 files, 13 B', text)             # the shared download and the generic asset, not the 9,2's
        self.assertEqual(a.unproven_reasons, ['the generic image (software graphics) for virtual machines and '
                                              'non-Apple PCs, not a proven Mac',
                                              'the generic image is an unsupported testing baseline'])
        self.assertNotIn('iMac20,1', text)               # the target's SMBIOS names no machine the user has
        self.assertIn('virtual machines and non-Apple PCs', text)
        self.assertEqual(writes(host), [])

    def test_selected_profile_owns_its_cache_rebuild_plan(self):
        with TwoProfiles() as r:
            release=json.loads(r.path.read_text())
            names=list(release['profiles'])
            release['install_cache_rebuild']=True
            release['profiles'][names[0]]['install_cache_rebuild']=True
            release['profiles'][names[1]]['install_cache_rebuild']=False
            self.assertTrue(INST.release_view(release,names[0])['install_cache_rebuild'])
            self.assertFalse(INST.release_view(release,names[1])['install_cache_rebuild'])

    def test_the_9_2_downloads_only_its_own(self):
        host = FakeMac(uid=0)
        with TwoProfiles() as r, FakeWriter() as w:
            fake = FakeAcquire()
            c, _, _ = console(['', '1', 'disk4'])
            a = ns(dry_run=False, release=str(r.path), cache=str(r.cache))
            self.assertEqual(INST.create_installer(a, c, host, acquire=fake.api), 0)
            view = json.loads(Path(a.release_view['path']).read_text())
            # the USB installer carries the signed release (beside its .sig), not the unsigned view
            self.assertEqual(Path(w.calls[0][1]['release']), r.path)
        self.assertEqual(sorted(fake.fetched), ['UniversalMac_27.2.1_26B131_Restore.ipsw', 'esp_mbp92.tar'])
        rec = w.calls[0][1]['record']
        self.assertEqual((rec['model'], rec['target'], rec['assembly'], rec['unproven']),
                         ('MacBookPro9,2', 'mbp92', 'mbp92-26B131', []))
        self.assertNotIn('profile', rec)
        self.assertEqual((view['profile'], view['assembly'], view['target']),
                         ('golden-gate-26B131', 'mbp92-26B131', 'mbp92'))
        self.assertNotIn('profiles', view)

    def test_the_stick_gets_the_kit_path_when_a_build_estimate_exists(self):
        # every real run has a build time estimate (make-on-mac's reference minutes); its "reserve" pair must not
        # replace the kit's path that stick.write receives (12-02 rehearsal: TypeError, not 'int')
        host = FakeMac(uid=0)
        with TwoProfiles() as r, FakeWriter() as w:
            kit = INST.prepare_kit(None, None, None)

            def prepare(a, c, path):
                c.build_task.build_estimate = dict(started=c.clock(), done=10, total=20, count=1, fraction=0,
                                                   reserve=[3, 8])
                c.build_task.on_tick = lambda: None      # the progress runner sets it in a real run
                return kit
            INST.prepare_kit = prepare
            c, _, _ = console(['', '1', 'disk4'])
            a = ns(dry_run=False, release=str(r.path), cache=str(r.cache))
            self.assertEqual(INST.create_installer(a, c, host, acquire=FakeAcquire().api), 0)
            self.assertEqual(w.calls[0][0][3], kit)

    def test_profile_generic_flag_writes_its_view_and_record(self):
        host = FakeMac(uid=0)
        with TwoProfiles() as r, FakeWriter() as w:
            fake = FakeAcquire()
            c, _, asked = console([])
            a = ns(dry_run=False, profile='generic', disk='disk4', confirm='disk4', release=str(r.path),
                   cache=str(r.cache))
            self.assertEqual(INST.create_installer(a, c, host, acquire=fake.api), 0)
            view = json.loads(Path(a.release_view['path']).read_text())
            self.assertEqual(Path(w.calls[0][1]['release']), r.path)     # the signed release, not the view
        self.assertEqual(asked, [])
        self.assertEqual(sorted(fake.fetched), ['UniversalMac_27.2.1_26B131_Restore.ipsw', 'esp_generic.tar'])
        rec = w.calls[0][1]['record']
        self.assertEqual((rec['profile'], rec['target'], rec['assembly']), ('generic', 'generic', 'generic-26B131'))
        self.assertTrue(rec['unproven'])                  # the stick's install launcher passes --unproven
        self.assertEqual((view['assembly'], view['harvested'], [x['row'] for x in view['assets']]),
                         ('generic-26B131', ['caches'], ['esp_generic']))
        self.assertEqual(Path(a.release_view['path']).parent, r.cache / 'releases')

    def test_this_unknown_mac_is_asked_and_stops_by_default(self):
        mini = dict(model='Macmini99,1', board=b'Mac-F65AE981FFA204ED\0')      # not in OCLP's model table
        with TwoProfiles() as r:
            c, out, _ = console(['2', '2', '1'])         # This Mac, yes the generic image, the first stick
            a = ns(release=str(r.path), cache=str(r.cache), unproven=True)     # a Mac: only with --unproven
            self.assertEqual(INST.create_installer(a, c, FakeMac(**mini)), 0)
            self.assertIn('This Mac (Macmini99,1) is not a model this release can install on', out.getvalue())
            self.assertEqual((a.image_profile, a.assembly, a.profile_data['model']),
                             ('generic', 'generic-26B131', 'Macmini99,1'))
            c, _, _ = console(['2', ''])                 # This Mac, then Return: the default is to stop
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(ns(release=str(r.path), cache=str(r.cache), unproven=True), c, FakeMac(**mini))
            self.assertIn('not one this release can install on', x.exception.what)
            c, out, _ = console(['2'])                   # without --unproven a Mac is not offered the generic image
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(ns(release=str(r.path), cache=str(r.cache)), c, FakeMac(**mini))
            self.assertNotIn('Make the generic image', out.getvalue())

    def test_a_mac_in_oclps_table_is_composed(self):
        """A Mac with no reviewed target but in OCLP's model table: its own composed target and assembly, the release
        rows of the image whose overlay it shares, and a record that names the composed assembly for the drive."""
        mini = dict(model='Macmini6,2', board=b'Mac-F65AE981FFA204ED\0')
        with TwoProfiles() as r:
            c, out, _ = console(['2', '1'])              # This Mac, the first stick
            a = ns(release=str(r.path), cache=str(r.cache), unproven=True)
            self.assertEqual(INST.create_installer(a, c, FakeMac(**mini)), 0)
            text = out.getvalue()
            self.assertIn('Macmini6,2: not proven on this model: hao can build it (try it and report)', text)
            self.assertIn('intel-hd4000', text)
            self.assertNotIn('mbp92 ', text.split('Packs', 1)[1].split('\n', 1)[0])
            self.assertEqual(a.profile_data['target'], 'macmini6-2')
            self.assertTrue(a.assembly.endswith('macmini6-2/assemblies/macmini6-2-26B131.json'), a.assembly)
            self.assertEqual(a.release_profile, 'golden-gate-26B131')
            self.assertEqual(json.loads(Path(a.release_view['path']).read_text())['profile'], 'golden-gate-26B131')

    def test_a_pc_with_its_own_opencore(self):
        """create-installer --opencore EFI: the merge shown, then blank with that OpenCore (a composed own- target),
        built from the generic image's release rows (blank is not released; its rows are generic's and fewer)."""
        import plistlib
        with TwoProfiles() as r, tempfile.TemporaryDirectory() as d:
            oc = Path(d) / 'EFI' / 'OC'
            oc.mkdir(parents=True)
            config = {'PlatformInfo': {'Generic': {'SystemProductName': 'iMac19,1'}}, 'Kernel': {'Add': []},
                      'Misc': {'Security': {}}, 'NVRAM': {'Add': {}, 'Delete': {}}}
            (oc / 'config.plist').write_bytes(plistlib.dumps(config))
            c, out, _ = console(['1'])                   # the first stick
            a = ns(release=str(r.path), cache=str(r.cache), opencore=str(oc.parent), unproven=True)
            self.assertEqual(INST.create_installer(a, c, FakeMac(machine='arm64')), 0)
            text = out.getvalue()
            self.assertIn('OpenCore   yours, from', text)   # one line by default; the list is at --show
            self.assertNotIn('Kept as yours', text)
            self.assertNotIn('dry run', text.split('Plan')[0])
            self.assertEqual((a.profile_data['target'], a.release_profile, a.opencore), ('own-imac19-1', 'generic', None))
            self.assertIn('user-opencore', text)
            self.assertEqual(json.loads(Path(a.release_view['path']).read_text())['profile'], 'generic')

    def test_an_old_cpu_is_refused_before_anything(self):
        with TwoProfiles() as r:
            c, out, _ = console([])
            a = ns(release=str(r.path), cache=str(r.cache), model='MacBook5,1', unproven=True)
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(a, c, FakeMac())
            self.assertEqual(x.exception.code, 5)
            self.assertIn('MacBook5,1 is not supported', x.exception.what)
            self.assertIn('popcnt', x.exception.why)

    def test_a_release_without_the_profile_refuses_it(self):
        with Release() as r, GenericTree():
            c, _, _ = console(['1'])
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(ns(release=str(r.path), cache=str(r.cache), profile='generic'), c, FakeMac())
            self.assertIn('has no image profile generic', x.exception.what)
            c, out, _ = console(['', '1'])               # and does not offer it
            INST.create_installer(ns(release=str(r.path), cache=str(r.cache)), c, FakeMac())
            self.assertNotIn('generic image', out.getvalue())

    def test_view(self):
        with TwoProfiles() as r:
            rel = json.loads(r.path.read_text())
        v = INST.release_view(rel, 'generic')
        self.assertEqual((v['profile'], v['assembly'], v['target'], v['patch_set']),
                         ('generic', 'generic-26B131', 'generic', 'generic'))
        self.assertEqual([x['row'] for x in v['downloads'] + v['assets']], ['ipsw_27_2_1', 'esp_generic'])
        self.assertEqual(INST.release_assembly(rel), 'mbp92-26B131')
        self.assertEqual(INST.release_assembly(rel, 'generic'), 'generic-26B131')


def writes(host):
    return [c for c in host.calls if any(x in c for x in ('eraseDisk', 'partitionDisk', 'unmountDisk', 'apfs',
                                                           'newfs_apfs', 'dd')) and c[:3] != ['diskutil', 'apfs', 'list']]


def passing_doctor(purpose, where, release, cache, offline=False):
    """hao doctor's survey with every check ok: the tests below do not ask this Mac (Xcode, the network)."""
    return [dict(name='python', state='ok', detail='Python 3.14', fix=None)]


def setUpModule():
    global REAL_DOCTOR
    REAL_DOCTOR, INST.DOCTOR_CHECKS = INST.DOCTOR_CHECKS, passing_doctor


def tearDownModule():
    INST.DOCTOR_CHECKS = REAL_DOCTOR


class DoctorFirstTest(unittest.TestCase):
    """create-installer runs hao doctor --for create-installer before any question; a failed check stops it (5)."""

    def test_a_failed_check_stops_before_any_question(self):
        calls = []

        def failing(purpose, where, release, cache, offline=False):
            calls.append((purpose, offline))
            return [dict(name='python', state='ok', detail='Python 3.14', fix=None),
                    dict(name='xcode', state='fail', detail='no Xcode', fix='install Xcode 27.2')]
        INST.DOCTOR_CHECKS = failing
        try:
            host = FakeMac(uid=0)
            with Release() as r:
                c, out, asked = console(['', '1', 'disk4'])
                with self.assertRaises(CON.Stopped) as x:
                    INST.create_installer(ns(dry_run=False, release=str(r.path), cache=str(r.cache)), c, host)
                self.assertFalse(r.cache.exists())
        finally:
            INST.DOCTOR_CHECKS = passing_doctor
        self.assertEqual(x.exception.code, 5)
        self.assertEqual(x.exception.what, '1 check failed: no Xcode')
        self.assertIn('install Xcode 27.2', x.exception.options)
        self.assertEqual(asked, [])
        self.assertEqual(calls, [('create-installer', False)])
        self.assertEqual([e['name'] for e in c.events if e['ev'] == 'doctor.check'], ['python', 'xcode'])
        self.assertEqual(writes(host), [])

    def test_passing_checks_go_on_to_the_questions(self):
        c, out, asked = console(['', '1'])
        self.assertEqual(INST.create_installer(ns(), c, FakeMac()), 0)
        # the Mac question's length depends on where hao runs (the generic image is offered from a checkout)
        self.assertRegex(asked[0], r'^  Choose 1–\d \[1\]: $')
        self.assertEqual(asked[1:], ['  Choose 1 [1]: '])
        self.assertEqual(c.events[0]['ev'], 'doctor.check')


class InstallQuestionTest(unittest.TestCase):
    """hao install in the stick's Recovery with no disk named: it asks which internal disk."""

    def test_asks_for_the_internal_disk(self):
        import builder as BUILD
        host = FakeMac(root_device='disk9s1')
        c, out, asked = console(['1'])
        a = ns(model='MacBookPro9,2', dry_run=True)
        self.assertEqual(BUILD.install(a, c, host), 0)
        self.assertEqual(a.disk, 'disk0')
        self.assertIn('Which disk should macOS 27 be installed on?', out.getvalue())
        self.assertIn('APPLE SSD SM512E', out.getvalue())

    def test_running_system_disk_cannot_be_chosen(self):
        import builder as BUILD
        host = FakeMac()                              # the running system is on disk0 (container disk1)
        c, out, _ = console([])
        with self.assertRaises(CON.Stopped) as x:
            BUILD.install(ns(model='MacBookPro9,2', dry_run=True), c, host)
        self.assertEqual(x.exception.what, 'no internal disk macOS 27 can be installed on')
        self.assertIn('holds the running system', out.getvalue())


class CreateInstallerTest(AsCheckout):
    def test_every_input_place_protects_its_drive(self):
        with tempfile.TemporaryDirectory() as d:
            kit = Path(d) / 'Volumes/Ext/kit'; kit.mkdir(parents=True)
            link = Path(d) / 'bs.dmg'; os.symlink(kit / 'BaseSystem.dmg', link)
            a = ns(kit=str(kit), basesystem=str(link), work=str(Path(d) / 'Volumes/Ext/work/not-yet'))
            got = INST.input_paths(a, Path(d) / 'cache', Path(d) / 'release.json')
            self.assertIn(str(kit), got)
            self.assertIn(str((Path(d) / 'Volumes/Ext/kit').resolve()), got)      # the link's target folder
            self.assertIn(str(Path(d) / 'Volumes/Ext'), got)                       # nearest existing folder of --work

    def test_folder_must_be_new_or_empty(self):
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / 'old').write_text('x')
            c, out, _ = console([])
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(ns(folder=d, dry_run=False), c, FakeMac())
            self.assertIn('is not a new or empty folder', x.exception.what)

    def test_a_bundle_that_does_not_check_stops_before_anything(self):
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / 'macOS-27').mkdir()
            (Path(d) / 'macOS-27' / 'IMAGE').write_text('format=ssdstream1\nframes=1\n')
            host = FakeMac()
            c, out, _ = console([])
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(ns(bundle=str(Path(d) / 'macOS-27'), dry_run=False), c, host)
            self.assertIn('macOS-27', x.exception.what)        # does not check, or cannot be read on this Python
            self.assertIn('nothing was downloaded or written', x.exception.untouched)

    def test_staged_kit_is_removed_after_the_write_unless_kept(self):
        with tempfile.TemporaryDirectory() as d:
            def staged():
                kit = Path(d) / 'work/stage/share'
                kit.mkdir(parents=True, exist_ok=True)
                (kit / 'kit.json').write_text('{}')
                (kit / 'big.dmg').write_bytes(b'x' * 4096)
                return kit
            kit = staged()
            c, out, _ = console([])
            left = INST.finish_kit(ns(), c, kit)
            self.assertFalse((Path(d) / 'work/stage').exists())
            self.assertEqual(left, [])
            self.assertNotIn('removed the staged kit', out.getvalue())
            self.assertTrue(any(e['ev'] == 'kit.removed' for e in c.events))
            self.assertEqual(c.events[-1]['ev'], 'kit.removed')
            kit = staged()
            self.assertIn('--keep-kit', INST.finish_kit(ns(keep_kit=True), c, kit)[0])
            self.assertTrue(kit.is_dir())
            self.assertEqual(INST.finish_kit(ns(kit=str(kit)), c, kit), [])     # a kit given with --kit is not ours
            self.assertTrue(kit.is_dir())

    def test_the_plan_counts_the_staged_kit_and_its_removal(self):
        import space as SPACE
        p = SPACE.plan({'downloads': [], 'assets': []})
        stages = {name: (mac, drive) for name, mac, drive, _ in p['stages']}
        self.assertAlmostEqual(stages['write'][0] - stages['after'][0], SPACE.load()['measured']['kit_stage_mac_gb'])
        self.assertEqual(p['mac_peak'], max(m for m, _ in stages.values()))

    def test_dry_run_asks_and_shows_the_plan(self):
        host = FakeMac()
        with Release() as r:
            c, out, asked = console(['', '1'])          # the default Mac, the first stick
            a = ns(release=str(r.path), cache=str(r.cache))
            self.assertEqual(INST.create_installer(a, c, host), 0)
            self.assertFalse(r.cache.exists())          # nothing downloaded
        text = out.getvalue()
        self.assertIn('Which Mac is the installer for?', text)
        self.assertIn('› 1  MacBook Pro (13-inch, Mid 2012)   MacBookPro9,2', text)    # the default is marked
        self.assertIn('2  This Mac (', text)           # an Intel Mac may detect itself
        self.assertIn('Which USB drive?', text)
        self.assertIn('› 1  SanDisk Ultra              disk4     62.0 GB', text)
        self.assertIn('–  Small Stick                disk6     16.0 GB   too small', text)
        for never in ('disk0', 'disk1', 'disk3'):      # internal, the running system's, a disk image
            self.assertNotIn(never, text)
        self.assertEqual(asked, ['  Choose 1–4 [1]: ', '  Choose 1 [1]: '])   # 4: another Mac
        self.assertIn('[1/3] Download', text)
        self.assertIn('2 files, 9 B, each checked by size and sha256', text)
        self.assertIn('[3/3] Build', text)
        self.assertIn('dry run: nothing was downloaded or written', text)
        self.assertNotIn('Type disk4', text)             # no confirmation in a dry run
        self.assertEqual(a.disk, 'disk4')
        self.assertEqual(a.model, 'MacBookPro9,2')
        evs = [e for e in c.events if e['ev'] in ('question', 'answer')]
        self.assertEqual([(e['ev'], e['key']) for e in evs], [('question', 'mac'), ('answer', 'mac'),
                                                               ('question', 'disk'), ('answer', 'disk')])
        self.assertEqual(writes(host), [])

    def test_bad_answers_ask_again(self):
        c, out, asked = console(['x', '9', '1', '2', '1'])
        a = ns(dry_run=True)
        self.assertEqual(INST.create_installer(a, c, FakeMac()), 0)
        self.assertEqual(a.disk, 'disk4')
        self.assertIn('Type a number from 1 to 5.', out.getvalue())   # 4: this checkout's generic image, 5: another Mac
        self.assertIn('Type 1.', out.getvalue())                         # one usable drive
        self.assertIn('no release.json beside hao', out.getvalue())

    def test_no_keyboard(self):
        c, _, _ = console([])
        with self.assertRaises(CON.Stopped) as x:
            INST.create_installer(ns(), c, FakeMac())
        self.assertIn('got none', x.exception.what)
        self.assertIn('keyboard connected', x.exception.options[0])
        self.assertNotIn('sudo', x.exception.options[0])

    def test_refuses_internal_system_image_and_small_disks(self):
        for disk, words in (('/dev/disk0', "this Mac's internal disk"), ('disk1', 'disk image'),
                            ('disk3', 'disk image'), ('disk6', 'too small'), ('disk4s1', 'whole disk'),
                            ('disk9', 'no such disk')):
            c, _, asked = console([])
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(ns(model='MacBookPro9,2', disk=disk), c, FakeMac())
            self.assertIn(words, x.exception.what, disk)
            self.assertIn('nothing was downloaded or written', x.exception.untouched)
            self.assertEqual(asked, [])
        # the boot disk is refused even when it is external
        host = FakeMac(root_device='disk4s1')
        c, _, _ = console([])
        with self.assertRaises(CON.Stopped) as x:
            INST.create_installer(ns(model='MacBookPro9,2', disk='disk4'), c, host)
        self.assertIn('the macOS you are running', x.exception.what)

    def test_no_usable_stick_waits_then_quits(self):
        host = FakeMac(listed=['disk0', 'disk6'])
        c, out, asked = console(['', 'q'])
        with self.assertRaises(CON.Stopped) as x:
            INST.create_installer(ns(model='MacBookPro9,2'), c, host)
        self.assertEqual(x.exception.what, 'no USB drive chosen')
        self.assertEqual(len(asked), 2)
        self.assertEqual(out.getvalue().count('No USB drive found. Plug in a USB drive of at least 64 GB.'), 2)
        self.assertIn('disk6  Small Stick 16.0 GB: it is too small', out.getvalue())

    def test_stick_holding_hao_is_not_offered(self):
        host = FakeMac()
        host.df[str(INST.TOP)] = 'disk4s2'
        c, out, _ = console(['1'])
        with self.assertRaises(CON.Stopped):              # disk6 is too small, disk4 holds hao: nothing to choose
            INST.create_installer(ns(model='MacBookPro9,2'), c, host)
        self.assertIn('it holds this hao folder or its downloads', out.getvalue())

    def test_needs_a_release_not_root(self):
        c, _, asked = console([])
        with self.assertRaises(CON.Stopped) as x:          # as a user: no refusal for that; a release is still needed
            INST.create_installer(ns(dry_run=False, release='/nonexistent/release.json'), c, FakeMac())
        self.assertIn('no release.json', x.exception.what)
        self.assertEqual(asked, [])                       # stopped before any question
        c, _, _ = console([])
        with self.assertRaises(CON.Stopped) as x:
            INST.create_installer(ns(dry_run=False, release='/nonexistent/release.json'), c, FakeMac(uid=0))
        self.assertIn('no release.json', x.exception.what)

    def test_a_user_is_asked_for_the_password_once_just_to_erase(self):
        import subprocess as sp
        asked = []
        ok = lambda argv: asked.append(argv) or sp.CompletedProcess(argv, 0)
        c, out, _ = console([])
        INST.administrator(c, FakeMac(), 'disk4', run=ok)
        self.assertEqual(len(asked), 1)
        self.assertEqual(asked[0][:2], ['sudo', '-v'])
        self.assertIn('USB installer', asked[0][-1])
        INST.administrator(c, FakeMac(uid=0), 'disk4', run=ok)      # as root: nothing asked
        self.assertEqual(len(asked), 1)
        with self.assertRaises(CON.Stopped) as x:
            INST.administrator(c, FakeMac(), 'disk4', run=lambda argv: sp.CompletedProcess(argv, 1))
        self.assertIn('not given', x.exception.what)

    def test_confirmation_is_the_disk_name(self):
        host = FakeMac(uid=0)
        with Release() as r:
            for typed in ('ERASE', 'disk5', 'yes'):
                fake = FakeAcquire()
                c, out, asked = console(['', '1', typed])
                with self.assertRaises(CON.Stopped) as x:
                    INST.create_installer(ns(dry_run=False, release=str(r.path), cache=str(r.cache)), c, host,
                                          acquire=fake.api)
                self.assertEqual(x.exception.what, 'not confirmed')
                self.assertEqual(fake.fetched, [])
                self.assertEqual(asked[-1], '  Type disk4 to erase it: ')
                self.assertIn('Everything on disk4  SanDisk Ultra 62.0 GB will be erased.', out.getvalue())
        self.assertEqual(writes(host), [])

    def test_downloads_prepares_and_writes(self):
        host = FakeMac(uid=0)
        with Release() as r, FakeWriter() as w:
            fake = FakeAcquire()
            c, out, _ = console(['', '1', 'disk4'])
            self.assertEqual(INST.create_installer(ns(dry_run=False, release=str(r.path), cache=str(r.cache)), c,
                                                   host, acquire=fake.api), 0)
        self.assertEqual(fake.fetched, ['UniversalMac_27.2.1_26B131_Restore.ipsw', 'shims.tar'])
        (disk, basesystem, opencore, kit, top), kw = w.calls[0]
        self.assertEqual((disk, basesystem.name, opencore.name, kit.name, top), ('disk4', 'BaseSystem.dmg', 'esp.tar',
                                                                              'kit', INST.TOP))
        self.assertEqual(kw['release'], r.path)
        self.assertEqual(kw['record']['model'], 'MacBookPro9,2')
        self.assertEqual(kw['record']['target'], 'mbp92')
        text = out.getvalue()
        self.assertIn('[1/3] Download', text)
        self.assertIn('2 files, 9 B', text)
        self.assertIn('[2/3] Prepare', text)
        self.assertIn('fixes for the MacBook Pro (13-inch, Mid 2012)', text)
        self.assertIn('[3/3] Build', text)
        self.assertIn('installer opens by itself', text)
        self.assertEqual(text.count('Keep the USB installer with you'), 1)        # once, at the end
        self.assertIn('ejected: you can unplug it', text)
        self.assertIn(['diskutil', 'eject', '/dev/disk4'], host.calls)
        self.assertEqual(writes(host), [])                # the fake writer touched no disk

    def test_write_failure_says_the_stick_is_incomplete(self):
        host = FakeMac(uid=0)
        with Release() as r, FakeWriter(fail='partitionDisk failed (1): busy') as w:
            c, _, _ = console(['', '1', 'disk4'])
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(ns(dry_run=False, release=str(r.path), cache=str(r.cache)), c, host,
                                      acquire=FakeAcquire().api)
        self.assertEqual(x.exception.what, 'writing the USB installer failed')
        self.assertIn('busy', x.exception.cause)
        self.assertIn(INST.REPORT, x.exception.options)

    def test_image_authorizes_startup_without_a_disk_question_or_confirmation(self):
        from unittest import mock
        host = FakeMac(uid=501)
        with FakeWriter() as w, tempfile.TemporaryDirectory() as d, \
             mock.patch('admin.Authorization.authorize') as authorize:
            c, _, asked = console([])
            a = ns(dry_run=False, model='MacBookPro9,2', release='/nonexistent/release.json',
                   image=str(Path(d) / 'stick.img'), image_size=64 * GB)
            self.assertEqual(INST.create_installer(a, c, host), 0)
            authorize.assert_called_once()
        self.assertEqual(asked, [])
        self.assertEqual(w.attached, [((Path(d) / 'stick.img').resolve(), 64 * GB)])
        self.assertEqual(w.calls[0][0][0], 'disk9')
        self.assertIsNone(w.calls[0][1]['release'])
        self.assertIn(['hdiutil', 'detach', '/dev/disk9'], host.calls)

    def test_an_existing_image_file_stops_before_anything_with_its_name(self):
        host = FakeMac(uid=501)
        with FakeWriter() as w, tempfile.TemporaryDirectory() as d:
            img = Path(d) / 'stick.img'
            img.write_bytes(b'mine')
            c, _, asked = console([])
            a = ns(dry_run=False, model='MacBookPro9,2', release='/nonexistent/release.json', image=str(img),
                   image_size=64 * GB)
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(a, c, host)
            self.assertEqual(img.read_bytes(), b'mine')
        self.assertEqual(x.exception.what, '%s exists: choose a new name' % img)
        self.assertEqual((w.attached, w.prepared, asked), ([], [], []))

    def test_a_stopped_image_run_detaches_and_removes_its_image(self):
        from unittest import mock
        host = FakeMac(uid=501)
        with Release() as r, FakeWriter() as w, tempfile.TemporaryDirectory() as d, \
             mock.patch('admin.Authorization.authorize'):
            img = Path(d) / 'stick.img'

            def attach(host, image, size):
                image.write_bytes(b'')            # what stick.attach_image makes
                return 'disk9'
            INST.STICK.attach_image = attach
            c, _, _ = console([])
            a = ns(dry_run=False, model='MacBookPro9,2', release=str(r.path), cache=str(r.cache), image=str(img),
                   image_size=64 * GB)
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(a, c, host, acquire=FakeAcquire(fail='x.ipsw: no source').api)
            self.assertFalse(img.exists())
        self.assertEqual(x.exception.what, 'a download failed')
        self.assertIn(['hdiutil', 'detach', '-force', '/dev/disk9'], host.calls)

    def test_a_stop_after_the_erase_does_not_say_the_drive_was_not_touched(self):
        host = FakeMac(uid=0)
        with Release() as r, FakeWriter() as w:
            INST.prepare_kit = lambda a, c, path: (_ for _ in ()).throw(
                CON.Stopped('preparing the installation files failed', untouched=INST.NOT_TOUCHED))
            c, _, _ = console([])
            a = ns(dry_run=False, model='MacBookPro9,2', disk='/dev/disk4', confirm='disk4', release=str(r.path),
                   cache=str(r.cache))
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(a, c, host, acquire=FakeAcquire().api)
        self.assertEqual(w.prepared, ['disk4'])
        self.assertEqual(x.exception.untouched, INST.UNTOUCHED)

    def test_a_written_image_is_kept(self):
        from unittest import mock
        host = FakeMac(uid=501)
        with FakeWriter() as w, tempfile.TemporaryDirectory() as d, mock.patch('admin.Authorization.authorize'):
            img = Path(d) / 'stick.img'
            INST.STICK.attach_image = lambda host, image, size: image.write_bytes(b'') or 'disk9'
            c, _, _ = console([])
            a = ns(dry_run=False, model='MacBookPro9,2', release='/nonexistent/release.json', image=str(img),
                   image_size=64 * GB)
            self.assertEqual(INST.create_installer(a, c, host), 0)
            self.assertTrue(img.exists())
        self.assertNotIn(['hdiutil', 'detach', '-force', '/dev/disk9'], host.calls)

    def test_a_work_folder_others_can_change_stops_before_the_erase(self):
        from unittest import mock
        host = FakeMac(uid=0)
        with Release() as r, FakeWriter() as w:
            release = json.loads(r.path.read_text())
            r.path.write_text(json.dumps(dict(release, made_on_mac=[{'row': 'x'}])))
            refused = CON.Stopped('the macOS files were not prepared: /Volumes/X lets any user of this Mac change its '
                                  'files')
            c, _, _ = console([])
            a = ns(dry_run=False, model='MacBookPro9,2', disk='/dev/disk4', confirm='disk4', release=str(r.path),
                   cache=str(r.cache))
            with mock.patch.object(INST, 'check_space'), \
                 mock.patch.object(INST, 'check_private', side_effect=refused) as check:
                with self.assertRaises(CON.Stopped) as x:
                    INST.create_installer(a, c, host, acquire=FakeAcquire().api)
        self.assertIs(x.exception, refused)
        self.assertEqual(check.call_args.args[1], 'nothing was downloaded or written')
        self.assertEqual(w.prepared, [])                 # the drive was not erased

    def test_a_given_kit_needs_no_release_and_downloads_nothing(self):
        host = FakeMac(uid=0)
        with FakeWriter() as w, tempfile.TemporaryDirectory() as d:
            kit = Path(d) / 'kit'
            kit.mkdir()
            (kit / 'kit.json').write_text(json.dumps({'schema': 1, 'assembly': 'mbp92-26B131'}))
            fake = FakeAcquire()
            c, out, _ = console([])
            a = ns(dry_run=False, model='MacBookPro9,2', disk='disk4', confirm='disk4', kit=str(kit),
                   release='/nonexistent/release.json')
            self.assertEqual(INST.create_installer(a, c, host, acquire=fake.api), 0)
        self.assertEqual(fake.fetched, [])
        self.assertEqual(a.assembly, 'mbp92-26B131')
        self.assertIn('nothing is downloaded', out.getvalue())
        self.assertIsNone(w.calls[0][1]['release'])

    def test_flags_answer_every_question(self):
        host = FakeMac(uid=0)
        with Release() as r, FakeWriter():
            fake = FakeAcquire()
            c, _, asked = console([])
            a = ns(dry_run=False, model='MacBookPro9,2', disk='/dev/disk4', confirm='disk4', release=str(r.path),
                   cache=str(r.cache))
            self.assertEqual(INST.create_installer(a, c, host, acquire=fake.api), 0)
        self.assertEqual(asked, [])
        self.assertEqual(len(fake.fetched), 2)

    def test_download_failure(self):
        host = FakeMac(uid=0)
        with Release() as r, FakeWriter() as w:
            c, _, _ = console(['', '1', 'disk4'])
            with self.assertRaises(CON.Stopped) as x:
                INST.create_installer(ns(dry_run=False, release=str(r.path), cache=str(r.cache)), c, host,
                                      acquire=FakeAcquire(fail='x.ipsw: no source gave the pinned file').api)
        self.assertEqual(x.exception.what, 'a download failed')
        self.assertIn(INST.REPORT, x.exception.options)
        self.assertEqual(w.prepared, ['disk4'])          # the drive is erased first, then filled
        self.assertIn('holds no installer yet', x.exception.untouched)

    def test_this_mac_and_profile_file(self):
        c, out, _ = console(['2', '1'])                 # This Mac (detected), first stick
        a = ns()
        self.assertEqual(INST.create_installer(a, c, FakeMac()), 0)
        self.assertEqual(a.profile_data['target'], 'mbp92')
        self.assertIn('intel-hd4000', out.getvalue())
        # an Apple silicon Mac is not offered "This Mac"; the profile file is choice 2 there
        with tempfile.TemporaryDirectory() as d:
            prof = Path(d) / 'my mac.json'
            prof.write_text(json.dumps(DETECT.for_model('MacBookPro9,2')))
            c, out, _ = console(['2', "'%s' " % prof, '1'])
            a = ns()
            self.assertEqual(INST.create_installer(a, c, FakeMac(machine='arm64')), 0)
            self.assertNotIn('This Mac (', out.getvalue())
            self.assertEqual(a.profile, str(prof))
        # an Intel Mac OCLP's model table does not know: asked about the checkout's generic image, stops by default
        c, _, _ = console(['2', ''])
        with self.assertRaises(CON.Stopped) as x:
            INST.create_installer(ns(), c, FakeMac(model='Macmini99,1', board=b'Mac-F65AE981FFA204ED\0'))
        self.assertIn('not one this release can install on', x.exception.what)
        # one it knows is composed (docs/layout.md, Composed targets): unproven, so it stops without --unproven
        c, _, _ = console(['2', '1'])
        a = ns()
        with self.assertRaises(CON.Stopped) as x:
            INST.create_installer(a, c, FakeMac(model='Macmini6,2', board=b'Mac-F65AE981FFA204ED\0'))
        self.assertIn('Macmini6,2 is not a Mac hao has proven', x.exception.what)
        self.assertEqual((a.profile_data['target'], x.exception.code), ('macmini6-2', 5))

    def test_a_release_offers_no_profile_file(self):
        # hao detect is a developer command: in a release (no .git) its profile file is not a choice
        import frontdoor as FD
        from unittest import mock
        c, out, _ = console(['1', '1'])
        with mock.patch.object(FD, 'checkout', return_value=False):
            self.assertEqual(INST.create_installer(ns(), c, FakeMac(machine='arm64')), 0)
        self.assertNotIn('profile file', out.getvalue())
        self.assertIn('Which Mac', out.getvalue())


class ReportTest(unittest.TestCase):
    ENV = {'USER': NAME, 'SUDO_USER': NAME, 'LOGNAME': 'root', 'HOME': HOME}

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.d = Path(self.tmp.name)
        self.logs, self.state = self.d / 'logs', self.d / 'state'
        self.state.mkdir()
        events = [{'ev': 'command', 'argv': [HOME + '/Downloads/hao/hao', 'create-installer']},
                  {'ev': 'note', 'text': 'IOPlatformSerialNumber = "%s"' % SERIAL},
                  {'ev': 'note', 'text': 'Wi-Fi SSID: HomeNetwork5G, owner alice@example.com, en1 a4:83:e7:01:02:03'},
                  {'ev': 'run.end', 'ok': False, 'what': 'a download failed on Alices-MacBook-Pro'}]
        old = REP.save_log('build-disk', ['build-disk'], [], self.logs, ver={},
                           now=datetime.datetime(2026, 11, 12, 9, 0, 0))
        os.utime(old, (1, 1))
        self.log = REP.save_log('create-installer', ['create-installer'], events, self.logs, ver={'commit': 'abc'},
                                now=datetime.datetime(2026, 11, 13, 10, 0, 0))
        (self.state / 'install-record.json').write_text(json.dumps({'disk': 'disk0', 'serial': SERIAL,
                                                                    'local': HOME + '/hao-install'}))

    def tearDown(self):
        self.tmp.cleanup()

    def collect(self):
        return REP.collect(FakeMac(), dict(self.ENV), [self.logs], self.state,
                           ver={'release': '27.2.1-26B131.0', 'commit': 'abc123'},
                           now=datetime.datetime(2026, 11, 13, 11, 0, 0))

    def test_contents(self):
        text = self.collect()
        for want in ('hao report  2026-11-13 11:00:00', 'For a GitHub issue. Removed before writing', '== hao',
                     'release         27.2.1-26B131.0', 'commit          abc123', '== This Mac',
                     'ProductVersion:\t\t27.2.1', 'model          MacBookPro9,2', 'memory         16 GB',
                     'machine        x86_64', '== hao detect', '"board_id": "Mac-6F01561E16C75D06"',
                     '"target": "mbp92"', '== Last command (create-installer-20261113-100000.json)',
                     'a download failed', '== Earlier command logs', 'build-disk-20261112-090000.json',
                     '== Install record', '"disk": "disk0"'):
            self.assertIn(want, text)

    def test_no_private_data(self):
        text = self.collect()
        for secret in (SERIAL, UUID, NAME, 'Alice', 'Alices-MacBook-Pro', 'HomeNetwork5G', 'example.com',
                       'a4:83:e7', HOME):
            self.assertNotIn(secret, text)
        self.assertIn(os.path.join('/', 'Users', 'USER', 'Downloads', 'hao', 'hao'), text)
        self.assertIn('[serial]', text)
        self.assertIn('[computer name]', text)

    def test_scrub(self):
        self.assertEqual(REP.scrub(os.path.join('/', 'Users', 'bob', 'x') + ' /Users/Shared/y', {}),
                         os.path.join('/', 'Users', 'USER', 'x') + ' /Users/Shared/y')
        self.assertEqual(REP.scrub('"IOPlatformSerialNumber": "ABC"', {}), '"IOPlatformSerialNumber": "[removed]"')
        self.assertEqual(REP.scrub('Serial Number (system): XYZ123', {}), 'Serial Number (system): [removed]')
        self.assertEqual(REP.scrub('SSID: Home Net', {}), 'SSID: [wifi]')
        # a secret is replaced as a whole word only
        self.assertEqual(REP.scrub('bob bobcat', {'bob': 'USER'}), 'USER bobcat')

    def test_installer_logs(self):
        session, window = self.d / 'hao-installer-session.log', self.d / 'hao-installer.log'
        session.write_text(''.join('line %d\n' % i for i in range(REP.TAIL + 5)) + 'serial %s\n' % SERIAL)
        text = REP.collect(FakeMac(), dict(self.ENV), [self.logs], self.state, ver={},
                           installer_logs=(session, window))
        self.assertIn('== Installer log (hao-installer-session.log)\n(6 earlier lines left out)\nline 6\n', text)
        self.assertNotIn('hao-installer.log', text)                  # not there: no section
        self.assertNotIn(SERIAL, text)

    def test_no_logs(self):
        text = REP.collect(FakeMac(), dict(self.ENV), [self.d / 'none'], self.d / 'nostate', ver={}, installer_logs=())
        self.assertIn('no hao command log', text)
        self.assertIn('Install record\nnone', text)
        self.assertIn('version unknown', text)

    def test_save_log_keeps_the_newest(self):
        folder = self.d / 'many'
        for i in range(REP.KEEP + 3):
            p = REP.save_log('install', [], [], folder, ver={}, now=datetime.datetime(2026, 1, 1, 0, 0, i))
            os.utime(p, (i, i))
        names = sorted(p.name for p in folder.iterdir())
        self.assertEqual(len(names), REP.KEEP)
        self.assertEqual(names[0], 'install-20260101-000003.json')

    def test_report_writes_the_file(self):
        out = self.d / 'r.txt'
        c, text, _ = console([])
        a = argparse.Namespace(output=str(out))
        self.assertEqual(REP.report(a, c, FakeMac(), dict(self.ENV), [self.logs], self.state, ver={}), 0)
        self.assertTrue(out.read_text().startswith('hao report'))
        self.assertIn('report written to %s' % out.resolve(), text.getvalue())
        self.assertIn('GitHub issue', text.getvalue())
        self.assertEqual(REP.default_output(datetime.datetime(2026, 11, 13, 1, 2, 3), self.d),
                         self.d / 'hao-report-20261113-010203.txt')


class CommandLineTest(unittest.TestCase):
    def hao(self, *argv, env=None):
        return subprocess.run([sys.executable, '-I', '-B', str(TOOL / 'hao')] + list(argv), capture_output=True,
                              text=True, stdin=subprocess.DEVNULL, env=dict(os.environ, **(env or {})))

    def test_create_installer_without_a_keyboard_stops_and_keeps_its_log(self):
        with tempfile.TemporaryDirectory() as d:
            if self.hao('doctor', '--offline', env={'HAO_LOGS': d}).returncode:
                self.skipTest('this Mac fails hao doctor, so create-installer stops first (DoctorFirstTest)')
            r = self.hao('create-installer', '--dry-run', env={'HAO_LOGS': d})
            self.assertEqual(r.returncode, 1, r.stderr)
            self.assertIn('Which Mac is the installer for?', r.stdout)
            self.assertIn('STOPPED', r.stderr)
            self.assertIn('sh -s -- report', r.stderr)
            (log,) = Path(d).glob('create-installer-*.json')
            evs = [e for e in json.loads(log.read_text())['events'] if e['ev'] != 'doctor.check']
            self.assertEqual(evs[0]['ev'], 'question')
            self.assertEqual(evs[-1]['ev'], 'run.end')

    def test_report(self):
        with tempfile.TemporaryDirectory() as d:
            out = Path(d) / 'report.txt'
            r = self.hao('report', '--output', str(out), env={'HAO_LOGS': d})
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn('report written to', r.stdout)
            text = out.read_text()
            self.assertIn('== This Mac', text)
            user = os.environ.get('USER', '')
            if len(user) >= 3:
                self.assertNotIn(user, text)
            self.assertNotIn(str(Path.home()), text)


class PrelinkedKit(unittest.TestCase):
    """By default the install links the kernel collections on the target; --prelinked (development) needs a kit that
    carries darwin27-kernel's prelinked collections."""
    def test_link_on_target_is_the_default(self):
        with tempfile.TemporaryDirectory() as d:
            kit = Path(d) / 'share'; (kit / 'hooks/01-darwin27-kernel').mkdir(parents=True)
            (kit / 'kit.json').write_text('{}')
            c = CON.Console(out=io.StringIO(), err=io.StringIO(), level='quiet')
            self.assertEqual(kit.resolve(), INST.prepare_kit(argparse.Namespace(kit=str(kit)), c, None))
            ran = []
            with self.assertRaises(CON.Stopped):        # staging: golden-run is asked for a kit without them
                INST.prepare_kit(argparse.Namespace(work=d + '/w'), c, Path(d) / 'asm.json', run=lambda cmd: ran.append(cmd) or 0)
            self.assertIn('--link-on-target', ran[0])

    def test_staging_with_prelinked_does_not_ask_for_linking(self):
        with tempfile.TemporaryDirectory() as d:
            c = CON.Console(out=io.StringIO(), err=io.StringIO(), level='quiet')
            ran = []
            with self.assertRaises(CON.Stopped):
                INST.prepare_kit(argparse.Namespace(work=d + '/w', prelinked=True), c, Path(d) / 'asm.json',
                                 run=lambda cmd: ran.append(cmd) or 0)
            self.assertNotIn('--link-on-target', ran[0])

    def test_kit_without_prelinked_collections_is_refused_with_prelinked(self):
        with tempfile.TemporaryDirectory() as d:
            kit = Path(d) / 'share'; (kit / 'hooks/01-darwin27-kernel').mkdir(parents=True)
            (kit / 'kit.json').write_text('{}')
            c = CON.Console(out=io.StringIO(), err=io.StringIO(), level='quiet')
            a = argparse.Namespace(kit=str(kit), prelinked=True)
            with self.assertRaises(CON.Stopped) as x:
                INST.prepare_kit(a, c, None)
            self.assertIn('no prelinked kernel collections', x.exception.what)
            p = kit / 'hooks/01-darwin27-kernel/prelinked'; p.mkdir()
            (p / 'prelinked.json').write_text(json.dumps(dict(key='k1', files={})))
            self.assertEqual(kit.resolve(), INST.prepare_kit(a, c, None))


class SpaceVolumes(unittest.TestCase):
    """create-installer's space check reads every volume the work lands on, not only the download cache's."""
    PLAN = dict(stages=[('download', 3.5, 0.0, '')], mac_peak=25.8, drive_need=28.7, margin=3.0, drive_fraction=0.96)

    def run_check(self, devices, free_gb, cache='/Volumes/Big/hao-cache'):
        import types
        def stat(path):
            path = str(path)
            return types.SimpleNamespace(st_dev=next((d for prefix, d in devices if path.startswith(prefix)), 1))
        usage = lambda path: types.SimpleNamespace(free=free_gb[stat(path).st_dev] * 10 ** 9)
        return INST.space_problems(self.PLAN, cache, 64 * 10 ** 9, usage=usage, stat=stat)

    def test_one_volume_as_before(self):
        self.assertEqual(self.run_check([('/', 1)], {1: 40}, cache=str(Path.home())), [])
        self.assertEqual(len(self.run_check([('/', 1)], {1: 20}, cache=str(Path.home()))), 1)

    def test_a_cache_on_a_big_drive_does_not_hide_a_full_internal_disk(self):
        # doctor's advice when this Mac is full: point --cache at a bigger volume. The store, the staged kit and the
        # temporary folder stay on this Mac's disk: 10 GB free there must still stop the run before the erase.
        bad = self.run_check([('/Volumes/Big', 2), ('/', 1)], {1: 10, 2: 500})
        self.assertEqual(len(bad), 1)
        self.assertIn('this Mac has', bad[0])
        self.assertNotIn('/Volumes/Big', bad[0])
        # with room on both, it goes on; the cache's volume needs only the downloads
        self.assertEqual(self.run_check([('/Volumes/Big', 2), ('/', 1)], {1: 30, 2: 7}), [])
        # the downloads are copied into the store from another volume (no clones): its volume needs the whole peak
        self.assertEqual(len(self.run_check([('/Volumes/Big', 2), ('/', 1)], {1: 27, 2: 500})), 1)


if __name__ == '__main__':
    unittest.main()
